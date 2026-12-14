//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// This pure transport contract has no hedge plan. Its explicit stub checks
// the ticket only. TestLedgerIncome and TestVenueWindowHalt run the real
// joint decision with the same primary as the trading ledger.
type windowWireFixture struct{ spot.Windows }

func (f windowWireFixture) ConfirmVenueWrite(ctx context.Context, s spot.WindowScope, id int64, _ hedge.WriteApproval) error {
	return f.CheckVenueWindow(ctx, s, id)
}

// Cross the transport boundary with fresh adapters and separate connections.
// A process-local throttle or deduplicator cannot make these checks green.
func windowClient(t *testing.T, origin string, store spot.Windows, a spot.WindowApproval, n int, pair string) (*cex.Client, venue.Order) {
	t.Helper()
	x := startTrial(t, false, simvenue.Match, "desk", 0)
	rules := x.r.Rules
	rules.Pair = pair
	c, err := (cex.Window{Store: windowWireFixture{store}, Scope: windowScope(a, n)}).Client(origin, rules, time.Now)
	requireOK(t, err)
	o := x.o
	o.Key = c.Key("H-1")
	return c, o
}

func TestVenueWindowWire(t *testing.T) {
	ctx := t.Context()
	d := windowSchema(t)
	a := venueApproval()
	a.UntilUS = 100_000_000
	a.Accounts[1].Orders = 0
	one, two := postgres.New(d.a), postgres.New(d.b)
	requireOK(t, one.ApproveVenueWindow(ctx, a))
	var posts, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/order":
			posts.Add(1)
			if r.FormValue("newClientOrderId") != "H-1" || r.FormValue("symbol") != "BTCUSDT" {
				t.Error("wrong original intent")
			}
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(http.StatusTooManyRequests)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/order":
			reads.Add(1)
			if r.URL.Query().Get("origClientOrderId") != "H-1" {
				t.Error("lost original alias")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"code":-2013}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/account":
			reads.Add(1)
			w.Header().Add("Retry-After", "1")
			w.Header().Add("Retry-After", "120")
			w.WriteHeader(http.StatusTeapot)
		default:
			t.Error("unexpected request")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	admit := func(order venue.Order, n int) hedge.WriteApproval {
		entity := a.Accounts[n].Entity
		p := hedge.Permit{Order: order, Claimed: time.Now().Add(-time.Minute), Deadline: time.Now().Add(time.Minute)}
		p.Entity = entity
		return hedge.WriteApproval{Permit: p, Control: hedge.Control{Entity: entity}}
	}
	first, o := windowClient(t, srv.URL, one, a, 0, "BTC/USDT")
	if _, err := first.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) || posts.Load() != 0 {
		t.Fatal("managed call without gate")
	}
	if e, err := first.SendChecked(ctx, admit(o, 0), func() {}); !errors.Is(err, venue.ErrUnavailable) || e.State != venue.Unknown || e.Order != o {
		t.Fatal("ambiguous 429", err)
	}
	retry, _ := windowClient(t, srv.URL, two, a, 0, "BTC/USDT")
	other, q := windowClient(t, srv.URL, two, a, 1, "ETH/USDT")
	// A valid inbound fill remains evidence during a REST cooldown. The
	// handler is a hint only. It does not consume an extra request or book.
	data := []byte(`{"subscriptionId":5,"event":{"e":"executionReport","E":2000,"s":"BTCUSDT","c":"H-1","S":"BUY","o":"LIMIT","f":"IOC","q":"0.1","p":"70000","x":"TRADE","X":"FILLED","r":"NONE","i":13,"l":"0.1","z":"0.1","L":"70000","n":"0","N":null,"T":2000,"t":1,"I":11}}`)
	if v, err := retry.ExecutionReport(ctx, data, 5, o); err != nil || v.Last == nil || v.Summary.State != venue.Filled || v.Last.Key != o.Key {
		t.Fatal("lost fill during cooldown", err)
	}
	p := windowScope(a, 0)
	for _, change := range []func(*spot.WindowScope){
		func(s *spot.WindowScope) { s.UID++ }, func(s *spot.WindowScope) { s.Entity = "other" }, func(s *spot.WindowScope) { s.Batch = "other" },
		func(s *spot.WindowScope) { s.Account = "two" }, func(s *spot.WindowScope) { s.Revision++ }, func(s *spot.WindowScope) { s.Egress = "other" },
	} {
		wrong := p
		change(&wrong)
		windowWant(t, two.CheckVenueInbound(ctx, wrong), postgres.ErrCapacity)
	}
	execute(t, d.a, "UPDATE window_clock SET us=4999999")
	_, err := retry.Lookup(ctx, o.Key)
	windowWant(t, err, venue.ErrUnavailable)
	_, err = other.Lookup(ctx, q.Key)
	windowWant(t, err, venue.ErrUnavailable)
	if reads.Load() != 0 {
		t.Fatal("peer ignored cooldown")
	}
	execute(t, d.a, "UPDATE window_clock SET us=5000000")
	// The original ID cannot be sent twice, including from another symbol
	// on the same UID; the other UID has zero new orders but may still query.
	eth, peer := windowClient(t, srv.URL, one, a, 0, "ETH/USDT")
	for _, v := range []struct {
		c *cex.Client
		o venue.Order
	}{{retry, o}, {eth, peer}, {other, q}} {
		n := 0
		if v.c == other {
			n = 1
		}
		_, err = v.c.SendChecked(ctx, admit(v.o, n), func() {})
		windowWant(t, err, venue.ErrUnavailable)
	}
	_, err = other.Lookup(ctx, q.Key)
	windowWant(t, err, venue.ErrUnknown)
	_, err = retry.Lookup(ctx, o.Key)
	windowWant(t, err, venue.ErrUnknown)
	_, err = other.Balances(ctx)
	windowWant(t, err, venue.ErrUnavailable)
	execute(t, d.a, "UPDATE window_clock SET us=99000000")
	next, _ := windowClient(t, srv.URL, postgres.New(connect(t, d.cfg)), a, 0, "BTC/USDT")
	_, err = next.Lookup(ctx, o.Key)
	windowWant(t, err, venue.ErrUnavailable)
	if posts.Load() != 1 || reads.Load() != 3 {
		t.Fatal("wire counts", posts.Load(), reads.Load())
	}
	expect(t, d.b, `(SELECT raw_left=16 AND weight_left=371 AND blocked_until_us=$1 AND live_ticket=0 FROM venue_windows)
  AND (SELECT count(*)=4 AND count(*) FILTER(WHERE kind='NEW')=1 FROM venue_rest_calls)
  AND (SELECT orders_left=4 FROM venue_window_accounts WHERE uid=101)
  AND (SELECT orders_left=0 FROM venue_window_accounts WHERE uid=202)`, int64(math.MaxInt64))
	requireOK(t, other.RetireBatch(ctx))
	if _, err = retry.ExecutionReport(ctx, data, 5, o); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("inbound after retirement")
	}
}

// The other session must be able to retire the batch while HTTP is
// blocked. A late positive result is discarded. A late ban still applies.
func TestVenueWindowLateReply(t *testing.T) {
	for _, status := range []int{200, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			d := windowSchema(t)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			a := venueApproval()
			one, two := postgres.New(d.a), postgres.New(d.b)
			requireOK(t, one.ApproveVenueWindow(ctx, a))
			started, release := make(chan struct{}, 1), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return
				}
				if status == 429 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(status)
					return
				}
				_, _ = fmt.Fprint(w, `{"balances":[{"asset":"BTC","free":"0.04","locked":"0.06"}]}`)
			}))
			defer srv.Close()
			c, _ := windowClient(t, srv.URL, one, a, 0, "BTC/USDT")
			peer, _ := windowClient(t, srv.URL, two, a, 1, "ETH/USDT")
			done := make(chan error, 1)
			go func() {
				got, err := c.Balances(ctx)
				if len(got) > 0 {
					err = errors.New("accepted a late positive result")
				}
				done <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("no dispatch")
			}
			err := peer.RetireBatch(ctx)
			close(release)
			windowWant(t, <-done, venue.ErrUnknown)
			requireOK(t, err)
			requireOK(t, ctx.Err())
			deadline := int64(0)
			if status == 429 {
				deadline = 3_000_000
			}
			expect(t, d.a, `(SELECT retired FROM venue_batches) AND (SELECT raw_left=19 AND weight_left=380 AND blocked_until_us=$1 AND live_ticket=0 FROM venue_windows)`, deadline)
		})
	}
}

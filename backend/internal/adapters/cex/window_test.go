package cex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type fakeWindow struct {
	scope                          spot.WindowScope
	verify                         func(context.Context, hedge.WriteApproval) error
	uses                           []spot.WindowUse
	finished                       []int64
	checks, failAt                 int
	claimErr, finishErr, retireErr error
	stale, zero, retired           bool
}

func (f *fakeWindow) match(scope spot.WindowScope) {
	if scope != f.scope {
		panic("changed window identity")
	}
}
func (f *fakeWindow) ClaimVenueWindow(_ context.Context, s spot.WindowScope, u spot.WindowUse) (int64, error) {
	f.match(s)
	f.uses = append(f.uses, u)
	if _, valid := u.Cost(); !valid {
		panic("invalid action")
	}
	if f.zero {
		return 0, nil
	}
	return 97, f.claimErr
}
func (f *fakeWindow) CheckVenueWindow(_ context.Context, s spot.WindowScope, id int64) error {
	f.match(s)
	if id != 97 && id != 0 {
		panic("changed ticket")
	}
	f.checks++
	if f.checks == f.failAt || f.retired {
		return venue.ErrUnavailable
	}
	return nil
}
func (f *fakeWindow) ConfirmVenueWrite(ctx context.Context, s spot.WindowScope, ticket int64, a hedge.WriteApproval) error {
	f.match(s)
	if ticket != 97 {
		panic("lost ticket")
	}
	return f.verify(ctx, a)
}
func (f *fakeWindow) CheckVenueInbound(ctx context.Context, s spot.WindowScope) error {
	return f.CheckVenueWindow(ctx, s, 0)
}
func (f *fakeWindow) FinishVenueWindow(ctx context.Context, s spot.WindowScope, id, delay int64) (bool, error) {
	f.match(s)
	if id != 97 || ctx.Err() != nil {
		panic("invalid completion")
	}
	f.finished = append(f.finished, delay)
	return !f.stale, f.finishErr
}
func (f *fakeWindow) RetireVenueBatch(_ context.Context, s spot.WindowScope) error {
	f.match(s)
	f.retired = true
	return f.retireErr
}
func sharedWindow() (Window, *fakeWindow) {
	scope := spot.WindowScope{Venue: localVenue, Egress: "fixture", Batch: "batch1", Account: "desk", Revision: 1, Entity: "issuer", UID: 7}
	store := &fakeWindow{scope: scope}
	return Window{Store: store, Scope: scope}, store
}

func TestWindowIdentity(t *testing.T) {
	w, f := sharedWindow()
	owner := TrialOwner{Entity: "issuer", Trial: "C1", UID: 7}
	const base = "http://127.0.0.1:7"
	for _, configuration := range []Window{{Scope: w.Scope}, {Store: f}} {
		if c, err := configuration.Client(base, rules(), time.Now); c != nil || !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("isolated fallback")
		}
		if p, err := configuration.Rehearsal(base, rules(), time.Now, owner); p != nil || !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("unbound trial")
		}
	}
	if c, err := w.Client("https://example.invalid", rules(), time.Now); c != nil || err == nil {
		t.Fatal("nonlocal client")
	}
	if p, err := w.Rehearsal("https://example.invalid", rules(), time.Now, owner); p != nil || err == nil {
		t.Fatal("nonlocal trial")
	}
	for _, user := range []TrialOwner{{Entity: "other", Trial: "C1", UID: 7}, {Entity: "issuer", Trial: "C1", UID: 8}} {
		if _, err := w.Rehearsal(base, rules(), time.Now, user); err == nil {
			t.Fatal("wrong trial owner")
		}
	}
	c, err := w.Client(base, rules(), time.Now)
	if err != nil || c.Key("ref").Account != "windowed:batch1:desk" {
		t.Fatal("wrong managed identity", err)
	}
	if !c.inbound(t.Context()) {
		t.Fatal("incoming event unexpectedly blocked")
	}
	f.failAt = f.checks + 1
	if c.inbound(t.Context()) {
		t.Fatal("unverified incoming batch")
	}
	w.Scope.Entity = "other"
	f.retireErr = venue.ErrUnavailable
	if err = c.RetireBatch(t.Context()); !errors.Is(err, venue.ErrUnavailable) || !f.retired {
		t.Fatal("failed retirement not reported", err)
	}
	if _, err = c.Balances(t.Context()); err == nil || len(f.uses) > 0 {
		t.Fatal("local retirement ignored")
	}
}

type brokenConnection struct{ calls int }

func (d *brokenConnection) RoundTrip(*http.Request) (*http.Response, error) {
	d.calls++
	return nil, errors.New("synthetic network failure")
}
func TestWindowDisconnect(t *testing.T) {
	w, f := sharedWindow()
	c, err := w.Client("http://127.0.0.1:7", rules(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	transport := new(brokenConnection)
	c.transport = transport
	got, err := c.Lookup(t.Context(), c.Key("H-1"))
	if err != venue.ErrUnavailable || got.State != venue.Unknown || transport.calls != 1 || len(f.uses) != 1 || len(f.finished) != 1 || f.finished[0] != 0 {
		t.Fatal("disconnect must finish once without replay", err, got, transport.calls, f.uses, f.finished)
	}
}

func TestWindowREST(t *testing.T) {
	for _, tc := range []struct{ method, path, kind string }{
		{"GET", orderPath, "LOOKUP"}, {"DELETE", orderPath, "CANCEL"},
		{"GET", "/api/v3/account", "BALANCE"}, {"GET", "/api/v3/myTrades", "FILLS"},
		{"POST", orderPath, "NEW"}, {"POST", "/api/v3/account", ""},
	} {
		ref := ""
		if tc.kind == "NEW" {
			ref = "H-1"
		}
		if got := restUse(tc.method, tc.path, url.Values{"newClientOrderId": {"H-1"}}); got != (spot.WindowUse{Kind: tc.kind, Reference: ref}) {
			t.Fatal(got)
		}
	}
	for _, name := range []string{"claim", "zero", "check", "stale", "finish", "cancel", "ban", "bad-retry", "duplicate-retry", "ok", "clock"} {
		t.Run(name, func(t *testing.T) {
			w, f := sharedWindow()
			clock := now
			c, err := w.Client("http://127.0.0.1:7", rules(), func() time.Time { return clock })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wantCalls, delay, wantClaims, wantFinish := 1, int64(0), 1, 1
			var want error
			switch name {
			case "claim":
				f.claimErr = errors.New("offline")
				wantCalls, wantFinish, want = 0, 0, venue.ErrUnavailable
			case "zero":
				f.zero = true
				wantCalls, wantFinish, want = 0, 0, venue.ErrUnavailable
			case "cancel":
				cancel()
				wantCalls, wantClaims, wantFinish, want = 0, 0, 0, venue.ErrUnavailable
			case "check":
				f.failAt = 1
				wantCalls, want = 0, venue.ErrUnavailable
			case "stale":
				f.stale = true
				want = venue.ErrUnknown
			case "finish":
				f.finishErr = errors.New("ambiguous")
				want = venue.ErrUnknown
			case "ban":
				delay, want = 3000, venue.ErrUnavailable
			case "bad-retry", "duplicate-retry":
				delay, want = -1, venue.ErrUnavailable
			case "clock":
				c.now = func() time.Time { at := clock; clock = clock.Add(6 * time.Second); return at }
				wantCalls, want = 0, venue.ErrUnavailable
			}
			sent := 0
			c.transport = recorded(func(rw http.ResponseWriter, _ *http.Request) {
				sent++
				if len(f.uses) != 1 || len(f.finished) != 0 || f.checks != 1 {
					t.Error("network before admission or after finish")
				}
				if name == "ban" {
					rw.Header().Set("Retry-After", "3")
					rw.WriteHeader(429)
					cancel()
					return
				}
				if name == "duplicate-retry" {
					rw.Header().Add("Retry-After", "1")
					rw.Header().Add("Retry-After", "120")
					rw.WriteHeader(429)
					return
				}
				if name == "bad-retry" {
					rw.WriteHeader(418)
					return
				}
				_, _ = fmt.Fprint(rw, `{"balances":[{"asset":"BTC","free":"0.04","locked":"0.06"}]}`)
			})
			v, err := c.Balances(ctx)
			if !errors.Is(err, want) || sent != wantCalls || len(f.uses) != wantClaims || len(f.finished) != wantFinish ||
				wantFinish == 1 && f.finished[0] != delay || wantClaims == 1 && f.uses[0].Kind != "BALANCE" || (len(v) == 1) != (want == nil) {
				t.Fatal(name, err, sent, f.uses, f.finished, v)
			}
		})
	}
}

func TestWindowTrial(t *testing.T) {
	for _, name := range []string{"denied", "cut", "last", "delayed-finish", "ok"} {
		d := rehearsal(t)
		w, f := sharedWindow()
		p, err := w.Rehearsal(d.client.base, rules(), d.client.now, d.trial.owner)
		if err != nil {
			t.Fatal(err)
		}
		p.client.transport = d.client.transport
		calls, finished := 5, 1
		switch name {
		case "denied":
			f.claimErr = venue.ErrUnavailable
			calls, finished = 0, 0
		case "cut":
			f.failAt = 4
			calls = 3
		case "last":
			f.stale = true
		case "delayed-finish":
			p.client.now = func() time.Time {
				if len(f.finished) > 0 {
					return d.in.Route.Ends
				}
				return d.client.now()
			}
		}
		result, err := p.Run(t.Context(), d.in)
		if (err == nil) != (name == "ok") || (result != (TrialEstimate{})) != (name == "ok") || len(f.uses) != 1 ||
			f.uses[0] != (spot.WindowUse{Kind: "TRIAL", Reference: "C1"}) || len(f.finished) != finished || d.calls != calls {
			t.Fatal(name, result, err, d.calls, f.uses, f.finished)
		}
	}
}

func TestWindowWriteCheck(t *testing.T) {
	for _, name := range []string{"unguarded", "foreign", "mismatch", "allow", "deny", "cancel", "slow", "expired"} {
		t.Run(name, func(t *testing.T) {
			w, f := sharedWindow()
			at := now
			c, err := w.Client("http://127.0.0.1:7", rules(), func() time.Time { return at })
			if err != nil {
				t.Fatal(err)
			}
			o := venue.Order{Key: c.Key("H-1"), Side: venue.Buy, Quantity: value("0.1"), Limit: value("70000")}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sent, checks := 0, 0
			c.transport = recorded(func(out http.ResponseWriter, _ *http.Request) {
				if checks != 1 || len(f.finished) != 0 {
					t.Error("write before check or after release")
				}
				sent++
				_, _ = fmt.Fprint(out, receipt)
			})
			if name == "unguarded" {
				if _, err = c.SendOnce(ctx, o); err != venue.ErrUnavailable || sent != 0 || len(f.uses) > 0 {
					t.Fatal("unguarded order")
				}
				return
			}
			a := hedge.WriteApproval{Control: hedge.Control{Entity: w.Scope.Entity}, Node: "node", Permit: hedge.Permit{Order: o, OrderID: 1, Claimed: at, Deadline: at.Add(time.Second)}}
			a.Permit.Entity = w.Scope.Entity
			if name == "foreign" || name == "mismatch" {
				f.verify = func(context.Context, hedge.WriteApproval) error {
					t.Error("foreign order reached final confirmation")
					return venue.ErrUnavailable
				}
				if name == "foreign" {
					a.Permit.Entity = "other"
				} else {
					a.Control.Entity = "other"
				}
				if _, err = c.SendChecked(ctx, a, func() {}); err != venue.ErrUnavailable || sent != 0 || len(f.uses) > 0 {
					t.Fatal("foreign order charged")
				}
				return
			}
			f.verify = func(write context.Context, got hedge.WriteApproval) error {
				if got != a {
					t.Fatal("changed write approval")
				}
				if _, ok := write.Deadline(); !ok || len(f.uses) != 1 || f.checks != 1 || len(f.finished) != 0 || sent != 0 {
					t.Fatal("wrong check position")
				}
				checks++
				switch name {
				case "deny":
					return venue.ErrUnavailable
				case "cancel":
					cancel()
				case "expired":
					at = a.Permit.Deadline
				case "slow":
					at = at.Add(signedWindow + time.Millisecond)
				}
				return nil
			}
			got, err := c.SendChecked(ctx, a, func() {})
			if checks != 1 || got.Order != o || len(f.finished) != 1 || f.uses[0] != (spot.WindowUse{Kind: "NEW", Reference: "H-1"}) ||
				name == "allow" && (sent != 1 || err != nil || got.State != venue.Filled) ||
				name != "allow" && (sent != 0 || err != venue.ErrUnavailable || got.State != venue.Unknown) {
				t.Fatal(sent, checks, got, err, f.uses, f.finished)
			}
		})
	}
}

type watchClose struct {
	io.ReadCloser
	observe func()
}

func (b watchClose) Close() error {
	err := b.ReadCloser.Close()
	b.observe()
	return err
}

type observeTransport struct {
	round  http.RoundTripper
	closed func()
}

func (o observeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := o.round.RoundTrip(req)
	if err == nil {
		res.Body = watchClose{res.Body, o.closed}
	}
	return res, err
}

func TestWindowTransportEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		delay  int64
		want   error
	}{
		{"ok", 200, 0, nil},
		{"cooldown", 429, 3000, venue.ErrUnavailable},
		{"ambiguous", 418, -1, venue.ErrUnavailable},
		{"commit", 200, 0, venue.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, store := sharedWindow()
			c, err := w.Client("http://127.0.0.1:7", rules(), func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			o := venue.Order{Key: c.Key("H-1"), Side: venue.Buy, Quantity: value("0.1"), Limit: value("70000")}
			a := hedge.WriteApproval{Control: hedge.Control{Entity: w.Scope.Entity}, Node: "node", Permit: hedge.Permit{Order: o, OrderID: 1, Claimed: now, Deadline: now.Add(time.Second)}}
			a.Permit.Entity = w.Scope.Entity
			if _, err = c.SendChecked(ctx, a, nil); err != venue.ErrInvalid || len(store.uses) != 0 {
				t.Fatal("missing end callback", err)
			}
			store.verify = func(context.Context, hedge.WriteApproval) error { return nil }
			if tc.name == "commit" {
				store.finishErr = io.EOF
			}
			var phases []string
			c.transport = observeTransport{round: recorded(func(rw http.ResponseWriter, _ *http.Request) {
				phases = append(phases, "send")
				if tc.status == 429 {
					rw.Header().Set("Retry-After", "3")
				}
				rw.WriteHeader(tc.status)
				_, _ = fmt.Fprint(rw, receipt)
			}), closed: func() { phases = append(phases, "close") }}
			got, err := c.SendChecked(ctx, a, func() {
				if len(store.finished) != 0 || ctx.Err() != nil {
					t.Error("end must precede quota completion")
				}
				phases = append(phases, "end")
				cancel()
			})
			if fmt.Sprint(phases) != "[send close end]" || len(store.finished) != 1 || store.finished[0] != tc.delay ||
				err != tc.want || got.Order != o || tc.want == nil && got.State != venue.Filled || tc.want != nil && got.State != venue.Unknown {
				t.Fatal(phases, store.finished, got, err)
			}
		})
	}
}

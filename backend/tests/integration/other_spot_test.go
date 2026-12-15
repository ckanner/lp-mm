//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// Separate synthetic wire protocols share a matching engine only. The
// server validates its wire format and signature independently of the client.
type localExchange struct {
	sim      *simvenue.Simulator
	key      venue.Key
	mu       sync.Mutex
	observed venue.Order
	nonces   map[string]bool
	quoteFee amount.Decimal
}

// The deterministic matcher has zero fees. A wire fixture may impose a
// fixed commission on the first fill, reflected in its independent wallet.
func (x *localExchange) charged(ctx context.Context) ([]venue.Balance, error) {
	balances, err := x.sim.Balances(ctx)
	if err != nil || x.quoteFee.Sign() == 0 {
		return balances, err
	}
	_, quote, _ := strings.Cut(x.key.Pair, "/")
	for _, e := range x.sim.Trace() {
		if e.Kind != "FILL" || e.Key != x.key {
			continue
		}
		for i, b := range balances {
			if b.Asset == quote {
				balances[i].Available, err = b.Available.Sub(x.quoteFee)
			}
		}
		break
	}
	return balances, err
}
func (x *localExchange) commission(i int) amount.Decimal {
	if i == 0 {
		return x.quoteFee
	}
	return amount.Decimal{}
}

func (x *localExchange) original(_ context.Context, k venue.Key) (venue.Order, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.observed.Key != k {
		return venue.Order{}, venue.ErrUnknown
	}
	return x.observed, nil
}
func (x *localExchange) write(r *http.Request, side, qty, limit string) venue.Evidence {
	q, e1 := amount.ParsePositive(qty, amount.MaxScale)
	p, e2 := amount.ParsePositive(limit, amount.MaxScale)
	if e1 != nil || e2 != nil {
		panic(http.ErrAbortHandler)
	}
	o := venue.Order{Key: x.key, Side: venue.Side(side), Quantity: q, Limit: p}
	x.mu.Lock()
	x.observed = o
	x.mu.Unlock()
	e, err := x.sim.SendOnce(r.Context(), o)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	return e
}

type replayEndpoint interface {
	endpoint
	Key(string) venue.Key
	RetireBatch()
}
type replayProtocol struct {
	create func(cex.ReplayAccount) (replayEndpoint, error)
	serve  func(*localExchange, http.ResponseWriter, *http.Request)
}

func (p replayProtocol) trial(t *testing.T, m simvenue.Mode, alias string, hidden int) trial {
	t.Helper()
	y, _, _ := p.build(t, m, alias, hidden)
	return y
}
func (p replayProtocol) build(t *testing.T, m simvenue.Mode, alias string, hidden int) (trial, cex.ReplayAccount, replayEndpoint) {
	return p.buildPair(t, m, alias, hidden, "BTC/USDT")
}
func (p replayProtocol) buildPair(t *testing.T, m simvenue.Mode, alias string, hidden int, pair string) (trial, cex.ReplayAccount, replayEndpoint) {
	t.Helper()
	x := &localExchange{nonces: make(map[string]bool)}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(x, w, r) }))
	t.Cleanup(srv.Close)
	y := startTrial(t, false, m, alias, hidden)
	cfg := simvenue.Fixture(36)
	cfg.Book.Pair = pair
	y.r.Rules.Pair = pair
	cfg.Mode, cfg.EmptyLookups = m, hidden
	if m == simvenue.Reject {
		y.r.Now = time.Now
	}
	account := cex.ReplayAccount{Origin: "http://" + srv.Listener.Addr().String(), Batch: "test36", Alias: alias, Enabled: true, Rules: y.r.Rules, FeeAsset: "USDT", Now: y.r.Now, Original: x.original}
	api, err := p.create(account)
	requireOK(t, err)
	key := btcRisk
	key.Instrument = pair
	x.key = api.Key((hedge.Intent{Key: key, Trigger: "fault-16"}).ClientID())
	cfg.Venue, cfg.Account = x.key.Venue, x.key.Account
	x.sim, err = simvenue.New(cfg)
	requireOK(t, err)
	srv.Start()
	y.o.Key, y.r.Venue, y.r.Account = x.key, x.key.Venue, x.key.Account
	y.api, y.s = api, x.sim
	return y, account, api
}

// V04: both protocols can refuse an original submit without creating an
// exchange order. Exercise the real T16/T21/T22 transaction for this case.
func directRefusal(t *testing.T, x trial) {
	t.Helper()
	ctx := t.Context()
	d, _ := orderSchema(t)
	_, down := extendSchema(t, d, "00020_direct_declines")
	s, _ := configureOrders(t, d)
	r := fixtureAccount(t, d, s, x.o.Key, x.r.Rules)
	initial := riskFill(t, btcRisk, 77, "-0.1", "70000", 0)
	initial.At = orderClock(t, d).Add(-time.Second)
	apply(ctx, d.a, riskPost(initial)).check(t, nil, false)
	ctrl := postgres.New(d.b)
	gate := hedge.NewGate(s.Entity, "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, ctrl))
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	worker := gate.Bind(ctrl.CheckHedgeWrite, dispatchFixture(d.a, r, x.api).Claim, x.api, time.Now)
	worker.Decline = ctrl.RecordDecline
	e, err := worker.Dispatch(ctx, r.Intent)
	if err != nil || e.State != venue.Rejected || e.Proof() == "" || e.OrderID != "" || e.Order != x.o || x.s.Stats().Writes != 1 {
		t.Fatal(e, err, x.s.Stats())
	}
	expect(t, d.b, `(SELECT state='REJECTED' AND filled=0 AND in_flight=0 AND external_id IS NULL FROM venue_orders)
     AND (SELECT count(*)=1 AND bool_and(reason='INSUFFICIENT_FUNDS' AND evidence_ref=$1 AND remote_id='' AND channel='DIRECT') FROM hedge_reports)
     AND (SELECT bool_and(held=0 AND spent=0) FROM hedge_holds)
     AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT net=-0.1 FROM positions)
     AND (SELECT closed FROM hedge_recovery_queue)`, e.Proof())
	if _, err := ctrl.OriginalOrder(s.Entity)(ctx, x.o.Key); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("attempted recovery of non-order", err)
	}
	code(t, d.migrate(ctx, down), "LP007")
}

func (p replayProtocol) restart(t *testing.T) {
	x, cfg, old := p.build(t, simvenue.LostReply, "recover", 0)
	d := newExecution(t)
	x.permit(t, d, "A")
	x.send(t, venue.Unknown)
	old.RetireBatch()
	x.s.Reconnect()
	c := postgres.New(d.b)
	cfg.Original = c.OriginalOrder("foreign")
	foreign, err := p.create(cfg)
	requireOK(t, err)
	if _, err = foreign.Lookup(t.Context(), x.o.Key); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	cfg.Original, cfg.Enabled = c.OriginalOrder("issuer"), false
	fresh, err := p.create(cfg)
	requireOK(t, err)
	if _, err = fresh.SendOnce(t.Context(), x.o); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("disabled resend", err)
	}
	x.api = fresh
	r := x.recover(t, venue.Filled)
	apply(t.Context(), d.a, confirm(r)).check(t, nil, false)
	apply(t.Context(), d.b, confirm(r)).check(t, nil, true)
	expect(t, d.a, "(SELECT count(*)=1 FROM venue_fills) AND (SELECT in_flight=0 FROM venue_orders)")
	if x.s.Stats().Writes != 1 {
		t.Fatal(x.s.Stats())
	}
}

func (p replayProtocol) pairScopes(t *testing.T) {
	d := newExecution(t)
	execute(t, d.a, `UPDATE capacity_usage SET ceiling=14014;
       INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
       SELECT 'issuer',k,cat,k,'main','ETH' FROM (VALUES ('trading','TRADING'),('client','CLIENT'),('venue','VENUE')) a(k,cat)`)
	for _, pair := range []string{"BTC/USDT", "ETH/USDT"} {
		x, _, _ := p.buildPair(t, simvenue.Match, "desk", 0, pair)
		x.permit(t, d, pair[:3])
		x.send(t, venue.Filled)
		verified := x.recover(t, venue.Filled)
		apply(t.Context(), d.a, confirm(verified)).check(t, nil, false)
		apply(t.Context(), d.b, confirm(verified)).check(t, nil, true)
	}
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT trade_id)=1 AND count(DISTINCT venue_account)=1 AND count(DISTINCT pair)=2 FROM venue_fills)
      AND (SELECT count(*)=2 FROM journals WHERE event_kind='VENUE_FILL')`)
}

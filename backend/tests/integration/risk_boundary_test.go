//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// P01. Both real customer confirmations precede the first hedge decision.
func TestRiskCustomerFlatBeforePlanning(t *testing.T) {
	d, _ := orderSchema(t)
	ctx := t.Context()
	s, _ := configureOrders(t, d)
	r, api, sim := faultRoute(t, d, s)
	primary := postgres.New(d.b)
	gate := hedge.NewGate(s.Entity, "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, primary))
	for _, side := range []string{"SELL", "BUY"} {
		q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: side, Quantity: "0.2"}, nil)
		last := q.Levels[len(q.Levels)-1]
		if last.Quantity != "0.2" {
			t.Fatal(last)
		}
		var receipt orders.Receipt
		x := orders.Intent{ClientOrderID: "p01-" + side, QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: last.Price}
		apply(ctx, d.a, executeOrder(s, x, &receipt)).check(t, nil, false)
		if receipt.Quantity != x.Quantity || receipt.Price != x.SeenPrice || receipt.Side != side {
			t.Fatal(receipt)
		}
	}
	var plan postgres.HedgeResult
	requireOK(t, apply(ctx, d.a, reserveHedge(r, &plan)).err)
	if plan.ID != 0 || plan.Reason != "FLAT" || plan.Decision.Alarm || plan.Decision.Mode != risk.Hold {
		t.Fatal(plan)
	}
	// The writer gate rejects the missing plan before allocation. Verify the
	// underlying allocator cannot create a dispatch from the intent either.
	claim := dispatchFixture(d.a, r, api).Claim
	if _, err := claim(ctx, r.Intent); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	blocked := gate.Bind(primary.CheckHedgeWrite, claim, api, time.Now)
	if _, err := blocked.Dispatch(ctx, r.Intent); !errors.Is(err, venue.ErrUnavailable) || sim.Stats().Sends != 0 || sim.Stats().Writes != 0 {
		t.Fatal(err, sim.Stats())
	}
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT side)=2 AND bool_and(quantity=0.2) FROM customer_trades)
 AND (SELECT count(*)=2 AND count(DISTINCT trade_id)=2 FROM order_receipts)
 AND (SELECT count(*)=2 AND count(DISTINCT j.id)=2 AND bool_and(j.line_count=4)
   FROM obligations o JOIN journals j ON j.entity_id=o.entity_id AND j.id=o.journal_id
   WHERE j.reference=o.trade_id::text AND j.event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=2 FROM risk_events WHERE kind='CLIENT')
 AND (SELECT count(*)=2 AND sum(quantity)=0 AND bool_and(abs(quantity)=0.2) FROM risk_legs)
 AND (SELECT count(*)=1 AND bool_and(net=0 AND revision=2 AND reason='FLAT') FROM positions)
 AND NOT EXISTS (SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM hedge_holds)
 AND NOT EXISTS (SELECT FROM hedge_dispatches) AND NOT EXISTS(SELECT FROM venue_orders)`)
}

// The books have matching prices and sufficient depth. Use zero
// fees to isolate the two protection boundaries from the fee-inclusive tests.
func boundaryVenue(t *testing.T, d *database, bid, ask string) (postgres.HedgeRequest, *simvenue.Simulator, *hedge.Gate) {
	t.Helper()
	ctx := t.Context()
	start := startExecution()
	store := postgres.New(d.b)
	_, err := store.ChangeExecution(ctx, start)
	requireOK(t, err)
	g := hedge.NewGate(start.Entity, "spot-1", start.Writer)
	requireOK(t, g.Sync(ctx, store))
	stockFixture(t, d, "1000")
	r := hedgeRequest(t, d, btcRisk)
	r.Routes[0].FeeRate = riskUnits(t, "0")
	r.Risk.Config.ForcedTolerance = units(t, "0.03")
	r.Risk.Bid, r.Risk.Ask = units(t, bid), units(t, ask)
	cfg := simvenue.Fixture(88)
	cfg.Start = orderClock(t, d)
	cfg.Venue, cfg.Account, cfg.Mode = "alpha", "demo", simvenue.Match
	cfg.Book.Bids = []venue.Level{{Price: r.Risk.Bid, Quantity: units(t, "1")}}
	cfg.Book.Asks = []venue.Level{{Price: r.Risk.Ask, Quantity: units(t, "1")}}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, key, r.Routes[0].Session, 2, bid, [2]string{ask, "1"})
	return r, sim, g
}

func boundaryWire(t *testing.T, d *database, g *hedge.Gate, r postgres.HedgeRequest, sim *simvenue.Simulator, side venue.Side, qty, price, net string) {
	t.Helper()
	ctx := t.Context()
	claim := dispatchFixture(d.a, r, sim).Claim
	send := g.Bind(postgres.New(d.b).CheckHedgeWrite, claim, sim, time.Now)
	e, err := send.Dispatch(ctx, r.Intent)
	requireOK(t, err)
	if sim.Stats().Writes != 1 || e.State != venue.Filled || e.Order.Key.ClientID != r.Intent.ClientID() || e.Order.Side != side || e.Order.Quantity.String() != qty || e.Filled.String() != qty || e.Order.Limit.String() != price {
		t.Fatal(e, sim.Stats())
	}
	proof, fills, err := rWithClock(r).Recover(ctx, sim, e.Order)
	requireOK(t, err)
	if len(fills) != 1 || fills[0].Quantity.String() != qty || fills[0].Price.String() != price {
		t.Fatal(fills)
	}
	report := hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "recovery", Reference: "boundary", Evidence: proof, Fills: fills}
	reported(t, d.b, report, hedge.Applied)
	reported(t, d.a, report, hedge.Duplicate)
	if _, err = send.Dispatch(ctx, r.Intent); !errors.Is(err, venue.ErrUnavailable) || sim.Stats().Writes != 1 || sim.Stats().Sends != 1 {
		t.Fatal(err, sim.Stats())
	}
	if _, err = claim(ctx, r.Intent); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(net=$1::numeric) FROM positions)
 AND (SELECT count(*)=1 AND bool_and(state='FILLED' AND in_flight=0) FROM venue_orders)
 AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND NOT EXISTS (SELECT FROM hedge_holds WHERE held<>0)`, net)
}

func TestRiskBandBothSides(t *testing.T) {
	d, _ := hedgeSchema(t)
	stockFixture(t, d, "1000")
	r := hedgeRequest(t, d, btcRisk)
	for i, tc := range []struct{ fill, net string }{{"0.1", "0.1"}, {"-0.2", "-0.1"}, {"0.19", "0.09"}} {
		hedgePosition(t, d, btcRisk, int64(i+1), tc.fill)
		r.Intent.Trigger = "band-" + tc.net
		var plan postgres.HedgeResult
		requireOK(t, apply(t.Context(), d.a, reserveHedge(r, &plan)).err)
		x := plan.Decision
		if plan.ID != 0 || x.Net.String() != tc.net || x.Alarm || x.BlockBuy || x.BlockSell || x.Mode != risk.Hold || x.Reason != "IN_BAND" || !x.DueAt.After(x.At) {
			t.Fatal(plan)
		}
		expect(t, d.b, `(SELECT p.net=$1::numeric AND p.reason='IN_BAND' AND p.wake_us=$2 AND p.excess_us=0
 AND p.wake_us=e.confirmed_us+3600000000 AND p.revision=$3
 FROM positions p JOIN risk_legs l USING (entity_id,instrument,revision)
 JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id)
 AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM venue_orders)`, tc.net, x.DueAt.UnixMicro(), i+1)
	}
}

func TestRiskMirrorPending(t *testing.T) {
	for _, tc := range []struct {
		name, initial, pending, fill, net, target, extra, totalBuy, totalSell string
	}{
		{"long", "0.18", "-0.08", "0.17", "0.35", "-0.25", "-0.17", "0", "0.25"},
		{"short", "-0.18", "0.08", "-0.17", "-0.35", "0.25", "0.17", "0.25", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := hedgeSchema(t)
			stockFixture(t, d, "1000")
			r := hedgeRequest(t, d, btcRisk)
			hedgePosition(t, d, btcRisk, 1, tc.initial)
			var first, add, other postgres.HedgeResult
			apply(t.Context(), d.a, reserveHedge(r, &first)).check(t, nil, false)
			if first.ID <= 0 || first.Decision.Sendable.String() != tc.pending {
				t.Fatal(first)
			}
			hedgePosition(t, d, btcRisk, 2, tc.fill)
			r.Intent.Trigger = "second"
			id, wait := d.contend(t, reserveHedge(r, &add), reserveHedge(r, &other), false)
			if wait.check(t, nil, true) != id || !other.Replay || add.ID == first.ID || add.ID != other.ID || add.Decision.Net.String() != tc.net || add.Decision.Target.String() != tc.target || add.Decision.Sendable.String() != tc.extra {
				t.Fatal(add, other)
			}
			// A distinct trigger re-evaluates the live portfolio. Matching a
			// previously reserved trigger above exercises a different path.
			r.Intent.Trigger = "recompute"
			var next postgres.HedgeResult
			requireOK(t, apply(t.Context(), d.a, reserveHedge(r, &next)).err)
			if next.ID != 0 || next.Replay || next.Reason != "PENDING" || next.Decision.Sendable.Sign() != 0 ||
				next.Decision.Target.String() != tc.target || next.Decision.Pending.Buy.String() != tc.totalBuy ||
				next.Decision.Pending.Sell.String() != tc.totalSell {
				t.Fatal(next)
			}
			assertPending(t, d.b, btcRisk, tc.totalBuy, tc.totalSell)
			if tc.totalSell != "0" {
				expect(t, d.a, `(SELECT count(*)=4 FROM hedge_holds)
 AND (SELECT sum(held)=0.25 FROM hedge_holds WHERE asset='BTC')
 AND (SELECT sum(held)=0.024975 FROM hedge_holds WHERE asset='USDT')`)
			} else {
				expect(t, d.a, `(SELECT count(*)=2 AND bool_and(asset='USDT') AND sum(held)=25.050025 FROM hedge_holds)`)
			}
			expect(t, d.a, `(SELECT count(*)=2 AND sum(quantity)=0.25 AND count(DISTINCT side)=1 FROM hedge_plans)
 AND NOT EXISTS (SELECT FROM venue_orders)`)
		})
	}
}

func TestRiskProtectedPrices(t *testing.T) {
	for _, tc := range []struct {
		name, position, bid, ask, protection, remaining string
		side                                            venue.Side
		send                                            bool
	}{
		{"sell-at-limit", "0.3", "99", "100", "99", "0.1", venue.Sell, true},
		{"buy-at-limit", "-0.3", "100", "101", "101", "-0.1", venue.Buy, true},
		{"sell-one-tick-low", "0.3", "98.99", "100", "99", "0.3", venue.Sell, false},
		{"buy-one-tick-high", "-0.3", "100", "101.01", "101", "-0.3", venue.Buy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := recoverySchema(t)
			r, sim, g := boundaryVenue(t, d, tc.bid, tc.ask)
			hedgePosition(t, d, btcRisk, 1, tc.position)
			var p postgres.HedgeResult
			requireOK(t, apply(t.Context(), d.a, reserveHedge(r, &p)).err)
			x := p.Decision
			if x.Mode != risk.Normal || x.LimitPrice.String() != tc.protection || x.Target.Abs().String() != "0.2" || x.Net.String() != tc.position {
				t.Fatal(p)
			}
			if tc.send {
				if p.ID <= 0 || x.Sendable != x.Target || x.Reason != "ELIGIBLE" {
					t.Fatal(p)
				}
				boundaryWire(t, d, g, r, sim, tc.side, "0.2", tc.protection, tc.remaining)
				return
			}
			if p.ID != 0 || x.Sendable.Sign() != 0 || x.Reason != "PRICE_PROTECTION" || x.Alarm || sim.Stats().Sends != 0 {
				t.Fatal(p, sim.Stats())
			}
			expect(t, d.b, `(SELECT net=$1::numeric AND reason='PRICE_PROTECTION' AND excess_us>0 FROM positions)
 AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_orders)`, tc.remaining)
		})
	}
}

func TestRiskMinimumCrossing(t *testing.T) {
	d, _ := recoverySchema(t)
	r, sim, g := boundaryVenue(t, d, "99.9", "100.1")
	r.Risk.Config.Long.Band = riskUnits(t, "0")
	r.Risk.Config.Short.Band = riskUnits(t, "0")
	hedgePosition(t, d, btcRisk, 1, "0.004")
	var first, second postgres.HedgeResult
	requireOK(t, apply(t.Context(), d.a, reserveHedge(r, &first)).err)
	if first.ID != 0 || first.Reason != "BELOW_MINIMUM" || first.Decision.Alarm || !first.Decision.ExcessSince.IsZero() || sim.Stats().Writes != 0 {
		t.Fatal(first)
	}
	expect(t, d.b, `(SELECT net=0.004 AND excess_us=0 AND reason='BELOW_MINIMUM' FROM positions) AND NOT EXISTS(SELECT FROM hedge_plans)`)
	hedgePosition(t, d, btcRisk, 2, "0.006")
	r.Intent.Trigger = "at-minimum"
	apply(t.Context(), d.b, reserveHedge(r, &second)).check(t, nil, false)
	x := second.Decision
	if x.Mode != risk.Normal || x.Target.String() != "-0.01" || x.Sendable != x.Target || !x.ExcessSince.Equal(x.At) || !x.DueAt.Equal(x.At.Add(10*time.Second)) {
		t.Fatal(second)
	}
	expect(t, d.a, `(SELECT net=0.01 AND excess_us=$1 FROM positions) AND (SELECT count(*)=1 FROM hedge_plans)`, x.At.UnixMicro())
	boundaryWire(t, d, g, r, sim, venue.Sell, "0.01", "99.9", "0")
}

// A prior decision below the normal floor is persisted using the actual
// transaction API. Its 10 s excess deadline is past at the next DB read,
// while the 30 s lot deadline is still in the future.
func TestRiskForceAfterWait(t *testing.T) {
	for _, bid := range []string{"98.99", "96.99"} {
		t.Run(bid, func(t *testing.T) {
			d, _ := recoverySchema(t)
			r, sim, g := boundaryVenue(t, d, bid, "100")
			fill := riskFill(t, btcRisk, 10001, "0.3", "100", 0)
			fill.At = orderClock(t, d).Add(-11 * time.Second)
			apply(t.Context(), d.a, riskPost(fill)).check(t, nil, false)
			before := r.Risk
			before.At = fill.At
			var x risk.Decision
			apply(t.Context(), d.b, riskRun(before, r.Marks, &x)).check(t, nil, false)
			if x.Mode != risk.Normal || x.Reason != "PRICE_PROTECTION" || x.Target.String() != "-0.2" || x.Sendable.Sign() != 0 || x.LimitPrice.String() != "99" || !x.DueAt.Equal(fill.At.Add(10*time.Second)) || x.Alarm {
				t.Fatal(x)
			}
			expect(t, d.a, `(SELECT net=0.3 AND excess_us=$1 AND wake_us=$2 FROM positions)
 AND NOT EXISTS(SELECT FROM hedge_plans)`, fill.At.UnixMicro(), x.DueAt.UnixMicro())
			var plan postgres.HedgeResult
			requireOK(t, apply(t.Context(), d.a, reserveHedge(r, &plan)).err)
			y := plan.Decision
			if y.Mode != risk.Forced || !y.ExcessSince.Equal(fill.At) || !y.DueAt.Equal(x.DueAt) || y.Target != x.Target || y.LimitPrice.String() != "97" {
				t.Fatal(plan)
			}
			if bid == "98.99" {
				if plan.ID <= 0 || y.Sendable.String() != "-0.2" || y.Reason != "ELIGIBLE" {
					t.Fatal(plan)
				}
				expect(t, d.a, `(SELECT mode='FORCED' AND side='SELL' AND quantity=0.2 AND limit_price=98.99 FROM hedge_plans)`)
				boundaryWire(t, d, g, r, sim, venue.Sell, "0.2", bid, "0.1")
				return
			}
			if plan.ID != 0 || y.Sendable.Sign() != 0 || y.Reason != "PRICE_PROTECTION" || !y.Alarm || !y.BlockBuy || y.BlockSell || sim.Stats().Sends != 0 {
				t.Fatal(plan)
			}
			expect(t, d.a, `(SELECT p.net=0.3 AND p.excess_us=$1 AND p.reason='PRICE_PROTECTION'
 AND a.reason='PRICE_PROTECTION' AND a.detail->>'alarm'='true' AND a.detail->>'sendable'='0'
 AND a.detail->>'block_buy'='true' AND a.detail->>'block_sell'='false'
 FROM positions p JOIN risk_actions a ON (a.entity_id,a.instrument,a.id,a.revision)=(p.entity_id,p.instrument,p.control_id,p.revision))
 AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_orders)`, fill.At.UnixMicro())
		})
	}
}

func TestRiskStopAtLoss(t *testing.T) {
	d, _ := recoverySchema(t)
	r, sim, g := boundaryVenue(t, d, "98", "100")
	hedgePosition(t, d, btcRisk, 1, "0.5")
	var p postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(r, &p)).check(t, nil, false)
	x := p.Decision
	if x.Mode != risk.Stop || !x.Alarm || !x.StopLatched || !x.BlockBuy || !x.BlockSell || x.Target.String() != "-0.5" || x.Sendable != x.Target || x.LimitPrice.String() != "97" {
		t.Fatal(p)
	}
	expect(t, d.b, `(SELECT mode='STOP' AND side='SELL' AND quantity=0.5 AND limit_price=98 FROM hedge_plans)`)
	boundaryWire(t, d, g, r, sim, venue.Sell, "0.5", "98", "0")
	expect(t, d.b, `(SELECT stopped AND realized=-1 AND net=0 FROM positions)`)
}

//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type overlapCase struct {
	name, bid                string
	mode                     risk.Mode
	reason, target, sendable string
}

// S08. Each case starts with an acknowledged sell, not a synthetic pending
// field. The first lot expires while a younger lot is still inside its window.
func TestBandOverlapAtExpiry(t *testing.T) {
	for _, tc := range []overlapCase{
		{"normal", "99.9", risk.Expired, "ELIGIBLE", "-0.05", "-0.03"},
		{"minimum", "99.9", risk.Expired, "BELOW_MINIMUM", "-0.05", "0"},
		{"protection", "98.99", risk.Expired, "PRICE_PROTECTION", "-0.05", "0"},
		{"stop", "99", risk.Stop, "ELIGIBLE", "-0.13", "-0.11"},
		{"halt", "99", risk.Halted, "HALTED", "-0.13", "0"},
		{"flip", "99.9", risk.Reconcile, "PENDING_CONFLICT", "0", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) { runBandOverlap(t, tc) })
	}
}

func runBandOverlap(t *testing.T, tc overlapCase) {
	ctx := t.Context()
	d, _ := recoverySchema(t)
	control := postgres.New(d.b)
	enable := startExecution()
	enable.Required = []string{"spot-1"}
	_, err := control.ChangeExecution(ctx, enable)
	requireOK(t, err)
	gate := hedge.NewGate(enable.Entity, "spot-1", enable.Writer)
	requireOK(t, gate.Sync(ctx, control))
	stockFixture(t, d, "100")
	r := hedgeRequest(t, d, btcRisk)
	r.Risk.Bid, r.Risk.Ask = units(t, "99.9"), units(t, "100.1")
	stop := tc.mode == risk.Stop || tc.mode == risk.Halted
	if stop {
		// The restored bid is exactly one dollar below cost on 0.13 BTC.
		r.Risk.Config.MaxLossUSD = units(t, "0.13")
	}
	start := orderClock(t, d)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	post := func(ref, side, qty string, when time.Time) int64 {
		t.Helper()
		base := riskCustomer(t, side, false)
		level := pricing.Level{Price: base.Price, Quantity: base.Quantity, Amount: base.Amount, Spot: base.Legs[0].Source}
		a, err := legs.Split(base.Plan, side, level, units(t, qty))
		requireOK(t, err)
		return apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.ApplyRisk(ctx, ref, a, when, riskWindow(btcRisk))
		}).check(t, nil, false)
	}

	origin := post("open", pricing.Sell, "0.12", start)
	var first postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &first)).check(t, nil, false)
	receiver := &bandReceiver{}
	sender := gate.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, r, receiver).Claim, receiver, time.Now)
	ack, err := sender.Dispatch(ctx, r.Intent)
	requireOK(t, err)
	if first.Decision.Mode != risk.Normal || receiver.writes != 1 || ack.Order.Side != venue.Sell ||
		ack.Order.Quantity.String() != "0.02" || !ack.At.Before(at(20)) {
		t.Fatal("missing original excess sell", first, ack)
	}
	reported(t, d.b, hedge.Report{Intent: r.Intent, Channel: hedge.Push, Sequence: 1,
		Actor: "receiver", Reference: "original", Evidence: ack}, hedge.Acknowledged)

	// Re-enter the band and actually clear the old excess timer. Otherwise
	// the first crossing would still use the wider FORCED tolerance.
	post("offset", pricing.Buy, "0.07", at(20))
	r.Intent.Trigger = "inside"
	inside := bandReserve(t, d.a, r, at(20))
	if inside.ID != 0 || inside.Reason != "PENDING" || inside.Decision.Net.String() != "0.05" ||
		!inside.Decision.ExcessSince.IsZero() || !inside.Decision.DueAt.Equal(at(30)) {
		t.Fatal("old excess timer survived reduction", inside)
	}

	// The second lot is confirmed, then the feed drops before the planner
	// runs. The missing quote prevents an early 0.01 reservation.
	young := post("young", pricing.Sell, "0.08", at(25))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	requireOK(t, control.CloseFeed(ctx, key, r.Routes[0].Session))
	r.Intent.Trigger = "outage"
	r.Risk.Bid, r.Risk.Ask = riskUnits(t, "0"), riskUnits(t, "0")
	outage := bandReserve(t, d.a, r, at(25))
	x := outage.Decision
	if outage.ID != 0 || x.Mode != risk.Normal || x.Reason != "NO_MARKET" || !x.ExcessSince.Equal(at(25)) ||
		!x.DueAt.Equal(at(30)) || x.Net.String() != "0.13" || x.Target.String() != "-0.03" ||
		x.Pending.Sell.String() != "0.02" || x.Sendable.Sign() != 0 {
		t.Fatal("outage must not advance or defer the sell", outage)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM hedge_plans)
 AND (SELECT detail->>'available'='false' AND reason='NO_MARKET' FROM risk_actions WHERE id=$1)`, x.ControlID)

	gen, err := control.OpenFeed(ctx, key)
	requireOK(t, err)
	if gen <= r.Routes[0].Session {
		t.Fatal("feed not replaced")
	}
	r.Routes[0].Session = gen
	r.Risk.Bid, r.Risk.Ask = units(t, tc.bid), units(t, "100.1")
	publishOrderBook(t, d, key, gen, 1, tc.bid, [2]string{"100.1", "1"})
	net, due := "0.13", at(30)
	var flip int64
	if tc.mode == risk.Reconcile {
		flip = post("flip", pricing.Buy, "0.14", at(26))
		net, due = "-0.01", at(71) // 45s short window, unrelated to the old long.
	}
	if tc.reason == "BELOW_MINIMUM" {
		// The earlier 0.02 was valid when approved. A new 0.04 minimum
		// applies only to future orders, including the 0.03 expiry remainder.
		r.Risk.Config.Revision++
		r.Risk.Config.Minimum = units(t, "0.04")
	}
	if tc.mode == risk.Halted {
		halt, err := control.ChangeExecution(ctx, stopExecution())
		requireOK(t, err)
		requireOK(t, gate.Sync(ctx, control))
		r.Risk.Halted = halt.Halted
	}
	r.Intent.Trigger = "overlap"
	plan := bandReserve(t, d.a, r, at(30))
	y := plan.Decision
	active := tc.sendable != "0"
	if (plan.ID > 0) != active || y.Mode != tc.mode || y.Reason != tc.reason || y.StopLatched != stop ||
		y.Target.String() != tc.target || y.Sendable.String() != tc.sendable || y.Net.String() != net ||
		y.Pending.Sell.String() != "0.02" || y.Pending.Buy.Sign() != 0 || !y.DueAt.Equal(due) ||
		y.Alarm != (!active || stop) || y.BlockBuy != y.Alarm || y.BlockSell != (stop || flip != 0) {
		t.Fatal("wrong overlap decision", tc, plan)
	}
	p := riskCheck(t, d.b, btcRisk, net, "100", "0")
	if flip != 0 {
		if len(p.Lots) != 1 || p.Lots[0].EventID != flip || p.Lots[0].Quantity.String() != "0.01" ||
			!p.Lots[0].OpenedAt.Equal(at(26)) || !p.Lots[0].DueAt.Equal(at(71)) {
			t.Fatal("flip inherited old deadline", p)
		}
	} else if len(p.Lots) != 2 || p.Lots[0].EventID != origin || p.Lots[0].Quantity.String() != "0.05" ||
		!p.Lots[0].DueAt.Equal(at(30)) || p.Lots[1].EventID != young || p.Lots[1].Quantity.String() != "0.08" ||
		!p.Lots[1].DueAt.Equal(at(55)) {
		t.Fatal("overlap changed lots", p)
	}
	expect(t, d.b, `(SELECT p.reason=$2 AND a.reason=$2 AND p.stopped=$3 AND a.at_us=$4
 AND a.detail->>'mode'=$5 AND a.detail->>'pending_sell'='0.02' AND a.detail->>'pending_buy'='0'
 AND a.detail->>'target'=$6 AND a.detail->>'sendable'=$7 AND (a.detail->>'due_us')::bigint=$8
 AND (a.detail->>'stop')::boolean=$3 AND (a.detail->>'alarm')::boolean=$9
 AND a.detail->>'available'='true' AND a.detail->>'long_band'='0.1' AND p.wake_us=$8
 AND a.detail->>'bid'=$10 AND a.detail->>'minimum'=$11 AND a.detail->>'max_loss'=$12
 FROM positions p JOIN risk_actions a ON (a.entity_id,a.instrument,a.revision,a.id)=(p.entity_id,p.instrument,p.revision,p.control_id)
 WHERE p.control_id=$1)`, y.ControlID, tc.reason, stop, at(30).UnixMicro(), string(tc.mode), tc.target, tc.sendable, due.UnixMicro(), y.Alarm,
		tc.bid, r.Risk.Config.Minimum.String(), r.Risk.Config.MaxLossUSD.String())
	writeOverlap(t, d, gate, r, plan, tc)
	assertPending(t, d.b, btcRisk, "0", "0.02")
	expect(t, d.b, `(SELECT o.in_flight=0.02 AND o.state='SENDING' AND NOT q.closed AND r.outcome='ACK'
 FROM venue_orders o JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id)
 JOIN hedge_reports r ON (r.entity_id,r.order_id)=(o.entity_id,o.id) WHERE o.plan_id=$1 AND o.client_order_id=$2)
 AND (SELECT count(*)=2 AND bool_and(held=original AND spent=0)
 AND sum(held) FILTER (WHERE asset='BTC')=0.02 AND sum(held) FILTER (WHERE asset='USDT')=0.001998
 FROM hedge_holds WHERE plan_id=$1)
 AND NOT EXISTS(SELECT FROM hedge_withdrawals)`, first.ID, ack.Order.Key.ClientID)
}

// Attempt exactly the same writer path even when the planner returned no
// reservation. A blocked case must have neither a plan nor a simulator call.
func writeOverlap(t *testing.T, d *database, gate *hedge.Gate, r postgres.HedgeRequest, plan postgres.HedgeResult, tc overlapCase) {
	t.Helper()
	ctx := t.Context()
	clock := &bandClock{Conn: d.a, at: plan.Decision.At.Add(time.Microsecond)}
	cfg := simvenue.Fixture(908)
	cfg.Venue, cfg.Account, cfg.Start = "alpha", "demo", clock.at
	cfg.BaseBalance, cfg.QuoteBalance = units(t, "1.98"), units(t, "99.998002")
	cfg.Book.Bids = []venue.Level{{Price: r.Risk.Bid, Quantity: units(t, "1")}}
	cfg.Book.Asks = []venue.Level{{Price: r.Risk.Ask, Quantity: units(t, "1")}}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	route := r.Routes[0]
	route.Now = func() time.Time { return clock.at }
	store := postgres.New(d.b)
	writer := gate.Bind(store.CheckHedgeWrite, func(ctx context.Context, i hedge.Intent) (hedge.Permit, error) {
		r.Intent = i
		return postgres.New(clock).AcquireHedge(ctx, r)
	}, bandWire{route, sim}, route.Now)
	reply, err := writer.Dispatch(ctx, r.Intent)
	if tc.sendable == "0" {
		if !errors.Is(err, venue.ErrUnavailable) || clock.reads != 0 || sim.Stats() != (simvenue.Stats{}) {
			t.Fatal("blocked case reached writer", err, clock.reads, sim.Stats())
		}
		expect(t, d.b, `(SELECT count(*)=1 FROM hedge_plans) AND (SELECT count(*)=1 FROM hedge_dispatches)
 AND (SELECT count(*)=1 FROM venue_orders) AND (SELECT count(*)=2 FROM hedge_holds)
 AND NOT EXISTS(SELECT FROM venue_fills)`)
		return
	}
	requireOK(t, err)
	qty := riskUnits(t, tc.sendable).Abs()
	w := sim.LastWrite()
	if clock.reads != 1 || sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1}) || w.Kind != "WRITE" ||
		w.Key != reply.Order.Key || w.Key.ClientID != r.Intent.ClientID() || w.Side != venue.Sell || w.Quantity != qty.String() ||
		w.Limit != tc.bid || w.At.Before(clock.at) || !w.At.Before(reply.At) ||
		reply.State != venue.Filled || reply.Filled != qty {
		t.Fatal("overlap must write only the uncovered remainder", w, reply, sim.Stats())
	}
	expect(t, d.b, `(SELECT d.claimed_us=$2 AND d.claimed_us<=$3 AND $3<d.deadline_us
 AND o.client_order_id=$4 AND o.state='SENDING' AND o.in_flight=$5 AND NOT q.closed
 FROM hedge_dispatches d JOIN venue_orders o ON (o.entity_id,o.id,o.plan_id)=(d.entity_id,d.order_id,d.plan_id)
 JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id) WHERE d.plan_id=$1)`,
		plan.ID, clock.at.UnixMicro(), w.At.UnixMicro(), w.Key.ClientID, qty.String())
	total, net, realized := "0.05", "0.1", "-0.003"
	if tc.mode == risk.Stop {
		total, net, realized = "0.13", "0.02", "-0.11"
	}
	assertPending(t, d.b, btcRisk, "0", total)
	proof, fills, err := route.Recover(ctx, sim, reply.Order)
	requireOK(t, err)
	if proof != reply || len(fills) != 1 || fills[0].Quantity != qty || fills[0].Price != r.Risk.Bid {
		t.Fatal("unverified overlap fill", proof, fills)
	}
	report := hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "overlap-fill", Evidence: proof, Fills: fills}
	reported(t, d.b, report, hedge.Applied)
	reported(t, d.a, report, hedge.Duplicate)
	after := riskCheck(t, d.b, btcRisk, net, "100", realized)
	// Normal expiry leaves 0.02 of the old lot and all of the young lot.
	// A stop consumes the entire old lot and leaves only 0.02 of the young.
	count, due := 2, plan.Decision.At
	if tc.mode == risk.Stop {
		count, due = 1, due.Add(25*time.Second)
	}
	if len(after.Lots) != count || !after.Lots[0].DueAt.Equal(due) || after.Lots[0].Quantity.String() != "0.02" ||
		after.Stopped != (tc.mode == risk.Stop) || !after.Lots[count-1].DueAt.Equal(plan.Decision.At.Add(25*time.Second)) {
		t.Fatal("wrong FIFO remainder after fill", after)
	}
	expect(t, d.b, `(SELECT count(*)=2 FROM hedge_plans) AND (SELECT count(*)=2 FROM hedge_dispatches)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT count(*)=1 AND bool_and(quantity=$1::text::numeric AND trade_id=$2) FROM venue_fills)
 AND (SELECT count(*)=2 AND bool_and(held=0 AND spent=CASE WHEN asset='BTC' THEN $1::text::numeric ELSE 0 END)
 FROM hedge_holds WHERE plan_id=$3)`, qty.String(), fills[0].TradeID, plan.ID)
}

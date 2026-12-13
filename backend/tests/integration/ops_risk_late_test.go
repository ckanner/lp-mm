//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Execution time and commit order diverge when the original send loses
// its reply and another customer order crosses the position through zero.
func TestTraderRiskLateLots(t *testing.T) {
	d, _ := orderSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	ctx := t.Context()
	s, policy := configureOrders(t, d)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	hedgeBook(t, d, btcRisk, s.Live[key], 2, "100.1")
	req := hedgeContract(t, btcRisk, s.Live[key])
	control := s.Controls[key.Pair]
	control.Config, control.USDPerBase, control.Window = req.Risk.Config, req.Risk.USDPerBase, riskWindow(btcRisk)
	s.Controls[key.Pair] = control
	policy.Tiers = []orders.Tier{{Through: "0.4", ExtraBPS: "0"}}
	policy.GlobalBPS = "0"
	apply(ctx, d.a, tradingRule(s, key.Pair, policy, 1)).check(t, nil, false)
	trade := func(side, qty, price string) orders.Receipt {
		t.Helper()
		q := orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: side, Quantity: qty}, nil)
		x := orders.Intent{ClientOrderID: "late-" + side, QuoteID: q.QuoteID, Quantity: qty, SeenPrice: price}
		var out orders.Receipt
		apply(ctx, d.a, executeOrder(s, x, &out)).check(t, nil, false)
		return out
	}
	trader := ops.Operator{Entity: btcRisk.Entity, Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1}
	read := func() ops.Position {
		t.Helper()
		var r ops.Risk
		requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			r, err = f.TraderRisk(ctx, trader)
			return err
		}))
		if len(r.Positions) != 1 || r.Positions[0].Since == nil || r.Positions[0].DueAt == nil {
			t.Fatal("missing clocks")
		}
		return r.Positions[0]
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	// Keep distinct events distinguishable in the millisecond wire format.
	advance := func(at time.Time) {
		t.Helper()
		execute(t, d.a, "SELECT pg_sleep_until($1::timestamptz + interval '1 millisecond')", at)
	}
	initial := trade("BUY", "0.3", "100.1")
	advance(initial.FilledAt)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	var planned int64
	requireOK(t, d.b.QueryRow(ctx, "SELECT planned_us FROM hedge_plans WHERE entity_id=$1 AND id=$2", btcRisk.Entity, plan.ID).Scan(&planned))
	held := read()
	if held.Net != "-0.3" || held.Pending != "0.2" || held.ExternalOrderID != "" || held.Reason != "UNVERIFIED" ||
		held.Sendable == nil || *held.Sendable != "0" || *held.Since != stamp(time.UnixMicro(planned)) ||
		*held.DueAt != stamp(initial.FilledAt.Add(control.Window.ShortWait)) {
		t.Fatal("reserved hedge clocks")
	}
	permit, err := postgres.New(d.a).AcquireHedge(ctx, req)
	requireOK(t, err)
	sim := hedgeSimulator(t, simvenue.LostReply)
	if _, err = sim.SendOnce(ctx, permit.Order); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	events := sim.Trace()
	// The simulator emits events on a 1 ms grid. Cross that clock on the
	// primary before accepting the second order; never fabricate a fill time.
	advance(events[len(events)-1].At)
	flip := trade("SELL", "0.4", "99.9")
	var sent time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT sending_at FROM venue_orders WHERE entity_id=$1 AND id=$2", btcRisk.Entity, permit.OrderID).Scan(&sent))
	waiting := read()
	if waiting.Net != "0.1" || waiting.Pending != "0.2" || waiting.Reason != "UNVERIFIED" || waiting.Sendable == nil || *waiting.Sendable != "0" ||
		waiting.ExternalOrderID == "" || *waiting.Since != stamp(sent) || *waiting.Since >= stamp(flip.FilledAt) || *waiting.DueAt != stamp(flip.FilledAt.Add(control.Window.LongWait)) {
		t.Fatal("in-flight clocks")
	}

	sim.Reconnect()
	e, err := sim.Lookup(ctx, permit.Order.Key)
	requireOK(t, err)
	fills, err := sim.Fills(ctx, permit.Order.Key)
	requireOK(t, err)
	if len(fills) != 1 || e.State != venue.Filled || sim.Stats().Writes != 1 || fills[0].At.Before(permit.Claimed) || !fills[0].At.Before(permit.Deadline) || !fills[0].At.Before(flip.FilledAt) {
		t.Fatal("lost reply not reproduced")
	}
	r := hedge.Report{Intent: req.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "recover", Evidence: e, Fills: fills}
	reported(t, d.a, r, hedge.Applied)
	reported(t, d.a, r, hedge.Duplicate)
	final := read()
	checked, err := postgres.New(d.b).RebuildRisk(ctx, btcRisk)
	requireOK(t, err)
	p := checked.Rebuilt
	if !checked.Matches || len(p.Lots) != 2 || !p.Lots[0].OpenedAt.Equal(flip.FilledAt) || !p.Lots[1].OpenedAt.Equal(fills[0].At) {
		t.Fatal("unexpected booking order")
	}
	input := req.Risk
	input.Position, input.At = p, orderClock(t, d)
	decision, err := risk.Decide(input)
	requireOK(t, err)
	if final.Net != "0.3" || final.Pending != "0" || final.ExternalOrderID != "" || !decision.DueAt.Equal(fills[0].At) ||
		*final.Since != stamp(fills[0].At) || *final.DueAt != stamp(decision.DueAt) {
		t.Fatalf("late execution: since=%s due=%s first booking=%s earliest=%s", *final.Since, *final.DueAt, stamp(flip.FilledAt), stamp(fills[0].At))
	}
}

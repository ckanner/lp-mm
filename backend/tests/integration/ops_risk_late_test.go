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
	// Use one continuous wallet and the live clock for both local writes.
	// A fixed millisecond replay grid can predate the second PG claim.
	cfg := simvenue.Fixture(21)
	cfg.Venue, cfg.Account, cfg.Mode = key.Venue, "demo", simvenue.LostReply
	cfg.Start, cfg.Now = time.Now(), time.Now
	cfg.Book.Bids = []venue.Level{{Price: units(t, "99.9"), Quantity: units(t, "1")}}
	cfg.Book.Asks = []venue.Level{{Price: units(t, "100.1"), Quantity: units(t, "1")}}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	send := func(p hedge.Permit) {
		t.Helper()
		if _, err := sim.SendOnce(ctx, p.Order); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
		write := sim.LastWrite()
		if write.Key != p.Order.Key || write.At.Before(p.Claimed) || !write.At.Before(p.Deadline) {
			t.Fatal("write outside the original permit")
		}
		// Keep verified venue events distinct in the millisecond wire format.
		events := sim.Trace()
		advance(events[len(events)-1].At)
	}
	recoverFill := func(p hedge.Permit, ref string) venue.Fill {
		t.Helper()
		sim.Reconnect()
		e, err := sim.Lookup(ctx, p.Order.Key)
		requireOK(t, err)
		fills, err := sim.Fills(ctx, p.Order.Key)
		requireOK(t, err)
		if len(fills) != 1 || e.State != venue.Filled || fills[0].At.Before(p.Claimed) || !fills[0].At.Before(p.Deadline) {
			t.Fatal("lost reply not reproduced")
		}
		r := hedge.Report{Intent: p.Intent, Channel: hedge.Query, Actor: "receiver", Reference: ref, Evidence: e, Fills: fills}
		reported(t, d.a, r, hedge.Applied)
		reported(t, d.a, r, hedge.Duplicate)
		return fills[0]
	}
	send(permit)
	flip := trade("SELL", "0.4", "99.9")
	var sent time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT sending_at FROM venue_orders WHERE entity_id=$1 AND id=$2", btcRisk.Entity, permit.OrderID).Scan(&sent))
	waiting := read()
	if waiting.Net != "0.1" || waiting.Pending != "0.2" || waiting.Reason != "UNVERIFIED" || waiting.Sendable == nil || *waiting.Sendable != "0" ||
		waiting.ExternalOrderID == "" || *waiting.Since != stamp(sent) || *waiting.Since >= stamp(flip.FilledAt) || *waiting.DueAt != stamp(flip.FilledAt.Add(control.Window.LongWait)) {
		t.Fatal("in-flight clocks")
	}

	fill := recoverFill(permit, "recover")
	if sim.Stats().Writes != 1 || !fill.At.Before(flip.FilledAt) {
		t.Fatal("late execution must predate the flip")
	}
	final := read()
	checked, err := postgres.New(d.b).RebuildRisk(ctx, btcRisk)
	requireOK(t, err)
	p := checked.Rebuilt
	if !checked.Matches || len(p.Lots) != 2 || !p.Lots[0].OpenedAt.Equal(flip.FilledAt) || !p.Lots[1].OpenedAt.Equal(fill.At) {
		t.Fatal("unexpected booking order")
	}
	input := req.Risk
	input.Position, input.At = p, orderClock(t, d)
	decision, err := risk.Decide(input)
	requireOK(t, err)
	if final.Net != "0.3" || final.Pending != "0" || final.ExternalOrderID != "" || !decision.DueAt.Equal(fill.At) ||
		*final.Since != stamp(fill.At) || *final.DueAt != stamp(decision.DueAt) {
		t.Fatalf("late execution: since=%s due=%s first booking=%s earliest=%s", *final.Since, *final.DueAt, stamp(flip.FilledAt), stamp(fill.At))
	}

	// 0.2 is both expired and above the band. Execute it only once.
	req.Risk.Bid, req.Risk.Ask = cfg.Book.Bids[0].Price, cfg.Book.Asks[0].Price
	req.Intent.Trigger = "late-offset"
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	if plan.Decision.Mode != risk.Expired || plan.Decision.Sendable.String() != "-0.2" {
		t.Fatal(plan.Decision)
	}
	offset, err := postgres.New(d.a).AcquireHedge(ctx, req)
	requireOK(t, err)
	if offset.Order.Side != venue.Sell || offset.Order.Quantity.String() != "0.2" {
		t.Fatal("wrong offset order")
	}
	send(offset)
	assertPending(t, d.b, btcRisk, "0", "0.2")
	recoverFill(offset, "offset")
	req.Intent.Trigger = "after-offset"
	requireOK(t, apply(ctx, d.a, reserveHedge(req, &plan)).err)
	due := flip.FilledAt.Add(control.Window.LongWait)
	if plan.ID != 0 || plan.Decision.Mode != risk.Hold || plan.Reason != "IN_BAND" ||
		plan.Decision.Sendable.Sign() != 0 || !plan.Decision.DueAt.Equal(due) {
		t.Fatalf("unexpected additional reservation before original expiry: %+v", plan)
	}
	assertPending(t, d.b, btcRisk, "0", "0")
	checked, err = postgres.New(d.b).RebuildRisk(ctx, btcRisk)
	requireOK(t, err)
	left := checked.Rebuilt
	if !checked.Matches || left.Net.String() != "0.1" || len(left.Lots) != 1 || left.Lots[0] != p.Lots[0] || sim.Stats().Writes != 2 {
		t.Fatalf("expected original customer lot after two venue writes: %+v", left)
	}
	held = read()
	if held.Net != "0.1" || held.Pending != "0" || *held.Since != stamp(flip.FilledAt) || *held.DueAt != stamp(due) {
		t.Fatal("remaining customer clock changed")
	}
	// Check the exact boundary with the rebuilt position, without sleeping or submitting a third order.
	input = req.Risk
	input.Position, input.At = left, due
	decision, err = risk.Decide(input)
	requireOK(t, err)
	if decision.Mode != risk.Expired || decision.Sendable.String() != "-0.1" {
		t.Fatal(decision)
	}
	auditLotAge(t, d, p.Lots[1], left.Revision)
}

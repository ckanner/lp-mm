//go:build integration && pgrestart

package integration

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// A separate scenario. These receipts, wires and deliberate delays cannot
// replace a failed two-to-one merge in the fixed T44 workload.
func TestPressureLateCompanion(t *testing.T) {
	dsn, _ := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	for _, tc := range []struct {
		name            string
		initial         int
		cancel, delayed bool
		second          int
	}{
		{"open", 0, false, false, 5},
		{"partial", 2, false, false, 5},
		{"canceled", 0, true, false, 10},
		{"remainder-canceled", 2, true, false, 8},
		{"full", 5, false, false, 5},
		{"delayed-full", 5, false, true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := orderSchema(t)
			extendSchema(t, d, "00016_recon")
			extendSchema(t, d, "00017_statements")
			extendSchema(t, d, "00025_fix_execution")
			explainTrades(t, d)
			scope, policy := configureOrders(t, d)
			p := &pressureRun{t: t, d: d, ctx: t.Context(), s: scope, workers: 2, origin: time.Now(), writer: "session-1"}
			p.routes = pressureRoutes(t, d, scope, policy, &p.market, false)
			p.connections()
			gate := hedge.NewGate(scope.Entity, "spot-1", p.writer)
			requireOK(t, gate.Sync(p.ctx, postgres.New(d.b)))
			p.gates = map[string]*hedge.Gate{"spot-1": gate}

			x, first := p.lateTrade("first")
			start := first.row["commit_low_ns"].(int64)
			confirmed := first.row["commit_high_ns"].(int64)
			hints := make(chan hedge.CommitHint, 2)
			hints <- hedge.CommitHint{Key: btcRisk, Fill: first.receipt.FillID, From: p.origin.Add(time.Duration(start))}
			batch, err := hedge.Coalesce(p.ctx, hints, 2, pressureMerge, time.Now)
			requireOK(t, err)
			if batch.Count != 1 || batch.Key != btcRisk || p.ns(batch.From) != start || p.now()-start < pressureMerge.Nanoseconds() {
				t.Fatal("early first fill was lost or its clock moved")
			}
			a := p.lateSend("first", 5, tc.initial)
			if a.wire <= start || a.wire-start > time.Second.Nanoseconds() {
				t.Fatal("first fill waited for companion", a.wire-start)
			}
			if tc.cancel {
				p.cancelLate(a)
			}
			state, outcome := venue.Filled, hedge.Applied
			switch {
			case tc.cancel:
				state = venue.Canceled
			case tc.initial == 0:
				state, outcome = venue.Accepted, hedge.Acknowledged
			case tc.initial < 5:
				state = venue.Partial
			}
			outstanding := 5 - tc.initial
			if tc.delayed {
				// The venue filled the entire order but no proof has been
				// recorded. The SENDING order still covers all five cents.
				outstanding = 5
				expect(t, d.a, `(SELECT count(*)=1 FROM venue_orders WHERE state='SENDING' AND in_flight=0.05)
                   AND NOT EXISTS(SELECT FROM venue_fills)`)
			} else {
				report := a.read(p)
				got := reported(t, d.b, report, outcome)
				if got.State != state || got.Filled.String() != pressureCents(tc.initial) {
					t.Fatal("wrong first result", got)
				}
				reported(t, d.a, report, hedge.Duplicate)
			}
			if tc.cancel {
				outstanding = 0
			}
			assertPending(t, d.a, btcRisk, pressureCents(outstanding), "0")
			// Do not submit either follow-up until >1 s after even the latest
			// possible first COMMIT. Replays must retain the original fill.
			time.Sleep(1050*time.Millisecond - time.Duration(p.now()-confirmed))
			repeated := p.order(p.customers[1], "late", "repeat", x)
			requireOK(t, repeated.err)
			if !repeated.receipt.Replay || repeated.receipt.FillID != first.receipt.FillID || repeated.row["start_ns"].(int64) <= confirmed+time.Second.Nanoseconds() {
				t.Fatal("delayed customer replay was re-executed or not delayed")
			}
			_, second := p.lateTrade("second")
			if second.receipt.FillID == first.receipt.FillID {
				t.Fatal("different fills share identity")
			}
			b := p.lateSend("second", tc.second, tc.second)
			if b.wire-second.row["commit_low_ns"].(int64) > time.Second.Nanoseconds() {
				t.Fatal("second hedge late")
			}
			p.lateSettle(b)
			assertPending(t, d.a, btcRisk, pressureCents(outstanding), "0")
			count := 2
			if tc.delayed {
				p.lateSettle(a)
			} else if outstanding != 0 {
				p.cancelLate(a)
				r := a.read(p)
				if reported(t, d.b, r, hedge.Applied).State != venue.Canceled {
					t.Fatal("lost cancellation")
				}
				reported(t, d.a, r, hedge.Duplicate)
				assertPending(t, d.a, btcRisk, "0", "0")
				p.lateSettle(p.lateSend("uncovered", outstanding, outstanding))
				count++
			}
			assertPending(t, d.a, btcRisk, "0", "0")
			posts, _, _ := p.market.stats()
			if posts != count {
				t.Fatal("extra hedge", posts)
			}
			expect(t, d.a, `(SELECT count(*)=2 FROM customer_trades)
				AND (SELECT count(*)=2 FROM order_receipts)
				AND (SELECT sum(quantity)=0.1 FROM venue_fills)
				AND NOT EXISTS(SELECT FROM positions WHERE net<>0)
				AND NOT EXISTS(SELECT FROM hedge_holds WHERE held<>0)
				AND NOT EXISTS(SELECT FROM hedge_recovery_queue WHERE NOT closed)`)
			if checks := p.compareStatements(1).Checks; len(checks) != 12 {
				t.Fatal("incomplete statement comparison", len(checks))
			}
			t.Logf("first_upper_ns=%d replay_after_ns=%d initial_hundredths=%d outstanding_hundredths=%d second_hundredths=%d posts=%d", a.wire-start,
				repeated.row["start_ns"].(int64)-confirmed, tc.initial, outstanding, tc.second, posts)
		})
	}
}
func (p *pressureRun) lateTrade(id string) (orders.Intent, pressureAnswer) {
	t := p.t
	t.Helper()
	answer, q := p.quote(p.d.a, "late", id, btcRisk.Instrument)
	requireOK(t, answer.err)
	x := orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	a := p.order(p.customers[0], "late", id, x)
	requireOK(t, a.err)
	if a.receipt.Replay || a.receipt.Mismatch || a.receipt.Quantity != "0.05" {
		t.Fatal("unexpected customer receipt")
	}
	return x, a
}
func (p *pressureRun) lateSend(trigger string, quantity, initial int) *pressureSend {
	t, d := p.t, p.d
	t.Helper()
	s := &pressureSend{pressureRoute: p.routes[btcRisk.Instrument], group: trigger, node: "spot-1", result: make(chan pressureResult, 1), qty: pressureCents(quantity)}
	s.req.Intent.Trigger = trigger
	var plan postgres.HedgeResult
	apply(p.ctx, d.a, reserveHedge(s.req, &plan)).check(t, nil, false)
	if plan.Decision.Sendable.String() != s.qty || plan.ID == 0 {
		t.Fatal(trigger, "incorrect uncovered quantity", plan.Decision.Sendable.String(), s.qty, plan.Reason)
	}
	id := s.req.Intent.ClientID()
	s.arrived = p.market.prepare(btcRisk.Instrument, id, 0, quantity)
	p.market.mu.Lock()
	p.market.orders[id].initial = initial
	p.market.mu.Unlock()
	s.dispatch = p.gates[s.node].Bind(postgres.New(d.b).CheckHedgeWrite, dispatchFixture(d.a, s.req, s.api).Claim, s.api, time.Now)
	s.submit(p)
	return s
}
func (p *pressureRun) cancelLate(s *pressureSend) {
	p.market.mu.Lock()
	defer p.market.mu.Unlock()
	p.market.orders[s.req.Intent.ClientID()].canceled = true
}
func (p *pressureRun) lateSettle(s *pressureSend) {
	p.t.Helper()
	r := s.read(p)
	a := reported(p.t, p.d.b, r, hedge.Applied)
	if a.State != venue.Filled || a.Filled.String() != s.qty {
		p.t.Fatal("unconfirmed hedge")
	}
	reported(p.t, p.d.a, r, hedge.Duplicate)
}

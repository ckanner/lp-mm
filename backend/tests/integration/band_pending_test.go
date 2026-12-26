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
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// Only advance HedgeClock in planning and rechecking. The original dispatch,
// inventory, book, holds, recovery queue and all writes use the real database.
type bandClock struct {
	*pgx.Conn
	at    time.Time
	reads int
}

type bandClockTx struct {
	pgx.Tx
	clock *bandClock
}

func (c *bandClock) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return bandClockTx{tx, c}, nil
}

func (tx bandClockTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	const clockSQL = "-- name: HedgeClock :one\nSELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint AS now_us\n"
	if sql == clockSQL && len(args) == 0 {
		tx.clock.reads++
		return tx.Tx.QueryRow(ctx, "SELECT $1::bigint", tx.clock.at.UnixMicro())
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func bandReserve(t *testing.T, c *pgx.Conn, req postgres.HedgeRequest, at time.Time) postgres.HedgeResult {
	t.Helper()
	ctx := t.Context()
	clock := &bandClock{Conn: c, at: at}
	var out postgres.HedgeResult
	requireOK(t, postgres.New(clock).WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		out, err = f.ReserveHedge(ctx, req)
		return err
	}))
	if clock.reads != 1 || !out.Decision.At.Equal(at) || out.Replay {
		t.Fatalf("planner clock reads=%d got=%v want=%v replay=%v", clock.reads, out.Decision.At, at, out.Replay)
	}
	return out
}

// The test counterparty only acknowledges receipt. No execution or cancellation
// has been confirmed, so the entire original sell order must stay in flight.
type bandReceiver struct{ writes int }

func (r *bandReceiver) SendOnce(ctx context.Context, order venue.Order) (venue.Evidence, error) {
	r.writes++
	return venue.Evidence{Order: order, OrderID: "band-order", State: venue.Accepted, At: time.Now().UTC().Truncate(time.Microsecond)}, ctx.Err()
}

func TestBandPendingAtExpiry(t *testing.T) {
	runBandPending(t, func(t *testing.T, d *database) *pgx.Conn {
		requireOK(t, d.a.Close(t.Context()))
		requireOK(t, d.b.Close(t.Context()))
		return connect(t, d.cfg)
	})
}

func runBandPending(t *testing.T, reconnect func(*testing.T, *database) *pgx.Conn) {
	for _, tc := range []struct{ name, second, net string }{
		{"remaining", "0.03", "0.05"},
		{"flat", "0.08", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d, _ := recoverySchema(t)
			control := postgres.New(d.b)
			enable := startExecution()
			enable.Required = []string{"spot-1"}
			running, err := control.ChangeExecution(ctx, enable)
			requireOK(t, err)
			if running.Halted || running.Revision != 1 || running.Writer != enable.Writer {
				t.Fatal("the initial execution epoch must be active")
			}
			gate := hedge.NewGate(enable.Entity, "spot-1", enable.Writer)
			requireOK(t, gate.Sync(ctx, control))
			stockFixture(t, d, "100")
			req := hedgeRequest(t, d, btcRisk)
			initial := req.Intent
			expiry := hedge.Intent{Key: btcRisk, Trigger: "due"}
			start := orderClock(t, d)
			due := start.Add(30 * time.Second)
			postClient := func(ref, side, qty string, at time.Time) int64 {
				t.Helper()
				base := riskCustomer(t, side, false)
				level := pricing.Level{Price: base.Price, Quantity: base.Quantity, Amount: base.Amount, Spot: base.Legs[0].Source}
				a, err := legs.Split(base.Plan, side, level, units(t, qty))
				requireOK(t, err)
				return apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
					return f.ApplyRisk(ctx, ref, a, at, riskWindow(btcRisk))
				}).check(t, nil, false)
			}

			// Generate the pending quantity from a genuine above-band order.
			origin := postClient("open", pricing.Sell, "0.12", start)
			var first postgres.HedgeResult
			apply(ctx, d.a, reserveHedge(req, &first)).check(t, nil, false)
			receiver := &bandReceiver{}
			sender := gate.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, req, receiver).Claim, receiver, time.Now)
			ack, err := sender.Dispatch(ctx, initial)
			requireOK(t, err)
			if first.Decision.Mode != risk.Normal || ack.Order.Side != venue.Sell || ack.Order.Quantity != units(t, "0.02") ||
				ack.Order.Key.ClientID != initial.ClientID() || !ack.At.Before(start.Add(20*time.Second)) {
				t.Fatal("wrong initial excess", first, ack)
			}
			expect(t, d.b, `(SELECT p.planned_us>c.changed_us AND d.claimed_us<=$1 AND $1<d.deadline_us
 FROM hedge_dispatches d JOIN hedge_plans p ON (p.entity_id,p.id)=(d.entity_id,d.plan_id)
 JOIN execution_controls c ON c.entity_id=d.entity_id AND c.revision=1 AND NOT c.halted
 WHERE p.id=$2 AND c.writer=$3)`, ack.At.UnixMicro(), first.ID, enable.Writer)
			reported(t, d.b, hedge.Report{Intent: initial, Channel: hedge.Push, Sequence: 1, Actor: "receiver",
				Reference: "band-ack", Evidence: ack}, hedge.Acknowledged)
			assertPending(t, d.b, btcRisk, "0", "0.02")
			postClient("first-offset", pricing.Buy, "0.04", ack.At)
			riskCheck(t, d.b, btcRisk, "0.08", "100", "0")
			postClient("second-offset", pricing.Buy, tc.second, start.Add(20*time.Second))
			req.Intent.Trigger = "before-due"
			before := bandReserve(t, d.a, req, due.Add(-time.Second))
			if before.ID != 0 || before.Decision.Sendable.Sign() != 0 || before.Decision.Pending.Sell != ack.Order.Quantity {
				t.Fatal("premature reservation or missing ACK", before)
			}

			// Recover the decision committed at T+29s on a new connection
			// before replaying any requests or evaluating expiry.
			c := reconnect(t, d)
			store := postgres.New(c)
			expect(t, c, `EXISTS (SELECT FROM positions p JOIN risk_actions a
 ON (a.entity_id,a.instrument,a.id)=(p.entity_id,p.instrument,p.control_id)
 WHERE a.id=$1 AND a.at_us=$2 AND a.reason=$3)`,
				before.Decision.ControlID, due.Add(-time.Second).UnixMicro(), before.Decision.Reason)
			open, err := store.HasOpenProbes(ctx, demoDesk(btcRisk.Entity))
			requireOK(t, err)
			if !open {
				t.Fatal("ACK incorrectly closed the original-ID probe")
			}
			assertPending(t, c, btcRisk, "0", "0.02")
			average := "100"
			if tc.net == "0" {
				average = "0"
			}
			p := riskCheck(t, c, btcRisk, tc.net, average, "0")
			var generation int64
			requireOK(t, c.QueryRow(ctx, "SELECT generation FROM market_heads WHERE venue='alpha' AND pair=$1 AND active",
				btcRisk.Instrument).Scan(&generation))
			req = hedgeContract(t, btcRisk, generation)
			var original postgres.HedgeResult
			if apply(ctx, c, reserveHedge(req, &original)).check(t, nil, true) != first.ID {
				t.Fatal("replay replaced the original dispatched plan")
			}
			wakes := func(through time.Time) []postgres.RiskWake {
				t.Helper()
				rows, err := store.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, through, postgres.RiskWake{}, 2)
				requireOK(t, err)
				return rows
			}
			if len(wakes(due.Add(-time.Microsecond))) != 0 {
				t.Fatal("premature wake")
			}
			rows := wakes(due)
			req.Intent = expiry
			next := bandReserve(t, c, req, due)
			got := next.Decision
			if got.Net != p.Net || got.Pending.Buy.Sign() != 0 || got.Pending.Sell != ack.Order.Quantity {
				t.Fatal("persisted pending quantity not applied once", got)
			}
			total := "0.02"
			if tc.net == "0" {
				if len(rows) != 0 || len(p.Lots) != 0 || next.ID != 0 || got.Mode != risk.Reconcile || !got.Alarm ||
					got.Reason != "PENDING_CONFLICT" || got.Sendable.Sign() != 0 || !got.BlockBuy || !got.BlockSell {
					t.Fatal("flat desk still has a live sell", rows, next)
				}
			} else {
				if before.Decision.Reason != "PENDING" || !before.Decision.DueAt.Equal(due) ||
					len(rows) != 1 || rows[0].Key != btcRisk || !rows[0].At.Equal(due) ||
					len(p.Lots) != 1 || p.Lots[0].EventID != origin || !p.Lots[0].OpenedAt.Equal(start) ||
					!p.Lots[0].DueAt.Equal(due) || p.Lots[0].Quantity != p.Net {
					t.Fatal("offset or reconnection reset the original deadline", before, rows, p)
				}
				if next.ID <= 0 || next.ID == first.ID || got.Mode != risk.Expired || !got.DueAt.Equal(due) ||
					got.Target != riskUnits(t, "-0.05") || got.Sendable != riskUnits(t, "-0.03") {
					t.Fatal("incorrect expiry reservation", next)
				}
				var replay postgres.HedgeResult
				if apply(ctx, c, reserveHedge(req, &replay)).check(t, nil, true) != next.ID {
					t.Fatal("replay replaced the reservation")
				}
				total = "0.05"
				req.Intent.Trigger = "rescan"
				again := bandReserve(t, c, req, due.Add(time.Microsecond))
				if again.ID != 0 || again.Decision.Reason != "PENDING" || again.Decision.Pending.Sell != p.Net || again.Decision.Sendable.Sign() != 0 {
					t.Fatal("second wake did not include the unsent plan", again)
				}
			}
			assertPending(t, c, btcRisk, "0", total)
			unsent, err := store.UnsentHedges(ctx, demoDesk(btcRisk.Entity), 0, 2)
			requireOK(t, err)
			if tc.net == "0" {
				if len(unsent) != 0 {
					t.Fatal("flat position has an unsent plan", unsent)
				}
			} else {
				if len(unsent) != 1 || unsent[0].ID != next.ID || unsent[0].Intent != expiry {
					t.Fatal("lost or duplicated expiry intent", unsent)
				}
				expect(t, c, `(SELECT p.trigger_ref=$2 AND p.client_order_id=$3 AND p.position_revision=$4
 AND p.planned_us=$5 AND p.quantity=0.03 AND p.mode='EXPIRED' AND p.risk_action_id=$6
 AND NOT EXISTS(SELECT FROM hedge_dispatches d WHERE (d.entity_id,d.plan_id)=(p.entity_id,p.id))
 FROM hedge_plans p WHERE p.id=$1)`, next.ID, expiry.Trigger, expiry.ClientID(), p.Revision, due.UnixMicro(), got.ControlID)
			}
			if receiver.writes != 1 {
				t.Fatal("unexpected send count", receiver.writes)
			}
			expect(t, c, `(SELECT count(*)=1 FROM hedge_dispatches)
 AND (SELECT count(*)=1 FROM venue_orders) AND (SELECT count(*)=1 FROM hedge_reports)
 AND (SELECT count(*)=1 FROM hedge_recovery_queue)
 AND (SELECT p.trigger_ref=$4 AND p.client_order_id=$5 AND o.client_order_id=$5 AND p.quantity=0.02
      AND o.state='SENDING' AND o.filled=0 AND o.in_flight=0.02 AND NOT q.closed
      AND r.outcome='ACK' AND r.applied_state='ACCEPTED' AND r.booked=0 AND r.remote_id=$6
      FROM hedge_plans p JOIN hedge_dispatches d ON (d.entity_id,d.plan_id)=(p.entity_id,p.id)
      JOIN venue_orders o ON (o.entity_id,o.id,o.plan_id)=(d.entity_id,d.order_id,d.plan_id)
      JOIN hedge_reports r ON (r.entity_id,r.order_id)=(o.entity_id,o.id)
      JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id) WHERE p.id=$1)
 AND NOT EXISTS (SELECT FROM venue_fills) AND NOT EXISTS (SELECT FROM hedge_withdrawals)
 AND (SELECT count(*)=3 AND bool_and(event_kind='OPENING') FROM journals)
 AND (SELECT count(*)=3 AND sum(quantity)=$2::text::numeric FROM risk_legs)
 AND (SELECT bool_and(side='SELL' AND limit_price=99.9) AND sum(quantity)=$3::text::numeric FROM hedge_plans)
 AND (SELECT bool_and(held=original AND spent=0)
      AND sum(held) FILTER (WHERE asset='BTC')=$3::text::numeric
      AND sum(held) FILTER (WHERE asset='USDT')=$3::text::numeric*99.9*0.001 FROM hedge_holds)`,
				first.ID, tc.net, total, initial.Trigger, initial.ClientID(), ack.OrderID)
			dispatchBandExpiry(t, c, req, enable.Writer, initial, expiry, due, unsent)
		})
	}
}

type bandWire struct {
	route hedge.Route
	sim   *simvenue.Simulator
}

func (w bandWire) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	return w.route.SendOnce(ctx, w.sim, o)
}

// Exercise the gated dispatcher, independent of the single-account demo loop
// that conservatively pauses all new work while any probe remains open.
func dispatchBandExpiry(t *testing.T, c *pgx.Conn, req postgres.HedgeRequest, writer string,
	initial, expiry hedge.Intent, due time.Time, unsent []hedge.Unsent) {
	t.Helper()
	ctx := t.Context()
	store := postgres.New(c)
	gate := hedge.NewGate(initial.Entity, "spot-1", writer)
	requireOK(t, gate.Sync(ctx, store))
	// The rescan was at due+1us. Replay the locked recheck at due+2us
	// and use the simulator's own WRITE event, not the claimed timestamp.
	clock := &bandClock{Conn: c, at: due.Add(2 * time.Microsecond)}
	cfg := simvenue.Fixture(90)
	cfg.Venue, cfg.Account, cfg.Start = "alpha", "demo", clock.at
	// The original order still encumbers 0.02 of the 2 BTC fixture.
	cfg.BaseBalance, cfg.QuoteBalance = units(t, "1.98"), units(t, "100")
	cfg.Book.Bids = []venue.Level{{Price: units(t, "99.9"), Quantity: units(t, "1")}}
	cfg.Book.Asks = []venue.Level{{Price: units(t, "100.1"), Quantity: units(t, "1")}}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	route := req.Routes[0]
	route.Now = func() time.Time { return clock.at }
	sender := gate.Bind(store.CheckHedgeWrite, func(ctx context.Context, i hedge.Intent) (hedge.Permit, error) {
		req.Intent = i
		return postgres.New(clock).AcquireHedge(ctx, req)
	}, bandWire{route, sim}, route.Now)

	// A stale read of either trigger must fail before transport, including
	// a second attempt before the new order's result reaches the database.
	if _, err := sender.Dispatch(ctx, initial); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("stale original position admitted after restart", err)
	}
	if len(unsent) == 0 {
		if _, err := sender.Dispatch(ctx, expiry); !errors.Is(err, venue.ErrUnavailable) ||
			clock.reads != 0 || sim.Stats() != (simvenue.Stats{}) || sim.LastWrite().Kind != "" {
			t.Fatal("flat desk attempted another write", err, clock.reads, sim.Stats())
		}
		t.Log("S07 flat, no additional sends or writes, original ACK still pending 0.02 BTC")
		return
	}
	reply, err := sender.Dispatch(ctx, unsent[0].Intent)
	if err != nil {
		t.Fatal("expiry remainder was not dispatched", err)
	}
	if _, err := sender.Dispatch(ctx, expiry); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal("already claimed expiry plan admitted a second time", err)
	}
	write := sim.LastWrite()
	if clock.reads != 1 || sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1}) || write.Kind != "WRITE" ||
		write.Key != reply.Order.Key || write.Key.ClientID != expiry.ClientID() || write.Side != venue.Sell ||
		write.Quantity != "0.03" || write.Limit != "99.9" || write.At.Before(due) || !write.At.Before(reply.At) ||
		reply.State != venue.Filled || reply.Filled != units(t, "0.03") {
		t.Fatal("unexpected expiry write or response", clock.reads, sim.Stats(), write, reply.State, reply.Filled)
	}
	remaining, err := store.UnsentHedges(ctx, demoDesk(initial.Entity), 0, 2)
	requireOK(t, err)
	if len(remaining) != 0 {
		t.Fatal("dispatched plan still eligible", remaining)
	}
	assertPending(t, c, btcRisk, "0", "0.05")
	expect(t, c, `(SELECT count(*)=2 FROM hedge_dispatches)
 AND (SELECT count(*)=4 AND bool_and(held=original AND spent=0) FROM hedge_holds)
 AND NOT EXISTS (SELECT FROM venue_fills)
 AND (SELECT d.claimed_us=$2 AND d.claimed_us<=$3 AND $3<d.deadline_us
       AND o.client_order_id=$4 AND o.state='SENDING' AND o.in_flight=0.03 AND NOT q.closed
      FROM hedge_dispatches d JOIN venue_orders o ON (o.entity_id,o.id,o.plan_id)=(d.entity_id,d.order_id,d.plan_id)
      JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id) WHERE d.plan_id=$1)`,
		unsent[0].ID, clock.at.UnixMicro(), write.At.UnixMicro(), write.Key.ClientID)

	// A successful write or reply alone must not release either hold.
	verified, fills, err := route.Recover(ctx, sim, reply.Order)
	requireOK(t, err)
	if verified != reply || len(fills) != 1 || fills[0].Price != reply.Order.Limit || fills[0].Fee.Sign() != 0 ||
		sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1}) {
		t.Fatal("expiry lookup did not confirm the simulated sale", fills, sim.Stats())
	}
	reported(t, c, hedge.Report{Intent: expiry, Channel: hedge.Query, Actor: "receiver",
		Reference: "expiry-fill", Evidence: verified, Fills: fills}, hedge.Applied)
	assertPending(t, c, btcRisk, "0", "0.02")
	riskCheck(t, c, btcRisk, "0.02", "100", "-0.003")
	expect(t, c, `(SELECT count(*)=1 AND bool_and(quantity=0.03 AND trade_id=$3) FROM venue_fills)
 AND (SELECT count(*)=2 AND bool_and(
      (o.client_order_id=$1 AND o.state='SENDING' AND o.in_flight=0.02 AND NOT q.closed)
      OR (o.client_order_id=$2 AND o.state='FILLED' AND o.filled=0.03 AND q.closed))
      FROM venue_orders o JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id))
 AND (SELECT count(*)=4 AND bool_and(
      (o.client_order_id=$1 AND h.held=h.original AND h.spent=0)
      OR (o.client_order_id=$2 AND h.held=0 AND h.spent=CASE WHEN h.asset='BTC' THEN 0.03 ELSE 0 END))
      AND sum(h.held) FILTER (WHERE h.asset='BTC')=0.02 AND sum(h.held) FILTER (WHERE h.asset='USDT')=0.001998
      FROM hedge_holds h JOIN venue_orders o USING(entity_id,plan_id))`, initial.ClientID(), expiry.ClientID(), fills[0].TradeID)
	t.Logf("S07 original due=%s, replay WRITE=%s (+%s), sold 0.03 BTC once, original ACK still pending 0.02", due, write.At, write.At.Sub(due))
}

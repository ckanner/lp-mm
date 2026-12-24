//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func reserved(t *testing.T, q string) (*database, postgres.HedgeRequest) {
	t.Helper()
	d, _ := dispatchSchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, q)
	req := hedgeRequest(t, d, btcRisk)
	var ready postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &ready)).check(t, nil, false)
	return d, req
}

func hedgeReport(t *testing.T, d *database, r postgres.HedgeRequest) hedge.Report {
	permit, err := postgres.New(d.a).AcquireHedge(t.Context(), r)
	requireOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	e := venue.Evidence{Order: permit.Order, OrderID: "remote-8", At: now, State: venue.Partial, Filled: units(t, "0.08")}
	return hedge.Report{Intent: r.Intent, Channel: hedge.Push, Sequence: 1, Actor: "receiver", Reference: "evidence-1", Evidence: e,
		Fills: []venue.Fill{{Key: e.Order.Key, OrderID: e.OrderID, TradeID: "trade-1", Quantity: e.Filled, Price: units(t, "100"), Fee: units(t, "0.008"), FeeAsset: "USDT", At: now}}}
}

func reported(t *testing.T, c *pgx.Conn, r hedge.Report, want hedge.Outcome) hedge.Assessment {
	t.Helper()
	got, e := postgres.New(c).RecordHedgeReport(t.Context(), r)
	if e != nil || got.Version <= 0 || got.Outcome != want {
		t.Fatalf("want %s, got %+v error %v", want, got, e)
	}
	return got
}

func TestHedgeReportOrderAndFees(t *testing.T) {
	d, req := reserved(t, "-0.3")
	ctx := t.Context()
	r := hedgeReport(t, d, req)
	ack := r
	ack.Evidence.State = venue.Accepted
	ack.Evidence.Filled = riskUnits(t, "0")
	ack.Fills = nil
	recorded := reported(t, d.b, ack, hedge.Acknowledged)
	r.Sequence = 3
	if a := reported(t, d.a, r, hedge.Verify); a.Reason != "SEQUENCE_GAP" {
		t.Fatal(a)
	}
	assertPending(t, d.b, btcRisk, "0.2", "0")
	r.Sequence = 2
	reported(t, d.a, r, hedge.Applied)
	assertPending(t, d.a, btcRisk, "0.12", "0")
	expect(t, d.b, `(SELECT held=12.02402 AND spent=8.008 FROM hedge_holds) AND (SELECT net=-0.22 FROM positions)
 AND (SELECT available=91.992 FROM hedge_inventory WHERE asset='USDT')
 AND (SELECT count(*)=6 FROM entries e JOIN journals j ON j.id=e.journal_id WHERE j.event_kind='VENUE_FILL')`)
	replay := r
	replay.Channel = hedge.Query
	replay.Sequence = 0
	repeated := reported(t, d.b, replay, hedge.Duplicate)
	replay.Channel = hedge.Manual
	replay.Authorized = true
	replay.ExpectedVersion = recorded.Version
	if _, err := postgres.New(d.a).RecordHedgeReport(ctx, replay); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatal(err)
	}
	replay.ExpectedVersion = repeated.Version
	if _, err := postgres.New(d.a).RecordHedgeReport(ctx, replay); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatal("direct manual write", err)
	}
	verifiedReplay(t, d, replay)
	if got := reported(t, d.a, ack, hedge.Verify); got.Reason != "QUANTITY_REGRESSION" {
		t.Fatal(got)
	}
	r.Sequence = 3
	r.Evidence.State = venue.Filled
	r.Evidence.Filled = r.Evidence.Order.Quantity
	final := r.Fills[0]
	final.TradeID = "trade-2"
	final.Price = units(t, "100.1")
	final.Quantity = units(t, "0.12")
	final.Fee = units(t, "0.012")
	r.Fills = []venue.Fill{final}
	reported(t, d.b, r, hedge.Applied)
	reported(t, d.b, r, hedge.Duplicate)
	assertPending(t, d.a, btcRisk, "0", "0")
	expect(t, d.a, `(SELECT count(*)=2 FROM venue_fills) AND (SELECT count(*)=2 FROM position_events)
 AND (SELECT count(*)=2 FROM hedge_tasks) AND (SELECT count(*)=2 AND sum(fee)=0.02 FROM hedge_fill_costs)
 AND (SELECT count(*)=2 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=-0.1 AND realized=-0.012 FROM positions)
 AND (SELECT held=0 AND spent=20.032 FROM hedge_holds)
 AND (SELECT balance=79.968 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')
 AND (SELECT balance=0.02 FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')
 AND (SELECT available=79.968 FROM hedge_inventory WHERE asset='USDT')`)
	trial, err := postgres.New(d.a).TrialBalance(ctx, btcRisk.Entity)
	if err != nil || !trial.Balanced {
		t.Fatal(trial, err)
	}
	r.Fills[0].Fee = units(t, "0.011")
	if a := reported(t, d.b, r, hedge.Alert); a.Reason != "FILL_CONFLICT" || !a.Review {
		t.Fatal(a)
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM venue_fills) AND (SELECT count(*)=1 FROM hedge_reports WHERE outcome='ALERT')")
	t.Log("F02/F03 push/query/verified manual one fill, gap and regression retained, delta accumulated: 0.2 BTC, 20.012 USDT + fees 0.02, conflict retained")
}

func TestHedgeTerminalBeforeDetails(t *testing.T) {
	for _, q := range []string{"-0.3", "0.3"} {
		d, req := reserved(t, q)
		r := hedgeReport(t, d, req)
		terminal := r
		terminal.Evidence.State = venue.Canceled
		terminal.Fills = nil
		if a := reported(t, d.a, terminal, hedge.Verify); a.Terminal != venue.Canceled || a.Reason != "MISSING_DETAILS" {
			t.Fatal(a)
		}
		expect(t, d.b, "(SELECT bool_and(held=original) FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_fills)")
		// The details arrive, but this answer calls the order open again. Nothing
		// is booked or released until the venue repeats the end.
		r.Channel = hedge.Query
		if a := reported(t, d.b, r, hedge.Verify); a.Reason != "STATE_REGRESSION" || a.Terminal != venue.Canceled {
			t.Fatal(a)
		}
		expect(t, d.b, "(SELECT bool_and(held=original) FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_fills)")
		r.Evidence.State = venue.Canceled
		if a := reported(t, d.b, r, hedge.Applied); a.State != venue.Canceled {
			t.Fatal(a)
		}
		reported(t, d.a, terminal, hedge.Duplicate)
		expect(t, d.a, `(SELECT state='CANCELED' AND filled=0.08 AND in_flight=0 FROM venue_orders)
 AND (SELECT sum(held)=0 FROM hedge_holds) AND (SELECT count(*)=1 FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)
 AND (SELECT count(*)=1 FROM venue_fills)`)
		req.Intent.Trigger = "recalculate"
		var next postgres.HedgeResult
		apply(t.Context(), d.a, reserveHedge(req, &next)).check(t, nil, false)
		if next.Decision.Sendable.Abs().String() != "0.12" {
			t.Fatal(next)
		}
	}
}

func TestHedgeBookingRollback(t *testing.T) {
	d, req := reserved(t, "-0.3")
	ctx := t.Context()
	r := hedgeReport(t, d, req)
	// The original single-leg path cannot bypass managed risk or release checks.
	foreign := postgres.VenueReport{Entity: btcRisk.Entity, Actor: r.Actor, TradingAccount: "desk", InventoryAccount: "inventory", Evidence: r.Evidence, Fills: []venue.Fill{r.Fills[0]}}
	foreign.Fills[0].Fee = riskUnits(t, "0")
	code(t, apply(ctx, d.a, confirm(foreign)).err, "LP022")
	execute(t, d.b, `CREATE FUNCTION reject_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected receipt failure' USING ERRCODE='LP008';END $$;
 CREATE TRIGGER fail_at_receipt BEFORE INSERT ON hedge_reports FOR EACH ROW EXECUTE FUNCTION reject_receipt()`)
	got, err := postgres.New(d.a).RecordHedgeReport(ctx, r)
	code(t, err, "LP008")
	if got.Version != 0 || len(got.Fresh) > 0 {
		t.Fatal(got)
	}
	expect(t, d.b, `NOT EXISTS(SELECT FROM venue_fills) AND NOT EXISTS(SELECT FROM hedge_fill_costs)
 AND NOT EXISTS(SELECT FROM hedge_tasks) AND NOT EXISTS(SELECT FROM position_events)
 AND NOT EXISTS(SELECT FROM hedge_reports) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT revision=1 AND net=-0.3 FROM positions) AND (SELECT state='SENDING' AND filled=0 FROM venue_orders)
 AND (SELECT held=original AND spent=0 FROM hedge_holds) AND (SELECT available=100 FROM hedge_inventory WHERE asset='USDT')`)
	execute(t, d.b, "DROP TRIGGER fail_at_receipt ON hedge_reports")
	reported(t, d.a, r, hedge.Applied)
	reported(t, d.b, r, hedge.Duplicate)
	expect(t, d.b, "(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')")
}

func TestHedgeLateVenueFacts(t *testing.T) {
	for _, terminal := range []venue.State{venue.Filled, venue.Canceled, venue.Rejected} {
		d, r := reserved(t, "-0.3")
		ctx := t.Context()
		mode := simvenue.PartialDisconnect
		if terminal == venue.Rejected {
			mode = simvenue.Reject
		}
		s := hedgeSimulator(t, mode)
		send := dispatchFixture(d.a, r, s)
		e, err := send.Dispatch(ctx, r.Intent)
		if terminal == venue.Rejected {
			requireOK(t, err)
		} else if !errors.Is(err, venue.ErrUnknown) {
			t.Fatal(err)
		}
		key := e.Order.Key
		s.Reconnect()
		read := func() hedge.Report {
			reply, err := s.Lookup(ctx, key)
			requireOK(t, err)
			fills, err := s.Fills(ctx, key)
			requireOK(t, err)
			return hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "lookup", Evidence: reply, Fills: fills}
		}
		if terminal != venue.Rejected {
			reported(t, d.a, read(), hedge.Applied)
			assertPending(t, d.b, btcRisk, "0.12", "0")
			duplicate := r
			duplicate.Intent.Trigger = "while-pending"
			var blocked postgres.HedgeResult
			if o := apply(ctx, d.b, reserveHedge(duplicate, &blocked)); o.err != nil || blocked.ID != 0 || blocked.Decision.Sendable.Sign() != 0 {
				t.Fatal(o, blocked)
			}
			if terminal == venue.Canceled {
				_, err = s.Cancel(ctx, key)
			} else {
				err = s.Complete(key)
			}
			requireOK(t, err)
		}
		if a := reported(t, d.b, read(), hedge.Applied); a.State != terminal {
			t.Fatal(a)
		}
		reported(t, d.b, read(), hedge.Duplicate)
		assertPending(t, d.a, btcRisk, "0", "0")
		if s.Stats().Writes != 1 {
			t.Fatal(s.Stats())
		}
		expect(t, d.a, "(SELECT sum(held)=0 FROM hedge_holds)")
		t.Logf("F05 %s, one original order, %d fills, complete evidence releases remainder once", terminal, len(read().Fills))
	}
}

func TestHedgeConcurrentReceipts(t *testing.T) {
	d, req := reserved(t, "-0.3")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	r := hedgeReport(t, d, req)
	gate := connect(t, d.cfg)
	tx, err := gate.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, "SELECT id FROM hedge_plans FOR UPDATE")
	requireOK(t, err)
	type reportOutcome struct {
		value hedge.Assessment
		err   error
	}
	done := make(chan reportOutcome, 2)
	pidA, pidB := int32(d.a.PgConn().PID()), int32(d.b.PgConn().PID())
	for j, c := range []*pgx.Conn{d.a, d.b} {
		rr := r
		if j == 1 {
			rr.Channel = hedge.Query
			rr.Sequence = 0
		}
		go func() { v, e := postgres.New(c).RecordHedgeReport(ctx, rr); done <- reportOutcome{v, e} }()
	}
	for {
		var blocked bool
		requireOK(t, tx.QueryRow(ctx, "SELECT cardinality(pg_blocking_pids($1))>0 AND cardinality(pg_blocking_pids($2))>0", pidA, pidB).Scan(&blocked))
		if blocked {
			break
		}
	}
	requireOK(t, tx.Commit(ctx))
	a, b := <-done, <-done
	if a.value.Outcome == hedge.Duplicate {
		a, b = b, a
	}
	if a.err != nil || b.err != nil || a.value.Outcome != hedge.Applied || b.value.Outcome != hedge.Duplicate {
		t.Fatal(a, b)
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM hedge_fill_costs)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT net=-0.22 FROM positions)
 AND (SELECT held=12.02402 AND spent=8.008 FROM hedge_holds)`)
}

func TestHedgeTradeScope(t *testing.T) {
	d, req := reserved(t, "-0.3")
	req.Routes[0].SendInterval = time.Microsecond
	first := hedgeReport(t, d, req)
	first.Evidence.State = venue.Canceled
	reported(t, d.b, first, hedge.Applied)
	req.Intent.Trigger = "residual"
	var next postgres.HedgeResult
	apply(t.Context(), d.b, reserveHedge(req, &next)).check(t, nil, false)
	second := hedgeReport(t, d, req)
	second.Evidence.OrderID = "remote-9"
	second.Fills[0].OrderID = "remote-9"
	if a := reported(t, d.a, second, hedge.Alert); a.Reason != "TRADE_OWNER" || !a.Review {
		t.Fatal(a)
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM hedge_fill_costs)
 AND (SELECT count(*)=1 FROM hedge_reports WHERE outcome='ALERT') AND (SELECT net=-0.22 FROM positions)`)
	assertPending(t, d.b, btcRisk, "0.12", "0")
}

// The balance response may reach storage before a delayed fill that it
// already reflects. Local receipt time cannot prove an exchange fact cutoff.
func TestHedgeStockSnapshotOverlapsReport(t *testing.T) {
	for _, observed := range []string{"19.92", "99"} {
		t.Run(observed, func(t *testing.T) {
			d, req := reserved(t, "-0.9")
			ctx := t.Context()
			r := hedgeReport(t, d, req)
			r.Evidence.State = venue.Filled
			r.Evidence.Filled = units(t, "0.8")
			r.Fills[0].Quantity = r.Evidence.Filled
			r.Fills[0].Fee = units(t, "0.08")
			stock := postgres.Stock{Entity: "issuer", Venue: "alpha", Account: "demo", Asset: "USDT", LedgerKey: "inventory"}
			observe := func(v string, revision int64) {
				t.Helper()
				requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&stock.Observed))
				stock.Expires = stock.Observed.Add(time.Minute)
				stock.Available = units(t, v)
				apply(ctx, d.b, stockChange(stock, revision)).check(t, nil, false)
			}
			observe(observed, 1)
			reported(t, d.a, r, hedge.Applied)
			reported(t, d.b, r, hedge.Duplicate)
			expect(t, d.b, `(SELECT count(*)=1 FROM venue_fills)
 AND (SELECT held=0 AND spent=80.08 FROM hedge_holds)
 AND (SELECT balance=19.92 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')
 AND (SELECT available=$1::text::numeric AND refresh_required FROM hedge_inventory WHERE asset='USDT')
 AND (SELECT count(*)=1 FROM hedge_dispatch_cuts c JOIN hedge_stock_debits u USING(entity_id,plan_id,asset)
      WHERE c.stock_revision=1 AND u.observed_revision=2 AND u.refresh_required
       AND u.debit=80.08 AND u.before_debit=$1::text::numeric)`, observed)
			// The same old response cannot re-enable the balance.
			apply(ctx, d.a, stockChange(stock, 2)).check(t, postgres.ErrConflict, false)
			hedgePosition(t, d, btcRisk, 2, "-0.05")
			req.Intent.Trigger = "next"
			var out postgres.HedgeResult
			requireOK(t, apply(ctx, d.a, reserveHedge(req, &out)).err)
			if out.ID != 0 {
				t.Fatal("overlapping balance admitted more stock", out)
			}
			observe("19.92", 2)
			apply(ctx, d.a, reserveHedge(req, &out)).check(t, nil, false)
			expect(t, d.a, "(SELECT available=19.92 AND NOT refresh_required AND revision=3 FROM hedge_inventory WHERE asset='USDT') AND (SELECT count(*)=2 FROM hedge_plans)")
			_, err := d.a.Exec(ctx, "DELETE FROM hedge_stock_debits")
			code(t, err, "LP003")
		})
	}
}

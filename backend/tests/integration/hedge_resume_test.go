//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

func resumeLead(name string) ops.Operator {
	s := opsAdmin()
	s.Actor = name
	s.Grants = append(s.Grants, "RESUME_SENDING")
	return s
}

func endedHedge(t *testing.T) (*database, postgres.HedgeRequest, hedge.Report, string) {
	t.Helper()
	d, _ := opsSchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &plan)).check(t, nil, false)
	return d, req, hedgeReport(t, d, req), externalID(t, d)
}

// waits is what quotes, orders and the hedger ask before anything new.
func waits(t *testing.T, d *database, want bool) {
	t.Helper()
	expect(t, d.a, "$1=EXISTS(SELECT FROM hedge_endings WHERE command_id IS NULL)", want)
	if alert := riskAlert(t, d, "HR-"); alert != want {
		t.Fatal("the alert and the gate disagree", alert, want)
	}
}

func riskAlert(t *testing.T, d *database, prefix string) bool {
	t.Helper()
	return slices.ContainsFunc(opsGet(t, d, resumeLead("reader"), ops.Query{Resource: "risk"}, "").(ops.Risk).Alerts, func(a ops.Alert) bool { return strings.HasPrefix(a.ID, prefix) })
}

func tradeAllowed(account string) string {
	return strings.ReplaceAll(postgres.TradeAllowed(account), "$4", "'issuer'")
}

// quotes asks the condition that admits quotes and orders at a real venue.
func quotes(t *testing.T, d *database, want bool) {
	t.Helper()
	expect(t, d.a, "$1=(SELECT "+tradeAllowed("'demo'")+" FROM (SELECT 'alpha'::text AS venue,'binance'::text AS origin,0::bigint AS sandbox_until) h)", want)
}

func stallLimit(t *testing.T, d *database, withdrawals int64, wait time.Duration) {
	t.Helper()
	execute(t, d.a, fmt.Sprintf(`INSERT INTO hedge_stall_limits VALUES('issuer',%d,%d)
 ON CONFLICT(entity_id) DO UPDATE SET withdrawals=excluded.withdrawals,wait_us=excluded.wait_us`, withdrawals, wait.Microseconds()))
}

// watched asks whether the system still reads the original order.
func watched(t *testing.T, d *database, want bool) {
	t.Helper()
	expect(t, d.a, "$1=(SELECT NOT closed FROM hedge_recovery_queue)", want)
}

func TestHedgeResume(t *testing.T) {
	d, _, r, id := endedHedge(t)
	s, q := resumeLead("lead"), ops.Query{Resource: "review", ID: id}
	read := func() ops.ReviewCase { t.Helper(); return opsGet(t, d, s, q, "").(ops.ReviewCase) }
	command := func(op string) ops.HedgeResume {
		return ops.HedgeResume{OperationID: op, ExternalID: id, ExpectedVersion: read().Revision, Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	}
	// No answer, and a part still open, are not an end.
	opsDo(t, d, s, command("early"), "TERMINAL_UNCONFIRMED")
	reported(t, d.b, r, hedge.Applied)
	opsDo(t, d, s, command("early"), "TERMINAL_UNCONFIRMED")
	waits(t, d, false)
	r.Sequence, r.Reference, r.Evidence.State = 2, "canceled", venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	waits(t, d, true)
	seen := read()
	if seen.Resume == nil || *seen.Resume != (ops.ReviewResume{Status: "REQUIRED", Terminal: "CANCELED"}) || seen.Revision != "3" || seen.Confirmed != "0.08" || seen.Released != "0.12" {
		t.Fatalf("final state is not readable: %+v", seen)
	}
	stale := command("stale")
	stale.ExpectedVersion = "2"
	opsDo(t, d, s, stale, "VERSION_CONFLICT")
	reader := s
	reader.Grants = opsAdmin().Grants
	opsDo(t, d, reader, command("reader"), "FORBIDDEN")
	waits(t, d, true)

	// One of two operators wins. The position is due at once, nothing else moves.
	execute(t, d.a, "UPDATE positions SET wake_us=9000000000000000")
	const facts = "SELECT (SELECT jsonb_agg(o) FROM venue_orders o)||(SELECT jsonb_agg(to_jsonb(p)-'wake_us') FROM positions p)||(SELECT jsonb_agg(h) FROM hedge_holds h)"
	var before, after string
	requireOK(t, d.a.QueryRow(t.Context(), facts).Scan(&before))
	first := command("confirm")
	var saved ops.Receipt
	_, out := d.contend(t, opsWrite(s, first, &saved), opsWrite(resumeLead("other"), command("late"), nil), false)
	opsWant(t, out.err, "ALREADY_RESUMED")
	requireOK(t, d.a.QueryRow(t.Context(), facts).Scan(&after))
	if before != after || saved.Audit.Version != "3" || saved.Audit.ResourceID != id {
		t.Fatal("a confirmation changed the order or the position", saved.Audit)
	}
	expect(t, d.a, "(SELECT wake_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint FROM positions) AND (SELECT count(*)=1 FROM hedge_plans)")
	sameReceipt(t, saved, opsDo(t, d, s, first, ""))
	waits(t, d, false)

	// The same report again changes nothing. One that says something else voids
	// the confirmation, and only a fresh look at the order can renew it.
	reported(t, d.b, r, hedge.Duplicate)
	waits(t, d, false)
	opsDo(t, d, s, command("again"), "ALREADY_RESUMED")
	odd := r
	odd.Sequence, odd.Reference = 3, "smaller"
	odd.Evidence.Filled = units(t, "0.04")
	odd.Fills = nil
	reported(t, d.b, odd, hedge.Verify)
	waits(t, d, true)
	opsDo(t, d, s, command("disputed"), "TERMINAL_UNCONFIRMED")
	r.Channel, r.Sequence, r.Reference = hedge.Query, 0, "looked-up"
	reported(t, d.b, r, hedge.Duplicate)
	waits(t, d, true)
	opsDo(t, d, s, command("renewed"), "")
	waits(t, d, false)
	if x := read().Resume; x == nil || x.Status != "CONFIRMED" {
		t.Fatal("confirmed order still asks", x)
	}
}

// A report and a confirmation of the state before it cannot both stand.
func TestHedgeResumeRace(t *testing.T) {
	d, _, r, id := endedHedge(t)
	r.Evidence.State = venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	s := resumeLead("lead")
	c := ops.HedgeResume{OperationID: "race", ExternalID: id, ExpectedVersion: "2", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	odd := r
	odd.Evidence.Filled = units(t, "0.04")
	odd.Fills = slices.Clone(r.Fills)
	odd.Fills[0].Quantity, odd.Fills[0].Fee = units(t, "0.04"), units(t, "0.004")
	apply(t.Context(), d.a, importExternal(id, "source", "smaller", odd)).check(t, nil, false)
	report := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		a, err := f.ReviewExternal(ctx, btcRisk.Entity, "auditor", id, "smaller", 2)
		if err == nil && a.Outcome == hedge.Duplicate {
			t.Error("the conflicting report was taken for a repeat")
		}
		return postgres.Result{ID: 1}, err
	}
	_, out := d.contend(t, report, opsWrite(s, c, nil), false)
	opsWant(t, out.err, "VERSION_CONFLICT")
	waits(t, d, true)
}

// What one person proved by hand takes another to act on.
func TestHedgeResumeSecondReviewer(t *testing.T) {
	d, _, r, id := endedHedge(t)
	r.Evidence.State = venue.Canceled
	apply(t.Context(), d.b, importExternal(id, "source", "statement", r)).check(t, nil, false)
	opsDo(t, d, resumeLead("lead"), ops.Review{OperationID: "by-hand", ExternalID: id, ExpectedVersion: "1", Proof: "statement", Reason: "read on the venue page"}, "")
	c := ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "2", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	opsDo(t, d, resumeLead("lead"), c, "SECOND_REVIEWER_REQUIRED")
	waits(t, d, true)
	opsDo(t, d, resumeLead("other"), c, "")
	waits(t, d, false)
	// The very next report already counts as newer.
	r.Sequence, r.Reference, r.Evidence.Filled, r.Fills = 1, "smaller", units(t, "0.04"), nil
	reported(t, d.b, r, hedge.Verify)
	waits(t, d, true)
}

// A confirmation speaks for one order only.
func TestHedgeResumeOtherOrder(t *testing.T) {
	d, req, r, id := endedHedge(t)
	r.Evidence.State = venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	req.Intent.Trigger = "second"
	var plan postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &plan)).check(t, nil, false)
	next := hedgeReport(t, d, req)
	next.Evidence.OrderID, next.Evidence.State, next.Reference = "remote-9", venue.Canceled, "second"
	next.Fills[0].OrderID, next.Fills[0].TradeID = "remote-9", "trade-2"
	reported(t, d.b, next, hedge.Applied)
	// The later order is confirmed first. That says nothing about the earlier
	// one, although every report of the earlier one is older.
	s := resumeLead("lead")
	c := ops.HedgeResume{OperationID: "later", ExternalID: id, ExpectedVersion: "3", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	opsDo(t, d, s, c, "VERSION_CONFLICT")
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT 'H-'||max(id) FROM venue_orders").Scan(&c.ExternalID))
	opsDo(t, d, s, c, "")
	waits(t, d, true)
	expect(t, d.a, "$1=(SELECT string_agg('H-'||order_id,',') FROM hedge_endings WHERE command_id IS NULL)", id)
	c.OperationID, c.ExternalID, c.ExpectedVersion = "earlier", id, "2"
	opsDo(t, d, s, c, "")
	waits(t, d, false)
	// Fresh doubt about one order leaves the confirmation of the other alone.
	r.Sequence, r.Reference, r.Evidence.Filled, r.Fills = 2, "smaller", units(t, "0.04"), nil
	reported(t, d.b, r, hedge.Verify)
	expect(t, d.a, "$1=(SELECT string_agg('H-'||order_id,',') FROM hedge_endings WHERE command_id IS NULL)", id)
	expect(t, d.a, "$1=(SELECT string_agg('H-'||order_id,',') FROM hedge_recovery_queue WHERE NOT closed)", id)
}

// A plan withdrawn before any send record has nothing for the venue to end and
// nothing to confirm. The record decides, inside the withdrawal itself. Once it
// exists the plan stays, whatever the sender knows, and business stops.
func TestHedgeResumeNeverSent(t *testing.T) {
	d, _ := opsSchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	open := func(want bool) { t.Helper(); waits(t, d, false); quotes(t, d, want) }
	stallLimit(t, d, 5, time.Hour)
	var first, second postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &first)).check(t, nil, false)
	apply(t.Context(), d.a, withdrawHedge(req)).check(t, nil, false)
	open(true)
	// The same exposure is due again and takes a new number.
	req.Intent.Trigger = "next-round"
	apply(t.Context(), d.a, reserveHedge(req, &second)).check(t, nil, false)
	if second.Order.Key.ClientID == first.Order.Key.ClientID || second.Order.Quantity != first.Order.Quantity {
		t.Fatal("not a new order for the same exposure", first.Order, second.Order)
	}
	_, err := postgres.New(d.b).AcquireHedge(t.Context(), req)
	requireOK(t, err)
	apply(t.Context(), d.a, withdrawHedge(req)).check(t, postgres.ErrConflict, false)
	open(false)
	expect(t, d.a, `(SELECT count(*)=1 AND bool_and(plan_id=$1) FROM hedge_withdrawals)
 AND (SELECT count(*)=1 AND bool_and(plan_id=$2) FROM hedge_dispatches) AND (SELECT count(*)=1 FROM venue_orders)
 AND (SELECT bool_and(held=original) FROM hedge_holds WHERE plan_id=$2)`, first.ID, second.ID)
}

// A stop plans the whole position. When an operator lifts it first, the claim
// refuses that order, even one that was already waiting for the same lock. It was
// never sent, so nothing stops and the next round takes the smaller amount.
func TestHedgeStopLiftedBeforeClaim(t *testing.T) {
	for _, side := range []struct{ name, net, stop string }{{"long", "0.35", "97"}, {"short", "-0.35", "103"}} {
		for _, race := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/race=%t", side.name, race), func(t *testing.T) {
				d, _ := opsSchema(t)
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				stockFixture(t, d, "100")
				hedgePosition(t, d, btcRisk, 1, side.net)
				req := hedgeRequest(t, d, btcRisk)
				bid, ask, mark := req.Risk.Bid, req.Risk.Ask, req.Risk.USDPerBase
				req.Risk.Bid, req.Risk.Ask, req.Risk.USDPerBase = units(t, side.stop), units(t, side.stop), flat(t, side.stop)
				req.Marks[btcRisk.Instrument] = req.Risk.USDPerBase
				var stop, next postgres.HedgeResult
				apply(ctx, d.a, reserveHedge(req, &stop)).check(t, nil, false)
				if stop.Decision.Mode != risk.Stop || stop.Order.Quantity != units(t, "0.35") {
					t.Fatal("the stop did not plan everything", stop.Decision, stop.Order)
				}
				req.Risk.Bid, req.Risk.Ask, req.Risk.USDPerBase = bid, ask, mark
				req.Marks[btcRisk.Instrument] = mark

				claimed := make(chan error, 1)
				claim := func() { _, err := postgres.New(d.b).AcquireHedge(ctx, req); claimed <- err }
				waiter := int32(d.b.PgConn().PID())
				requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
					p, err := f.LockPosition(ctx, btcRisk)
					if err != nil {
						return err
					}
					if _, err = f.RestoreRisk(ctx, p, "lead", true, time.Now().UTC().Truncate(time.Microsecond)); err != nil || !race {
						return err
					}
					go claim()
					for blocked := false; !blocked; {
						if err = d.a.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))", waiter).Scan(&blocked); err != nil {
							return err
						}
					}
					return nil
				}))
				if !race {
					claim()
				}
				if err := <-claimed; !errors.Is(err, venue.ErrUnavailable) {
					t.Fatal("the order of a lifted stop was allowed out", err)
				}
				expect(t, d.a, "NOT EXISTS(SELECT FROM venue_orders) AND NOT EXISTS(SELECT FROM hedge_dispatches)")
				apply(ctx, d.a, withdrawHedge(req)).check(t, nil, false)
				waits(t, d, false)

				req.Intent.Trigger = "next-round"
				apply(ctx, d.a, reserveHedge(req, &next)).check(t, nil, false)
				if next.Decision.Mode != risk.Normal || next.Order.Quantity != units(t, "0.25") || next.Order.Side != stop.Order.Side || next.Order.Key.ClientID == stop.Order.Key.ClientID {
					t.Fatal("the next round did not start from the new target", next.Decision, next.Order)
				}
				permit, err := postgres.New(d.b).AcquireHedge(ctx, req)
				requireOK(t, err)
				if permit.Order != next.Order {
					t.Fatal("another order went out", permit.Order)
				}
			})
		}
	}
}

// The testnet and a production venue follow one rule. Only the end of the
// testnet authorization is its own.
func TestHedgeResumeOrigins(t *testing.T) {
	d, _, r, id := endedHedge(t)
	allowed := tradeAllowed("'demo'")
	check := func(stage string, real bool) {
		t.Helper()
		for _, x := range []struct {
			origin, until string
			want          bool
		}{
			{"testnet", "9000000000000000", real}, {"testnet", "1", false},
			{"binance", "0", real}, {"kraken", "0", real}, {market.SyntheticOrigin, "0", true},
		} {
			var got bool
			requireOK(t, d.a.QueryRow(t.Context(), "SELECT "+allowed+" FROM (SELECT 'alpha'::text AS venue,$1::text AS origin,$2::text::bigint AS sandbox_until) h", x.origin, x.until).Scan(&got))
			if got != x.want {
				t.Fatal("wrong permission", stage, x.origin, x.until, got)
			}
		}
	}
	check("in flight", false)
	r.Evidence.State = venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	execute(t, d.a, "UPDATE hedge_recovery_queue SET closed=true")
	check("ended", false)
	opsDo(t, d, resumeLead("lead"), ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "2", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}, "")
	check("confirmed", true)
	if market.SyntheticOrigin == "" {
		t.Fatal("the harness origin was not set")
	}
}

// A lookup is still on its way while one person enters the end of the order and
// another confirms it. Its answer calls the order open with the same quantity.
// That is news, not a repeat, and it takes the confirmation back.
func TestHedgeResumeProbeInFlight(t *testing.T) {
	d, _, r, id := endedHedge(t)
	ctx, store, lead := t.Context(), postgres.New(d.b), resumeLead("lead")
	execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
	probe, err := store.ClaimProbe(ctx, demoDesk(btcRisk.Entity), "reader", time.Minute)
	requireOK(t, err)
	if probe.ID == 0 {
		t.Fatal("no lookup is due")
	}
	ended := r
	ended.Evidence.State = venue.Canceled
	apply(ctx, d.b, importExternal(id, "source", "statement", ended)).check(t, nil, false)
	opsDo(t, d, lead, ops.Review{OperationID: "by-hand", ExternalID: id, ExpectedVersion: "1", Proof: "statement", Reason: "read on the venue page"}, "")
	c := ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "2", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	opsDo(t, d, lead, c, "SECOND_REVIEWER_REQUIRED")
	opsDo(t, d, resumeLead("other"), c, "")
	waits(t, d, false)

	got, err := store.FinishProbe(ctx, probe, hedge.Observation{Reason: hedge.Received, Delay: time.Second, Evidence: r.Evidence, Fills: r.Fills})
	requireOK(t, err)
	if got.Assessment.Outcome != hedge.Verify || got.Assessment.Reason != "STATE_REGRESSION" || got.Assessment.State != venue.Canceled {
		t.Fatal("an open order was taken for a repeat of its end", got.Assessment)
	}
	watched(t, d, true)
	waits(t, d, true)
	quotes(t, d, false)
	c.OperationID, c.ExpectedVersion = "unsettled", "3"
	opsDo(t, d, resumeLead("other"), c, "TERMINAL_UNCONFIRMED")
	if x := opsGet(t, d, lead, ops.Query{Resource: "review", ID: id}, "").(ops.ReviewCase); x.State != "UNVERIFIED" || x.Resume != nil {
		t.Fatal("nobody is asked to check the order again", x)
	}

	// The venue repeats the end. Whoever entered it by hand at any time is still
	// not the second person, although the latest report is not theirs.
	ended.Channel, ended.Sequence, ended.Reference = hedge.Query, 0, "looked-up"
	execute(t, d.a, "UPDATE hedge_recovery_queue SET manual=true")
	reported(t, d.b, ended, hedge.Duplicate)
	watched(t, d, false)
	expect(t, d.a, "(SELECT NOT manual FROM hedge_recovery_queue)")
	c.OperationID, c.ExpectedVersion = "renewed", "4"
	opsDo(t, d, lead, c, "SECOND_REVIEWER_REQUIRED")
	waits(t, d, true)
	opsDo(t, d, resumeLead("other"), c, "")
	waits(t, d, false)
	quotes(t, d, true)
}

// The venue once calls an ended order open again. The system goes on reading the
// original number, finds the end by itself and stops reading. Until then nobody
// can confirm, and business stays closed for that reason too.
func TestHedgeResumeLooksAgain(t *testing.T) {
	d, _, r, id := endedHedge(t)
	ctx, store, lead := t.Context(), postgres.New(d.b), resumeLead("lead")
	r.Channel, r.Sequence = hedge.Query, 0
	open, ended := r, r
	ended.Evidence.State = venue.Canceled
	reported(t, d.b, ended, hedge.Applied)
	watched(t, d, false)
	c := ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "2", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	opsDo(t, d, lead, c, "")
	quotes(t, d, true)
	none, err := store.ClaimProbe(ctx, demoDesk(btcRisk.Entity), "reader", time.Minute)
	if err != nil || none.ID != 0 {
		t.Fatal("a confirmed end is still looked up", none, err)
	}

	open.Reference = "open-again"
	if a := reported(t, d.b, open, hedge.Verify); a.Reason != "STATE_REGRESSION" {
		t.Fatal(a)
	}
	look := func(e venue.Evidence, reason hedge.ProbeReason, fills []venue.Fill) hedge.ProbeResult {
		t.Helper()
		watched(t, d, true)
		waits(t, d, true)
		quotes(t, d, false)
		execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
		probe, err := store.ClaimProbe(ctx, demoDesk(btcRisk.Entity), "reader", time.Minute)
		if err != nil || probe.ID == 0 {
			t.Fatal("nobody looks at the order again", err)
		}
		got, err := store.FinishProbe(ctx, probe, hedge.Observation{Reason: reason, Delay: time.Second, Evidence: e, Fills: fills, Escalated: true})
		requireOK(t, err)
		return got
	}
	if x := look(open.Evidence, hedge.Received, open.Fills); x.Assessment.Reason != "STATE_REGRESSION" || !x.Manual {
		t.Fatal(x)
	}
	if x := look(venue.Evidence{Order: r.Evidence.Order}, hedge.Unavailable, nil); x.Assessment.Outcome != hedge.Verify {
		t.Fatal(x)
	}
	c.OperationID, c.ExpectedVersion = "unsettled", "5"
	opsDo(t, d, lead, c, "TERMINAL_UNCONFIRMED")
	if x := look(ended.Evidence, hedge.Received, ended.Fills); x.Assessment.Outcome != hedge.Duplicate || x.Manual {
		t.Fatal(x)
	}
	watched(t, d, false)
	waits(t, d, true)
	expect(t, d.a, "(SELECT NOT manual FROM hedge_recovery_queue)")
	c.OperationID, c.ExpectedVersion = "renewed", "6"
	opsDo(t, d, lead, c, "")
	waits(t, d, false)
	quotes(t, d, true)
}

// More fills than the known end need a person, whether they are named at once or
// while the order is being looked up again. Both ways leave the same state.
func TestHedgeConflictStopsTheLook(t *testing.T) {
	state := `(SELECT closed AND NOT manual FROM hedge_recovery_queue) AND (SELECT count(*)=1 FROM hedge_endings WHERE command_id IS NULL)
 AND (SELECT state='CANCELED' AND filled=0.08 FROM venue_orders) AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT review AND announced=0.12 AND outcome='ALERT' AND reason='TERMINAL_CONFLICT' FROM hedge_reports ORDER BY id DESC LIMIT 1)`
	for _, tc := range []struct {
		name    string
		reopen  bool
		looked  bool
		version string
	}{{"direct", false, false, "3"}, {"after a push", true, false, "4"}, {"from the lookup", true, true, "4"}} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, r, id := endedHedge(t)
			ctx, store := t.Context(), postgres.New(d.b)
			r.Channel, r.Sequence = hedge.Query, 0
			open := r
			r.Evidence.State = venue.Canceled
			reported(t, d.b, r, hedge.Applied)
			if tc.reopen {
				if open.Evidence.State != venue.Partial {
					t.Fatal("the order must look open with a part filled", open.Evidence.State)
				}
				if a := reported(t, d.b, open, hedge.Verify); a.Reason != "STATE_REGRESSION" {
					t.Fatal(a)
				}
				watched(t, d, true)
			}
			more, late := r, r.Fills[0]
			late.TradeID, late.Quantity = "trade-late", units(t, "0.04")
			late.Fee, _ = late.Quantity.Mul(units(t, "0.1"))
			more.Reference, more.Evidence.Filled, more.Fills = "more", units(t, "0.12"), append(slices.Clone(r.Fills), late)
			if tc.looked {
				execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1,manual=true")
				probe, err := store.ClaimProbe(ctx, demoDesk(btcRisk.Entity), "reader", time.Minute)
				requireOK(t, err)
				x, err := store.FinishProbe(ctx, probe, hedge.Observation{Reason: hedge.Received, Delay: time.Second, Evidence: more.Evidence, Fills: more.Fills, Escalated: true})
				requireOK(t, err)
				if x.Manual || x.Assessment.Reason != "TERMINAL_CONFLICT" {
					t.Fatal(x)
				}
			} else if a := reported(t, d.b, more, hedge.Alert); a.Reason != "TERMINAL_CONFLICT" {
				t.Fatal(a)
			}
			expect(t, d.a, state)
			quotes(t, d, false)
			// Whatever comes next on its own leaves it to the person.
			execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
			none, err := store.ClaimProbe(ctx, demoDesk(btcRisk.Entity), "reader", time.Minute)
			if err != nil || none.ID != 0 {
				t.Fatal("a disputed end is still looked up", none, err)
			}
			apply(ctx, d.b, importExternal(id, "source", "more", more)).check(t, nil, false)
			if got := opsDo(t, d, resumeLead("lead"), ops.Review{OperationID: "book", ExternalID: id, ExpectedVersion: tc.version, Proof: "more", Reason: "read on the venue page"}, ""); got.Status != "APPLIED" {
				t.Fatal("the evidence did not settle the order", got.Status)
			}
			expect(t, d.a, "(SELECT filled=0.12 FROM venue_orders)")
			watched(t, d, false)
			waits(t, d, true)
		})
	}
}

// The venue refused the send at once and gave no number. A lookup then finds
// fills. The system may not book them, but no smaller total is accepted later.
func TestHedgeRefusedThenFilled(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00020_direct_declines")
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	ctx, store := t.Context(), postgres.New(d.a)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	permit, err := store.AcquireHedge(ctx, req)
	requireOK(t, err)
	_, err = hedge.Dispatcher{Claim: func(context.Context, hedge.Intent) (hedge.Permit, error) { return permit, nil },
		Enter:   func(ctx context.Context, _ hedge.Permit) (context.Context, func(), error) { return ctx, func() {}, nil },
		Sender:  declineResponse{venue.DirectRefusal(plan.Order, "INSUFFICIENT_FUNDS", time.Now().UTC().Truncate(time.Microsecond), [32]byte{3})},
		Decline: store.RecordDecline, Now: time.Now}.Dispatch(ctx, req.Intent)
	requireOK(t, err)
	expect(t, d.a, "(SELECT state='REJECTED' AND external_id IS NULL FROM venue_orders)")
	id := externalID(t, d)

	now := time.Now().UTC().Truncate(time.Microsecond)
	r := hedge.Report{Intent: req.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "found",
		Evidence: venue.Evidence{Order: plan.Order, OrderID: "remote-8", At: now, State: venue.Filled, Filled: units(t, "0.2")}}
	for i, q := range []string{"0.08", "0.12"} {
		x := venue.Fill{Key: plan.Order.Key, OrderID: "remote-8", TradeID: fmt.Sprintf("trade-%d", i), Quantity: units(t, q), Price: units(t, "100"), FeeAsset: "USDT", At: now}
		x.Fee, _ = x.Quantity.Mul(units(t, "0.1"))
		r.Fills = append(r.Fills, x)
	}
	if a := reported(t, d.b, r, hedge.Alert); a.Reason != "ORDER_CONFLICT" || a.Remote != "" || a.Announced != units(t, "0.2") {
		t.Fatal("the larger total was not kept", a)
	}
	waits(t, d, true)
	small := r
	small.Evidence.State, small.Evidence.Filled, small.Fills = venue.Canceled, units(t, "0.08"), r.Fills[:1]
	for _, step := range []struct {
		version, proof, want string
		evidence             hedge.Report
	}{{"3", "part", "VERIFY", small}, {"4", "whole", "APPLIED", r}} {
		apply(ctx, d.b, importExternal(id, "source", step.proof, step.evidence)).check(t, nil, false)
		got := opsDo(t, d, resumeLead("lead"), ops.Review{OperationID: step.proof, ExternalID: id, ExpectedVersion: step.version, Proof: step.proof, Reason: "read on the venue page"}, "")
		if got.Status != step.want {
			t.Fatal("wrong outcome of the evidence", step.proof, got.Status)
		}
	}
	expect(t, d.a, `(SELECT state='FILLED' AND filled=0.2 AND in_flight=0 AND external_id='remote-8' FROM venue_orders)
 AND (SELECT sum(quantity)=0.2 AND count(*)=2 FROM venue_fills) AND (SELECT net=-0.1 FROM positions) AND (SELECT held=0 AND spent=20.02 FROM hedge_holds)`)
	opsDo(t, d, resumeLead("other"), ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "5", Terminal: "FILLED", Filled: "0.2", Reason: "compared with the venue"}, "")
	waits(t, d, false)
}

// The venue reports more fills after the end was confirmed. They are booked on
// verified evidence only, by two people, and exactly once. The smaller amount
// that was right before can never settle the order again.
func TestHedgeResumeLateFills(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		first                    venue.State
		before                   string
		last                     venue.State
		added, total, spent, net string
		next                     string
	}{
		{"still short", venue.Canceled, "0.08", venue.Canceled, "0.04", "0.12", "12.012", "-0.18", "0.08"},
		{"completed", venue.Canceled, "0.08", venue.Filled, "0.12", "0.2", "20.02", "-0.1", "0"},
		{"refusal", venue.Rejected, "0", venue.Canceled, "0.08", "0.08", "8.008", "-0.22", "0.12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, r, id := endedHedge(t)
			ctx, lead, other := t.Context(), resumeLead("lead"), resumeLead("other")
			trade := r.Fills[0]
			if tc.before == "0" {
				r.Fills = nil
			}
			r.Channel, r.Sequence, r.Evidence.State, r.Evidence.Filled = hedge.Query, 0, tc.first, riskUnits(t, tc.before)
			if tc.first == venue.Rejected {
				r.Evidence.Reason = "FILTER_FAILURE"
			}
			reported(t, d.b, r, hedge.Applied)
			confirm := ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "2", Terminal: string(tc.first), Filled: tc.before, Reason: "compared with the venue"}
			opsDo(t, d, lead, confirm, "")
			waits(t, d, false)

			trade.TradeID, trade.Quantity = "trade-late", units(t, tc.added)
			trade.Fee, _ = trade.Quantity.Mul(units(t, "0.1"))
			late := r
			late.Reference, late.Evidence.Reason, late.Evidence.State, late.Evidence.Filled = "late", "", tc.last, units(t, tc.total)
			late.Fills = append(slices.Clone(r.Fills), trade)
			if a := reported(t, d.b, late, hedge.Alert); a.Reason != "TERMINAL_CONFLICT" {
				t.Fatal(a)
			}
			watched(t, d, false) // Only a person can settle this one.
			waits(t, d, true)
			quotes(t, d, false)
			expect(t, d.a, "(SELECT state=$1 AND filled=$2::text::numeric FROM venue_orders) AND (SELECT count(*)=$3 FROM venue_fills)", string(tc.first), tc.before, len(r.Fills))

			review := func(op, version, proof string, x hedge.Report, want string) {
				t.Helper()
				apply(ctx, d.b, importExternal(id, "source", proof, x)).check(t, nil, false)
				if got := opsDo(t, d, lead, ops.Review{OperationID: op, ExternalID: id, ExpectedVersion: version, Proof: proof, Reason: "read on the venue page"}, ""); got.Status != want {
					t.Fatal("wrong outcome of the evidence", got.Status, want)
				}
			}
			review("old-amount", "3", "old", r, "VERIFY")
			watched(t, d, false)
			confirm.OperationID, confirm.ExpectedVersion = "too-small", "4"
			opsDo(t, d, other, confirm, "TERMINAL_UNCONFIRMED")
			waits(t, d, true)

			review("late-fill", "4", "complete", late, "APPLIED")
			expect(t, d.a, `(SELECT state=$1 AND filled=$2::text::numeric AND in_flight=0 FROM venue_orders)
 AND (SELECT sum(quantity)=$2::text::numeric FROM venue_fills) AND (SELECT count(*)=$3 FROM venue_fills)
 AND (SELECT count(*)=$3 FROM hedge_fill_costs) AND (SELECT count(*)=$3 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=$4::text::numeric FROM positions) AND (SELECT held=0 AND spent=$5::text::numeric FROM hedge_holds)
 AND (SELECT count(*)=1 FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)`, string(tc.last), tc.total, len(late.Fills), tc.net, tc.spent)
			waits(t, d, true)
			watched(t, d, false)
			confirm.OperationID, confirm.ExpectedVersion = "with-late-fill", "5"
			opsDo(t, d, other, confirm, "EVIDENCE_MISMATCH")
			confirm.Terminal, confirm.Filled = string(tc.last), tc.total
			opsDo(t, d, lead, confirm, "SECOND_REVIEWER_REQUIRED")
			opsDo(t, d, other, confirm, "")
			waits(t, d, false)
			quotes(t, d, true)
			reported(t, d.b, late, hedge.Duplicate)
			waits(t, d, false)

			// The next order counts the late fills.
			req.Intent.Trigger = "rest"
			var plan postgres.HedgeResult
			if o := apply(ctx, d.a, reserveHedge(req, &plan)); o.err != nil || (plan.ID == 0) != (tc.next == "0") || plan.ID != 0 && plan.Order.Quantity != units(t, tc.next) {
				t.Fatal("the next hedge forgot the late fills", o.err, plan.Order)
			}
		})
	}
}

// Withdrawing the same exposure again and again, without ever sending, stops
// new business. The hedger goes on, and one order on its way out starts afresh.
func TestHedgeStall(t *testing.T) {
	d, _ := opsSchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req, round := hedgeRequest(t, d, btcRisk), 0
	var plan postgres.HedgeResult
	reserve := func() {
		t.Helper()
		round++
		req.Intent.Trigger = fmt.Sprintf("round-%d", round)
		if o := apply(t.Context(), d.a, reserveHedge(req, &plan)); o.err != nil {
			t.Fatal(o.err)
		}
	}
	withdraw := func() {
		t.Helper()
		reserve()
		if plan.ID == 0 {
			t.Fatal("the hedger stopped too")
		}
		apply(t.Context(), d.a, withdrawHedge(req)).check(t, nil, false)
	}
	open := func(want bool) {
		t.Helper()
		quotes(t, d, want)
		if riskAlert(t, d, "HW-BTC-USDT") == want {
			t.Fatal("the alert and the gate disagree", want)
		}
	}
	// Opening the book of an entity has set its limit, without any import.
	expect(t, d.a, "(SELECT count(*)=1 AND bool_and(entity_id='issuer' AND withdrawals=5 AND wait_us=120000000) FROM hedge_stall_limits)")
	open(true)
	withdraw()
	open(true)
	execute(t, d.a, "DELETE FROM hedge_stall_limits")
	open(false) // Somebody took the limit away.
	stallLimit(t, d, 3, time.Hour)
	open(true)
	expect(t, d.a, "(SELECT s.since_us=(extract(epoch FROM w.withdrawn_at)*1000000)::bigint FROM hedge_stalls s,hedge_withdrawals w)")
	withdraw()
	open(true)
	withdraw()
	open(false)
	expect(t, d.a, "(SELECT withdrawn=3 AND since_us=(SELECT (extract(epoch FROM min(withdrawn_at))*1000000)::bigint FROM hedge_withdrawals) FROM hedge_stalls)")
	stallLimit(t, d, 4, time.Hour)
	open(true)
	execute(t, d.a, "UPDATE hedge_stalls SET since_us=since_us-3600000000")
	open(false) // Not often, but for too long.

	// Another pair has its own count, which nothing below may touch.
	execute(t, d.a, "INSERT INTO hedge_stalls VALUES('issuer','ETH/USDT',1,(extract(epoch FROM clock_timestamp())*1000000)::bigint)")
	// The position comes back into its band. Nothing is left to send, so that
	// nothing else would ever open business again.
	hedgePosition(t, d, btcRisk, 2, "0.25")
	reserve()
	if plan.ID != 0 {
		t.Fatal("the position still needs a hedge", plan.Order)
	}
	expect(t, d.a, "(SELECT array_agg(withdrawn ORDER BY instrument)='{0,1}' FROM hedge_stalls)")
	open(true)

	hedgePosition(t, d, btcRisk, 3, "-0.25")
	stallLimit(t, d, 1, time.Hour)
	withdraw()
	open(false)
	reserve()
	open(false) // A plan alone sends nothing.
	_, err := postgres.New(d.b).AcquireHedge(t.Context(), req)
	requireOK(t, err)
	expect(t, d.a, "(SELECT array_agg(withdrawn ORDER BY instrument)='{0,1}' FROM hedge_stalls) AND (SELECT string_agg(instrument,'')='ETH/USDT' FROM hedge_stalled)")
	if riskAlert(t, d, "HW-BTC-USDT") {
		t.Fatal("the alert outlived the send")
	}
}

// The database refuses what the service would never write.
func TestHedgeEndingGuards(t *testing.T) {
	d, req, r, id := endedHedge(t)
	r.Evidence.State = venue.Canceled
	apply(t.Context(), d.b, importExternal(id, "source", "statement", r)).check(t, nil, false)
	number := func(next string) {
		t.Helper()
		execute(t, d.a, "ALTER TABLE hedge_reports ALTER COLUMN id RESTART WITH "+next)
	}
	number("100")
	opsDo(t, d, resumeLead("lead"), ops.Review{OperationID: "by-hand", ExternalID: id, ExpectedVersion: "1", Proof: "statement", Reason: "read on the venue page"}, "")
	refuse := func(name, want, sql string) {
		t.Run(name, func(t *testing.T) {
			_, err := d.a.Exec(t.Context(), sql)
			code(t, err, want)
		})
	}
	const attach = "UPDATE hedge_endings SET command_id=(SELECT id FROM ops_commands WHERE operation_id='%s') WHERE command_id IS NULL"
	refuse("another action", "LP022", fmt.Sprintf(attach, "by-hand"))
	refuse("confirmed from the start", "LP022", `ALTER TABLE hedge_endings DISABLE TRIGGER hedge_ending_identity; DELETE FROM hedge_endings;
 INSERT INTO hedge_endings SELECT entity_id,(SELECT id FROM venue_orders),id FROM ops_commands WHERE operation_id='by-hand'`)
	refuse("no withdrawals allowed", "23514", "UPDATE hedge_stall_limits SET withdrawals=0")
	refuse("no time allowed", "23514", "UPDATE hedge_stall_limits SET wait_us=0")
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_endings)")
	refuse("deleted", "LP003", "DELETE FROM hedge_endings")
	refuse("moved", "LP003", "UPDATE hedge_endings SET order_id=order_id+1")
	refuse("grown without a report", "LP022", "UPDATE venue_orders SET filled=0.1")
	refuse("grown at another number", "LP003", "UPDATE venue_orders SET filled=0.1,external_id='remote-9'")
	refuse("reopened", "LP003", "UPDATE venue_orders SET state='PARTIAL',filled=0.1")
	refuse("refused after fills", "LP003", "UPDATE venue_orders SET state='REJECTED',filled=0.1")
	refuse("fills taken back", "LP003", "UPDATE venue_orders SET filled=0.04")

	c := ops.HedgeResume{OperationID: "confirm", ExternalID: id, ExpectedVersion: "101", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}
	opsDo(t, d, resumeLead("other"), c, "")
	req.Intent.Trigger = "second"
	var plan postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &plan)).check(t, nil, false)
	next := hedgeReport(t, d, req)
	next.Evidence.OrderID, next.Evidence.State, next.Reference = "remote-9", venue.Canceled, "second"
	next.Fills[0].OrderID, next.Fills[0].TradeID = "remote-9", "trade-2"
	// The number of this report is below the version that the receipt names.
	// Only the name of the order tells the two apart.
	number("50")
	reported(t, d.b, next, hedge.Applied)
	refuse("receipt of another order", "LP022", fmt.Sprintf(attach, "confirm"))
	opsDo(t, d, resumeLead("other"), ops.HedgeResume{OperationID: "second", ExternalID: fmt.Sprintf("H-%d", orderNumber(t, d, "remote-9")), ExpectedVersion: "51", Terminal: "CANCELED", Filled: "0.08", Reason: "compared with the venue"}, "")
	waits(t, d, false)
	// The very number that the older receipt expected next.
	number("101")
	r.Channel, r.Sequence, r.Reference, r.Evidence.Filled, r.Fills = hedge.Query, 0, "smaller", units(t, "0.04"), nil
	reported(t, d.b, r, hedge.Verify)
	refuse("older receipt", "LP022", fmt.Sprintf(attach, "confirm"))
	waits(t, d, true)
	raw, err := os.ReadFile("../../db/migrations/00044_hedge_endings.sql")
	requireOK(t, err)
	_, down, _ := strings.Cut(string(raw), "-- +goose Down")
	code(t, d.migrate(t.Context(), down), "LP007")
}

// Somebody removed the rows behind the triggers. The next start puts back one
// for every order that did end short, and all of them wait for a confirmation.
func TestHedgeEndingRestore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state venue.State
		late  bool
		want  int
	}{{"open", venue.Partial, false, 0}, {"filled", venue.Filled, false, 0}, {"canceled", venue.Canceled, false, 1}, {"completed late", venue.Canceled, true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, r, id := endedHedge(t)
			rest := r.Fills[0]
			rest.TradeID, rest.Quantity, rest.Fee = "trade-rest", units(t, "0.12"), units(t, "0.012")
			full := r
			full.Evidence.State, full.Evidence.Filled, full.Fills = venue.Filled, units(t, "0.2"), append(slices.Clone(r.Fills), rest)
			if r.Evidence.State = tc.state; tc.state == venue.Filled {
				r = full
			}
			reported(t, d.b, r, hedge.Applied)
			if tc.late {
				apply(t.Context(), d.b, importExternal(id, "source", "statement", full)).check(t, nil, false)
				opsDo(t, d, resumeLead("lead"), ops.Review{OperationID: "by-hand", ExternalID: id, ExpectedVersion: "2", Proof: "statement", Reason: "read on the venue page"}, "")
			}
			execute(t, d.a, "ALTER TABLE hedge_endings DISABLE TRIGGER USER; DELETE FROM hedge_endings; ALTER TABLE hedge_endings ENABLE TRIGGER USER")
			waits(t, d, false)
			restore := func(entity string) []int64 {
				t.Helper()
				missing, err := postgres.New(d.a).RestoreHedgeEndings(t.Context(), entity)
				requireOK(t, err)
				return missing
			}
			if got := restore("neighbor"); len(got) != 0 {
				t.Fatal("orders of another entity", got)
			}
			waits(t, d, false)
			got := restore(btcRisk.Entity)
			if len(got) != tc.want || tc.want == 1 && fmt.Sprintf("H-%d", got[0]) != id {
				t.Fatal("wrong orders wait for a confirmation", got)
			}
			waits(t, d, tc.want == 1)
			quotes(t, d, tc.state == venue.Filled)
			if again := restore(btcRisk.Entity); len(again) != 0 {
				t.Fatal("restored twice", again)
			}
			if tc.state == venue.Filled {
				// Nothing was left of this one. An older answer changes nothing.
				r.Channel, r.Sequence, r.Reference = hedge.Query, 0, "older"
				r.Evidence.State, r.Evidence.Filled, r.Fills = venue.Partial, units(t, "0.08"), r.Fills[:1]
				reported(t, d.b, r, hedge.Verify)
				watched(t, d, false)
				quotes(t, d, true)
			}
		})
	}
}

// Orders that ended before the table existed wait for a confirmation too.
func TestHedgeEndingUpgrade(t *testing.T) {
	d, _, r, id := endedHedge(t)
	r.Evidence.State = venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	execute(t, d.a, "ALTER TABLE hedge_endings DISABLE TRIGGER USER; DELETE FROM hedge_endings")
	raw, err := os.ReadFile("../../db/migrations/00044_hedge_endings.sql")
	requireOK(t, err)
	up, down, _ := strings.Cut(string(raw), "-- +goose Down")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	expect(t, d.a, "$1=(SELECT string_agg('H-'||order_id,',') FROM hedge_endings WHERE command_id IS NULL)", id)
	waits(t, d, true)
	// The entity opened its book before the limit existed.
	expect(t, d.a, "(SELECT count(*)=1 AND bool_and(entity_id='issuer' AND withdrawals=5 AND wait_us=120000000) FROM hedge_stall_limits)")
}

func orderNumber(t *testing.T, d *database, remote string) (id int64) {
	t.Helper()
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT id FROM venue_orders WHERE external_id=$1", remote).Scan(&id))
	return id
}

// Two desks can hedge at one venue from two accounts. What one has sent stops
// the other only if it moves the same balances. No program sends a conversion
// yet, so the rows are relabelled here.
func TestHedgeAccounts(t *testing.T) {
	d, req, r, _ := endedHedge(t)
	ctx := t.Context()
	store := postgres.New(d.a)
	coinDesk := hedge.Scope{Entity: "issuer", Desk: risk.ConversionDesk, Accounts: []hedge.Account{{Venue: "alpha", Name: "coin"}, {Venue: "beta", Name: "demo"}}}
	execute(t, d.a, "SET session_replication_role=replica")
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor) VALUES('issuer','client','client','BTC/USDT',1,'{"Routes":[{"Venue":"alpha","Account":"demo"}]}','operator')`)
	execute(t, d.a, "SET session_replication_role=origin")
	relabel := func(pair, account string) {
		t.Helper()
		i := req.Intent
		i.Instrument = pair
		requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
			for _, sql := range []string{"SET LOCAL session_replication_role=replica",
				"UPDATE hedge_plans SET instrument='" + pair + "',venue_account='" + account + "',client_order_id='" + i.ClientID() + "'",
				"UPDATE venue_orders SET pair='" + pair + "',venue_account='" + account + "',client_order_id='" + i.ClientID() + "'"} {
				if _, err := tx.Exec(ctx, sql); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	allowed := func(account string, want bool) {
		t.Helper()
		expect(t, d.a, "$1=(SELECT "+tradeAllowed(account)+" FROM (SELECT 'alpha'::text AS venue,'binance'::text AS origin,0::bigint AS sandbox_until) h)", want)
	}
	cases := []struct {
		pair, account string
		blocks, own   bool // the quotes with the hedger, and the queue of the institutions
	}{{"BTC/USDT", "demo", true, true}, {"BTC/USDT", "coin", true, false}, {market.StableDollar, "demo", true, true}, {market.StableDollar, "coin", false, false}}
	gates := func(stage string, queued bool) {
		t.Helper()
		for _, x := range cases {
			t.Log(stage, x)
			relabel(x.pair, x.account)
			allowed("'demo'", !x.blocks)
			allowed("''", false) // An unknown account hides nothing.
			for _, a := range opsGet(t, d, resumeLead("reader"), ops.Query{Resource: "risk"}, "").(ops.Risk).Alerts {
				if strings.HasPrefix(a.ID, "HR-") && (queued || strings.Contains(a.Text, "报价与对冲已停") != x.blocks || strings.Contains(a.Text, "机构报价不受影响") == x.blocks) {
					t.Fatal("the alert and the gate disagree", x, a)
				}
			}
			for _, desk := range []struct {
				scope      hedge.Scope
				stops, own bool
			}{{demoDesk("issuer"), x.blocks, x.own}, {coinDesk, x.pair == market.StableDollar || !x.own, !x.own}} {
				// Quoting and hedging stop together. Who looks the order up is another question.
				if open, err := store.HasOpenProbes(ctx, desk.scope); err != nil || open != (queued && desk.stops) {
					t.Fatal("wrong queue", x, desk, open, err)
				}
				if !queued {
					continue
				}
				execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
				if p, err := store.ClaimProbe(ctx, desk.scope, "reader", time.Minute); err != nil || (p.ID != 0) != desk.own {
					t.Fatal("wrong hedger claims the lookup", x, desk, p, err)
				}
			}
		}
	}
	gates("sent", true)
	relabel("BTC/USDT", "demo")
	r.Evidence.State = venue.Canceled
	reported(t, d.b, r, hedge.Applied)
	expect(t, d.a, "(SELECT bool_and(closed) FROM hedge_recovery_queue) AND EXISTS(SELECT FROM hedge_endings WHERE command_id IS NULL)")
	gates("ended", false)
	// A plan that was never sent, and one that keeps being withdrawn.
	execute(t, d.a, "SET session_replication_role=replica")
	execute(t, d.a, "DELETE FROM hedge_endings")
	execute(t, d.a, "DELETE FROM hedge_dispatches")
	allowed("'demo'", true)
	for _, x := range cases {
		relabel(x.pair, x.account)
		for _, desk := range []struct {
			scope hedge.Scope
			own   bool
		}{{demoDesk("issuer"), x.own}, {coinDesk, !x.own}} {
			if rows, err := store.UnsentHedges(ctx, desk.scope, 0, 2); err != nil || (len(rows) == 1) != desk.own {
				t.Fatal("wrong hedger resumes the plan", x, desk, rows, err)
			}
		}
	}
	for pair, open := range map[string]bool{market.StableDollar: true, "BTC/USDT": false} {
		execute(t, d.a, "DELETE FROM hedge_stalls")
		execute(t, d.a, "INSERT INTO hedge_stalls VALUES('issuer','"+pair+"',9,1)")
		allowed("'demo'", open)
	}
}

// Admission reads the few open rows, however many orders were ever confirmed.
func TestHedgeResumeLongHistory(t *testing.T) {
	d, _ := opsSchema(t)
	ctx := t.Context()
	execute(t, d.a, "CREATE TEMP TABLE hedge_endings (LIKE hedge_endings INCLUDING INDEXES)")
	execute(t, d.a, "INSERT INTO pg_temp.hedge_endings SELECT 'issuer',n,1 FROM generate_series(1,20000) n")
	execute(t, d.a, "ANALYZE pg_temp.hedge_endings")
	execute(t, d.a, "CREATE TEMP TABLE hedge_dispatches (LIKE hedge_dispatches INCLUDING INDEXES)")
	execute(t, d.a, "INSERT INTO pg_temp.hedge_dispatches SELECT 'issuer',n,n,1,1,1,1,2,2 FROM generate_series(1,20000) n")
	execute(t, d.a, "ANALYZE pg_temp.hedge_dispatches")
	execute(t, d.a, "CREATE TEMP TABLE hedge_plans (LIKE hedge_plans INCLUDING INDEXES)")
	execute(t, d.a, `INSERT INTO pg_temp.hedge_plans SELECT n,'issuer','BTC/USDT',n::text,1,1,1,1,'alpha','demo','h'||n,'BUY',1,1,0,1,
  'trading','inventory','expense','NORMAL',1,1,1,1,'QUOTE' FROM generate_series(1,20000) n`)
	execute(t, d.a, "ANALYZE pg_temp.hedge_plans")
	rows, err := d.a.Query(ctx, "EXPLAIN SELECT "+tradeAllowed("'demo'")+" FROM (SELECT 'alpha'::text AS venue,'binance'::text AS origin,0::bigint AS sandbox_until OFFSET 0) h")
	requireOK(t, err)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	requireOK(t, err)
	if plan := strings.Join(lines, "\n"); !strings.Contains(plan, "hedge_endings_entity_id_order_id_idx") || strings.Contains(plan, "venue_orders") ||
		strings.Count(plan, "hedge_dispatches_entity_id_order_id_key") != 2 || strings.Count(plan, " on hedge_dispatches") != 2 || strings.Contains(plan, "Seq Scan on hedge_plans") {
		t.Fatal("admission reads the whole history\n" + plan)
	}
}

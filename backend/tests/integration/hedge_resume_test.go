//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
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
	expect(t, d.a, "$1=EXISTS(SELECT FROM venue_orders o WHERE "+postgres.HedgeUnconfirmed+")", want)
	alert := false
	for _, a := range opsGet(t, d, resumeLead("reader"), ops.Query{Resource: "risk"}, "").(ops.Risk).Alerts {
		alert = alert || strings.HasPrefix(a.ID, "HR-")
	}
	if alert != want {
		t.Fatal("the alert and the gate disagree", alert, want)
	}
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

// A confirmation speaks for one order only. An exchange of cash is no hedge.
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
	expect(t, d.a, "$1=(SELECT string_agg('H-'||o.id,',') FROM venue_orders o WHERE "+postgres.HedgeUnconfirmed+")", id)
	c.OperationID, c.ExternalID, c.ExpectedVersion = "earlier", id, "2"
	opsDo(t, d, s, c, "")
	waits(t, d, false)
	nobody := strings.ReplaceAll(postgres.HedgeUnconfirmed, "ops_commands", "(SELECT * FROM ops_commands WHERE false)")
	expect(t, d.a, "EXISTS(SELECT FROM venue_orders o WHERE "+nobody+")")
	expect(t, d.a, "NOT EXISTS(SELECT FROM (SELECT entity_id,id,NULL::bigint AS plan_id,state FROM venue_orders) o WHERE "+nobody+")")
}

// A plan withdrawn before any send record has nothing for the venue to end and
// nothing to confirm. The record decides, inside the withdrawal itself. Once it
// exists the plan stays, whatever the sender knows, and business stops.
func TestHedgeResumeNeverSent(t *testing.T) {
	d, _ := opsSchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	open := func(want bool) {
		t.Helper()
		waits(t, d, false)
		expect(t, d.a, "$1=(SELECT "+strings.ReplaceAll(postgres.TradeAllowed(), "$4", "'issuer'")+" FROM (SELECT 'binance'::text AS origin,0::bigint AS sandbox_until) h)", want)
	}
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
	allowed := strings.ReplaceAll(postgres.TradeAllowed(), "$4", "'issuer'")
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
			requireOK(t, d.a.QueryRow(t.Context(), "SELECT "+allowed+" FROM (SELECT $1::text AS origin,$2::text::bigint AS sandbox_until) h", x.origin, x.until).Scan(&got))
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

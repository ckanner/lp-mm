//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

func externalID(t *testing.T, d *database) string {
	t.Helper()
	var id string
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT 'H-'||id FROM venue_orders").Scan(&id))
	return id
}
func importExternal(id, source, ref string, r hedge.Report) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.VerifyExternal(ctx, r.Entity, source, id, ref, r.Evidence, r.Fills)
	}
}
func useProof(ctx context.Context, c *pgx.Conn, actor, id, proof string, version int64) (hedge.Assessment, error) {
	var x hedge.Assessment
	err := postgres.New(c).WithinFacts(ctx, func(f *postgres.Facts) error {
		var e error
		x, e = f.ReviewExternal(ctx, btcRisk.Entity, actor, id, proof, version)
		return e
	})
	return x, err
}
func verifiedReplay(t *testing.T, d *database, r hedge.Report) {
	t.Helper()
	ctx := t.Context()
	extendSchema(t, d, "00019_external_proofs")
	id := externalID(t, d)
	apply(ctx, d.a, importExternal(id, "verifier", r.Reference, r)).check(t, nil, false)
	if _, e := useProof(ctx, d.a, r.Actor, id, r.Reference, r.ExpectedVersion); !errors.Is(e, postgres.ErrConflict) {
		t.Fatal("stale manual proof", e)
	}
	a, e := useProof(ctx, d.b, r.Actor, id, r.Reference, r.ExpectedVersion+1)
	if e != nil || a.Outcome != hedge.Duplicate {
		t.Fatal(a, e)
	}
}
func TestExternalProofRace(t *testing.T) {
	t.Run("manual_first", func(t *testing.T) { externalRace(t, true) })
	t.Run("automatic_first", func(t *testing.T) { externalRace(t, false) })
}
func externalRace(t *testing.T, manualFirst bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d, _ := recoverySchema(t)
	up, down := extendSchema(t, d, "00019_external_proofs")
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	r := hedgeReport(t, d, req)
	id := externalID(t, d)
	read := func(entity string, want error) postgres.ExternalSnapshot {
		var s postgres.ExternalSnapshot
		err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
			var e error
			s, e = f.ExternalReview(ctx, entity, id)
			return e
		})
		if !errors.Is(err, want) {
			t.Fatal(err, want)
		}
		return s
	}
	read("foreign", pgx.ErrNoRows)
	before := read(r.Entity, nil)
	if before.Version != 1 || before.Pending != "0.2" || before.Filled != "0" || before.Proof != "" || !before.VerifiedAt.IsZero() || !before.LastReportAt.IsZero() || before.ClientID != r.ClientID() || len(before.Holds) != 1 || before.Holds[0].Held.String() != "20.04002" {
		t.Fatal(before)
	}
	checkDenied := func(actor, ref string, version int64) {
		if a, err := useProof(ctx, d.b, actor, id, ref, version); !errors.Is(err, postgres.ErrConflict) || a.Version != 0 {
			t.Fatal(actor, ref, version, a, err)
		}
	}
	checkDenied("auditor", "forged", 1)
	corrupt := r
	corrupt.Evidence.Order.Key.Account = "foreign"
	apply(ctx, d.b, importExternal(id, "source", "foreign", corrupt)).check(t, postgres.ErrConflict, false)
	apply(ctx, d.b, importExternal(id, "source", "old", r)).check(t, nil, false)
	first := importExternal(id, "source", "p1", r)
	saved := apply(ctx, d.a, first).check(t, nil, false)
	if saved != apply(ctx, d.b, first).check(t, nil, true) {
		t.Fatal("unstable proof replay")
	}
	apply(ctx, d.b, importExternal(id, "other", "p1", r)).check(t, postgres.ErrConflict, false)
	checkDenied("source", "p1", 1)
	checkDenied("auditor", "old", 1)
	checkDenied("auditor", "p1", 2)
	waiting := read(r.Entity, nil)
	if waiting.Proof != "p1" || waiting.VerifiedAt.IsZero() || waiting.Version != 1 || waiting.Filled != "0" {
		t.Fatal(waiting)
	}
	_, err := d.a.Exec(ctx, "UPDATE external_proofs SET verifier='altered'")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
	a, err := useProof(ctx, d.b, "auditor", id, "p1", 1)
	if err != nil || a.Outcome != hedge.Applied || a.State != venue.Partial || a.Filled.String() != "0.08" {
		t.Fatal(a, err)
	}
	partial := read(r.Entity, nil)
	if partial.Version != a.Version+1 || partial.Pending != "0.12" || partial.Filled != "0.08" || partial.Proof != "" || !partial.VerifiedAt.IsZero() || partial.LastReportAt.IsZero() || len(partial.Fills) != 1 || partial.FillProof["trade-1"] != "p1" || partial.Holds[0].Held.String() != "12.02402" {
		t.Fatal(partial)
	}
	checkDenied("auditor", "p1", 1)
	checkDenied("auditor", "p1", partial.Version)
	apply(ctx, d.b, first).check(t, nil, true)
	checkDenied("auditor", "p1", partial.Version)

	r.Channel, r.Sequence, r.Reference = hedge.Query, 0, "rest"
	r.Evidence.Filled, r.Evidence.State = r.Evidence.Order.Quantity, venue.Filled
	second := r.Fills[0]
	second.TradeID = "trade-2"
	second.Quantity, second.Fee = units(t, "0.12"), units(t, "0.012")
	r.Fills = append(r.Fills, second)
	apply(ctx, d.a, importExternal(id, "source", "p2", r)).check(t, nil, false)
	gate := connect(t, d.cfg)
	tx, err := gate.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, "SELECT id FROM hedge_plans FOR UPDATE")
	requireOK(t, err)
	pidA, pidB := int32(d.a.PgConn().PID()), int32(d.b.PgConn().PID())
	type result struct {
		value hedge.Assessment
		err   error
	}
	operator, automatic := make(chan result, 1), make(chan result, 1)
	manual := func() { a, e := useProof(ctx, d.a, "auditor", id, "p2", partial.Version); operator <- result{a, e} }
	auto := func() { a, e := postgres.New(d.b).RecordHedgeReport(ctx, r); automatic <- result{a, e} }
	wait := func(pid int32) {
		t.Helper()
		for {
			var blocked bool
			requireOK(t, tx.QueryRow(ctx, "SELECT cardinality(pg_blocking_pids($1))>0", pid).Scan(&blocked))
			if blocked {
				return
			}
		}
	}
	if manualFirst {
		go manual()
		wait(pidA)
		go auto()
		wait(pidB)
	} else {
		go auto()
		wait(pidB)
		go manual()
		wait(pidA)
	}
	requireOK(t, tx.Commit(ctx))
	m, q := <-operator, <-automatic
	requireOK(t, q.err)
	ref := "rest"
	if manualFirst {
		ref = "p2"
		if m.err != nil || m.value.Outcome != hedge.Applied || q.value.Outcome != hedge.Duplicate {
			t.Fatal(m, q)
		}
	} else if !errors.Is(m.err, postgres.ErrConflict) || q.value.Outcome != hedge.Applied {
		t.Fatal(m, q)
	}
	final := read(r.Entity, nil)
	if final.Pending != "0" || final.Filled != "0.2" || final.State != "FILLED" || len(final.Fills) != 2 || final.FillProof["trade-1"] != "p1" ||
		final.FillProof["trade-2"] != ref || final.Proof != "" || final.Version <= partial.Version {
		t.Fatal(final)
	}
	expect(t, d.a, `(SELECT count(*)=2 FROM venue_fills)
 AND (SELECT count(*)=2 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=-0.1 FROM positions) AND (SELECT held=0 AND spent=20.02 FROM hedge_holds)
 AND (SELECT count(*)=3 FROM external_proofs) AND (SELECT closed AND NOT manual FROM hedge_recovery_queue)`)
	t.Logf("T41 original=%s manual=%s(%v) automatic=%s pending=0 fills=2 verified trade refs=%v", id, m.value.Outcome, m.err, q.value.Outcome, final.FillProof)
}

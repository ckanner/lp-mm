//go:build integration

package integration

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/statement"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/jackc/pgx/v5"
)

func statementSchema(t *testing.T) (*database, string) {
	t.Helper()
	d, _ := reconSchema(t)
	up, down := extendSchema(t, d, "00017_statements")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	return d, down
}
func statementAdd(p recon.Page) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.AppendStatement(ctx, p)
	}
}
func statementPage(c recon.Cut, s recon.Sheet, profile string) recon.Page {
	p := recon.Page{Entity: c.Entity, Actor: "collector", Proof: "sample", Profile: profile, Source: s.Source, Sequence: 1, Cursor: "cursor1", CutID: c.ID, CutUS: c.At.UnixMicro(), ObservedUS: c.At.UnixMicro(), Complete: true}
	for _, r := range s.Rows {
		ts := p.CutUS
		if r.Field == "EXECUTED_US" {
			ts, _ = strconv.ParseInt(r.Value, 10, 64)
		}
		p.Items = append(p.Items, recon.Item{Datum: r, EffectiveUS: ts})
	}
	return p
}
func statementCompare(t *testing.T, d *database, b recon.Batch, want error) recon.Report {
	t.Helper()
	var report recon.Report
	e := postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var e error
		report, e = f.ReconcileStatements(t.Context(), b)
		return e
	})
	if !errors.Is(e, want) || (report.ID > 0) != (want == nil) {
		t.Fatal(e, want, report)
	}
	return report
}
func TestStatementPagesAndAmendments(t *testing.T) {
	d, down := statementSchema(t)
	explainTrades(t, d)
	ctx := t.Context()
	x := reconcileFixture(t, d)
	c := capture(t, d, reconCapture("hour-1"))
	spot := statementPage(c, x.Sheets[0], recon.SpotA)
	fx := statementPage(c, x.Sheets[1], recon.FX)
	initial := spot
	initial.Complete = false
	initial.Items = spot.Items[:8]
	id, dup := d.contend(t, statementAdd(initial), statementAdd(initial), false)
	if dup.check(t, nil, true) != id {
		t.Fatal("lost page identity")
	}
	apply(ctx, d.a, statementAdd(fx)).check(t, nil, false)
	b := recon.Batch{Entity: x.Entity, Actor: x.Actor, Owner: x.Owner, Reference: "first", CutID: c.ID, Statements: []recon.Cursor{
		{Source: spot.Source, Cursor: spot.Cursor}, {Source: fx.Source, Cursor: fx.Cursor}}}
	statementCompare(t, d, b, pgx.ErrNoRows)
	second := spot
	second.Sequence, second.Cursor, second.Previous = 2, "cursor2", "cursor1"
	second.Items = append([]recon.Item{spot.Items[7]}, spot.Items[9:]...)
	for _, edit := range []func(*recon.Page){
		func(p *recon.Page) { p.Sequence++ }, func(p *recon.Page) { p.CutUS-- }, func(p *recon.Page) { p.Previous = "missing" },
		func(p *recon.Page) { p.Account = "other" }, func(p *recon.Page) { p.Profile = recon.SpotB },
		func(p *recon.Page) {
			p.Items = []recon.Item{{Datum: datum("FILL", "BTC/USDT", "trade-1", "PRICE", "101"), EffectiveUS: p.CutUS}}
		},
	} {
		bad := second
		edit(&bad)
		if bad.CutUS != c.At.UnixMicro() {
			// Keep the rows internally consistent to reach the DB cut guard.
			bad.Items = slices.Clone(second.Items)
			bad.CutUS = c.At.UnixMicro() + 1
			for i := range bad.Items {
				if bad.Items[i].Kind == "BALANCE" {
					bad.Items[i].EffectiveUS = bad.CutUS
				}
			}
			bad.ObservedUS = bad.CutUS
		}
		apply(ctx, d.a, statementAdd(bad)).check(t, postgres.ErrConflict, false)
	}
	apply(ctx, d.a, statementAdd(second)).check(t, nil, false)
	b.Statements[0].Cursor = second.Cursor
	before := statementCompare(t, d, b, nil)
	if len(before.Findings) != 1 || before.Findings[0].Reason != "MISSING_EXTERNAL" || before.Findings[0].Field != "FEE" {
		t.Fatal(before)
	}
	// Advance another cut first. A delayed correction to the old cutoff must
	// not rewrite that initial batch or reuse the other account's cursor.
	next := capture(t, d, reconCapture("hour-2"))
	current := spot
	current.Sequence, current.Previous, current.Cursor = 3, "cursor2", "cursor3"
	current.CutID, current.CutUS, current.ObservedUS = next.ID, next.At.UnixMicro(), next.At.UnixMicro()
	apply(ctx, d.a, statementAdd(current)).check(t, recon.ErrInvalid, false)
	expect(t, d.a, "NOT EXISTS(SELECT FROM statement_pages WHERE page_cursor='cursor3')")
	current = statementPage(next, x.Sheets[0], recon.SpotA)
	current.Sequence, current.Previous, current.Cursor = 3, "cursor2", "cursor3"
	apply(ctx, d.a, statementAdd(current)).check(t, nil, false)
	late := spot
	late.Sequence, late.Previous, late.Cursor, late.ObservedUS = 4, "cursor3", "cursor4", orderClock(t, d).UnixMicro()
	late.Items = spot.Items[8:9]
	apply(ctx, d.a, statementAdd(late)).check(t, postgres.ErrConflict, false)
	late.Amends = "cursor2"
	late.Proof = "late-fee"
	lateID := apply(ctx, d.a, statementAdd(late)).check(t, nil, false)
	if got := apply(ctx, d.a, statementAdd(late)).check(t, nil, true); got != lateID {
		t.Fatal(got)
	}
	b.Reference, b.Statements[0].Cursor = "second", "cursor4"
	updated := statementCompare(t, d, b, nil)
	if len(updated.Findings) != 0 || updated.ID == before.ID {
		t.Fatal(updated)
	}
	b.Reference, b.Statements[0].Cursor = "first", "cursor2"
	if replay := statementCompare(t, d, b, nil); replay.ID != before.ID || len(replay.Findings) != 1 {
		t.Fatal(replay)
	}
	requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		a, e := f.StatementHead(ctx, x.Entity, spot.Source)
		if e != nil || a.Cursor != "cursor4" || a.Amends != "cursor2" || a.Proof != "late-fee" {
			t.Fatal(a, e)
		}
		k, e := f.StatementHead(ctx, x.Entity, fx.Source)
		if e != nil || k.Sequence != 1 || k.Cursor != "cursor1" {
			t.Fatal(k, e)
		}
		return nil
	}))
	expect(t, d.b, `(SELECT count(*) FROM statement_pages)=5 AND (SELECT count(*) FROM recon_runs)=2 AND (SELECT count(*) FROM venue_fills)=1
     AND (SELECT count(*) FROM journals)=$1 AND (SELECT sum(fee) FROM hedge_fill_costs)=0.008`, c.LastJournal)
	code(t, d.migrate(ctx, down), "LP007")
}
func TestStatementLateTradeIndependentSource(t *testing.T) {
	d, _ := statementSchema(t)
	c := capture(t, d, reconCapture("cut"))
	previous := c.At.Add(-24 * time.Hour).UnixMicro()
	meta := statementPage(c, sheet(c, "beta", "desk", "cursor1"), recon.SpotB)
	rows := "time_us,id,type,pair,attribute,value\n" + strconv.FormatInt(previous, 10) + ",late,FILL,BTC/USDT,QUANTITY,0.01\n"
	p, e := statement.Read([]byte(rows), meta)
	requireOK(t, e)
	sameCursorDifferentAmount := p
	sameCursorDifferentAmount.Items = []recon.Item{{Datum: datum("FILL", "BTC/USDT", "late", "QUANTITY", "0.02"), EffectiveUS: previous}}
	_, loser := d.contend(t, statementAdd(p), statementAdd(sameCursorDifferentAmount), false)
	loser.check(t, postgres.ErrConflict, false)
	expect(t, d.a, `(SELECT (items->0->>'EffectiveUS')::bigint=$1 AND observed_us>$1 FROM statement_pages)`, previous)
	b := recon.Batch{Entity: c.Entity, CutID: c.ID, Reference: "delayed", Actor: "reader", Owner: "finance",
		Statements: []recon.Cursor{{Source: p.Source, Cursor: p.Cursor}}}
	r := statementCompare(t, d, b, nil)
	if len(r.Findings) != 1 || r.Findings[0].Reason != "MISSING_INTERNAL" || r.Findings[0].Observed != "0.01" || r.Findings[0].Reference != "late" {
		t.Fatal(r)
	}
	b.Entity = "other"
	statementCompare(t, d, b, pgx.ErrNoRows)
	expect(t, d.b, "NOT EXISTS(SELECT FROM venue_fills) AND NOT EXISTS(SELECT FROM journals)")
}

func TestStatementVenueIsolation(t *testing.T) {
	d, _ := statementSchema(t)
	c := capture(t, d, reconCapture("account-cut"))
	ctx := t.Context()
	type entry struct{ venue, profile, qty string }
	for _, x := range []entry{{"binance", recon.SpotA, "0.01"}, {"bitstamp", recon.SpotB, "0.02"}, {"kraken", recon.SpotC, "0.03"}} {
		meta := statementPage(c, sheet(c, x.venue, "desk", "cursor1", datum("FILL", "BTC/USDT", "same-trade", "QUANTITY", x.qty)), x.profile)
		first := apply(ctx, d.a, statementAdd(meta)).check(t, nil, false)
		if got := apply(ctx, d.a, statementAdd(meta)).check(t, nil, true); got != first {
			t.Fatal("same account replay")
		}
		b := recon.Batch{Entity: c.Entity, CutID: c.ID, Actor: "reader", Owner: "finance", Reference: "venue-" + x.venue, Statements: []recon.Cursor{{Source: meta.Source, Cursor: meta.Cursor}}}
		report := statementCompare(t, d, b, nil)
		if len(report.Findings) != 1 || report.Findings[0].Observed != x.qty || report.Findings[0].Reference != "same-trade" {
			t.Fatal(report)
		}
	}
	expect(t, d.b, "(SELECT count(*) FROM statement_pages)=3 AND NOT EXISTS(SELECT FROM venue_fills) AND NOT EXISTS(SELECT FROM journals)")
}

//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Simulate an immutable page that passed the old importer. Page metadata,
// values, capture and SQL constraints are all valid. One snapshot predates
// the shared cut by a microsecond in each source.
func TestStatementSnapshotCut(t *testing.T) {
	d, _ := statementSchema(t)
	explainTrades(t, d)
	ctx := t.Context()
	x := reconcileFixture(t, d)
	c := capture(t, d, reconCapture("hour-1"))
	b := recon.Batch{Entity: x.Entity, Actor: x.Actor, Owner: x.Owner, Reference: "skewed", CutID: c.ID}
	var corrections []recon.Page
	for i, profile := range []string{recon.SpotA, recon.FX} {
		p := statementPage(c, x.Sheets[i], profile)
		// Only change the last row. A check of the first row is insufficient.
		last := len(p.Items) - 1
		if p.Items[last].Field != []string{"FROZEN", "MARGIN"}[i] {
			t.Fatal("missing snapshot")
		}
		fresh := p.Items[last]
		p.Items[last].EffectiveUS--
		raw, e := json.Marshal(p.Items)
		requireOK(t, e)
		_, e = db.New(d.a).AppendStatement(ctx, db.AppendStatementParams{
			EntityID: p.Entity, Venue: p.Venue, VenueAccount: p.Account, Profile: p.Profile, Proof: p.Proof, Actor: p.Actor,
			Seq: p.Sequence, Previous: p.Previous, PageCursor: p.Cursor, Amends: p.Amends, CutID: p.CutID, CutUs: p.CutUS,
			ObservedUs: p.ObservedUS, Complete: true, Items: raw,
		})
		requireOK(t, e)
		b.Statements = append(b.Statements, recon.Cursor{Source: p.Source, Cursor: p.Cursor})
		p.Previous, p.Cursor, p.Amends, p.Sequence = p.Cursor, "fixed", p.Cursor, 2
		p.Proof = "same-cut"
		p.Items = []recon.Item{fresh}
		corrections = append(corrections, p)
	}

	statementCompare(t, d, b, recon.ErrCut)
	expect(t, d.a, "NOT EXISTS(SELECT FROM recon_runs)")
	for i, p := range corrections {
		// An amendment must use its own verified snapshot. The old page
		// must remain immutable and cannot be accepted for a new batch.
		apply(ctx, d.a, statementAdd(p)).check(t, nil, false)
		b.Statements[i].Cursor = p.Cursor
		if i == 0 {
			statementCompare(t, d, b, recon.ErrCut)
			expect(t, d.a, "NOT EXISTS(SELECT FROM recon_runs)")
		}
	}
	clean := statementCompare(t, d, b, nil)
	if len(clean.Findings) != 0 || len(clean.Checks) != 12 || len(clean.Cursors) != 2 {
		t.Fatal(clean)
	}
	for _, check := range clean.Checks {
		if check.State != "MATCH" || check.Count <= 0 {
			t.Fatal(check)
		}
	}
	b.Reference = "reuse-previous"
	b.Statements[0].Cursor = "cursor1"
	statementCompare(t, d, b, recon.ErrCut)
	expect(t, d.a, `(SELECT count(*)=1 FROM recon_runs)
       AND (SELECT count(*)=4 FROM statement_pages)
       AND (SELECT count(*)=2 FROM statement_pages WHERE page_cursor='cursor1'
           AND (items->-1->>'EffectiveUS')::bigint=cut_us-1)`)

	// Reproduce a report already saved by the old importer, which stripped
	// timestamps before passing the evidence to RunRecon. Its amounts match.
	// The audit must flag both original sources, but not the amended cursors.
	x.Reference = "historic-unchecked"
	for i := range x.Sheets {
		x.Sheets[i].Cursor = "cursor1"
	}
	legacy := compare(t, d, x, nil)
	if len(legacy.Findings) != 0 || legacy.ID == clean.ID {
		t.Fatal(legacy)
	}
	x.Reference = "historic-direct"
	x.Sheets[0].Cursor = "no-page"
	x.Sheets[1].Cursor = "fixed"
	direct := compare(t, d, x, nil)
	// A same-name page arriving after the saved report must not retroactively
	// qualify it. A matching cursor with different values must not qualify either.
	late := corrections[0]
	late.Sequence, late.Previous, late.Amends, late.Cursor = 3, "fixed", "fixed", "no-page"
	late.ObservedUS = orderClock(t, d).UnixMicro()
	late.Proof = "later-page"
	apply(ctx, d.a, statementAdd(late)).check(t, nil, false)
	x.Reference = "historic-different"
	x.Sheets[0].Cursor = "fixed"
	x.Sheets[1].Rows[0].Value = "13"
	different := compare(t, d, x, nil)
	sql, e := os.ReadFile("../../../scripts/audit_statement_cuts.sql")
	requireOK(t, e)
	rows, e := d.a.Query(ctx, string(sql))
	requireOK(t, e)
	defer rows.Close()
	for _, want := range []struct {
		run   int64
		issue string
		count int
	}{{legacy.ID, "SNAPSHOT_CUT_MISMATCH", 2}, {direct.ID, "UNBOUND_SOURCE", 1}, {different.ID, "SOURCE_CONTENT_MISMATCH", 1}} {
		if !rows.Next() {
			t.Fatal("missing history review", rows.Err())
		}
		var id int64
		var issue string
		var count int
		requireOK(t, rows.Scan(&id, &issue, &count))
		if id != want.run || issue != want.issue || count != want.count {
			t.Fatal(id, issue, count)
		}
	}
	if rows.Next() {
		t.Fatal("unexpected audit findings for corrected evidence")
	}
	requireOK(t, rows.Err())
}

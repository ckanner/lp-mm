package postgres

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func TestOpsBatchPages(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "reconciliations", ID: "B-71"}
	full := ops.Batch{Summary: ops.Summary{ID: q.ID, FindingCount: "3"},
		Cursors: []ops.Cursor{{Cursor: "a"}, {Cursor: "b"}},
		Findings: []ops.Finding{
			{ID: "D-71-1", Version: "1"},
			{ID: "D-71-2", Version: "4", State: "RECHECK", Proof: "last", Notes: []ops.Note{{OperationID: "first"}, {OperationID: "two"}, {OperationID: "three"}}},
			{ID: "D-71-3", Version: "1"},
		},
	}
	read := func(width int32, want ...string) {
		t.Helper()
		var seen []string
		v := q
		for i := 0; i < 10; i++ {
			p, err := batchPage(s, v, width, full)
			if err != nil || p.FindingCount != "3" || p.SummaryOnly || p.ID != q.ID || p.Cursors == nil || p.Findings == nil || encodedSize(p) > 64<<10 {
				t.Fatalf("batch page %+v %v", p, err)
			}
			before := len(seen)
			for _, c := range p.Cursors {
				seen = append(seen, c.Cursor)
			}
			for _, line := range p.Findings {
				if line.Notes == nil {
					t.Fatal("null note list")
				}
				if len(line.Notes) == 0 {
					seen = append(seen, line.ID)
					continue
				}
				if line.Proof != "last" || line.Version != "4" || line.State != "RECHECK" || line.ID != "D-71-2" {
					t.Fatal("metadata must not be sliced")
				}
				for _, n := range line.Notes {
					seen = append(seen, n.OperationID)
				}
			}
			if len(seen) == before || len(seen)-before > int(width) {
				t.Fatal("no progress or oversized page")
			}
			if p.NextCursor == "" {
				break
			}
			v.Cursor = p.NextCursor
		}
		if !slices.Equal(seen, want) {
			t.Fatalf("seen %v, want %v", seen, want)
		}
	}
	for width := int32(1); width <= 8; width++ {
		read(width, "a", "b", "D-71-1", "three", "two", "first", "D-71-3")
	}
	q.FindingID = "D-71-2"
	read(2, "three", "two", "first")
	p, _ := batchPage(s, q, 1, full)
	q.Cursor = p.NextCursor
	expect := func(who ops.Operator, x ops.Query, size int32, want string) {
		t.Helper()
		_, err := batchPage(who, x, size, full)
		var failure *ops.Failure
		if !errors.As(err, &failure) || failure.Code != want {
			t.Fatalf("wanted %s, got %v", want, err)
		}
	}
	for _, id := range []string{"D-72-2", "D-71-02", "D-71-0"} {
		v := q
		v.FindingID = id
		expect(s, v, 1, "INVALID_CONFIG")
	}
	v := q
	v.FindingID = "D-71-4"
	expect(s, v, 1, "NOT_FOUND")
	for _, raw := range []string{"1..", "malformed", "0.", "99.", q.Cursor + "bad"} {
		v := q
		v.Cursor = raw
		expect(s, v, 1, "VERSION_CONFLICT")
	}
	for _, change := range []func(*ops.Operator){func(o *ops.Operator) { o.Actor = "other" }, func(o *ops.Operator) { o.Revision++ }, func(o *ops.Operator) { o.Entity = "branch" }} {
		a := s
		change(&a)
		expect(a, q, 1, "VERSION_CONFLICT")
	}
	expect(s, q, 2, "VERSION_CONFLICT")
	v = q
	v.FindingID = ""
	expect(s, v, 1, "VERSION_CONFLICT")
	full.Findings[0].Version = "2"
	expect(s, q, 1, "VERSION_CONFLICT")
	full.Cursors[1].Cursor = strings.Repeat("x", batchMaxBytes+1)
	v = q
	v.FindingID, v.Cursor = "", ""
	partial, err := batchPage(s, v, 2, full)
	if err != nil || len(partial.Cursors) != 1 || partial.NextCursor == "" {
		t.Fatal("missing prefix of oversized page")
	}
	v.Cursor = partial.NextCursor
	expect(s, v, 2, "REPORT_TOO_LARGE")
	full.Findings[1].Notes[2].Reason = strings.Repeat("x", batchMaxBytes+1)
	v = q
	v.Cursor = ""
	expect(s, v, 2, "REPORT_TOO_LARGE")
	x := ops.Query{Resource: q.Resource, ID: "B-1", Limit: 101}
	opFail(t, nil, opRead(t, s, x), "INVALID_CONFIG")
	x.Limit = 1
	x.ID = "B-0"
	opFail(t, nil, opRead(t, s, x), "INVALID_CONFIG")
	x.ID = "B-1"
	s.AllAccounts = false
	opFail(t, nil, opRead(t, s, x), "FORBIDDEN")
}
func TestOpsBatchBodyBudget(t *testing.T) {
	s := opAdmin()
	full := ops.Batch{Summary: ops.Summary{ID: "B-51", FindingCount: "1"}, Findings: []ops.Finding{{ID: "D-51-1", Version: "101"}}}
	q := ops.Query{Resource: "reconciliations", ID: full.ID, Limit: 100}
	for i := range 100 {
		full.Findings[0].Notes = append(full.Findings[0].Notes, ops.Note{OperationID: fmt.Sprint(i), Reason: strings.Repeat("<", 120)})
	}
	p, err := batchPage(s, q, 100, full)
	if err != nil || p.NextCursor == "" || encodedSize(p) > 64<<10 {
		t.Fatal("missing byte ceiling", err)
	}
	q.Cursor = p.NextCursor
	end, err := batchPage(s, q, 100, full)
	if err != nil || end.NextCursor != "" || len(p.Findings[0].Notes)+len(end.Findings[0].Notes) != 100 || end.Findings[0].Notes[len(end.Findings[0].Notes)-1].OperationID != "0" {
		t.Fatal("lost notes over byte boundary", err)
	}
	items := []map[string]any{}
	for i := 100; i >= 1; i-- {
		r := recon.Report{Cut: recon.Cut{Entity: "desk", At: sampleTime}, Owner: "finance"}
		for j := range 12 {
			r.Checks = append(r.Checks, recon.Check{Code: fmt.Sprintf("RECON-%02d", j), State: "DIFFERENCE"})
		}
		items = append(items, map[string]any{"ID": i, "Body": r})
	}
	orderRun(t, []sqlStep{rowOf("ListReconReports", orderUS, asJSON(items))}, func(f *Facts) error {
		r, e := f.ReadOperations(t.Context(), s, ops.Query{Resource: q.Resource, Limit: 100})
		p := r.(ops.BatchPage)
		if len(p.Items) == 0 || p.NextCursor == "" || encodedSize(p) > 64<<10 {
			t.Fatal("100 summaries exceed wire budget")
		}
		c, _, e2 := pageFor(s, ops.Query{Resource: q.Resource, Cursor: p.NextCursor, Limit: 100})
		if e2 != nil || c.Last != p.Items[len(p.Items)-1].ID {
			t.Fatal("summary cursor skipped an item")
		}
		return e
	}, nil)
}
func TestOpsLongNote(t *testing.T) {
	s := opAdmin()
	oversized := strings.Repeat("x", 65<<10)
	build := func() ops.Receipt {
		return ops.Receipt{OperationID: "save", Audit: &ops.Audit{Actor: s.Actor, ResourceID: "D-1-1"}, Finding: &ops.Finding{ID: "D-1-1", Version: "3", Notes: []ops.Note{{Reason: oversized}, {Actor: s.Actor, OperationID: "save", Proof: "retained"}}}}
	}
	for _, change := range []func(*ops.Receipt){
		func(r *ops.Receipt) { r.Finding = nil; r.Status = oversized },
		func(r *ops.Receipt) { r.Finding.Notes[1].Actor = "elsewhere" },
		func(r *ops.Receipt) { r.Finding.Notes[1].OperationID = "other" },
		func(r *ops.Receipt) { r.Audit.ResourceID = "D-2-1" },
		func(r *ops.Receipt) { r.Finding.Notes[1].Proof = oversized },
	} {
		r := build()
		change(&r)
		if fitNoteReceipt(&r) != ErrInvalid {
			t.Fatal("unbound note accepted")
		}
	}
	r := build()
	if fitNoteReceipt(&r) != nil || len(r.Finding.Notes) != 1 || r.Finding.Notes[0].Proof != "retained" {
		t.Fatal("lost receipt")
	}
	prior := func(r ops.Receipt) sqlStep {
		return rowOf("ReadOperation", "RECON_FOLLOWUP", "sig", int64(9), "", "", "", true, asJSON(r), false)
	}
	q := ops.Query{Resource: "operations", ID: "save"}
	orderRun(t, []sqlStep{prior(build())}, func(f *Facts) error {
		v, e := f.ReadOperations(t.Context(), s, q)
		if e != nil || encodedSize(v) > 64<<10 || len(v.(ops.Receipt).Finding.Notes) != 1 {
			t.Fatal("unsafe archive replay", e)
		}
		return e
	}, nil)
	bad := build()
	bad.Audit.Actor = "other"
	orderRun(t, []sqlStep{prior(bad)}, opRead(t, s, q), ErrInvalid)
	report := recon.Report{Cut: recon.Cut{Entity: s.Entity, At: sampleTime}, Owner: "finance", Findings: []recon.Finding{{ID: 1, Version: 1, Trace: oversized}}}
	step := func() sqlStep { return rowOf("ReadReconRun", asJSON(report), asJSON([]recon.Note{})) }
	cmd := ops.Followup{OperationID: "save", Batch: "B-1", FindingID: "D-1-1", ExpectedVersion: "1", Proof: "retained", Reason: "check"}
	orderRun(t, []sqlStep{opClaim(), rowOf("AddReconNote", int64(2)), step()}, opWrite(t, s, cmd), ErrInvalid)
	trace := rowOf("OpsTrace", int64(1), orderUS, orderUS, asJSON(orders.Receipt{OrderID: "O1", FilledAt: sampleTime}), "client", int64(12), asJSON([]ops.Leg{{ID: "L-1-SPOT"}}), []byte("[]"), []byte("[]"), int64(1))
	orderRun(t, []sqlStep{trace, step()}, func(f *Facts) error {
		event, e := f.ReadOperations(t.Context(), s, ops.Query{Resource: "traces", ID: "O1"})
		b := event.(ops.Trace).Batch
		if !b.SummaryOnly || b.FindingCount != "1" || b.Findings == nil || b.Cursors == nil || len(b.Findings) != 0 || b.ID != "B-1" {
			t.Fatal("trace must link to the original batch")
		}
		return e
	}, nil)
}

func TestOpsRiskSummary(t *testing.T) {
	base := rowOf("RiskFrame", orderUS, orderUS, false, asJSON(ops.Aggregate{Asset: "USD"}), []byte("[]"), []byte("[]"), []byte("[]"))
	view := func(id, count int, items []recon.Finding) []sqlStep {
		return []sqlStep{base, rowOf("LatestReconProblems", asJSON(map[string]any{"id": id, "count": count, "items": items}))}
	}
	q := ops.Query{Resource: "risk"}
	for _, facts := range [][]sqlStep{view(6, 2, nil), view(-1, 110, nil), view(2, -1, nil)} {
		orderRun(t, facts, opRead(t, opAdmin(), q), ErrInvalid)
	}
	for _, facts := range [][]sqlStep{view(6, 120, nil), view(6, 1, []recon.Finding{{Reason: strings.Repeat("x", 64<<10)}})} {
		orderRun(t, facts, func(f *Facts) error {
			x, e := f.ReadOperations(t.Context(), opAdmin(), q)
			r := x.(ops.Risk)
			if r.DifferenceSummary == nil || r.DifferenceSummary.Batch != "B-6" || r.Differences == nil || len(r.Differences) != 0 {
				t.Fatal("no visible link to omitted differences")
			}
			return e
		}, nil)
	}
}

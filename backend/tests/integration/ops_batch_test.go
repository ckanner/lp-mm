//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestOpsBatchHistory(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	x := reconcileFixture(t, d)
	x.Sheets[0].Rows[8].Value = "0.018"
	report := compare(t, d, x, nil)
	s := opsAdmin()
	b := ops.Query{Resource: "reconciliations", ID: fmt.Sprintf("B-%d", report.ID)}
	item := opsGet(t, d, s, b, "").(ops.Batch).Findings[0]
	add := func(i int) ops.Followup {
		return ops.Followup{OperationID: fmt.Sprintf("actor-note-%03d", i), Batch: b.ID, FindingID: item.ID, Proof: fmt.Sprintf("proof-%03d", i), ExpectedVersion: fmt.Sprint(i), Reason: strings.Repeat("核", 120)}
	}
	measure := func(v any) int {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	const total = 145
	var receipt ops.Receipt
	for i := 1; i <= total; i++ {
		receipt = opsDo(t, d, s, add(i), "")
		notes := receipt.Finding.Notes
		if measure(receipt) > 64<<10 || len(notes) == 0 || notes[len(notes)-1].OperationID != add(i).OperationID {
			t.Fatalf("inaccessible receipt %d: %d bytes", i, measure(receipt))
		}
	}
	sameReceipt(t, receipt, opsDo(t, d, s, add(total), ""))
	sameReceipt(t, receipt, opsGet(t, d, s, ops.Query{Resource: "operations", ID: add(total).OperationID}, "").(ops.Receipt))
	trace := opsGet(t, d, s, ops.Query{Resource: "traces", ID: "O1"}, "").(ops.Trace)
	if measure(trace) > 64<<10 || trace.Batch == nil || !trace.Batch.SummaryOnly || trace.Batch.ID != b.ID || len(trace.Batch.Findings) != 0 {
		t.Fatalf("unreadable trace: %d", measure(trace))
	}
	q := b
	q.Limit = 100
	q.FindingID = item.ID
	next := total
	var start string
	for {
		pg := opsGet(t, d, s, q, "").(ops.Batch)
		if len(pg.Cursors) != 0 || pg.FindingCount != fmt.Sprint(len(report.Findings)) || len(pg.Findings) != 1 || measure(pg) > 64<<10 {
			t.Fatalf("batch detail scope or body %d", measure(pg))
		}
		row := pg.Findings[0]
		if row.ID != item.ID || row.State != "RECHECK" || row.Proof != add(total).Proof || row.Version != fmt.Sprint(total+1) || len(row.Notes) == 0 || len(row.Notes) > int(q.Limit) {
			t.Fatal("lost original finding or its current version")
		}
		for _, n := range row.Notes {
			cmd := add(next)
			if n.OperationID != cmd.OperationID || n.Proof != cmd.Proof || n.Actor != s.Actor || n.Reason != cmd.Reason {
				t.Fatalf("unstable note order at %d", next)
			}
			next--
		}
		if pg.NextCursor == "" {
			break
		}
		if q.Cursor == "" {
			start = pg.NextCursor
		}
		if len(pg.NextCursor) > 128 || pg.NextCursor == q.Cursor {
			t.Fatal("invalid next cursor")
		}
		q.Cursor = pg.NextCursor
	}
	if next != 0 || start == "" {
		t.Fatal("missing note history")
	}
	b.Cursor = start
	b.Limit = q.Limit
	opsGet(t, d, s, b, "VERSION_CONFLICT")
	q.Cursor = start
	q.Limit = 30
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	q.Limit = 100
	other := s
	other.Revision++
	opsGet(t, d, other, q, "VERSION_CONFLICT")
	opsDo(t, d, s, add(total+1), "")
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	sameReceipt(t, receipt, opsGet(t, d, s, ops.Query{Resource: "operations", ID: add(total).OperationID}, "").(ops.Receipt))
	q.Cursor = ""
	q.FindingID = "D-9999999-1"
	opsGet(t, d, s, q, "INVALID_CONFIG")
	q.FindingID = fmt.Sprintf("D-%d-9999999", report.ID)
	opsGet(t, d, s, q, "NOT_FOUND")
}

func TestOpsRiskManyFindings(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	x := reconcileFixture(t, d)
	s := opsAdmin()
	for i := range 110 {
		v := fmt.Sprintf("T%03d", i)
		x.Sheets[0].Rows = append(x.Sheets[0].Rows, datum("BALANCE", v, v, "AVAILABLE", "1"))
	}
	report := compare(t, d, x, nil)
	b := fmt.Sprintf("B-%d", report.ID)
	q := ops.Query{Resource: "risk"}
	r := opsGet(t, d, s, q, "").(ops.Risk)
	if len(report.Findings) != 110 || r.DifferenceSummary == nil || len(r.Differences) != 0 || r.DifferenceSummary.Batch != b || r.DifferenceSummary.FindingCount != "110" {
		t.Fatalf("missing summary %d %+v", len(report.Findings), r.DifferenceSummary)
	}
	restricted := s
	restricted.Grants = []string{"RISK_READ"}
	limited := opsGet(t, d, restricted, q, "").(ops.Risk)
	if limited.DifferenceSummary != nil || len(limited.Differences) != 0 {
		t.Fatal("summary leaked across grants")
	}
	page := ops.Query{Resource: "reconciliations", ID: b, Limit: 30}
	seen := map[string]bool{}
	for {
		got := opsGet(t, d, s, page, "").(ops.Batch)
		if got.FindingCount != "110" || got.SummaryOnly || len(got.Findings)+len(got.Cursors) > 30 {
			t.Fatalf("invalid summary target %+v", got.Summary)
		}
		for _, v := range got.Findings {
			if seen[v.ID] || v.Batch != b || len(v.Notes) != 0 {
				t.Fatal("unexpected duplicated finding")
			}
			seen[v.ID] = true
		}
		if got.NextCursor == "" {
			break
		}
		page.Cursor = got.NextCursor
	}
	if len(seen) != 110 {
		t.Fatal("paged findings lost")
	}
}

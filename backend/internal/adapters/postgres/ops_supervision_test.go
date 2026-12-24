package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func opReportStep() sqlStep {
	r := recon.Report{Cut: recon.Cut{Entity: "desk", At: sampleTime}, Owner: "fin", Checks: []recon.Check{{Code: "RECON-01", Count: 1}},
		Findings: []recon.Finding{{ID: 1, Version: 1, Check: "RECON-01", Difference: "1"}}, Cursors: []recon.Cursor{{Cursor: "end"}}}
	notes := []recon.Note{{Actor: "agent", Proof: "verified", OperationID: opRef("agent", "note"), Expected: 1, ReportID: 1, FindingID: 1, At: sampleTime}}
	return rowOf("ReadReconRun", asJSON(r), asJSON(notes))
}
func TestOpsReporting(t *testing.T) {
	s := opAdmin()
	x := ops.Followup{OperationID: "note", Batch: "B-1", FindingID: "D-1-1", ExpectedVersion: "1", Proof: "proof", Reason: "check"}
	write := func(f *Facts) error { _, e := f.WriteOperations(t.Context(), s, x); return e }
	ok := []sqlStep{opClaim(), rowOf("AddReconNote", int64(2)), opReportStep(), opSave()}
	opSuccess(t, ok, write)
	x.FindingID = "D-1-2"
	orderRun(t, ok[:3], write, ErrInvalid)
	x.Batch = "B-2"
	opFail(t, ok[:1], write, "INVALID_CONFIG")
	s.AllAccounts = false
	opFail(t, ok[:1], write, "FORBIDDEN")
	s.AllAccounts = true
	q := ops.Query{Resource: "reconciliations", ID: "B-1"}
	opSuccess(t, []sqlStep{opReportStep()}, opRead(t, s, q))
	q.ID = ""
	q.Limit = 1
	facts := []map[string]any{{"ID": 2, "Body": recon.Report{Cut: recon.Cut{At: sampleTime}}}, {"ID": 1}}
	list := []sqlStep{rowOf("ListReconReports", orderUS, asJSON(facts))}
	opSuccess(t, list, opRead(t, s, q))
	orderRun(t, []sqlStep{rowOf("ListReconReports", orderUS, []byte("{"))}, opRead(t, s, q), ErrInvalid)
	c, _, _ := pageFor(s, q)
	c.Last = "B-2"
	q.Cursor = c.encode()
	opSuccess(t, list, opRead(t, s, q))
	c.Last = "H-1"
	q.Cursor = c.encode()
	opFail(t, nil, opRead(t, s, q), "INVALID_CONFIG")
}
func TestOpsRiskDetail(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "risk"}
	facts := []sqlStep{rowOf("RiskFrame", orderUS, orderUS, false, asJSON(ops.Aggregate{Asset: "USD"}), []byte("[]"), []byte("[]"), []byte("[]")),
		rowOf("LatestReconProblems", asJSON(map[string]any{"id": 11, "count": 1, "items": []recon.Finding{{Reason: "gap", Difference: "3"}}}))}
	opSuccess(t, facts, opRead(t, s, q))
	orderRun(t, []sqlStep{facts[0], rowOf("LatestReconProblems", []byte("bad"))}, opRead(t, s, q), ErrInvalid)
	s.Grants = []string{"RISK_READ"}
	opSuccess(t, facts[:1], opRead(t, s, q))
	q.Resource = "traces"
	q.ID = "O1"
	step := func(n int64, data []byte) sqlStep {
		return rowOf("OpsTrace", n, orderUS, orderUS, data, "client", int64(12), asJSON([]ops.Leg{{ID: "L-1-SPOT"}}), []byte("[]"), []byte("[]"), int64(1))
	}
	body := asJSON(orders.Receipt{OrderID: "O1", FilledAt: sampleTime})
	opSuccess(t, []sqlStep{step(1, body), opReportStep()}, opRead(t, opAdmin(), q))
	orderRun(t, []sqlStep{step(1, []byte("{}"))}, opRead(t, s, q), ErrInvalid)
	opFail(t, []sqlStep{step(2, body)}, opRead(t, s, q), "VERSION_CONFLICT")
}
func TestOpsReview(t *testing.T) {
	s := opAdmin()
	s.Entity = riskKey.Entity
	c := ops.Review{OperationID: "id", ExternalID: "H-11", ExpectedVersion: "1", Proof: "proof", Reason: "verified"}
	opFail(t, nil, opRead(t, s, ops.Query{Resource: "review", ID: "H-00"}), "NOT_FOUND")
	proofFixture(t, externalRead...).checkProof(t, nil, opRead(t, s, ops.Query{Resource: "review", ID: "H-11"}))
	s.AllAccounts = false
	opFail(t, []sqlStep{opClaim()}, opWrite(t, s, c), "FORBIDDEN")
	s.AllAccounts = true
	stale := c
	stale.ExpectedVersion = "0"
	opFail(t, []sqlStep{opClaim()}, opWrite(t, s, stale), "INVALID_CONFIG")
	check := func(tx *proofTx, cmd ops.Review, status, code string, expected error) {
		t.Helper()
		tx.values["ClaimOperation"] = []any{int64(1), orderUS, false}
		if code != "" {
			expected = errors.New("matched " + code)
		}
		tx.checkProof(t, expected, func(f *Facts) error {
			r, e := f.WriteOperations(t.Context(), s, cmd)
			if e == nil && r.Status != status {
				t.Fatal(status, r.Status)
			}
			if e != nil && code != "" && e.Error() == code {
				return expected
			}
			return e
		})
	}
	read := slices.Concat([]string{"ClaimOperation"}, externalRead)
	stale.ExpectedVersion = "2"
	check(proofFixture(t, read...), stale, "", "VERSION_CONFLICT", nil)
	stale.ExpectedVersion = "1"
	stale.Proof = "bad"
	check(proofFixture(t, read...), stale, "", "EVIDENCE_MISMATCH", nil)
	full := slices.Concat(read, externalWrite, externalRead, []string{"SaveOperation"})
	check(proofFixture(t, full...), c, "APPLIED", "", nil)
	for _, j := range []int{1, len(read), len(read) + len(externalWrite), len(full) - 1} {
		tx := proofFixture(t, full...)
		tx.failed(j, io.EOF)
		check(tx, c, "", "", io.EOF)
	}
	conflict := slices.Concat(read, externalLock, []string{"LatestExternalProof"}, receiptRead, []string{"OtherTradeOwner", "RecordHedgeReport"}, externalRead, []string{"SaveOperation"})
	tx := proofFixture(t, conflict...)
	tx.values["OtherTradeOwner"] = []any{true}
	check(tx, c, "EXECUTION_MISMATCH", "", nil)
	x := ExternalSnapshot{AsOf: sampleTime, State: "CANCELED", Filled: "0.4", Quantity: "0.9", Fills: receiptExample(t).Fills, FillProof: map[string]string{"trade-1": "proof"}}
	y := opReviewCase(x)
	if y.AsOf != opTime(sampleTime) {
		t.Fatal(y)
	}
	if y.Released != "0.5" || len(y.Fills) != 1 || y.Fills[0].Proof != "proof" {
		t.Fatal(y)
	}
	x.State = "FILLED"
	if opReviewCase(x).State != "FILLED" {
		t.Fatal(x)
	}
	x.Review = true
	if opReviewCase(x).State != "UNVERIFIED" {
		t.Fatal(x)
	}
}

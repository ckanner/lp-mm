package postgres

import (
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
)

func TestOpsCapacity(t *testing.T) {
	s := opAdmin()
	var v ops.PartyCapacity
	q := ops.Query{Resource: "capacity", ID: "client"}
	read := func(f *Facts) error {
		x, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			v = x.(ops.PartyCapacity)
		}
		return e
	}
	s.AllParties = false
	opFail(t, nil, read, "FORBIDDEN")
	s.AllParties = true
	lots := asJSON([]capacity.Lot{{Currency: "USD", Principal: "30", Frozen: "3", Paid: "2", Verified: true, Reference: "12"}})
	step := func(used string, p []byte, blocked bool) []sqlStep {
		return []sqlStep{rowOf("OpsCapacity", p, int64(3), int64(4), used, int64(100), "100", blocked, lots)}
	}
	p := asJSON(policySample())
	opSuccess(t, step("79", p, false), read)
	if d := v.Capacity.Deposit; d.Principal != "25" || d.Verified != "30" || d.Withdrawal != "3" || d.Offset != "2" || v.Capacity.Status != "READY" {
		t.Fatal(v, d)
	}
	for _, test := range [][2]string{{"80", "NEAR"}, {"100", "LIMIT"}, {"101", "GAP"}, {"1", "FROZEN"}, {"bad", "MISSING"}} {
		orderRun(t, step(test[0], p, test[1] == "FROZEN"), read, nil)
		if v.Capacity.Status != test[1] || v.Capacity.Available != "0" {
			t.Fatal(v)
		}
	}
	orderRun(t, step("0", []byte("bad"), false), read, ErrInvalid)
}
func opDueStep(owed string, sources []opCashState) sqlStep {
	history := make([]opAllocationRow, 0, len(sources))
	for i, src := range sources {
		src.Observed = 100
		history = append(history, opAllocationRow{Cash: src, Action: &opAssignment{Actor: "operator", ID: int64(7 - i), At: 100, Assigned: ops.Assigned{OperationID: opRef("operator", "paid"), Source: "event", Amount: "10", Journal: "J-3"}}})
	}
	return rowOf("OpsObligation", "client", int64(2), int64(0), int64(3), int64(2), "50", int64(100), "USD", owed, "1", "BTC", "1", "0", int64(500), false, "", asJSON(history))
}
func TestOpsSettlement(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "obligations", ID: "S-1", Limit: 1}
	src := opSourceSample()
	src.Source.Direction, src.Source.Asset = "OUT", "BTC"
	src.Source.Account = "bank-ledger"
	projected := opAvailable(s, src, ops.Obligation{})
	if projected.Account != src.Source.Account || projected.Account == src.Counter {
		t.Fatal("missing or incorrect settlement source alias")
	}
	read := opRead(t, s, q)
	opSuccess(t, []sqlStep{opDueStep("50", []opCashState{src, src})}, read)
	for _, x := range []string{"bad", "0"} {
		orderRun(t, []sqlStep{opDueStep(x, nil)}, read, ErrInvalid)
	}
}
func TestOpsApply(t *testing.T) {
	s := opAdmin()
	x := ops.Allocation{OperationID: "paid", Reason: "confirmed", Source: "event", Journal: "J-CASH-12", ObligationID: "S-1", Amount: "10", ExpectedVersion: "1", CashVersion: "3", PolicyVersion: "2"}
	write := func(f *Facts) error {
		r, err := f.WriteOperations(t.Context(), s, x)
		if err == nil {
			item := r.Current.(ops.Obligation)
			if !item.AllocationOnly || len(item.Allocations) != 1 || item.Allocations[0].OperationID != x.OperationID || item.NextCursor != "" {
				t.Fatal("wrong receipt")
			}
		}
		return err
	}
	v := opSourceSample()
	v.Reversal = ""
	start := slices.Concat(opSourceSteps(v), []sqlStep{opPayLock()}, budgets()[:2])
	locked := append(slices.Clone(start), opDueStep("50", []opCashState{v}))
	full := slices.Concat(locked, settledSteps(opPayLock(), "0", "0"), []sqlStep{
		rowOf("AvailablePayment", "10"), rowOf("ClaimJournal", int64(3)), countOf("WriteEntry", 1), countOf("WriteEntry", 1), countOf("AuditJournal", 1), rowOf("RecordAllocation", int64(7)), opDueStep("50", []opCashState{v}), opSave()})
	opSuccess(t, full, write)
	unexpected := append(slices.Clone(full[:len(full)-2]), opDueStep("50", nil))
	orderRun(t, unexpected, write, ErrInvalid)

	opFail(t, append(start, opDueStep("50", nil)), write, "EVIDENCE_MISMATCH")
	x.Amount = "10.01"
	opFail(t, locked, write, "ALLOCATION_EXCEEDED")
	x.PolicyVersion = "3"
	opFail(t, locked, write, "VERSION_CONFLICT")
	v.Source.Purpose = "DEPOSIT"
	s.Grants = s.Grants[:len(s.Grants)-1]
	opFail(t, opSourceSteps(v), write, "FORBIDDEN")
	v.Evidence = 0
	opFail(t, opSourceSteps(v), write, "EVIDENCE_MISMATCH")
}

func TestOpsExactRemainder(t *testing.T) {
	s := opAdmin()
	x := ops.Allocation{OperationID: "claim", Reason: "confirmed", Source: "event", Journal: "J-CASH-12", ObligationID: "S-1", Amount: "0.0000001", ExpectedVersion: "1", CashVersion: "3", PolicyVersion: "2"}
	src := opSourceSample()
	src.Reversal, src.Source.Asset, src.Remaining = "", "USDT", "0.0000001"
	due := rowOf("OpsObligation", "client", int64(2), int64(0), int64(3), int64(2), "50", int64(100), "USDT", "50", "0", "BTC", "1", "0", int64(500), false, "", asJSON([]opAllocationRow{{Cash: src}}))
	lock := rowOf("LockCashEvidence", int64(12), "RECEIPT", "USDT", "suspense", "10")
	steps := slices.Concat(opSourceSteps(src), []sqlStep{lock}, budgets()[:2], []sqlStep{due})
	write := func(f *Facts) error { _, err := f.WriteOperations(t.Context(), s, x); return err }
	// Only the exact amount may reach the locked settlement recheck.
	opFail(t, append(slices.Clone(steps), sqlError("LockCashEvidence", ErrConflict)), write, "VERSION_CONFLICT")
	for _, raw := range []string{"0.00000010", "0.00000001", "0.0000002", "1e-7"} {
		x.Amount = raw
		opFail(t, steps, write, "ALLOCATION_EXCEEDED")
	}
}

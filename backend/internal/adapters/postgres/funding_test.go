package postgres

import (
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/jackc/pgx/v5"
)

func fundingValuation() []sqlStep {
	b := budgets()
	return slices.Concat(b[:3], b[5:], []sqlStep{countOf("UpdateCeiling", 1)})
}
func proofScript(t *testing.T, steps []sqlStep, fn transactionCase) {
	t.Helper()
	runSQL(t, steps, fn, nil)
	interruptSQL(t, steps, fn)
}
func TestCashClaims(t *testing.T) {
	p := funding.Proof{Entity: "issuer", Institution: "client", Operation: "one", Actor: "finance", Kind: funding.Deposit, Verified: true,
		Statement: "statement", Detail: "row", At: time.Unix(30, 0), Leg: funding.Leg{Account: "bank", Counter: "margin", Currency: "USD", Amount: decimalValue(t, "15")}}
	ctx := t.Context()
	post := func(f *Facts) error { _, err := f.RecordCash(ctx, p); return err }
	claim := []sqlStep{rowOf("CheckCashAccount", int64(1)), rowOf("CheckCashAccount", int64(2))}
	full := slices.Concat(claim, []sqlStep{rowOf("ClaimJournal", int64(120)), countOf("WriteEntry", 1), countOf("WriteEntry", 1), countOf("AuditJournal", 1),
		rowOf("AddCashEvidence", int64(31)), countOf("BookDepositLot", 1)}, fundingValuation())
	proofScript(t, full, post)
	proofScript(t, slices.Concat(claim, []sqlStep{sqlError("ClaimJournal", pgx.ErrNoRows), rowOf("MatchJournal", int64(120)), rowOf("ReplayCashEvidence", int64(31))}), post)
	runSQL(t, []sqlStep{sqlError("CheckCashAccount", pgx.ErrNoRows)}, post, ErrInvalid)
	p.Verified = false
	runSQL(t, nil, post, funding.ErrInvalid)
}
func sourceLock() sqlStep {
	return rowOf("LockCashEvidence", int64(120), "DEPOSIT", "USD", "margin", "15")
}
func TestCashCorrections(t *testing.T) {
	x := funding.Correction{Entity: "issuer", Institution: "client", Operation: "once", Actor: "finance", EvidenceID: 31, Reason: "RETURNED"}
	fn := func(f *Facts) error { _, err := f.CorrectCash(t.Context(), x); return err }
	proofScript(t, slices.Concat([]sqlStep{sourceLock(), rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), rowOf("AddCashCorrection", int64(7))}, fundingValuation()), fn)
	proofScript(t, []sqlStep{sourceLock(), sqlError("ClaimReversal", pgx.ErrNoRows), rowOf("MatchJournal", int64(13)), rowOf("ReplayCashCorrection", int64(7))}, fn)
	runSQL(t, []sqlStep{sqlError("LockCashEvidence", pgx.ErrNoRows)}, fn, ErrConflict)
	x.Reason = ""
	runSQL(t, nil, fn, ErrInvalid)
}
func TestDepositFreezes(t *testing.T) {
	x := funding.Freeze{Entity: "issuer", Institution: "client", Operation: "once", Actor: "finance", EvidenceID: 31, Delta: decimalValue(t, "1")}
	fn := func(f *Facts) error { _, err := f.FreezeDeposit(t.Context(), x); return err }
	locks := slices.Concat([]sqlStep{sourceLock()}, budgets()[:2])
	proofScript(t, slices.Concat(locks, []sqlStep{rowOf("AddDepositFreeze", int64(3)), rowOf("AdjustFrozen", int64(120))}, fundingValuation()), fn)
	proofScript(t, slices.Concat(locks, []sqlStep{sqlError("AddDepositFreeze", pgx.ErrNoRows), rowOf("MatchDepositFreeze", int64(3))}), fn)
	x.Delta = decimalValue(t, "1.001")
	runSQL(t, []sqlStep{sourceLock()}, fn, ErrInvalid)
	x.EvidenceID = 0
	runSQL(t, nil, fn, ErrInvalid)
}

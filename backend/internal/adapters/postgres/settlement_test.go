package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/jackc/pgx/v5"
)

var settleKey = settlement.Key{Entity: "issuer", Institution: "client", ObligationID: 2}
var settleCmd = settlement.Command{Key: settleKey, Operation: "apply", Actor: "lead"}

func obligationRow(received, delivered string) sqlStep {
	return rowOf("ReadSettlement", int64(0), "client", "USD", "50", "client", "BTC", "1", received, delivered, int64(500), false, "", "50", "USD", int64(100))
}
func TestObligationSnapshot(t *testing.T) {
	ctx := t.Context()
	x := Obligation{Entity: "issuer", Institution: "client", Actor: "lead", ClientOrderID: "12", DueAt: time.Unix(50, 0),
		Receivable: legs.Cash{Currency: "USD", Amount: decimalValue(t, "50")}, Payable: legs.Cash{Currency: "BTC", Amount: decimalValue(t, "1")}}
	open := func(f *Facts) error { _, err := f.OpenObligation(ctx, x); return err }
	proofScript(t, []sqlStep{rowOf("OpenObligation", int64(2))}, open)
	proofScript(t, []sqlStep{sqlError("OpenObligation", pgx.ErrNoRows), rowOf("MatchObligation", int64(2))}, open)
	x.Institution = ""
	runSQL(t, nil, open, ErrInvalid)
	read := func(f *Facts) error { _, err := f.ReadObligation(ctx, settleKey); return err }
	proofScript(t, []sqlStep{obligationRow("40", "0")}, read)
	runSQL(t, []sqlStep{obligationRow("51", "0")}, read, settlement.ErrInvalid)
	runSQL(t, []sqlStep{obligationRow("invalid", "0")}, read, ErrInvalid)
	proofScript(t, []sqlStep{rowOf("SettlementHeld", int64(1))}, func(f *Facts) error {
		held, err := f.SettlementHeld(ctx, "issuer", "client")
		if err == nil && !held {
			t.Fatal("review ignored")
		}
		return err
	})
}
func settledSteps(src sqlStep, received, delivered string) []sqlStep {
	return slices.Concat([]sqlStep{src}, budgets()[:2], []sqlStep{sqlError("ExistingAllocation", pgx.ErrNoRows), rowOf("LockObligation", int64(2)), obligationRow(received, delivered)})
}
func TestSettlementAssignments(t *testing.T) {
	ctx := t.Context()
	x := settlement.Allocation{Command: settleCmd, EvidenceID: 7, Quantity: decimalValue(t, "10"), DepositApproved: true}
	apply := func(f *Facts) error { _, err := f.Allocate(ctx, x); return err }
	principal := settledSteps(sourceLock(), "10", "0")
	post := []sqlStep{rowOf("ClaimJournal", int64(12)), countOf("WriteEntry", 1), countOf("WriteEntry", 1), countOf("AuditJournal", 1), rowOf("RecordAllocation", int64(99))}
	avail := []sqlStep{rowOf("AvailablePayment", "12")}
	full := slices.Concat(principal, avail, []sqlStep{rowOf("UseDeposit", int64(120))}, fundingValuation(), post)
	proofScript(t, full, apply)
	undo := settlement.Correction{Command: settleCmd, EvidenceID: x.EvidenceID, AllocationID: 11, Reason: "WRONG"}
	reverse := func(f *Facts) error { _, err := f.CorrectAllocation(ctx, undo); return err }
	proofScript(t, slices.Concat(principal, []sqlStep{rowOf("AllocationOriginal", "RECEIVE", "10", int64(9)), rowOf("UseDeposit", int64(120))},
		fundingValuation(), []sqlStep{rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), rowOf("RecordAllocation", int64(19))}), reverse)
	undo.Reason = ""
	runSQL(t, nil, reverse, ErrInvalid)
	x.DepositApproved = false
	runSQL(t, principal, apply, ErrInvalid)
	src := func(kind, unit string) []sqlStep {
		return settledSteps(rowOf("LockCashEvidence", int64(3), kind, unit, "suspense", "25"), "0", "0")
	}
	base := src("RECEIPT", "USD")
	proofScript(t, slices.Concat(base, avail, post), apply)
	runSQL(t, src("RECEIPT", "EUR"), apply, ErrInvalid)
	runSQL(t, src("UNKNOWN", "USD"), apply, ErrInvalid)
	runSQL(t, slices.Concat(base, []sqlStep{rowOf("AvailablePayment", "9")}), apply, ErrConflict)
	runSQL(t, slices.Concat(base, avail, []sqlStep{sqlError("ClaimJournal", pgx.ErrNoRows), rowOf("MatchJournal", int64(9))}), apply, ErrConflict)
	runSQL(t, slices.Concat(base[:3], []sqlStep{rowOf("ExistingAllocation", int64(8), "old")}), apply, ErrConflict)
	hash := (settlementAction{Command: settleCmd, source: 7, change: settlement.Change{Delta: x.Quantity}}).fingerprint()
	runSQL(t, slices.Concat(base[:3], []sqlStep{rowOf("ExistingAllocation", int64(8), hash)}), apply, nil)
	x.Quantity = decimalValue(t, "100")
	runSQL(t, slices.Concat(base, []sqlStep{rowOf("AvailablePayment", "200")}), apply, settlement.ErrInvalid)
	x.Quantity = decimalValue(t, "1")
	proofScript(t, slices.Concat(src("DELIVERY", "BTC"), avail, post), apply)
	x.Expected = 1
	runSQL(t, base, apply, ErrConflict)
	x.Actor = ""
	runSQL(t, nil, apply, ErrInvalid)
	x.EvidenceID = 0
	runSQL(t, nil, apply, ErrInvalid)
}
func TestSettlementReview(t *testing.T) {
	x := settlement.Review{Command: settleCmd, Authorized: true, Reason: "HOLD"}
	review := func(f *Facts) error { _, err := f.ReviewObligation(t.Context(), x); return err }
	steps := slices.Concat(settledSteps(sourceLock(), "1", "0")[1:], []sqlStep{rowOf("RecordAllocation", int64(3))})
	proofScript(t, steps, review)
	x.Resolve = true
	runSQL(t, steps[:len(steps)-1], review, settlement.ErrInvalid)
	x.Authorized = false
	runSQL(t, nil, review, ErrInvalid)
}

type paymentTx struct{ *scriptTx }

func (tx *paymentTx) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.scriptTx.BeginTx(ctx, o)
	return tx, err
}
func (tx *paymentTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	step := tx.next(sql, args)
	return &riskRows{data: [][]any{step.values}}, step.err
}
func TestCorrectPaymentBatch(t *testing.T) {
	x := funding.Correction{Entity: "issuer", Institution: "client", Operation: "c", Actor: "lead", Reason: "RETURN", EvidenceID: 7}
	prior := settledSteps(sourceLock(), "10", "0")
	steps := slices.Concat(prior[:3], []sqlStep{rowOf("ActiveAllocations", int64(5), int64(2), "RECEIVE", "10", int64(9))},
		prior, []sqlStep{rowOf("AllocationOriginal", "RECEIVE", "10", int64(9)), rowOf("UseDeposit", int64(120))}, fundingValuation(),
		[]sqlStep{rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), rowOf("RecordAllocation", int64(19)),
			sourceLock(), rowOf("ClaimReversal", int64(42)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), rowOf("AddCashCorrection", int64(3))}, fundingValuation())
	injected := errors.New("injected")
	for i := range len(steps) + 1 {
		s := slices.Clone(steps)
		var want error
		if i < len(steps) {
			s[i] = sqlError(steps[i].name, injected)
			s = s[:i+1]
			want = injected
		}
		tx := &paymentTx{&scriptTx{fakeTx: &fakeTx{t: t}, script: s}}
		for _, v := range s {
			tx.steps = append(tx.steps, v.step)
		}
		err := New(tx).WithinFacts(t.Context(), func(f *Facts) error { _, err := f.CorrectPayment(t.Context(), x); return err })
		if !errors.Is(err, want) || len(tx.steps) != 0 || (tx.commit == 1) != (err == nil) {
			t.Fatal(i, want, err, tx.steps)
		}
	}
}

func TestLockedAllocationRemainder(t *testing.T) {
	src := rowOf("LockCashEvidence", int64(3), "DELIVERY", "BTC", "suspense", "1")
	steps := settledSteps(src, "50", "0.999999997")
	x := settlement.Allocation{Command: settleCmd, EvidenceID: 7, Quantity: decimalValue(t, "0.000000001")}
	apply := func(f *Facts) error { _, err := f.Allocate(t.Context(), x); return err }
	// A value below both locked bounds is an arbitrary split, not a residual.
	runSQL(t, append(slices.Clone(steps), rowOf("AvailablePayment", "0.000000002")), apply, ErrInvalid)
	for _, c := range [][2]string{{"0.000000001", "0.000000001"}, {"0.000000003", "1"}} {
		x.Quantity = decimalValue(t, c[0])
		runSQL(t, slices.Concat(steps, []sqlStep{rowOf("AvailablePayment", c[1]), sqlError("ClaimJournal", ErrConflict)}), apply, ErrConflict)
	}
}

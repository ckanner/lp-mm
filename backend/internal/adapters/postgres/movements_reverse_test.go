package postgres

import (
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/jackc/pgx/v5"
	"slices"
	"testing"
)

func TestMovementCorrectionImport(t *testing.T) {
	ctx := t.Context()
	id := "J-CASH-12"
	exists := func(f *Facts) error { _, e := f.IsMovementJournal(ctx, "desk", id); return e }
	approve := func(f *Facts) error { _, e := f.VerifyMovementCorrection(ctx, "desk", "reviewer", id, "c"); return e }
	opSuccess(t, []sqlStep{rowOf("IsMovementJournal", true)}, exists)
	owned := rowOf("LockOriginalMovement", "")
	client := rowOf("LockOriginalMovement", "client")
	accepted := rowOf("AuthorizeMovementCorrection", int64(12))
	opSuccess(t, []sqlStep{owned, accepted}, approve)
	opSuccess(t, []sqlStep{client, accepted, rowOf("LockOpsCash", "event"), rowOf("TrustCorrection", int64(12))}, approve)
	opSuccess(t, []sqlStep{owned, sqlError("AuthorizeMovementCorrection", pgx.ErrNoRows), rowOf("SameMovementCorrection", int64(12))}, approve)
	orderRun(t, []sqlStep{sqlError("LockOriginalMovement", pgx.ErrNoRows)}, approve, pgx.ErrNoRows)
	id = "J-12"
	opFail(t, nil, exists, "INVALID_CONFIG")
	orderRun(t, nil, approve, ErrInvalid)
}
func TestMovementReverse(t *testing.T) {
	s := movementActor()
	x := ops.Reversal{OperationID: "undo", JournalID: "J-CASH-12", Proof: "c", ExpectedVersion: "1", Reason: "corrected"}
	var result mv.Result
	write := func(f *Facts) (e error) { result, e = f.ReverseMovement(t.Context(), s, x); return e }
	owned := rowOf("LockOriginalMovement", "")
	read := func(allocated, reserved, reversed bool) sqlStep {
		return rowOf("OriginalMovement", "TRANSFER", "", allocated, reserved, reversed, "c", "reviewer", "USD")
	}
	original := read(false, false, false)
	reverse := []sqlStep{rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1)}
	save := countOf("SaveMovementReversal", 1)
	own := slices.Concat([]sqlStep{owned, original}, reverse, []sqlStep{save})
	orderRun(t, own, write, nil)
	if result.Current.Reverses != x.JournalID || result.Current.JournalID != "J-CASH-13" || result.Current.Status != "REVERSED" || result.Journal != nil || !result.Global || result.Audit.Currency != "USD" {
		t.Fatal("missing cancellation fact")
	}
	orderInterrupt(t, own, write)
	opFail(t, []sqlStep{owned, read(true, false, false)}, write, "VERSION_CONFLICT")
	opFail(t, []sqlStep{owned, read(false, true, false)}, write, "VERSION_CONFLICT")
	opFail(t, []sqlStep{owned, read(false, false, true)}, write, "ALREADY_REVERSED")
	opFail(t, []sqlStep{owned, original, sqlError("ClaimReversal", pgx.ErrNoRows), rowOf("MatchJournal", int64(13))}, write, "ALREADY_REVERSED")
	opFail(t, []sqlStep{sqlError("LockOriginalMovement", pgx.ErrNoRows)}, write, "NOT_FOUND")
	x.ExpectedVersion = "2"
	opFail(t, own[:2], write, "VERSION_CONFLICT")
	x.ExpectedVersion, x.Proof = "1", "wrong"
	opFail(t, own[:2], write, "EVIDENCE_MISMATCH")
	x.Proof = "c"
	s.Actor = "reviewer"
	opFail(t, own[:2], write, "FORBIDDEN")
	s = movementActor()
	src := opSourceSteps(opSourceSample())[1:]
	locked := append([]sqlStep{opPayLock()}, budgets()[:2]...)
	steps := slices.Concat([]sqlStep{rowOf("LockOriginalMovement", "client")}, src, locked,
		[]sqlStep{rowOf("OriginalMovement", "RECEIPT", "client", false, false, false, "c", "reviewer", "USD")},
		src, locked, []sqlStep{rowOf("ActiveAllocations", [][]any{}), opPayLock()}, reverse,
		[]sqlStep{rowOf("AddCashCorrection", int64(7)), rowOf("OpsJournal", int64(12), int64(13), orderUS), save})
	orderRun(t, steps, write, nil)
	if result.Journal == nil || result.Current.JournalID != result.Journal.ID || result.Party != "client" || !result.Global {
		t.Fatal("wrong customer reversal")
	}
	orderInterrupt(t, steps, write)
	for _, grant := range []string{"CASH_READ", "CASH_REVERSE", "REGISTRY_READ", "JOURNAL_READ"} {
		s = movementActor()
		idx := slices.Index(s.Grants, grant)
		s.Grants = slices.Delete(s.Grants, idx, idx+1)
		opFail(t, nil, write, "FORBIDDEN")
	}
	s = movementActor()
	s.AllParties = false
	opFail(t, nil, write, "FORBIDDEN")
	s = movementActor()
	x.Reason = "raw 100200300"
	opFail(t, nil, write, "INVALID_CONFIG")
	x.Reason, x.Proof = "corrected", "100200300"
	opFail(t, nil, write, "INVALID_CONFIG")
	x.Proof = "c"
	x.JournalID = "J-12"
	opFail(t, nil, write, "INVALID_CONFIG")
}

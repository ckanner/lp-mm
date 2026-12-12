package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (f *Facts) IsMovementJournal(ctx context.Context, entity, journalID string) (bool, error) {
	id := opID(journalID, "J-CASH-")
	if !catalog.ValidSubject(entity) || id == 0 {
		return false, opInvalid()
	}
	return f.q.IsMovementJournal(ctx, db.IsMovementJournalParams{EntityID: entity, JournalID: id})
}

// Only the external verifier can grant a correction. The original claim is
// locked before either legacy or new authority is recorded.
func (f *Facts) VerifyMovementCorrection(ctx context.Context, entity, verifier, journalID, proof string) (Result, error) {
	return f.record(func() (Result, error) {
		id := opID(journalID, "J-CASH-")
		if !catalog.ValidSubject(entity) || !catalog.ValidSubject(verifier) || id == 0 || !mv.ValidProof(proof) {
			return Result{}, ErrInvalid
		}
		party, err := f.q.LockOriginalMovement(ctx, db.LockOriginalMovementParams{EntityID: entity, JournalID: id})
		if err != nil {
			return Result{}, err
		}
		n, e := f.q.AuthorizeMovementCorrection(ctx, db.AuthorizeMovementCorrectionParams{Entity: entity, Original: id, Proof: proof, Verifier: verifier})
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.SameMovementCorrection(ctx, db.SameMovementCorrectionParams{EntityID: entity, OriginalID: id, Proof: proof, Verifier: verifier}))
		}
		if e == nil && party != "" {
			_, e = f.VerifyCorrection(ctx, entity, verifier, journalID, proof)
		}
		return Result{ID: n}, e
	})
}

func (f *Facts) lockOriginal(ctx context.Context, s ops.Operator, id int64) error {
	party, err := f.q.LockOriginalMovement(ctx, db.LockOriginalMovementParams{EntityID: s.Entity, JournalID: id})
	if err != nil || party == "" {
		return err
	}
	t, e := f.opSource(ctx, s, "", id)
	if e != nil {
		return e
	}
	if _, e = f.cashLock(ctx, s.Entity, party, t.Evidence); e != nil {
		return e
	}
	return f.lockSettlement(ctx, s.Entity, party)
}
func (f *Facts) reverseEntry(ctx context.Context, s ops.Operator, x ops.Reversal, id int64, party string) (int64, *ops.Journal, error) {
	if party != "" {
		r, e := f.opReverse(ctx, s, x)
		if e != nil {
			return 0, nil, e
		}
		return opID(r.Journal.ID, "J-CASH-"), r.Journal, nil
	}
	result, e := f.Reverse(ctx, Reversal{Entity: s.Entity, Reference: cashReference("move-reverse", x.OperationID), Actor: s.Actor, OriginalID: id})
	if result.Replay {
		return 0, nil, opError("ALREADY_REVERSED")
	}
	return result.ID, nil, e
}
func (f *Facts) ReverseMovement(ctx context.Context, s ops.Operator, x ops.Reversal) (mv.Result, error) {
	var out mv.Result
	_, err := f.record(func() (Result, error) {
		if !s.CanWrite("CASH_REVERSE") || !s.Has("CASH_READ") || !s.Has("REGISTRY_READ") || !bookScope(s, "JOURNAL_READ") {
			return Result{}, opForbidden()
		}
		id := opID(x.JournalID, "J-CASH-")
		if id == 0 || !orders.ValidID(x.OperationID) || !mv.ValidReason(x.Reason) || !mv.ValidProof(x.Proof) {
			return Result{}, opInvalid()
		}
		if e := f.lockOriginal(ctx, s, id); e != nil {
			return Result{}, e
		}
		// Re-read after waiting for any concurrent application or reversal.
		row, e := f.q.OriginalMovement(ctx, db.OriginalMovementParams{EntityID: s.Entity, JournalID: id})
		if e != nil {
			return Result{}, e
		}
		switch {
		case row.Reversed:
			return Result{}, opError("ALREADY_REVERSED")
		case row.Allocated || row.Reserved || x.ExpectedVersion != "1":
			return Result{}, opVersion(1)
		case row.Proof != x.Proof || row.Verifier == "":
			return Result{}, opError("EVIDENCE_MISMATCH")
		case s.Actor == row.Verifier:
			return Result{}, opForbidden()
		}
		written, journal, e := f.reverseEntry(ctx, s, x, id, row.Party)
		if e != nil {
			return Result{}, e
		}
		if e = f.q.SaveMovementReversal(ctx, db.SaveMovementReversalParams{EntityID: s.Entity, OriginalID: id, OperationID: x.OperationID, JournalID: written}); e != nil {
			return Result{}, e
		}
		out = mv.Result{Party: row.Party, Global: true, Journal: journal, Current: mv.Current{JournalID: opCashID(written), Reverses: x.JournalID, Kind: row.Kind, Status: "REVERSED"},
			Audit: ops.Audit{Section: "cash", Kind: "CASH_REVERSE", Version: "2", ResourceID: x.JournalID, Currency: row.Currency, OldValue: "POSTED", NewValue: "REVERSED"}}
		return Result{ID: written}, nil
	})
	return out, opPublicError(err)
}

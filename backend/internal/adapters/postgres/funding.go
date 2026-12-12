package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func cashReference(group string, parts ...string) string {
	// All inputs are validated tokens excluding '|'. No statement identifiers
	// are copied into account references.
	h := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return group + ":" + hex.EncodeToString(h[:])
}
func (f *Facts) fundingJournal(ctx context.Context, p funding.Proof) (Result, error) {
	lines, err := p.Plan()
	if err != nil {
		return Result{}, err
	}
	j := Journal{Entity: p.Entity, Actor: p.Actor, Kind: string(p.Kind), Purpose: "verified", Reference: cashReference("cash", p.Account, p.Statement, p.Detail)}
	for _, l := range lines {
		_, err = f.q.CheckCashAccount(ctx, db.CheckCashAccountParams{EntityID: p.Entity, AccountKey: l.Account, Currency: l.Currency,
			Category: l.Category, Owner: l.Owner, Sub: l.Subaccount})
		if errors.Is(err, pgx.ErrNoRows) {
			return Result{}, ErrInvalid
		}
		if err != nil {
			return Result{}, err
		}
		j.Lines = append(j.Lines, Entry{Account: l.Account, Currency: l.Currency, Amount: l.Amount.String(), Side: l.Side})
	}
	return f.Post(ctx, j)
}

// RecordCash links one verified external detail to a journal. A changed
// operation ID cannot turn the same observation into a second payment.
func (f *Facts) RecordCash(ctx context.Context, p funding.Proof) (Result, error) {
	return f.record(func() (Result, error) {
		j, err := f.fundingJournal(ctx, p)
		if err != nil {
			return Result{}, err
		}
		if j.Replay {
			return replay(f.q.ReplayCashEvidence(ctx, db.ReplayCashEvidenceParams{
				EntityID: p.Entity, InstitutionID: p.Institution, JournalID: j.ID, ObservedUs: p.At.UnixMicro(), Kind: string(p.Kind),
				AccountKey: p.Account, StatementID: p.Statement, DetailID: p.Detail, OperationID: p.Operation,
			}))
		}
		id, err := f.q.AddCashEvidence(ctx, db.AddCashEvidenceParams{EntityID: p.Entity, InstitutionID: p.Institution, OperationID: p.Operation,
			Actor: p.Actor, Kind: string(p.Kind), StatementID: p.Statement, DetailID: p.Detail, ObservedUs: p.At.UnixMicro(), AccountKey: p.Account,
			CounterKey: p.Counter, Currency: p.Currency, Cash: p.Amount.String(), JournalID: j.ID})
		if err != nil {
			return Result{}, err
		}
		if p.Kind == funding.Deposit {
			// This journal is new and private to this transaction. The lot trigger
			// takes the same policy and shared-usage locks as admission.
			if err = f.q.BookDepositLot(ctx, db.BookDepositLotParams{EntityID: p.Entity, InstitutionID: p.Institution, JournalID: j.ID}); err != nil {
				return Result{}, err
			}
			_, err = f.RevalueCapacity(ctx, p.Entity, p.Institution)
		}
		return Result{ID: id}, err
	})
}

// Always lock the external journal first, including when reversing or
// splitting a payment. All source writers take this lock before collateral.
func (f *Facts) cashLock(ctx context.Context, entity, owner string, id int64) (db.LockCashEvidenceRow, error) {
	row, err := f.q.LockCashEvidence(ctx, db.LockCashEvidenceParams{EntityID: entity, InstitutionID: owner, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrConflict
	}
	return row, err
}

func (f *Facts) lockSettlement(ctx context.Context, entity, owner string) error {
	if _, err := f.q.LockBudget(ctx, db.LockBudgetParams{EntityID: entity, InstitutionID: owner}); err != nil {
		return err
	}
	_, err := f.q.LockCapacity(ctx, db.LockCapacityParams{EntityID: entity, InstitutionID: owner})
	return err
}

// CorrectCash is an append-only reversal. Allocated cash additionally needs
// linked allocation corrections in the same commit (T60).
func (f *Facts) CorrectCash(ctx context.Context, c funding.Correction) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(c.Entity, c.Operation, c.Actor) || c.EvidenceID <= 0 || !identifier.MatchString(c.Reason) {
			return Result{}, ErrInvalid
		}
		origin, err := f.cashLock(ctx, c.Entity, c.Institution, c.EvidenceID)
		if err != nil {
			return Result{}, err
		}
		j, err := f.Reverse(ctx, Reversal{Entity: c.Entity, Actor: c.Actor, Reference: cashReference("correct", c.Operation), OriginalID: origin.JournalID})
		if err != nil {
			return Result{}, err
		}
		if j.Replay {
			return replay(f.q.ReplayCashCorrection(ctx, db.ReplayCashCorrectionParams{
				EntityID: c.Entity, InstitutionID: c.Institution, EvidenceID: c.EvidenceID, JournalID: j.ID, OperationID: c.Operation, Reason: c.Reason,
			}))
		}
		id, err := f.q.AddCashCorrection(ctx, db.AddCashCorrectionParams{EntityID: c.Entity, InstitutionID: c.Institution, EvidenceID: c.EvidenceID,
			JournalID: j.ID, OperationID: c.Operation, Actor: c.Actor, Reason: c.Reason})
		if err != nil {
			return Result{}, err
		}
		if origin.Kind == string(funding.Deposit) {
			_, err = f.RevalueCapacity(ctx, c.Entity, c.Institution)
		}
		return Result{ID: id}, err
	})
}

// FreezeDeposit only adjusts eligibility. No cash is moved or withdrawn.
func (f *Facts) FreezeDeposit(ctx context.Context, x funding.Freeze) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(x.Entity, x.Operation, x.Actor) || x.EvidenceID <= 0 {
			return Result{}, ErrInvalid
		}
		src, err := f.cashLock(ctx, x.Entity, x.Institution, x.EvidenceID)
		if err != nil {
			return Result{}, err
		}
		if src.Kind != string(funding.Deposit) || !funding.ValidCash(src.Currency, x.Delta.Abs()) {
			return Result{}, ErrInvalid
		}
		if err = f.lockSettlement(ctx, x.Entity, x.Institution); err != nil {
			return Result{}, err
		}
		id, err := f.q.AddDepositFreeze(ctx, db.AddDepositFreezeParams{EntityID: x.Entity, InstitutionID: x.Institution, EvidenceID: x.EvidenceID,
			OperationID: x.Operation, Actor: x.Actor, Change: x.Delta.String()})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchDepositFreeze(ctx, db.MatchDepositFreezeParams{
				EntityID: x.Entity, InstitutionID: x.Institution, EvidenceID: x.EvidenceID, OperationID: x.Operation, Change: x.Delta.String(),
			}))
		}
		if err != nil {
			return Result{}, err
		}
		if _, err = changed(f.q.AdjustFrozen(ctx, db.AdjustFrozenParams{EntityID: x.Entity, JournalID: src.JournalID, Change: x.Delta.String()})); err != nil {
			return Result{}, err
		}
		_, err = f.RevalueCapacity(ctx, x.Entity, x.Institution)
		return Result{ID: id}, err
	})
}

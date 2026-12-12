package postgres

import (
	"context"
	"encoding/json"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func movementResult(x mv.Result, e error) (opResult, error) {
	if e != nil {
		return opResult{}, e
	}
	return opResult{party: x.Party, account: x.AccountKey, global: x.Global, Receipt: ops.Receipt{Audit: &x.Audit, Current: x.Current, Journal: x.Journal}}, nil
}
func (f *Facts) movementCommand(ctx context.Context, s ops.Operator, session string, x mv.Command) (any, error) {
	p, e := mv.Prepare(s.Entity, session, x)
	if e != nil {
		return nil, opInvalid()
	}
	if !s.Has("OPS_CONTEXT") || !p.ValidateAccess(s) {
		return nil, opForbidden()
	}
	if x.PreviewOnly() {
		return f.PreviewMovement(ctx, s, p)
	}
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: p, apply: func(ctx context.Context) (opResult, error) {
		return movementResult(f.ApplyMovement(ctx, s, p))
	}})
}

// An upgraded installation preserves the original legacy correction path for
// historical cash journals. It cannot handle a new multi-leg registration.
func (f *Facts) reverseRegistration(ctx context.Context, s ops.Operator, x ops.Reversal, managed bool) (opResult, error) {
	if managed {
		if !s.Has("OPS_CONTEXT") || !s.Has("JOURNAL_READ") || !s.Has("REGISTRY_READ") || !s.EntityWide() {
			return opResult{}, opForbidden()
		}
		if !mv.ValidProof(x.Proof) || !mv.ValidReason(x.Reason) {
			return opResult{}, opInvalid()
		}
		found, e := f.IsMovementJournal(ctx, s.Entity, x.JournalID)
		if e != nil {
			return opResult{}, e
		}
		if found {
			return movementResult(f.ReverseMovement(ctx, s, x))
		}
	}
	return f.opReverse(ctx, s, x)
}

// Check grants on both a same-key retry and a later GET. Never infer the
// receiving channel from the submitted draft or from a selected currency.
func (f *Facts) checkMovementReplay(ctx context.Context, s ops.Operator, row db.ReadOperationRow, hasMovement bool) error {
	if row.AuthRevision != s.Revision || !s.Has("OPS_CONTEXT") || !s.Has("REGISTRY_READ") || row.GlobalAccess && !s.EntityWide() {
		return opForbidden()
	}
	if row.Action == "CASH_REVERSE" {
		if !s.EntityWide() || !s.Has("JOURNAL_READ") {
			return opForbidden()
		}
		return nil
	}
	// A pre-upgrade registration has no legs. Shared checks above bind the
	// current session, original operator revision and ledger scope.
	if !hasMovement {
		return nil
	}
	var stored struct {
		OperationID string     `json:"operationId"`
		Current     mv.Current `json:"current"`
	}
	if json.Unmarshal(row.Receipt, &stored) != nil || opID(stored.Current.JournalID, "J-CASH-") == 0 {
		return ErrInvalid
	}
	allowed, err := f.q.MayReadMovementReceipt(ctx, db.MayReadMovementReceiptParams{Entity: s.Entity, Actor: s.Actor, Party: row.Party, AllAccounts: s.AllAccounts, Accounts: s.Accounts, Beneficiaries: s.Has("BENEFICIARY_READ"), BankReveal: s.Has("BANK_REVEAL"), Intent: stored.OperationID, Journal: opID(stored.Current.JournalID, "J-CASH-")})
	if err != nil {
		return err
	}
	if !allowed {
		return opForbidden()
	}
	return nil
}

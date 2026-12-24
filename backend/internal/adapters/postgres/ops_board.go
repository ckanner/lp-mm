package postgres

import (
	"context"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
)

// Check both the category grant and the exact field when returning a stored
// receipt. Older catalogue commands use the field ID as the action itself.
func canReplayBoard(s ops.Operator, action string, revision int64, resource string) bool {
	if !s.TradingLead || !canReadBoard(s) || revision != s.Revision {
		return false
	}
	switch action {
	case "HALT", "RESUME_SENDING":
		return resource == "HALT"
	case "RULE_MANAGE", "RESUME_RISK":
		return s.CanWrite(resource)
	default:
		return s.Has("RULE_MANAGE")
	}
}

func (f *Facts) writeBoard(ctx context.Context, s ops.Operator, x ops.Command) (ops.Receipt, error) {
	p, e := board.Prepare(s.Entity, x)
	if e != nil {
		return ops.Receipt{}, opInvalid()
	}
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: p, apply: func(ctx context.Context) (opResult, error) {
		v, err := f.ApplyPolicyBoard(ctx, s, p)
		if err != nil {
			return opResult{}, err
		}
		a := ops.Audit{Section: v.Section, Kind: p.Action(), ResourceID: v.ResourceID, Currency: v.Currency, Version: v.Version, NewValue: v.NewValue, OldValue: v.OldValue}
		return opResult{Receipt: ops.Receipt{Audit: &a, Notice: v.Notice}, changedUS: v.ChangedUS, history: v.History, setupGrants: v.SetupGrants, party: v.Party, subject: v.Subject, account: v.AccountKey, global: v.Global}, nil
	}})
}

package postgres

import (
	"context"
	"errors"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

// A protected command has already been validated in its domain. The
// fingerprint is deterministic even for randomized ciphertext. Only that
// digest and the actor-specific receipt enter the common operation log.
type protectedIntent interface {
	ops.Command
	Action() string
	ReadGrant() string
	Reason() string
	Fingerprint() string
}
type preparedCommand struct {
	protectedIntent `json:"-"`
	apply           func(context.Context) (opResult, error)
	// verify compares, before an earlier receipt is given again, what the
	// fingerprint must not cover.
	verify func(context.Context, ops.Receipt) error
}

func NewProtected(source Beginner, key *registry.Protector) *Store {
	return &Store{source: source, protector: key}
}

func (f *Facts) registryPage(ctx context.Context, s ops.Operator, q ops.Query) (any, error) {
	if !s.Has("OPS_CONTEXT") {
		return nil, opForbidden()
	}
	if q.Resource == "account-preview" {
		if !s.CanWrite("ACCOUNT_MANAGE") || !s.Has("REGISTRY_READ") || !s.AllAccounts || q.Role == "CLIENT" && !s.Within(q.Owner, "") || q.Role != "CLIENT" && !s.EntityWide() {
			return nil, opForbidden()
		}
		v, err := registry.Preview(s.Entity, registry.Dimensions{Role: q.Role, Owner: q.Owner, Subaccount: q.Subaccount, Currency: q.Currency})
		if err != nil {
			return nil, opInvalid()
		}
		return v, nil
	}
	return f.ReadRegistry(ctx, s, registry.Query{Resource: q.Resource, ID: q.ID, Kind: q.Kind, Status: q.Status, Search: q.Search, OwnerKind: q.OwnerKind, Party: q.Party, Currency: q.Currency, Channel: q.Channel, Limit: q.Limit, Cursor: q.Cursor})
}

func (f *Facts) writeRegistry(ctx context.Context, s ops.Operator, session string, key *registry.Protector, x ops.Command) (any, error) {
	if !s.Has("OPS_CONTEXT") {
		return nil, opForbidden()
	}
	intent, e := registry.Identify(s.Entity, session, key, x)
	if e != nil {
		if errors.Is(e, registry.ErrProtected) {
			return nil, e
		}
		return nil, opInvalid()
	}
	var disclosure *registry.Disclosure
	cmd := preparedCommand{protectedIntent: intent, apply: func(ctx context.Context) (opResult, error) {
		// Only a newly claimed ID reaches apply. Returning an error rolls
		// back the provisional claim before any directory or audit write.
		p, err := intent.Admit()
		if err != nil {
			return opResult{}, opInvalid()
		}
		v, e := f.ApplyRegistry(ctx, s, p)
		if e != nil {
			return opResult{}, e
		}
		disclosure = v.Disclosure
		audit := ops.Audit{Section: v.Section, Kind: p.Action(), ResourceID: v.ResourceID, OldValue: v.OldValue, NewValue: v.NewValue, Version: v.Version}
		return opResult{Receipt: ops.Receipt{Audit: &audit}, party: v.Party, account: v.AccountKey, global: v.Global}, nil
	}}
	receipt, e := f.WriteOperations(ctx, s, cmd)
	if e != nil {
		if errors.Is(e, ErrInvalid) {
			return nil, opInvalid()
		}
		return nil, e
	}
	if intent.Action() == "BANK_REVEAL" {
		return ops.RevealReceipt{Receipt: receipt, Disclosure: disclosure}, nil
	}
	return receipt, nil
}

package postgres

import (
	"context"
	"errors"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// ApplyRegistry runs only after the session, grants and operation claim have
// been locked by the console. Never re-enter on replay. Discard the provisional
// disclosure on any callback, receipt, audit or commit failure.
func (f *Facts) ApplyRegistry(ctx context.Context, s ops.Operator, p registry.Prepared) (registry.Result, error) {
	var out registry.Result
	_, err := f.record(func() (Result, error) {
		if !s.CanWrite(p.Action()) || !s.Has(p.ReadGrant()) || p.Entity() != s.Entity {
			return Result{}, opForbidden()
		}
		if x, ok := p.Payload().(registry.AccountChange); ok && (x.Role == "CLIENT" || x.Role == "TRADING") && x.Action == "DISABLE" {
			// A first publish may be uncommitted while a dictionary edit
			// creates the registry guard. Always serialize on the quote row
			// first, in the same order as publish_trading and lockBoardFrame.
			if _, e := f.q.LockBoardQuote(ctx, s.Entity); e != nil {
				return Result{}, e
			}
		}
		if e := f.q.EditRegistry(ctx, s.Entity); e != nil {
			return Result{}, e
		}
		v, e := f.registryChange(ctx, s, p)
		if e != nil {
			return Result{}, e
		}
		edit := p.Edit()
		e = f.q.SaveRegistryEvent(ctx, db.SaveRegistryEventParams{EntityID: s.Entity, OperationID: edit.OperationID, Actor: s.Actor,
			Section: v.Section, ResourceID: v.ResourceID, Action: edit.Action, OldValue: v.OldValue, NewValue: v.NewValue,
			Revision: opID(v.Version, ""), Proof: edit.Proof, Reason: edit.Reason})
		out = v
		return Result{}, e
	})
	if err != nil {
		return registry.Result{}, opPublicError(err)
	}
	return out, nil
}

func (f *Facts) registryChange(ctx context.Context, s ops.Operator, p registry.Prepared) (registry.Result, error) {
	switch x := p.Payload().(type) {
	case registry.RecipientChange:
		return f.registryRecipient(ctx, s, p, x)
	case registry.Reveal:
		return f.registryReveal(ctx, s, p, x)
	case registry.AccountChange:
		return f.registryAccount(ctx, s, x)
	}
	if !s.EntityWide() {
		return registry.Result{}, opForbidden()
	}
	if x, ok := p.Payload().(registry.DictionaryChange); ok {
		return f.registryCode(ctx, s.Entity, x)
	}
	return f.registryExternal(ctx, s.Entity, p, p.Payload().(registry.ExternalChange))
}

func (f *Facts) registryCheck(ctx context.Context, v db.RegistryDependenciesParams) error {
	ok, e := f.q.RegistryDependencies(ctx, v)
	if e != nil {
		return e
	}
	if !ok {
		return ErrInvalid
	}
	return nil
}

func (f *Facts) registryCode(ctx context.Context, entity string, x registry.DictionaryChange) (registry.Result, error) {
	r := registry.Result{Section: "dictionaries", ResourceID: x.Kind + ":" + x.Code, Version: "1", NewValue: x.Name, Global: true}
	if x.Action == "CREATE" {
		if x.Kind != "ENTITY" {
			if e := f.registryCheck(ctx, db.RegistryDependenciesParams{Entity: entity}); e != nil {
				return r, e
			}
		}
		return r, f.q.CreateRegistryCode(ctx, db.CreateRegistryCodeParams{EntityID: entity, Kind: x.Kind, Code: x.Code, DisplayName: x.Name, ChannelType: x.ChannelType})
	}
	if x.Action == "DISABLE" {
		busy, e := f.q.RegistryCodeBusy(ctx, db.RegistryCodeBusyParams{Entity: entity, Kind: x.Kind, Code: x.Code})
		if e != nil {
			return r, e
		}
		if busy {
			return r, ErrConflict
		}
		r.NewValue = "DISABLED"
	}
	changed, e := f.q.ChangeRegistryCode(ctx, db.ChangeRegistryCodeParams{Entity: entity, Kind: x.Kind, Code: x.Code, Expected: opID(x.ExpectedVersion, ""), KeepActive: x.Action == "RENAME", NewName: x.Name})
	if errors.Is(e, pgx.ErrNoRows) {
		return r, ErrConflict
	}
	r.OldValue, r.Version = registry.PublicName(changed.Previous), opNumber(changed.Revision)
	return r, e
}

func registryBank(p registry.Prepared, b *registry.Bank) (registry.Bank, registry.Sealed) {
	if b == nil {
		return registry.Bank{}, registry.Sealed{Ciphertext: []byte{}}
	}
	return *b, p.Bank()
}

func (f *Facts) registryExternal(ctx context.Context, entity string, p registry.Prepared, x registry.ExternalChange) (registry.Result, error) {
	r := registry.Result{Section: "externals", ResourceID: x.ID, Version: "1", NewValue: "ACTIVE", Global: true}
	if x.Action == "DISABLE" {
		n, e := f.q.CloseRegistryExternal(ctx, db.CloseRegistryExternalParams{Entity: entity, ExternalID: x.ID, Expected: opID(x.ExpectedVersion, "")})
		if e == nil && n == 0 {
			return r, ErrConflict
		}
		r.Version, r.OldValue, r.NewValue = "2", "ACTIVE", "DISABLED"
		return r, e
	}
	dep := db.RegistryDependenciesParams{Entity: entity, Assets: x.Assets, Kind: "VENUE", Provider: x.Provider}
	if x.Kind == "BANK" {
		dep.Kind, dep.ChannelType = "CHANNEL", "BANK"
	}
	if e := f.registryCheck(ctx, dep); e != nil {
		return r, e
	}
	b, k := registryBank(p, x.Bank)
	e := f.q.CreateRegistryExternal(ctx, db.CreateRegistryExternalParams{EntityID: entity, ID: x.ID, Kind: x.Kind, Provider: x.Provider,
		AccountAlias: x.AccountAlias, DisplayName: x.Name, BankHolder: b.Holder, BankName: b.BankName, Region: b.Region, BankLast4: k.Last4, BankIndex: k.Index, KeyID: k.KeyID, ProtectedNumber: k.Ciphertext})
	if e != nil {
		return r, e
	}
	accounts, _ := x.Accounts(entity) // dimensions checked by Prepare
	for _, a := range accounts {
		acct, err := f.registryOpen(ctx, entity, a, true)
		if err != nil {
			return r, err
		}
		if err = f.q.CreateRegistryBinding(ctx, db.CreateRegistryBindingParams{EntityID: entity, ExternalID: x.ID, AccountKey: acct.LedgerKey, Currency: a.Currency, Role: a.Role}); err != nil {
			return r, err
		}
	}
	return r, nil
}

// Reuse an explicit legacy dimension only after matching owner, category,
// subaccount, currency and entity. Never revive a disabled dimension.
func (f *Facts) registryOpen(ctx context.Context, entity string, a registry.Account, reuse bool) (registry.Account, error) {
	ref := db.RegistryLedgerParams{EntityID: entity, Category: a.Category, OwnerKey: a.Owner, Subaccount: a.Subaccount, Currency: a.Currency}
	row, e := f.q.RegistryLedger(ctx, ref)
	if errors.Is(e, pgx.ErrNoRows) {
		_, e = f.OpenAccount(ctx, Account{Entity: entity, Key: a.LedgerKey, Owner: a.Owner, Subaccount: a.Subaccount, Category: a.Category, Currency: a.Currency})
		if e != nil {
			return a, e
		}
		row, e = f.q.RegistryLedger(ctx, ref)
	} else if e == nil && !reuse {
		return a, ErrConflict
	}
	if e != nil {
		return a, e
	}
	if !row.RegistryActive {
		return a, ErrConflict
	}
	a.Balance, a.LedgerKey = row.Balance, row.AccountKey
	a.State = registry.State{Status: "ACTIVE", Version: opNumber(row.RegistryRevision), UpdatedAt: opStamp(row.ChangedUs)}
	return a, nil
}

func (f *Facts) registryAccount(ctx context.Context, s ops.Operator, x registry.AccountChange) (registry.Result, error) {
	a, _ := registry.Preview(s.Entity, x.Dimensions)
	r := registry.Result{Section: "accounts", ResourceID: a.LedgerKey + ":" + a.Currency, Version: "1", NewValue: "ACTIVE", AccountKey: a.LedgerKey}
	if x.Role == "CLIENT" {
		r.Party = x.Owner
	}
	if !s.Within(r.Party, a.LedgerKey) || !s.AllAccounts || r.Party == "" && !s.EntityWide() {
		return r, opForbidden()
	}
	if x.Action == "CREATE" {
		if e := f.registryCheck(ctx, db.RegistryDependenciesParams{Entity: s.Entity, Party: r.Party, Assets: []string{a.Currency}}); e != nil {
			return r, e
		}
		_, e := f.registryOpen(ctx, s.Entity, a, false)
		return r, e
	}
	// A concurrent journal can have opposite lines and a zero net
	// change. Wait for its posting before reading dependent facts in a
	// new statement. A fresh snapshot matters even if balance is unchanged.
	if x.Role == "CLIENT" {
		_, err := f.q.RegistryLedger(ctx, db.RegistryLedgerParams{EntityID: s.Entity, Category: a.Category, OwnerKey: a.Owner, Subaccount: a.Subaccount, Currency: a.Currency})
		if errors.Is(err, pgx.ErrNoRows) {
			return r, ErrConflict
		}
		if err != nil {
			return r, err
		}
	}
	key, e := f.q.CloseRegistryLedger(ctx, db.CloseRegistryLedgerParams{Entity: s.Entity, Currency: a.Currency, Category: a.Category, OwnerKey: a.Owner, Sub: a.Subaccount, Expected: opID(x.ExpectedVersion, "")})
	if errors.Is(e, pgx.ErrNoRows) {
		// Refreshing the page cannot help with an account that belongs to the
		// wallet book. Refuse it by name instead of reporting a stale version.
		reserved, err := f.q.ReservedLedger(ctx, db.ReservedLedgerParams{EntityID: s.Entity, Category: a.Category, OwnerKey: a.Owner, Subaccount: a.Subaccount, Currency: a.Currency})
		if err != nil {
			return r, err
		}
		if reserved {
			return r, opForbidden()
		}
		return r, ErrConflict
	}
	if e != nil {
		return r, e
	}
	r.AccountKey, r.ResourceID = key, key+":"+a.Currency
	r.Version, r.OldValue, r.NewValue = "2", "ACTIVE", "DISABLED"
	return r, nil
}

func canOpenClientAccounts(s ops.Operator, party string) bool {
	return s.CanWrite("ACCOUNT_MANAGE") && s.Has("REGISTRY_READ") && s.AllAccounts && s.Within(party, "")
}

func (f *Facts) OpenClientAccounts(ctx context.Context, s ops.Operator, party string, assets []string) ([]registry.Account, error) {
	var out []registry.Account
	_, err := f.record(func() (Result, error) {
		if !canOpenClientAccounts(s, party) {
			return Result{}, opForbidden()
		}
		if party == "" || !registry.Assets(assets) {
			return Result{}, ErrInvalid
		}
		if e := f.q.EditRegistry(ctx, s.Entity); e != nil {
			return Result{}, e
		}
		if e := f.registryCheck(ctx, db.RegistryDependenciesParams{Entity: s.Entity, Party: party, Assets: assets}); e != nil {
			return Result{}, e
		}
		for _, c := range assets {
			for i, sub := range []string{"SETTLEMENT", "UNALLOCATED"} {
				a, e := registry.Preview(s.Entity, registry.Dimensions{Role: "CLIENT", Owner: party, Subaccount: sub, Currency: c})
				if e != nil {
					return Result{}, ErrInvalid
				}
				item, e := f.registryOpen(ctx, s.Entity, a, true)
				if e != nil {
					return Result{}, e
				}
				if len(out) > i && out[i].LedgerKey != item.LedgerKey {
					return Result{}, ErrConflict
				}
				out = append(out, item)
			}
		}
		return Result{}, nil
	})
	if err != nil {
		return nil, opPublicError(err)
	}
	return out, nil
}

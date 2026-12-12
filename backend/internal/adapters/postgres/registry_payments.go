package postgres

import (
	"context"
	"errors"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func (f *Facts) registryRecipient(ctx context.Context, s ops.Operator, p registry.Prepared, x registry.RecipientChange) (registry.Result, error) {
	r := registry.Result{Section: "recipients", ResourceID: x.ID, Version: "1", NewValue: "ACTIVE", Party: x.Party, Global: x.OwnerKind == "OWN"}
	if x.Action == "DISABLE" {
		v, e := f.q.DisableRegistryRecipient(ctx, db.DisableRegistryRecipientParams{Entity: s.Entity, ID: x.ID, Expected: opID(x.ExpectedVersion, ""),
			GlobalAccess: s.EntityWide(), AllParties: s.AllParties, Parties: s.Parties})
		if errors.Is(e, pgx.ErrNoRows) {
			return r, ErrConflict
		}
		r.Party, r.Global, r.Version, r.OldValue, r.NewValue = v.Party, v.Party == "", opNumber(v.Revision), "ACTIVE", "DISABLED"
		return r, e
	}
	if !s.Within(x.Party, "") || r.Global && !s.EntityWide() {
		return r, opForbidden()
	}
	dep := db.RegistryDependenciesParams{Entity: s.Entity, Kind: "CHANNEL", Provider: x.Channel, ChannelType: "CHAIN", Party: x.Party, Assets: []string{x.Currency}}
	if x.Bank != nil {
		dep.ChannelType = "BANK"
	}
	if e := f.registryCheck(ctx, dep); e != nil {
		return r, e
	}
	b, k := registryBank(p, x.Bank)
	return r, f.q.CreateRegistryRecipient(ctx, db.CreateRegistryRecipientParams{EntityID: s.Entity, ID: x.ID, OwnerKind: x.OwnerKind, Party: x.Party,
		Currency: x.Currency, Channel: x.Channel, Network: x.Network, Address: x.Address, Tag: x.Tag, BankHolder: b.Holder, BankName: b.BankName, Region: b.Region,
		BankLast4: k.Last4, BankIndex: k.Index, KeyID: k.KeyID, ProtectedNumber: k.Ciphertext, TargetRef: p.TargetRef()})
}

func (f *Facts) registryReveal(ctx context.Context, s ops.Operator, p registry.Prepared, x registry.Reveal) (registry.Result, error) {
	r := registry.Result{Section: "externals", ResourceID: x.ID, Version: x.ExpectedVersion, OldValue: "MASKED", NewValue: "DISCLOSED_ONCE", AccountKey: x.LedgerKey}
	if x.Target == "RECIPIENT" {
		if !s.Has("REGISTRY_READ") || !s.Within("", x.LedgerKey) {
			return r, opForbidden()
		}
		r.Section = "recipients"
	}
	v, e := f.q.RevealRegistryTarget(ctx, db.RevealRegistryTargetParams{Entity: s.Entity, ID: x.ID, Expected: opID(x.ExpectedVersion, ""), Target: x.Target,
		GlobalAccess: s.EntityWide(), AllParties: s.AllParties, Parties: s.Parties, ExternalID: x.ExternalID, ExternalRevision: x.ExternalRevision, LedgerKey: x.LedgerKey, Currency: x.Currency})
	if e != nil {
		return r, e
	}
	raw, e := p.Unseal(registry.Sealed{KeyID: v.KeyID, Last4: v.BankLast4, Index: v.BankIndex, Ciphertext: v.ProtectedNumber})
	if e != nil {
		return r, e
	}
	expires, e := f.q.RecordRegistryReveal(ctx, db.RecordRegistryRevealParams{EntityID: s.Entity, RevealID: x.OperationID, Actor: s.Actor, AuthRevision: s.Revision,
		SessionRef: p.SessionRef(), Target: x.Target, TargetID: x.ID, TargetRevision: opID(x.ExpectedVersion, ""), OperationID: x.MovementID, LegID: x.LegID,
		Currency: x.Currency, AmountText: x.Amount, LedgerKey: x.LedgerKey, ExternalID: x.ExternalID, ExternalRevision: x.ExternalRevision})
	if e != nil {
		return r, e
	}
	r.Party, r.Global = v.Party, v.Party == ""
	r.Disclosure = &registry.Disclosure{RevealID: x.OperationID, Number: raw, ExpiresAt: opStamp(expires)}
	return r, nil
}

func (f *Facts) LockRegistry(ctx context.Context, s ops.Operator, m registry.Movement) (registry.Binding, error) {
	out, err := f.LockRegistryBatch(ctx, s, []registry.Movement{m})
	if err != nil {
		return registry.Binding{}, err
	}
	return out[0], nil
}

// LockRegistryBatch shares a single entity guard for all legs. This removes
// lock-order inversion between opposite transfers without serializing normal
// registrations. Original fact claims must already be held in sorted order.
// The returned bindings and every disclosure use commit with the journal.
func (f *Facts) LockRegistryBatch(ctx context.Context, s ops.Operator, req []registry.Movement) ([]registry.Binding, error) {
	var out []registry.Binding
	_, err := f.record(func() (Result, error) {
		if !s.CanWrite("CASH_REGISTER") || !s.Has("CASH_READ") || !s.Has("REGISTRY_READ") {
			return Result{}, opForbidden()
		}
		if !registry.Batch(req) {
			return Result{}, ErrInvalid
		}
		for _, m := range req {
			if !s.Within(m.Party, m.LedgerKey) || m.OwnerKind == "OWN" && !s.EntityWide() ||
				m.Direction == "OUTBOUND" && (!s.Has("BENEFICIARY_READ") || m.RevealID != "" && !s.Has("BANK_REVEAL")) {
				return Result{}, opForbidden()
			}
		}
		if _, e := f.q.ShareRegistry(ctx, s.Entity); e != nil {
			return Result{}, e
		}
		for _, m := range req {
			v, e := f.q.RegisterMovement(ctx, db.RegisterMovementParams{Entity: s.Entity, Actor: s.Actor, AuthRevision: s.Revision,
				OperationID: m.OperationID, LegID: m.LegID, Direction: m.Direction, OwnerKind: m.OwnerKind, Party: m.Party, Channel: m.Channel, Network: m.Network,
				LedgerKey: m.LedgerKey, Currency: m.Currency, AmountText: m.Amount, ExternalID: m.ExternalID, ExternalRevision: m.ExternalRevision,
				RecipientID: m.RecipientID, RecipientRevision: m.RecipientRevision, Proof: m.Proof, RevealID: m.RevealID,
				SessionRef: registry.SessionRef(s.Entity, m.Session), Occurred: m.At.Format(time.RFC3339Nano)})
			if e != nil {
				return Result{}, e
			}
			out = append(out, registry.Binding{LedgerKey: m.LedgerKey, Category: v.Category, Venue: v.Provider, AccountAlias: v.AccountAlias,
				Currency: m.Currency, Party: m.Party, RecipientID: m.RecipientID, RecipientRevision: m.RecipientRevision, TargetRef: m.Proof})
		}
		return Result{}, nil
	})
	if err != nil {
		return nil, opPublicError(err)
	}
	return out, nil
}

package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// ClientOpening is a verified internal import, never an HTTP request. The
// importer authenticates the source, its independent verifier and the exact
// approved terms before calling OpenClient. A proof is an opaque alias only.
type ClientOpening struct {
	Entity, Party, Proof, Verifier string
	Assets                         []string
	Policy                         capacity.Policy
}

// ClientAccounts returns the actual posting keys, including compatible
// pre-existing dimensions. Neither key is a bank account number.
type ClientAccounts struct {
	Settlement, Unallocated string
	Replay                  bool
}

func (x ClientOpening) validate(s ops.Operator) error {
	kind := "CREDIT_LIMIT"
	if x.Policy.Mode == capacity.Deposit {
		kind = "DEPOSIT_LIMIT"
	}
	if x.Entity != s.Entity || !canReadBoard(s) || !canOpenClientAccounts(s, x.Party) ||
		!s.CanWrite("RULE_MANAGE") || !s.CanWrite(ops.ResourceID(s.Entity, kind, x.Party, "", "")) {
		return opForbidden()
	}
	if !catalog.ValidSubject(x.Party) || !catalog.ValidSubject(x.Verifier) || x.Verifier == s.Actor ||
		!mv.ValidProof(x.Proof) || !registry.Assets(x.Assets) || x.Policy.Frozen || x.Policy.Validate() != nil {
		return ErrInvalid
	}
	for currency := range x.Policy.Conversions {
		if !slices.Contains(x.Assets, currency) {
			return ErrInvalid
		}
	}
	return nil
}

func (x ClientOpening) fingerprint(actor string) string {
	x.Assets = slices.Clone(x.Assets)
	slices.Sort(x.Assets)
	// These closed value types contain only strings, integers, booleans,
	// slices and a string-keyed map. JSON sorts map keys.
	data, _ := json.Marshal(struct {
		Actor string
		ClientOpening
	}{actor, x})
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// OpenClient atomically installs the first budget, all business-currency
// accounts and one immutable proof receipt. It grants no login, trading or
// money-movement authority. Later budget edits still require their own gate.
func (f *Facts) OpenClient(ctx context.Context, s ops.Operator, x ClientOpening) (ClientAccounts, error) {
	var out ClientAccounts
	_, err := f.record(func() (Result, error) {
		if e := x.validate(s); e != nil {
			return Result{}, e
		}
		// Take the exclusive guard before budget triggers take shared locks.
		if e := f.q.EditRegistry(ctx, s.Entity); e != nil {
			return Result{}, e
		}
		ref := db.ClientOpeningDigestParams{Entity: s.Entity, OperationID: "open-client/" + x.Proof}
		prior, e := f.q.ClientOpeningDigest(ctx, ref)
		if e != nil {
			return Result{}, e
		}
		digest := x.fingerprint(s.Actor)
		if prior != "" && prior != digest {
			return Result{}, ErrConflict
		}
		if e = f.registryCheck(ctx, db.RegistryDependenciesParams{Entity: s.Entity, Assets: []string{x.Policy.Currency}}); e != nil {
			return Result{}, e
		}
		if prior == "" {
			edit := BudgetEdit{Entity: s.Entity, Institution: x.Party, Actor: s.Actor}
			if _, e = f.PutBudget(ctx, edit, x.Policy); e != nil {
				return Result{}, e
			}
		}
		accounts, e := f.OpenClientAccounts(ctx, s, x.Party, x.Assets)
		if e != nil {
			return Result{}, e
		}
		out = ClientAccounts{Settlement: accounts[0].LedgerKey, Unallocated: accounts[1].LedgerKey, Replay: prior != ""}
		// Conversions is non-empty only for a verified deposit policy.
		// The registry guard covers creation and the final uniqueness check.
		// Replays, including older receipts, may never grant a new account.
		var deposits []string
		if !out.Replay {
			deposits = slices.Sorted(maps.Keys(x.Policy.Conversions))
			for _, asset := range deposits {
				account := registry.ClientDeposit(s.Entity, x.Party, asset)
				if _, err := f.registryOpen(ctx, s.Entity, account, true); err != nil {
					return Result{}, err
				}
			}
		}
		state, e := f.q.ClientOpeningState(ctx, db.ClientOpeningStateParams{Entity: s.Entity, Party: x.Party,
			Settlement: out.Settlement, Unallocated: out.Unallocated, Deposits: deposits})
		if e != nil {
			return Result{}, e
		}
		if !state.Compatible {
			return Result{}, ErrConflict
		}
		if out.Replay {
			return Result{}, nil
		}
		if state.NowUs < x.Policy.FromUS || state.NowUs >= x.Policy.UntilUS {
			return Result{}, ErrInvalid
		}
		return Result{}, f.q.SaveRegistryEvent(ctx, db.SaveRegistryEventParams{EntityID: s.Entity, OperationID: ref.OperationID,
			Actor: s.Actor, Section: "accounts", ResourceID: x.Party, Action: "OPEN_CLIENT", NewValue: digest,
			Revision: 1, Proof: x.Proof, Reason: "verified-by/" + x.Verifier})
	})
	if err != nil {
		return ClientAccounts{}, opPublicError(err)
	}
	return out, nil
}

package postgres

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// Account is an accounting dimension, not a bank or exchange credential.
// Ownership is fixed at creation. Opening balances require a journal.
// An empty Scope is the institutional book, as on every earlier schema.
type Account struct {
	Entity, Key, Category, Owner, Subaccount, Currency, Scope string
}

const (
	scopeOTC = "OTC"
	// ScopeWallet marks the custody wallet book. It shares the journal
	// machinery with the institutional book and never a single posting.
	ScopeWallet = "WALLET"
	// Policies name an account key without its currency, so a key belongs to
	// one book. The prefix decides which, here and in the database.
	walletKey = "wallet:"
)

func (a Account) scoped() bool {
	reserved := strings.HasPrefix(a.Subaccount, "wallet_")
	if strings.HasPrefix(a.Key, walletKey) != (a.Scope == ScopeWallet) {
		return false
	}
	switch a.Scope {
	case "", scopeOTC:
		return a.Category != "CUSTODY" && !reserved
	case ScopeWallet:
		switch a.Category {
		case "CLIENT":
			return a.Subaccount == "wallet_available" || a.Subaccount == "wallet_withdraw_frozen" || a.Subaccount == "wallet_compliance_hold"
		case "BANK", "CUSTODY", "TRADING", "FEE", "EQUITY":
			return true
		}
	}
	return false
}

func (a Account) valid() bool {
	switch a.Category {
	case "VENUE", "CLIENT", "TRADING", "FEE", "EQUITY", "BANK", "BROKER", "MARGIN", "CUSTODY":
		return a.scoped() && identifier.MatchString(a.Entity) && identifier.MatchString(a.Key) &&
			identifier.MatchString(a.Owner) && identifier.MatchString(a.Subaccount) &&
			currency.MatchString(a.Currency)
	}
	return false
}

func (f *Facts) OpenAccount(ctx context.Context, a Account) (Result, error) {
	return f.record(func() (Result, error) {
		if !a.valid() {
			return Result{}, ErrInvalid
		}
		args := db.OpenLedgerAccountParams{
			EntityID: a.Entity, AccountKey: a.Key, Category: a.Category, OwnerKey: a.Owner, Subaccount: a.Subaccount, Currency: a.Currency,
		}
		var id int64
		var err error
		scope := cmp.Or(a.Scope, scopeOTC)
		if scope == ScopeWallet {
			id, err = f.q.OpenWalletAccount(ctx, db.OpenWalletAccountParams(args))
		} else {
			id, err = f.q.OpenLedgerAccount(ctx, args)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.FindLedgerAccount(ctx, db.FindLedgerAccountParams{
				EntityID: a.Entity, AccountKey: a.Key, Category: a.Category, OwnerKey: a.Owner, Subaccount: a.Subaccount, Currency: a.Currency, Scope: scope,
			}))
		}
		return Result{ID: id}, err
	})
}

// AccountBalance uses canonical decimal text. Debits minus credits gives the
// reconstructed balance, which may differ from stored even in a balanced book.
type AccountBalance struct {
	Account
	Debits, Credits, Rebuilt, Stored, Difference, CurrencyTotal string
}

type Trial struct {
	Accounts []AccountBalance
	Balanced bool
}

// TrialBalance reads a single statement snapshot. It never repairs a difference
// and never reports an absent account set as a successful reconciliation.
func (s *Store) TrialBalance(ctx context.Context, entity string) (Trial, error) {
	if !identifier.MatchString(entity) {
		return Trial{}, ErrInvalid
	}
	var trial Trial
	err := s.WithinFacts(ctx, func(f *Facts) error {
		rows, err := f.q.RebuildLedger(ctx, entity)
		if err != nil {
			return err
		}
		trial.Balanced = len(rows) > 0
		for _, r := range rows {
			a := Account{Entity: r.EntityID, Key: r.AccountKey, Category: r.Category, Owner: r.OwnerKey, Subaccount: r.Subaccount, Currency: r.Currency, Scope: r.Scope}
			if r.EntityID != entity || !a.valid() {
				return ErrInvalid
			}
			trial.Accounts = append(trial.Accounts, AccountBalance{
				Account: a, Debits: r.DebitsText, Credits: r.CreditsText, Rebuilt: r.RebuiltText, Stored: r.StoredText,
				Difference: r.DifferenceText, CurrencyTotal: r.CurrencyTotal,
			})
			if r.CurrencyTotal != "0" || r.DifferenceText != "0" {
				trial.Balanced = false
			}
		}
		return nil
	})
	if err != nil {
		return Trial{}, err
	}
	return trial, nil
}

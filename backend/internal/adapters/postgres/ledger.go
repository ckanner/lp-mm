package postgres

import (
	"context"
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// Account is an accounting dimension, not a bank or exchange credential.
// Ownership is fixed at creation. Opening balances require a journal.
type Account struct {
	Entity, Key, Category, Owner, Subaccount, Currency string
}

func (a Account) valid() bool {
	switch a.Category {
	case "VENUE", "CLIENT", "TRADING", "FEE", "EQUITY", "BANK", "BROKER", "MARGIN":
		return identifier.MatchString(a.Entity) && identifier.MatchString(a.Key) &&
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
		id, err := f.q.OpenLedgerAccount(ctx, args)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.FindLedgerAccount(ctx, db.FindLedgerAccountParams(args)))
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
			a := Account{Entity: r.EntityID, Key: r.AccountKey, Category: r.Category, Owner: r.OwnerKey, Subaccount: r.Subaccount, Currency: r.Currency}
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

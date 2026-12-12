//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

func openAccount(a postgres.Account) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.OpenAccount(ctx, a) }
}

func TestLedgerAccountsAndCurrencyTrial(t *testing.T) {
	d, _, _ := catalogSchema(t)
	up, down := extendSchema(t, d, "00004_ledger")
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	s := postgres.New(d.b)
	empty, err := s.TrialBalance(ctx, "issuer")
	requireOK(t, err)
	if empty.Balanced || len(empty.Accounts) != 0 {
		t.Fatal("empty balance report")
	}
	for _, cat := range []string{"VENUE", "CLIENT", "TRADING", "FEE", "EQUITY", "BANK", "BROKER", "MARGIN"} {
		for _, asset := range []string{"BTC", "USDT", "JPY", "HKD"} {
			a := postgres.Account{Entity: "issuer", Key: cat, Category: cat, Owner: "fixture", Subaccount: "spot", Currency: asset}
			id := apply(ctx, d.a, openAccount(a)).check(t, nil, false)
			if apply(ctx, d.b, openAccount(a)).check(t, nil, true) != id {
				t.Fatal("new account on replay")
			}
			b := a
			b.Key = "other"
			apply(ctx, d.b, openAccount(b)).check(t, postgres.ErrConflict, false)
			a.Owner = "other"
			apply(ctx, d.b, openAccount(a)).check(t, postgres.ErrConflict, false)
		}
	}
	code(t, d.migrate(ctx, down), "LP007")
	for _, sql := range []string{
		"UPDATE ledger_accounts SET owner_key='other'",
		"UPDATE ledger_accounts SET balance=balance+1",
		"DELETE FROM ledger_accounts",
		"INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,balance) VALUES ('issuer','m','BANK','other','main','JPY',1)",
	} {
		_, err := d.a.Exec(ctx, sql)
		code(t, err, "LP003")
	}
	type line = postgres.Entry
	journalAt := func(id string, lines ...line) postgres.Journal {
		return postgres.Journal{Entity: "issuer", Kind: "CAPTURE", Reference: id, Purpose: "spot", Actor: "finance", Lines: lines}
	}
	for _, bad := range []struct {
		j   postgres.Journal
		err error
	}{
		{journalAt("cross", line{Account: "TRADING", Currency: "BTC", Side: "D", Amount: "1"}, line{Account: "CLIENT", Currency: "USDT", Side: "C", Amount: "1"}), postgres.ErrUnbalanced},
		{journalAt("unit", line{Account: "TRADING", Currency: "BTC", Side: "D", Amount: "1"}, line{Account: "CLIENT", Currency: "BTC", Side: "C", Amount: "1.000000000000000001"}), postgres.ErrUnbalanced},
		{journalAt("jpy", line{Account: "TRADING", Currency: "JPY", Side: "D", Amount: "1.1"}, line{Account: "CLIENT", Currency: "JPY", Side: "C", Amount: "1.1"}), postgres.ErrInvalid},
		{journalAt("hkd", line{Account: "TRADING", Currency: "HKD", Side: "D", Amount: "1.001"}, line{Account: "CLIENT", Currency: "HKD", Side: "C", Amount: "1.001"}), postgres.ErrInvalid},
	} {
		apply(ctx, d.a, post(bad.j)).check(t, bad.err, false)
	}
	customer := journalAt("C", line{Account: "TRADING", Currency: "BTC", Side: "D", Amount: "0.2"}, line{Account: "CLIENT", Currency: "BTC", Side: "C", Amount: "0.2"},
		line{Account: "CLIENT", Currency: "USDT", Side: "D", Amount: "14014"}, line{Account: "TRADING", Currency: "USDT", Side: "C", Amount: "14014"})
	neighbor := customer
	neighbor.Entity = "neighbor"
	apply(ctx, d.a, post(neighbor)).check(t, postgres.ErrInvalid, false)
	expect(t, d.b, "NOT EXISTS (SELECT FROM journals) AND NOT EXISTS (SELECT FROM entries)")
	apply(ctx, d.a, post(customer)).check(t, nil, false)
	apply(ctx, d.a, post(journalAt("V", line{Account: "VENUE", Currency: "BTC", Side: "D", Amount: "0.2"}, line{Account: "TRADING", Currency: "BTC", Side: "C", Amount: "0.2"},
		line{Account: "TRADING", Currency: "USDT", Side: "D", Amount: "14000"}, line{Account: "VENUE", Currency: "USDT", Side: "C", Amount: "14000"},
		line{Account: "FEE", Currency: "USDT", Side: "D", Amount: "2.80"}, line{Account: "VENUE", Currency: "USDT", Side: "C", Amount: "2.80"}))).check(t, nil, false)
	trial, err := s.TrialBalance(ctx, "issuer")
	requireOK(t, err)
	if !trial.Balanced || len(trial.Accounts) != 32 {
		t.Fatalf("unexpected trial %+v", trial)
	}
	want := map[string]string{"BTC/VENUE": "0.2", "BTC/CLIENT": "-0.2", "USDT/CLIENT": "14014", "USDT/VENUE": "-14002.8", "USDT/TRADING": "-14", "USDT/FEE": "2.8"}
	for _, a := range trial.Accounts {
		key := a.Currency + "/" + a.Key
		val, ok := want[key]
		if !ok {
			val = "0"
		}
		if a.Difference != "0" || a.CurrencyTotal != "0" || a.Rebuilt != val || a.Stored != val {
			t.Fatalf("account mismatch %+v", a)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatalf("missing balances %v", want)
	}
	// Database-owner fault injection. Two corruptions cancel in the total.
	execute(t, d.a, `ALTER TABLE ledger_accounts DISABLE TRIGGER ledger_balance_posted;
    UPDATE ledger_accounts SET balance=balance+CASE category WHEN 'BANK' THEN 1 ELSE -1 END
    WHERE category IN ('BANK','CLIENT') AND currency='HKD';
    ALTER TABLE ledger_accounts ENABLE TRIGGER ledger_balance_posted;`)
	changed, err := s.TrialBalance(ctx, "issuer")
	requireOK(t, err)
	var count int
	for _, a := range changed.Accounts {
		if a.Difference != "0" && a.CurrencyTotal == "0" {
			count++
		}
	}
	if changed.Balanced || count != 2 {
		t.Fatal("offsetting errors masked each other")
	}
	expect(t, d.b, "(SELECT count(*) FROM ledger_accounts WHERE currency='HKD' AND balance<>0)=2")
}

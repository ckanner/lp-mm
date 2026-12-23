//go:build integration && pgrestart

package bootstrap

import (
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/jackc/pgx/v5/pgconn"
)

// A posted institutional ledger, written by the earlier schema.
const walletUpgradeSeed = `
	INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency) VALUES
	 ('issuer','bank','BANK','house','main','USDT'),('issuer','client','CLIENT','client','trade','USDT'),
	 ('issuer','idle','FEE','issuer','main','USDT');
	WITH j AS (INSERT INTO journals(entity_id,event_kind,reference,purpose,content_hash,line_count)
	 VALUES ('issuer','DEPOSIT','before','legacy',sha256('before'),2) RETURNING id), a AS (
	 INSERT INTO audit_events(entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM j)
	INSERT INTO entries(entity_id,journal_id,line_count,line_no,account_key,currency,side,amount)
	 SELECT 'issuer',j.id,2,v.* FROM j,(VALUES (1,'bank','USDT','D',250.5),(2,'client','USDT','C',250.5)) v;`

// Upgrade a non-empty ledger under the real owner and worker roles. Balances
// stay as posted, and the worker can use the wallet book but not rewrite it.
func testWalletUpgrade(t *testing.T) {
	ctx := t.Context()
	owner, worker := upgradeCluster(t, "00037_wallet_ledger.sql", walletUpgradeSeed)
	check := func(condition string) {
		t.Helper()
		var ok bool
		checkLocal(t, worker.QueryRow(ctx, "SELECT "+condition).Scan(&ok))
		if !ok {
			t.Fatal("assertion failed:", condition)
		}
	}
	check(`lpmm_check_schema()
		AND (SELECT count(*)=3 AND bool_and(business_scope='OTC') AND sum(balance)=0 AND max(balance)=250.5 FROM ledger_accounts)
		AND (SELECT count(*)=1 FROM journals) AND (SELECT count(*)=2 FROM entries) AND (SELECT count(*)=1 FROM audit_events)
		AND (SELECT prosecdef FROM pg_proc WHERE proname='check_and_post_journal')
		AND has_column_privilege('ledger_accounts','business_scope','INSERT')
		AND NOT has_column_privilege('ledger_accounts','business_scope','UPDATE')
		AND NOT has_column_privilege('ledger_accounts','balance','INSERT,UPDATE')`)
	store := postgres.New(worker)
	write := func(op func(*postgres.Facts) (postgres.Result, error)) error {
		return store.WithinFacts(ctx, func(f *postgres.Facts) error { _, err := op(f); return err })
	}
	open := func(a postgres.Account) error {
		return write(func(f *postgres.Facts) (postgres.Result, error) { return f.OpenAccount(ctx, a) })
	}
	post := func(kind, ref, debit, credit, amount string) error {
		return write(func(f *postgres.Facts) (postgres.Result, error) {
			return f.Post(ctx, postgres.Journal{Entity: "issuer", Kind: kind, Reference: ref, Purpose: "upgrade", Actor: "operator", Lines: []postgres.Entry{
				{Account: debit, Currency: "USDT", Side: "D", Amount: amount}, {Account: credit, Currency: "USDT", Side: "C", Amount: amount}}})
		})
	}
	checkLocal(t, open(postgres.Account{Entity: "issuer", Key: "wallet:vault", Category: "CUSTODY", Owner: "vault", Subaccount: "main", Currency: "USDT", Scope: postgres.ScopeWallet}))
	checkLocal(t, open(postgres.Account{Entity: "issuer", Key: "wallet:client", Category: "CLIENT", Owner: "client", Subaccount: "wallet_available", Currency: "USDT", Scope: postgres.ScopeWallet}))
	checkLocal(t, post("DEPOSIT", "after", "bank", "client", "0.5"))
	checkLocal(t, post("WALLET_DEPOSIT", "after", "wallet:vault", "wallet:client", "100"))
	if err := post("WALLET_WITHDRAW", "after", "wallet:client", "wallet:vault", "100.5"); !errors.Is(err, postgres.ErrOverdraft) {
		t.Fatal("overdraft accepted by the worker", err)
	}
	if err := post("WALLET_DEPOSIT", "mixed", "bank", "wallet:client", "1"); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal("mixed posting accepted by the worker", err)
	}
	check(`(SELECT count(*)=3 FROM journals) AND (SELECT count(*)=6 FROM entries)
		AND (SELECT balance=251 FROM ledger_accounts WHERE account_key='bank') AND (SELECT balance=-251 FROM ledger_accounts WHERE account_key='client')
		AND (SELECT balance=100 FROM ledger_accounts WHERE account_key='wallet:vault') AND (SELECT balance=-100 FROM ledger_accounts WHERE account_key='wallet:client')`)
	for _, change := range []string{"business_scope='OTC'", "balance=0"} {
		_, err := worker.Exec(ctx, "UPDATE ledger_accounts SET "+change+" WHERE account_key='wallet:client'")
		var denied *pgconn.PgError
		if !errors.As(err, &denied) || denied.Code != "42501" {
			t.Fatalf("expected permission denial, got %v", err)
		}
		_, err = owner.Exec(ctx, "UPDATE ledger_accounts SET "+change+" WHERE account_key='wallet:client'")
		if !errors.As(err, &denied) || denied.Code != "LP003" {
			t.Fatalf("expected an immutable dimension, got %v", err)
		}
	}
}

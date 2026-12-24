//go:build integration && pgrestart

package bootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// The same with a wallet book, for the tables that follow it.
const walletTablesSeed = walletUpgradeSeed + `
	INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES
	 ('issuer','wallet:vault','CUSTODY','vault','main','USDT','WALLET'),('issuer','wallet:client','CLIENT','w1','wallet_available','USDT','WALLET');
	WITH j AS (INSERT INTO journals(entity_id,event_kind,reference,purpose,content_hash,line_count)
	 VALUES ('issuer','WALLET_DEPOSIT','before','wallet',sha256('wallet'),2) RETURNING id), a AS (
	 INSERT INTO audit_events(entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM j)
	INSERT INTO entries(entity_id,journal_id,line_count,line_no,account_key,currency,side,amount)
	 SELECT 'issuer',j.id,2,v.* FROM j,(VALUES (1,'wallet:vault','USDT','D',80),(2,'wallet:client','USDT','C',80)) v;`

// Upgrade both books to the customer tables. Every privilege is tried as the
// role that would use it, not read from the grant list.
func testWalletTablesUpgrade(t *testing.T) {
	ctx := t.Context()
	owner, worker := upgradeCluster(t, "00038_wallet_auth.sql", walletTablesSeed)
	var ok bool
	checkLocal(t, worker.QueryRow(ctx, `SELECT lpmm_check_schema() AND (SELECT count(*)=2 FROM journals) AND (SELECT count(*)=4 FROM entries)
		AND (SELECT array_agg(balance::text ORDER BY account_key)=ARRAY['250.5','-250.5','0','-80','80'] FROM ledger_accounts)`).Scan(&ok))
	if !ok {
		t.Fatal("the upgrade changed the posted books")
	}
	denied := func(role, sql string) {
		t.Helper()
		tx, err := owner.Begin(ctx)
		checkLocal(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, "SET LOCAL ROLE "+role)
		checkLocal(t, err)
		_, err = tx.Exec(ctx, sql)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "42501" {
			t.Errorf("%s: want a permission denial for %s, got %v", role, sql, err)
		}
	}
	rows, err := owner.Query(ctx, `SELECT c.relname,a.attname,
		 coalesce(position(quote_literal(a.attname) IN pg_get_triggerdef(t.oid))>0
		  -- With a digest that a later key may replace, and what was sealed beside it.
		  OR t.oid IS NOT NULL AND a.attname ~ '_(hmac|cipher|key_version)$' AND EXISTS (SELECT FROM pg_attribute h WHERE h.attrelid=c.oid AND h.attname ~ '_hmac$'),false)
		FROM pg_class c JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
		LEFT JOIN pg_trigger t ON t.tgrelid=c.oid AND t.tgfoid='wallet_columns()'::regprocedure
		WHERE c.relnamespace='public'::regnamespace AND c.relkind='r' AND c.relname ~ '^(wallet|kyc|channel|withdraw)_'`)
	checkLocal(t, err)
	type field struct {
		Table, Column string
		Mutable       bool
	}
	fields, err := pgx.CollectRows(rows, pgx.RowToStructByPos[field])
	checkLocal(t, err)
	seen := map[string]bool{}
	for _, f := range fields {
		change := "UPDATE " + f.Table + " SET " + f.Column + "=DEFAULT WHERE false"
		if f.Mutable && f.Table != "wallet_key_versions" {
			_, err := worker.Exec(ctx, change)
			checkLocal(t, err)
		} else {
			denied("lpmm_app", change)
		}
		if !seen[f.Table] {
			seen[f.Table] = true
			denied("lpmm_app", "DELETE FROM "+f.Table+" WHERE false")
			denied("lpmm_app", "TRUNCATE "+f.Table)
			denied("lpmm_receipt", "SELECT count(*) FROM "+f.Table)
			_, err := worker.Exec(ctx, "SELECT count(*) FROM "+f.Table)
			checkLocal(t, err)
		}
	}
	if len(seen) != 44 {
		t.Fatal("tables were not covered", len(seen))
	}
	denied("lpmm_app", "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('wallet_users','email_hmac_key_version',2,'worker','case-1')")
	// A table and a trigger of its own would let a role write protected history.
	// Neither step is possible, and the second is refused even without the first.
	for _, role := range []string{"lpmm_app", "lpmm_receipt"} {
		denied(role, "CREATE TEMP TABLE wallet_controls(entity_id text)")
		denied(role, "CREATE TABLE public.wallet_copy(entity_id text)")
	}
	tx, err := owner.Begin(ctx)
	checkLocal(t, err)
	_, err = tx.Exec(ctx, `GRANT TEMPORARY ON DATABASE postgres TO lpmm_app; SET LOCAL ROLE lpmm_app;
		CREATE TEMP TABLE switch(entity_id text,control text,version bigint,halted boolean,changed_by text,reason text,changed_at timestamptz)`)
	checkLocal(t, err)
	_, err = tx.Exec(ctx, "CREATE TRIGGER forge AFTER INSERT ON switch FOR EACH ROW EXECUTE FUNCTION public.wallet_control_log()")
	var forged *pgconn.PgError
	if !errors.As(err, &forged) || forged.Code != "42501" {
		t.Fatal("the worker attached a protected function to its own table", err)
	}
	checkLocal(t, tx.Rollback(ctx))
	// The worker's own rights suffice for a new customer, a switch with its
	// history, and two journals locked together.
	for _, sql := range []string{
		`INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac,email_hmac_key_version,locale,login_revision)
		 VALUES('issuer','u1',decode(repeat('00',40),'hex'),1,sha256('mail'),1,'en-US',1);
		 INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
		 VALUES('issuer','u1',1,'ARGON2ID',19456,2,1,sha256('salt'),sha256('hash'))`,
		"UPDATE wallet_users SET email_verified_at=now() WHERE uid='u1'",
		"INSERT INTO wallet_controls(entity_id,control,halted,changed_by,reason) VALUES('issuer','PAYOUT',true,'admin','start')",
	} {
		checkLocal(t, pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }))
	}
	journal := func(ref, debit, credit string) postgres.Journal {
		return postgres.Journal{Entity: "issuer", Kind: "WALLET_DEPOSIT", Reference: ref, Purpose: "upgrade", Actor: "operator", Lines: []postgres.Entry{
			{Account: debit, Currency: "USDT", Side: "D", Amount: "10"}, {Account: credit, Currency: "USDT", Side: "C", Amount: "10"}}}
	}
	checkLocal(t, postgres.New(worker).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := f.PostAll(ctx, []postgres.Journal{journal("one", "wallet:vault", "wallet:client"), journal("two", "wallet:vault", "wallet:client")})
		return err
	}))
	checkLocal(t, worker.QueryRow(ctx, `SELECT (SELECT balance=-100 FROM ledger_accounts WHERE account_key='wallet:client')
		AND (SELECT count(*)=1 FROM wallet_control_events) AND (SELECT email_verified_at IS NOT NULL FROM wallet_users)`).Scan(&ok))
	if !ok {
		t.Fatal("the worker's writes are missing")
	}
	testWalletRekey(t, owner, worker)
	testWalletInbox(t, worker)
	for _, change := range []string{
		"GRANT DELETE ON wallet_payouts TO lpmm_app",
		"GRANT UPDATE ON wallet_withdrawals TO lpmm_app",
		"GRANT INSERT ON wallet_key_versions TO lpmm_app",
		"GRANT UPDATE(closed_at) ON wallet_key_versions TO lpmm_app",
		"GRANT SELECT(email_cipher) ON wallet_users TO lpmm_receipt",
		"GRANT SELECT ON kyc_drafts TO PUBLIC",
		"ALTER TABLE wallet_payouts DISABLE TRIGGER USER",
		"GRANT TEMPORARY ON DATABASE postgres TO lpmm_app",
		"GRANT TEMPORARY ON DATABASE postgres TO PUBLIC",
		"ALTER FUNCTION wallet_control_log() RESET search_path",
		"ALTER FUNCTION wallet_payout_guard() SET search_path=pg_temp,public",
		"ALTER FUNCTION check_and_post_journal() RESET search_path",
		"GRANT EXECUTE ON FUNCTION wallet_control_log() TO lpmm_app",
		"DROP TABLE wallet_control_events CASCADE",
	} {
		tx, err := owner.Begin(ctx)
		checkLocal(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, change)
		checkLocal(t, err)
		checkLocal(t, tx.QueryRow(ctx, "SELECT lpmm_check_schema() IS TRUE").Scan(&ok))
		checkLocal(t, tx.Rollback(ctx))
		if ok {
			t.Error("the service accepted an unsafe schema:", change)
		}
	}
}

// The rights of the service are enough for every statement of the inbox.
func testWalletInbox(t *testing.T, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	vault, err := postgres.NewVault(postgres.VaultKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	store, err := postgres.NewInbox(postgres.New(worker), "another", vault, inbox.Retry{Limit: 1, First: time.Microsecond, Max: time.Microsecond, Lease: time.Microsecond})
	checkLocal(t, err)
	sealer, err := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	refuse := true
	merger, err := inbox.NewMerger(sealer, func(context.Context, *postgres.InboxTx, inbox.Change) (string, error) {
		if refuse {
			return "", errors.New("not yet")
		}
		return "done", nil
	}, func(context.Context, inbox.Incident) {})
	checkLocal(t, err)
	service, err := inbox.New(store, merger)
	checkLocal(t, err)
	raw := []byte("first")
	e := inbox.Event{Key: inbox.Key{Provider: "sim", EventID: "worker"}, Raw: raw, Digest: sha256.Sum256(raw), Kind: ports.EventPayout, Evidence: inbox.Evidence{
		Content: map[string]ports.Secret{"target": ports.NewSecret("target")}, Fact: inbox.Fact{Subject: "payout:sim:worker", Stage: inbox.Open, Outcome: "ACCEPTED", At: time.Now()}}}
	if r, err := service.Accept(ctx, e); err == nil || r.State != inbox.Suspended {
		t.Fatal(r.State, err)
	}
	other := e
	other.Raw = []byte("second")
	other.Digest = sha256.Sum256(other.Raw)
	if _, err := service.Accept(ctx, other); !errors.Is(err, inbox.ErrConflict) {
		t.Fatal(err)
	}
	checkLocal(t, store.Release(ctx, e.Key, "operator", "case-1"))
	refuse = false
	if n, err := service.Resume(ctx, 10); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if b, err := store.Backlog(ctx); err != nil || b.Suspended != 0 {
		t.Fatal(b, err)
	}
}

// The change of a digest key as the delivery notes describe it, with the rights
// of the service. The owner opens the new versions first and closes them at the
// end. The second key of a value is simulated by another digest.
func testWalletRekey(t *testing.T, owner, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	run := func(sql string) error {
		return pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err })
	}
	refused := func(code, sql string) {
		t.Helper()
		var e *pgconn.PgError
		if err := run(sql); !errors.As(err, &e) || e.Code != code {
			t.Errorf("want %s for %s, got %v", code, sql, err)
		}
	}
	guard := "INSERT INTO wallet_login_guards(entity_id,kind,subject_hmac,subject_hmac_key_version) VALUES('issuer','EMAIL',"
	event := "INSERT INTO channel_webhook_events(subject,evidence_cipher,evidence_key_version,provider,delivery_event_id,entity_id,kind,content_hmac,content_hmac_key_version,raw_cipher,raw_key_version,detail) VALUES('payout:cobo:p1',decode(repeat('00',40),'hex'),1,'cobo','e1','issuer','PAYOUT',"
	checkLocal(t, run(guard+"sha256('mail'),1)"))
	checkLocal(t, run(event+"sha256('raw'),1,decode(repeat('00',40),'hex'),1,'{}')"))
	// While both keys are in use a value is looked up under each of them.
	var ok bool
	both := "SELECT count(*)=1 FROM wallet_users WHERE entity_id='issuer' AND (email_hmac_key_version,email_hmac) IN ((1,sha256('mail')),(2,sha256('mail-2')))"
	checkLocal(t, worker.QueryRow(ctx, both).Scan(&ok))
	if !ok {
		t.Fatal("the row was not found under the old key")
	}
	refused("LP013", "UPDATE wallet_users SET email_hmac=sha256('mail-2') WHERE uid='u1'")
	refused("LP003", "UPDATE wallet_login_guards SET subject_hmac=sha256('mail-2')")
	refused("LP003", "UPDATE channel_webhook_events SET raw_cipher=decode(repeat('01',40),'hex')")
	refused("LP003", "INSERT INTO wallet_rekeys(table_name,row_key,old_versions,new_versions) VALUES('wallet_users','{}','{}','{}')")
	moves := []string{
		"UPDATE wallet_users SET email_hmac=sha256('mail-2'),email_hmac_key_version=2 WHERE uid='u1' AND email_hmac_key_version=1",
		"UPDATE wallet_login_guards SET subject_hmac=sha256('mail-2'),subject_hmac_key_version=2 WHERE subject_hmac_key_version=1",
		`UPDATE channel_webhook_events SET content_hmac=sha256('raw-2'),content_hmac_key_version=2,raw_cipher=decode(repeat('01',40),'hex'),raw_key_version=2,
		 evidence_cipher=decode(repeat('01',40),'hex'),evidence_key_version=2 WHERE content_hmac_key_version=1`,
	}
	for _, sql := range moves {
		refused("LP013", sql)
	}
	_, err := owner.Exec(ctx, `INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES
		('wallet_users','email_hmac_key_version',2,'owner','case-1'),('wallet_login_guards','subject_hmac_key_version',2,'owner','case-1'),
		('channel_webhook_events','content_hmac_key_version',2,'owner','case-1'),('channel_webhook_events','raw_key_version',2,'owner','case-1'),
		('channel_webhook_events','evidence_key_version',2,'owner','case-1')`)
	checkLocal(t, err)
	for _, sql := range moves {
		checkLocal(t, run(sql))
	}
	_, err = owner.Exec(ctx, "UPDATE wallet_key_versions SET closed_at=now()")
	checkLocal(t, err)
	// A row that was still written with the old key waits for another opening.
	checkLocal(t, run(guard+"sha256('late'),1)"))
	refused("LP013", "UPDATE wallet_login_guards SET subject_hmac=sha256('late-2'),subject_hmac_key_version=2 WHERE subject_hmac_key_version=1")
	checkLocal(t, worker.QueryRow(ctx, both).Scan(&ok))
	if !ok {
		t.Fatal("the row was not found under the new key")
	}
	refused("23505", guard+"sha256('mail-2'),2)")
	refused("LP003", "UPDATE wallet_login_guards SET subject_hmac=sha256('mail'),subject_hmac_key_version=1")
	checkLocal(t, worker.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM wallet_users WHERE email_hmac_key_version=1) AND count(*)=3
		AND bool_and(new_versions->>k='2') AND (SELECT email_verified_at IS NOT NULL AND identity_revision=1 FROM wallet_users)
		FROM wallet_rekeys, jsonb_object_keys(new_versions) k WHERE k LIKE '%hmac%'`).Scan(&ok))
	if !ok {
		t.Fatal("the change of keys left no complete history")
	}
}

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

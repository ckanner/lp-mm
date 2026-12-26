//go:build integration && pgrestart

package bootstrap

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 as every authenticator implements it.
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/gorilla/websocket"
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
// unnamed posts to customers what no deposit explains. A real journal of that kind may
// not do without one.
func unnamed(t *testing.T, owner *pgxpool.Pool, post func() error) {
	t.Helper()
	_, err := owner.Exec(t.Context(), "ALTER TABLE journals DISABLE TRIGGER journals_wallet_deposit")
	checkLocal(t, err)
	checkLocal(t, post())
	_, err = owner.Exec(t.Context(), "ALTER TABLE journals ENABLE TRIGGER journals_wallet_deposit")
	checkLocal(t, err)
}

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
	// A generated column is in the list of its trigger, but nobody writes it.
	rows, err := owner.Query(ctx, `SELECT c.relname,a.attname,
		 a.attgenerated='' AND coalesce(position(quote_literal(a.attname) IN pg_get_triggerdef(t.oid))>0
		  -- With a digest that a later key may replace, and what was sealed beside it.
		  -- The papers of a customer have none, and move to a later key as well.
		  OR t.oid IS NOT NULL AND a.attname ~ '_(hmac|cipher|key_version)$' AND (c.relname ~ '^kyc_' OR EXISTS (SELECT FROM pg_attribute h WHERE h.attrelid=c.oid AND h.attname ~ '(_hmac|^secret_cipher)$')),false)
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
	if len(seen) != 74 {
		t.Fatal("tables were not covered", len(seen))
	}
	denied("lpmm_app", "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('wallet_users','email_hmac_key_version',2,'worker','case-1')")
	denied("lpmm_app", "INSERT INTO channel_requests(entity_id,request,used_for) VALUES('issuer','r1','channel_cases.propose_request')")
	// A table and a trigger of its own would let a role write protected history.
	// Neither step is possible, and the second is refused even without the first.
	for _, role := range []string{"lpmm_app", "lpmm_receipt"} {
		denied(role, "CREATE TEMP TABLE wallet_controls(entity_id text)")
		denied(role, "CREATE TABLE public.wallet_copy(entity_id text)")
	}
	tx, err := owner.Begin(ctx)
	checkLocal(t, err)
	_, err = tx.Exec(ctx, `GRANT TEMPORARY ON DATABASE postgres TO lpmm_app; SET LOCAL ROLE lpmm_app;
		CREATE TEMP TABLE switch(entity_id text,control text,version bigint,halted boolean,proposal_id text,requested_by text,approved_by text,reason text,changed_at timestamptz)`)
	checkLocal(t, err)
	_, err = tx.Exec(ctx, "CREATE TRIGGER forge AFTER INSERT ON switch FOR EACH ROW EXECUTE FUNCTION public.wallet_control_log()")
	var forged *pgconn.PgError
	if !errors.As(err, &forged) || forged.Code != "42501" {
		t.Fatal("the worker attached a protected function to its own table", err)
	}
	checkLocal(t, tx.Rollback(ctx))
	// The worker's own rights suffice for a new customer, and two journals locked
	// together.
	for _, sql := range []string{
		`INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac,email_hmac_key_version,email_masked,locale,login_revision)
		 VALUES('issuer','u1',decode(repeat('00',40),'hex'),1,sha256('mail'),1,'x***@mail.test','en-US',1);
		 INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
		 VALUES('issuer','u1',1,'ARGON2ID',19456,2,1,sha256('salt'),sha256('hash'))`,
		`INSERT INTO wallet_email_tokens(token_hash,entity_id,uid,purpose,target_email_hmac,target_email_hmac_key_version,identity_revision,expires_at)
		 VALUES(sha256('link'),'issuer','u1','VERIFY_EMAIL',sha256('mail'),1,1,now()+interval '10 minutes')`,
		"UPDATE wallet_email_tokens SET consumed_at=now()",
		"UPDATE wallet_users SET email_verified_at=now() WHERE uid='u1'",
	} {
		checkLocal(t, pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }))
	}
	journal := func(ref, debit, credit string) postgres.Journal {
		return postgres.Journal{Entity: "issuer", Kind: "WALLET_DEPOSIT", Reference: ref, Purpose: "upgrade", Actor: "operator", Lines: []postgres.Entry{
			{Account: debit, Currency: "USDT", Side: "D", Amount: "10"}, {Account: credit, Currency: "USDT", Side: "C", Amount: "10"}}}
	}
	unnamed(t, owner, func() error {
		return postgres.New(worker).WithinFacts(ctx, func(f *postgres.Facts) error {
			_, err := f.PostAll(ctx, []postgres.Journal{journal("one", "wallet:vault", "wallet:client"), journal("two", "wallet:vault", "wallet:client")})
			return err
		})
	})
	checkLocal(t, worker.QueryRow(ctx, `SELECT (SELECT balance=-100 FROM ledger_accounts WHERE account_key='wallet:client')
		AND (SELECT email_verified_at IS NOT NULL FROM wallet_users)`).Scan(&ok))
	if !ok {
		t.Fatal("the worker's writes are missing")
	}
	testWalletRekey(t, owner, worker)
	testWalletInbox(t, worker)
	testWalletCustomer(t, owner, worker)
	testWalletReview(t, owner, worker)
	testWalletPolicies(t, owner, worker)
	testWalletPlaces(t, worker)
	testWalletDeposits(t, owner, worker)
	for _, change := range []string{
		"GRANT DELETE ON wallet_payouts TO lpmm_app",
		"GRANT UPDATE ON wallet_withdrawals TO lpmm_app",
		"GRANT INSERT ON wallet_key_versions TO lpmm_app",
		"GRANT INSERT ON channel_requests TO lpmm_app",
		"GRANT UPDATE(closed_at) ON wallet_key_versions TO lpmm_app",
		"GRANT INSERT(pair) ON wallet_convert_policies TO lpmm_app",
		"GRANT UPDATE(enabled) ON wallet_convert_policies TO lpmm_app",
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

// The rights of the service are enough for places of our own, for a report that
// comes later, and for one that two people have adopted.
func testWalletPlaces(t *testing.T, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	vault, err := postgres.NewWalletVault(postgres.VaultKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	store, err := postgres.NewReviews(postgres.New(worker), "places", vault)
	checkLocal(t, err)
	reviews, err := deposits.NewReviews(store, "SIMULATED", func(context.Context, inbox.Incident) {}, time.Hour)
	checkLocal(t, err)
	pool := deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}
	one, err := amount.Parse("1", 6)
	checkLocal(t, err)
	_, err = worker.Exec(ctx, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('places','wallet:hot','CUSTODY','pool','hot_vault:ERC20','USDT','WALLET')")
	checkLocal(t, err)
	_, err = reviews.ProposeAccount(ctx, "place-1", "admin", "case-1", pool)
	checkLocal(t, err)
	_, err = reviews.ProposePolicy(ctx, "place-2", "admin", deposits.DepositPolicy{Network: "ERC20", Version: 1, Finality: "PROVIDER", Minimum: one, RecheckHours: 24})
	checkLocal(t, err)
	_, err = reviews.Admit(ctx, "place-1", "place-1-ok", "lead")
	checkLocal(t, err)
	_, err = reviews.Admit(ctx, "place-2", "place-2-ok", "lead")
	checkLocal(t, err)
	_, err = reviews.ProposeReceiver(ctx, "hot", "admin", deposits.Receiver{Account: pool, Network: "ERC20", Location: "0x00000000000000000000000000000000000000Ab", Asset: "USDT", Vault: "HOT", Pool: "wallet:hot", Reference: "case-1"})
	checkLocal(t, err)
	_, err = reviews.Admit(ctx, "hot", "hot-ok", "lead")
	checkLocal(t, err)
	for _, sql := range []string{
		`INSERT INTO channel_transfers(entity_id,transfer_id,provider,environment,provider_account,asset,network,external_tx_id,line_index,kind,amount,destination_missing,source_channel,source_reference,occurred_at)
		 VALUES('places','t1','cobo','SIMULATED','pool','USDT','ERC20','0x'||repeat('ab',32),0,'DEPOSIT',5,'NOT_REPORTED','QUERY','1.1',now())`,
		"UPDATE channel_transfers SET destination='0x00000000000000000000000000000000000000aC',destination_missing=NULL,counterparty_cipher=decode(repeat('00',40),'hex'),counterparty_key_version=1",
		`INSERT INTO channel_cases(entity_id,provider,environment,provider_account,kind,subject,transfer_id,source_channel,source_reference,content_hmac,content_hmac_key_version,evidence_cipher,evidence_key_version)
		 VALUES('places','cobo','SIMULATED','pool','TRANSFER_DIVERGENT','t1','t1','QUERY','2.1',sha256('b'),1,decode(repeat('00',40),'hex'),1)`,
		"UPDATE channel_cases SET status='PROPOSED',decision='ADOPT',grounds='as reported',decided_digest=sha256('a'),proposed_by='ops-1',propose_request='r1',proposed_at=now()",
		`UPDATE channel_cases SET status='OPEN',decision=NULL,grounds=NULL,decided_digest=NULL,proposed_by=NULL,propose_request=NULL,proposed_at=NULL,returned_by='ops-2',return_reason='not clear'`,
		`UPDATE channel_cases SET status='PROPOSED',decision='ADOPT',grounds='as reported',decided_digest=sha256('a'),proposed_by='ops-1',propose_request='r2',proposed_at=now(),returned_by=NULL,return_reason=NULL`,
		"UPDATE channel_cases SET status='APPROVED',approved_by='ops-2',approve_request='r3',approved_at=now(),due_at=now(),execute_by=now()",
		`UPDATE channel_transfers SET amount=6,adopted_case_id=(SELECT case_id FROM channel_cases);
		 UPDATE channel_cases SET status='CLOSED',attempts=1,executed_at=now(),closed_at=now(),replaced_cipher=decode(repeat('00',40),'hex'),replaced_key_version=1`,
	} {
		checkLocal(t, pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }))
	}
	var ok bool
	if err := worker.QueryRow(ctx, "SELECT (SELECT amount=6 FROM channel_transfers) AND (SELECT jsonb_array_length(rounds)=1 FROM channel_cases)").Scan(&ok); err != nil || !ok {
		t.Fatal("the report was not adopted", err)
	}
}

// The rights of the service are enough for a deposit from the first report to the
// credit, for money that nobody claims, and for a case.
func testWalletDeposits(t *testing.T, owner, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	const receiver, contract = "0x00000000000000000000000000000000000000cd", "0xdac17f958d2ee523a2206206994597c13d831ec7"
	for _, sql := range []string{
		`INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES
		 ('places','wallet:w5','CLIENT','w5','wallet_available','USDT','WALLET'),('places','wallet:nobody','CLIENT','unmatched','wallet_compliance_hold','USDT','WALLET')`,
		`INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac,email_hmac_key_version,email_masked,locale,login_revision)
		 VALUES('places','u5',decode(repeat('00',40),'hex'),1,sha256('mail5'),1,'y***@mail.test','en-US',1);
		 INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
		 VALUES('places','u5',1,'ARGON2ID',19456,2,1,sha256('salt'),sha256('hash'))`,
		"SET LOCAL session_replication_role=replica; UPDATE wallet_users SET email_verified_at=now() WHERE uid='u5'",
		"INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('places','w5','u5','party5')",
		"UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w5'",
		"INSERT INTO wallet_crypto_addresses(entity_id,wallet_account_id,network,address,provider,provider_reference) VALUES('places','w5','ERC20','" + receiver + "','cobo','x5')",
	} {
		checkLocal(t, pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }))
	}
	vault, err := postgres.NewWalletVault(postgres.VaultKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	books, err := postgres.NewDeposits(postgres.New(worker), "places", vault)
	checkLocal(t, err)
	sealer, err := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	service, err := deposits.New(books, "SIMULATED", sealer, func(context.Context, inbox.Incident) {}, inbox.Retry{Limit: 1, First: time.Minute, Max: time.Minute, Lease: time.Minute}, map[string]string{"ERC20": contract})
	checkLocal(t, err)
	five, err := amount.Parse("5", 6)
	checkLocal(t, err)
	at, x := deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}, ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "pool", Asset: "USDT", Network: "ERC20", ExternalTxID: "d1"},
		Kind: ports.Deposit, Status: ports.Confirming, Amount: five, Destination: receiver, Contract: contract, At: time.Now()}
	checkLocal(t, service.Line(ctx, at, "p1", x))
	x.Status, x.Counterparty = ports.Booked, ports.NewSecret("0x00000000000000000000000000000000000000ef")
	checkLocal(t, service.Line(ctx, at, "p1", x))
	x.Risk = ports.RiskClear
	checkLocal(t, service.Line(ctx, at, "p1", x))
	stranger, fake := x, x
	stranger.ID.ExternalTxID, stranger.Destination, stranger.Risk = "d2", "0x00000000000000000000000000000000000000ee", ports.Unscreened
	checkLocal(t, service.Line(ctx, at, "p1", stranger))
	stranger.Risk = ports.RiskHigh
	checkLocal(t, service.Line(ctx, at, "p1", stranger))
	fake.ID.ExternalTxID, fake.Contract = "d3", ""
	checkLocal(t, service.Line(ctx, at, "p1", fake))
	checkLocal(t, service.Line(ctx, at, "p1", fake))
	_, err = books.Unclaimed(ctx, "", 10)
	checkLocal(t, err)
	var state string
	checkLocal(t, worker.QueryRow(ctx, `SELECT (SELECT string_agg(t.external_tx_id||':'||d.status||':'||d.kyt_result||':'||(d.journal_id IS NOT NULL),' ' ORDER BY t.external_tx_id) FROM wallet_deposits d JOIN channel_transfers t USING(entity_id,transfer_id) WHERE entity_id='places')
		||' '||(SELECT kind||'*'||seen FROM channel_cases WHERE kind='FAKE_TOKEN')`).Scan(&state))
	if state != "d1:AVAILABLE:PASSED:true d2:COMPLIANCE_HOLD:HIGH_RISK:true FAKE_TOKEN*2" {
		t.Fatal("the deposits stand at", state)
	}
	testWalletDecisions(t, worker, vault, books, service, at, x)
}

// Two people decide, and the same role carries it out.
func testWalletDecisions(t *testing.T, worker *pgxpool.Pool, vault *postgres.Vault, books *postgres.Deposits, service *deposits.Service[*postgres.DepositTx], at deposits.Account, x ports.Transfer) {
	t.Helper()
	ctx := t.Context()
	store, err := postgres.NewReviews(postgres.New(worker), "places", vault)
	checkLocal(t, err)
	reviews, err := deposits.NewReviews(store, "SIMULATED", func(context.Context, inbox.Incident) {}, time.Hour)
	checkLocal(t, err)
	x.ID.ExternalTxID, x.Status = "d4", ports.Confirming
	checkLocal(t, service.Line(ctx, at, "p1", x))
	six, err := amount.Parse("6", 6)
	checkLocal(t, err)
	x.Status, x.Amount = ports.Booked, six
	checkLocal(t, service.Line(ctx, at, "p1", x))
	checkLocal(t, service.Line(ctx, at, "p1", x))
	var id int64
	checkLocal(t, worker.QueryRow(ctx, "SELECT case_id FROM channel_cases WHERE kind='TRANSFER_DIVERGENT' AND subject LIKE 'transfer:%'").Scan(&id))
	for _, request := range []string{"p1", "p2", "p3"} {
		_, err = reviews.Propose(ctx, id, deposits.Decision{Request: request, By: "ops-1", Choice: "ADOPT", Grounds: "letter"})
		checkLocal(t, err)
		if request == "p1" {
			_, err = reviews.Reject(ctx, id, request, "ops-2", "not yet")
		} else {
			_, err = reviews.Approve(ctx, id, request, "a-"+request, "ops-2")
		}
		checkLocal(t, err)
		if request != "p1" {
			checkLocal(t, books.Within(ctx, false, func(ctx context.Context, tx *postgres.DepositTx) error { return tx.Postpone(ctx, id, 0) }))
		}
		if request == "p2" {
			_, err = reviews.Recall(ctx, id, request, "r-p2", "ops-1", "try again")
			checkLocal(t, err)
			_, err = reviews.TakeBack(ctx, id, "r-p2", "ops-2")
			checkLocal(t, err)
		}
	}
	checkLocal(t, service.Remind(ctx, time.Hour, 10))
	due, err := books.Due(ctx, 10)
	if err != nil || len(due) != 1 || due[0] != id {
		t.Fatal(due, err)
	}
	checkLocal(t, service.Execute(ctx, id))
	_, err = reviews.ProposeEnd(ctx, "ended", "ops-1", "hot", "letter")
	checkLocal(t, err)
	_, err = reviews.Admit(ctx, "ended", "ended-ok", "ops-2")
	checkLocal(t, err)
	var state string
	checkLocal(t, worker.QueryRow(ctx, `SELECT (SELECT status||':'||attempts||':'||(replaced_cipher IS NOT NULL) FROM channel_cases WHERE case_id=$1)||' '||
		(SELECT d.status||':'||d.amount FROM wallet_deposits d JOIN channel_transfers t USING(entity_id,transfer_id) WHERE t.external_tx_id='d4')`, id).Scan(&state))
	if state != "CLOSED:2:true AVAILABLE:6" {
		t.Fatal("the decision stands at", state)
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
	merger, err := inbox.NewMerger(sealer, func(context.Context, *postgres.InboxTx, inbox.Change) (string, error) { return "done", nil }, func(context.Context, inbox.Incident) {})
	checkLocal(t, err)
	refuse := true
	service, err := inbox.New(store, merger, inbox.Listener[*postgres.InboxTx]{Environment: "sandbox", Rules: map[ports.EventKind]inbox.Rule[*postgres.InboxTx]{ports.EventPayout: {
		Lock: func(e inbox.Event) string { return e.Fact.Subject },
		Knows: func(context.Context, *postgres.InboxTx, inbox.Event) (inbox.Standing, error) {
			if refuse {
				return inbox.Stranger, errors.New("not yet")
			}
			return inbox.Expected, nil
		},
		Room: 1,
	}}})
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
	// The answer to the question is what gets written.
	checkLocal(t, store.Within(ctx, func(ctx context.Context, tx *postgres.InboxTx) error {
		r, err := merger.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, e.Evidence)
		if err == nil && r.Disposition != inbox.Applied {
			err = errors.New(string(r.Disposition))
		}
		return err
	}))
	var ok bool
	if err := worker.QueryRow(ctx, "SELECT (SELECT count(*)=1 AND bool_and(kind='PAYOUT' AND ended_at IS NULL) FROM channel_lookups WHERE entity_id='another') AND (SELECT source_channel='QUERY' FROM channel_facts WHERE entity_id='another')").Scan(&ok); err != nil || !ok {
		t.Fatal("no question or no fact", err)
	}
}

// The rights of the service are enough to review an application and to ask the
// provider about it. How the version came in is made up by the owner.
func testWalletReview(t *testing.T, owner, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	_, err := owner.Exec(ctx, `BEGIN; SET LOCAL session_replication_role=replica;
		INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled) VALUES ('issuer','ops-first',1,'{"Organization":"issuer","Principal":"ops-first","Role":"operator","Grants":["WALLET_COMPLIANCE"]}',decode(repeat('00',16),'hex'),sha256('x'),decode(repeat('00',60),'hex'),true);
		INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES ('issuer','ops-first','P1',1,'WALLET_REVIEW_RESUME',repeat('0',64));
		INSERT INTO kyc_applications(entity_id,application_id,version,uid,applicant_type,schema_version,client_submission_id,content_hmac,content_hmac_key_version,draft_revision,payload_cipher,payload_key_version,owner_count,attachment_count)
		 VALUES ('issuer','A1',1,'u1','INDIVIDUAL',1,'S1',sha256('a'),1,1,decode(repeat('00',60),'hex'),1,0,1);
		INSERT INTO kyc_review_events(entity_id,application_id,version,revision,actor,source,from_status,to_status) VALUES ('issuer','A1',1,1,'u1','CUSTOMER','UNSUBMITTED','PENDING_INTERNAL');
		INSERT INTO kyc_attachments(entity_id,uid,attachment_id,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version,scan_status,scan_report,scanned_at)
		 VALUES ('issuer','u1','00000000-0000-4000-8000-00000000000a','passport','image/png',10,sha256('a'),'paper-1',decode(repeat('00',60),'hex'),1,'CLEAN','test',now());
		INSERT INTO kyc_application_attachments(entity_id,application_id,version,uid,attachment_id) VALUES ('issuer','A1',1,'u1','00000000-0000-4000-8000-00000000000a'); COMMIT`)
	checkLocal(t, err)
	vault, err := postgres.NewWalletVault(postgres.VaultKey{Version: 3, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	store, err := postgres.NewWalletAuth(postgres.New(worker), issuer, vault, walletauth.Standard())
	checkLocal(t, err)
	sealer, err := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret(rand.Text() + rand.Text())})
	checkLocal(t, err)
	channel, err := postgres.NewKycChannel(store, sealer, func(context.Context, inbox.Incident) {}, kyc.Channel{Provider: "sim", Environment: "sandbox", Level: "L1", Types: []string{kyc.Individual}, Lease: time.Minute})
	checkLocal(t, err)
	revision := int64(1)
	decide := func(action kyc.Action, want string) {
		t.Helper()
		order := kyc.Order{RequestID: fmt.Sprint("R", revision), By: "ops-1", Reference: "case-1", ID: "A1", Version: 1, Revision: revision, Action: action, Code: "TEST", Note: "seen"}
		if action == kyc.Approve {
			order.Checklist, order.Checked = 1, "nameMatches"
		}
		if action.Paired() {
			first := order
			first.RequestID, first.By, order.Pair = "P1", "ops-first", "P1"
			_, err := store.ReviewApplication(ctx, first)
			checkLocal(t, err)
		}
		got, err := store.ReviewApplication(ctx, order)
		if checkLocal(t, err); got.Status != want {
			t.Fatal("wrong status", got)
		}
		revision = got.Revision
	}
	take := func(want kyc.Task) kyc.Job {
		t.Helper()
		job, _, err := channel.Take(ctx, "worker-1", true)
		if checkLocal(t, err); job.Task != want {
			t.Fatal("wrong task", job)
		}
		return job
	}
	decide(kyc.Approve, kyc.ApprovedInternal)
	_, err = channel.Settle(ctx, take(kyc.Send), kyc.Result{Answer: kyc.Refused, Code: "BAD"})
	checkLocal(t, err)
	revision++
	decide(kyc.Retry, kyc.PendingVendor)
	job, err := channel.Renew(ctx, take(kyc.Send), "V1")
	checkLocal(t, err)
	// It reads what goes out. This content was sealed with nothing.
	if _, err = channel.Dossier(ctx, job); !errors.Is(err, kyc.ErrSealed) {
		t.Fatal("not read", err)
	}
	const document = "00000000-0000-4000-8000-00000000000a"
	if held, err := channel.Open(ctx, job, document); err != nil || held.ID != document {
		t.Fatal("a document without its trace", held, err)
	}
	for _, at := range []kyc.Health{{Status: "UNKNOWN", Code: kyc.Unconfigured}, {Status: "ONLINE"}} {
		checkLocal(t, store.MarkKyc(ctx, "sim", "SIMULATED", at))
	}
	_, err = channel.Settle(ctx, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"})
	checkLocal(t, err)
	_, err = owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; UPDATE wallet_provisioning_steps SET due_at=now() WHERE entity_id='issuer'; COMMIT")
	checkLocal(t, err)
	_, err = channel.Settle(ctx, take(kyc.Find), kyc.Result{Answer: kyc.Filed})
	checkLocal(t, err)
	poll := func() kyc.Job {
		t.Helper()
		_, err := owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; UPDATE channel_lookups SET due_at=now(),claimed_until=NULL,claimed_by=NULL WHERE entity_id='issuer'; COMMIT")
		checkLocal(t, err)
		return take(kyc.Poll)
	}
	checkLocal(t, channel.Stall(ctx, poll(), kyc.Hidden))
	if status, err := channel.Learn(ctx, poll(), port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 1, Level: "L1", State: port.RejectedFinal, At: time.Now()}); err != nil || status != kyc.RejectedVendor {
		t.Fatal(status, err)
	}
	revision++
	decide(kyc.Release, kyc.RejectedVendor)
	if left, err := store.KycBacklog(ctx); err != nil || left != (kyc.Backlog{}) {
		t.Fatal(left, err)
	}
}

// The rights of the service are enough for a customer from the first letter to
// the last session. The other tests of these use cases run as the owner.
func testWalletCustomer(t *testing.T, owner, worker *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	// The rows of the change of keys above are stored under both versions.
	root := owner.Config().ConnConfig.Host
	keys := make([]map[string]any, 3)
	for i := range keys {
		keys[i] = map[string]any{"version": i + 1, "secret": []byte(rand.Text() + rand.Text())}
	}
	under := func(current int) *walletSetup {
		setup, err := readWallet(walletSettingsFile(t, root, map[string]any{"currentKey": current, "keys": keys}), walletSite)
		checkLocal(t, err)
		setup.letters = &walletauth.Letters{Origin: walletSite, Brand: "Sample", Support: "help@example.test", Pages: sharedLetters(walletSite, "help@example.test").Pages, Text: func(_, key string) string { return key + " {link}" }}
		return setup
	}
	vault := under(2).vault
	service, _, err := walletAccounts(under(2), localCluster{trading: worker, control: worker, ops: worker})
	checkLocal(t, err)
	var ok bool
	store, isStore := service.Store.(*postgres.WalletAuth)
	if checkLocal(t, worker.QueryRow(ctx, "SELECT current_user='lpmm_app'").Scan(&ok)); !ok || !isStore {
		t.Fatal("not the role of the service")
	}
	from := walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	email, password := ports.NewSecret("person@example.test"), ports.NewSecret(rand.Text())
	_, err = service.Register(ctx, from, walletauth.Registration{Email: email, Password: password, Locale: "en-US"})
	checkLocal(t, err)
	outbox := store.Outbox(time.Minute)
	job, found, err := outbox.Claim(ctx)
	if err != nil || found != walletauth.Held || job.Message.To != email {
		t.Fatal("no letter", found, err)
	}
	checkLocal(t, outbox.Settle(ctx, job, walletauth.Outcome{Status: "SENT"}))
	in := walletauth.SignIn{Email: email, Password: ports.NewSecret(rand.Text())}
	if _, err = service.SignIn(ctx, from, in); !errors.Is(err, walletauth.ErrCredentials) {
		t.Fatal(err)
	}
	in.Password = password
	pass, err := service.SignIn(ctx, from, in)
	checkLocal(t, err)
	in.Device = pass.Device
	again, err := service.SignIn(ctx, from, in)
	if err != nil || pass.Device == (ports.Secret{}) || again.Device == (ports.Secret{}) || again.Device == pass.Device {
		t.Fatal("the browser is not known", err)
	}
	_, token, _ := strings.Cut(job.Message.Body.Reveal(), "token=")
	checkLocal(t, service.VerifyEmail(ctx, from, pass.Session, ports.NewSecret(token[:43])))
	ticket, session, err := service.Renew(ctx, from, pass.Ticket)
	if err != nil || !session.Verified {
		t.Fatal("not verified", err)
	}
	sites := localCluster{trading: worker, control: worker, ops: worker}
	papers, err := walletApplications(under(2), sites)
	checkLocal(t, err)
	me := kyc.Customer{UID: session.UID, Revision: session.Revision, Verified: session.Verified}
	for base, name := range []string{"First Ltd", "Second Ltd"} {
		draft, err := papers.SaveDraft(ctx, me, kyc.Change{Base: int64(base), Schema: papers.Matrix.Version, Form: kyc.Form{Type: kyc.Business, Fields: map[string]string{"companyName": name}}})
		if err != nil || draft.Revision != int64(base+1) {
			t.Fatal("no draft", err)
		}
	}
	checkLocal(t, service.SignOut(ctx, from, ticket))
	checkLocal(t, store.Dismiss(ctx, from, email))
	in = testWalletSecurity(t, owner, worker, service, vault, in)

	// The command as the owner and the service, over the private socket.
	run := func(want error, first string) {
		t.Helper()
		var out bytes.Buffer
		if err := (Runtime{Root: root, Action: walletRekey, WalletOrigin: walletSite, WalletFile: filepath.Join(root, "wallet.json"), Operator: "owner", Reference: "case-3"}).rekey(ctx, nil, &out, localPool); err != want || !strings.HasPrefix(out.String(), first) || want == errRekeyOther && !strings.Contains(out.String(), "\nchannel_webhook_events replaced=0 left=2 kept=0\n") {
			t.Fatal(out.String(), err)
		}
	}
	under(3)
	run(errRekeyLeft, "wallet_users replaced=1 left=1 kept=0\n")
	// Neither that customer nor the document that was made up here ever opens.
	_, err = owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; UPDATE wallet_users SET email_key_version=3,email_hmac_key_version=3 WHERE uid='u1'; UPDATE kyc_attachments SET dek_key_version=3; COMMIT")
	checkLocal(t, err)
	// The tables of the inbox have no replacement yet.
	run(errRekeyOther, "wallet_users replaced=0 left=0 kept=0\n")
	run(errRekeyOther, "wallet_users replaced=0 left=0 kept=0\n")
	keys = keys[2:]
	service, _, err = walletAccounts(under(3), localCluster{trading: worker, control: worker, ops: worker})
	checkLocal(t, err)
	_, err = service.SignIn(ctx, from, in)
	checkLocal(t, err)
	papers, err = walletApplications(under(3), sites)
	checkLocal(t, err)
	if draft, err := papers.ReadDraft(ctx, me); err != nil || draft.Form.Fields["companyName"] != "Second Ltd" {
		t.Fatal("the draft did not move to the next key", err)
	}
	// The deleted target has moved as well.
	if saved, err := service.Store.(*postgres.WalletAuth).PayeeByNumber(ctx, session.UID, "payee-1"); err != nil || saved.Holder != "Ann Example" {
		t.Fatal("the payout target did not move to the next key", err)
	}
	// So has what the customer asked for.
	checkLocal(t, worker.QueryRow(ctx, "SELECT count(*)=2 AND bool_and(intent_hmac_key_version=3 AND request_key_version=3) FROM wallet_withdrawals WHERE wallet_account_id='payer'").Scan(&ok))
	if !ok {
		t.Fatal("the withdrawals did not move to the next key")
	}
	checkLocal(t, worker.QueryRow(ctx, `SELECT count(*)=27 AND bool_and(closed_at IS NOT NULL) AND (SELECT count(*)=8 FROM wallet_rekeys WHERE new_versions @> '{"payload_hmac_key_version":3}')
		FROM wallet_key_versions WHERE key_version=3 AND registered_by='owner' AND reference='case-3'`).Scan(&ok))
	if !ok {
		t.Fatal("the change of keys left no complete history")
	}
}

// The same customer sets, changes, loses and recovers everything there is. The
// letters follow each other without the usual minute.
func testWalletSecurity(t *testing.T, owner, worker *pgxpool.Pool, service walletauth.Service, vault *postgres.Vault, in walletauth.SignIn) walletauth.SignIn {
	t.Helper()
	ctx, from := t.Context(), walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	rules := walletauth.Standard()
	rules.Resend = time.Microsecond
	store, err := postgres.NewWalletAuth(postgres.New(worker), issuer, vault, rules)
	checkLocal(t, err)
	service.Store, service.Rules, service.Step = store, rules, time.Nanosecond
	outbox := store.Outbox(time.Minute)
	link := func(template string) ports.Secret {
		t.Helper()
		job, found, err := outbox.Claim(ctx)
		_, token, _ := strings.Cut(job.Message.Body.Reveal(), "token=")
		if err != nil || found != walletauth.Held || job.Message.Template != template || len(token) < 43 {
			t.Fatal("wrong letter", job.Message.Template, found, err)
		}
		checkLocal(t, outbox.Settle(ctx, job, walletauth.Outcome{Status: "SENT"}))
		return ports.NewSecret(token[:43])
	}
	// The browser is known, so the wide limits of the network do not matter here.
	enter := func() walletauth.Pass {
		t.Helper()
		pass, err := service.SignIn(ctx, from, in)
		checkLocal(t, err)
		return pass
	}
	fund := ports.NewSecret(rand.Text())
	pass, err := service.SetFundPassword(ctx, from, enter().Session, walletauth.FundPasswordChange{Login: in.Password, Next: fund})
	checkLocal(t, err)
	enrolled, err := service.EnrollTotp(ctx, from, pass.Session, in.Password, ports.Secret{})
	checkLocal(t, err)
	now := time.Now()
	pass, err = service.ConfirmTotp(ctx, from, pass.Session, enrolled.ID, walletCode(t, enrolled.Secret, now))
	checkLocal(t, err)
	testWalletPayees(t, owner, worker, service, vault, pass.Session, fund, walletCode(t, enrolled.Secret, now.Add(30*time.Second)), link)
	testWalletOrders(t, owner, worker, service, vault, pass.Session, fund, walletCode(t, enrolled.Secret, now.Add(30*time.Second)))
	next := ports.NewSecret("next@example.test")
	_, err = service.ChangeEmail(ctx, from, pass.Session, walletauth.EmailRequest{Password: in.Password, Email: next, Code: walletCode(t, enrolled.Secret, now.Add(30*time.Second))})
	checkLocal(t, err)
	for _, template := range []string{"mail.changeEmailOld", "mail.changeEmailNew"} {
		_, _, err = service.ConfirmEmailChange(ctx, from, pass.Session, link(template))
		checkLocal(t, err)
	}

	in.Email, in.Recovery = next, true
	pass = enter()
	_, err = service.SendRecoveryMail(ctx, from, pass.Session)
	checkLocal(t, err)
	const document = "00000000-0000-4000-8000-000000000001"
	_, err = worker.Exec(ctx, "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version) VALUES($1,$3,$2,'recoveryIdentity','image/png',10,sha256('a'),'recovery-1',decode(repeat('00',60),'hex'),1)", issuer, pass.Session.UID, document)
	checkLocal(t, err)
	_, err = service.StartRecovery(ctx, from, pass.Session, walletauth.RecoveryRequest{Kind: walletauth.LostTotp, Attachment: document, Password: in.Password, Token: link("mail.recovery")})
	checkLocal(t, err)
	asked, err := service.ReadRecovery(ctx, pass.Session)
	checkLocal(t, err)
	_, err = worker.Exec(ctx, "UPDATE kyc_attachments SET scan_status='CLEAN',scan_report='test',scanned_at=now() WHERE attachment_id=$1", document)
	checkLocal(t, err)
	// Two people compare it with a passport that was accepted once.
	const passport = "00000000-0000-4000-8000-000000000002"
	_, err = owner.Exec(ctx, strings.NewReplacer("$1", pass.Session.UID, "$2", passport).Replace(`BEGIN; SET LOCAL session_replication_role=replica;
		INSERT INTO kyc_applications(entity_id,application_id,version,uid,applicant_type,schema_version,client_submission_id,content_hmac,content_hmac_key_version,draft_revision,payload_cipher,payload_key_version,owner_count,attachment_count,revision,status)
		 VALUES ('issuer','A0',1,'$1','INDIVIDUAL',1,'S0',sha256('a'),3,1,decode(repeat('00',60),'hex'),3,0,1,2,'APPROVED_INTERNAL');
		INSERT INTO kyc_review_events(entity_id,application_id,version,revision,actor,source,from_status,to_status,request_id,reference,checklist_version,checklist_items) VALUES ('issuer','A0',1,2,'ops-1','OPERATOR','PENDING_INTERNAL','APPROVED_INTERNAL','R0','case-0',1,'nameMatches');
		INSERT INTO kyc_attachments(entity_id,uid,attachment_id,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version,scan_status,scan_report,scanned_at)
		 VALUES ('issuer','$1','$2','passport','image/png',10,sha256('a'),'paper-0',decode(repeat('00',60),'hex'),1,'CLEAN','test',now());
		INSERT INTO kyc_application_attachments(entity_id,application_id,version,uid,attachment_id) VALUES ('issuer','A0',1,'$1','$2'); COMMIT`))
	checkLocal(t, err)
	console := postgres.New(worker)
	console.ReviewWallet(nil, postgres.Reviewing{Views: kyc.StandardViews, Preview: true})
	for i, by := range []string{"ops-1", "ops-2"} {
		decide := walletReviewer(t, owner, console, by, identity.WalletCompliance)
		in := operations.RecoveryDecision{OperationID: "recovery-" + by, RecoveryID: asked.ID, ExpectedVersion: strconv.Itoa(i + 1), Consent: "AGREE", Reason: "documents checked"}
		var closed *operations.Failure
		if err := decide(in); !errors.As(err, &closed) || closed.Code != operations.RecoveryUnseen {
			t.Fatal("open before anybody has seen a document", err)
		}
		// The service may record who looks, and when a page was drawn.
		for n, what := range []string{"'" + document + "',NULL,NULL", "'" + passport + "','A0',1"} {
			request, view := "look-"+by+strconv.Itoa(n), int64(0)
			_, err = owner.Exec(ctx, strings.ReplaceAll("BEGIN; SET LOCAL session_replication_role=replica; INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES ('issuer','BY','ID',1,'WALLET_VIEW_PAPER',repeat('0',64)); COMMIT", "ID", request))
			checkLocal(t, err)
			checkLocal(t, worker.QueryRow(ctx, "INSERT INTO kyc_attachment_views(entity_id,uid,attachment_id,application_id,version,recovery_id,viewer,purpose,request_id,reference,page) VALUES($1,$2,"+what+",$3,$4,'RECOVERY_REVIEW',$5,'case-1',1) RETURNING view_id", issuer, pass.Session.UID, asked.ID, by, request).Scan(&view))
			checkLocal(t, console.PaperShown(ctx, issuer, view, 1))
		}
		checkLocal(t, decide(in))
	}
	_, err = owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES ('issuer','ops-1','read-1',1,'WALLET_VIEW_FIELDS',repeat('0',64)); COMMIT")
	checkLocal(t, err)
	_, err = worker.Exec(ctx, "INSERT INTO kyc_field_views(entity_id,application_id,version,section,viewer,purpose,request_id,reference) VALUES('issuer','A0',1,'NAME','ops-1','RECHECK','read-1','case-1')")
	checkLocal(t, err)

	in.Recovery = false
	pass = enter()
	if s := pass.Session; s.TwoFactor || !s.FundPassword || !s.Verified || s.CooldownUntil.IsZero() {
		t.Fatal("wrong customer")
	}
	_, err = service.ChangeEmail(ctx, from, pass.Session, walletauth.EmailRequest{Password: in.Password, Email: ports.NewSecret("third@example.test")})
	checkLocal(t, err)
	_, err = service.CancelEmailChange(ctx, from, pass.Session)
	checkLocal(t, err)
	for range 2 {
		if _, found, err := outbox.Claim(ctx); found != walletauth.Ended || err != nil {
			t.Fatal("wrote about a change that is over", err)
		}
	}
	session, err := service.SetLocale(ctx, pass.Session, "zh-CN")
	if checkLocal(t, err); session.Locale != "zh-CN" {
		t.Fatal("wrong language")
	}
	changed := ports.NewSecret(rand.Text())
	_, err = service.ChangePassword(ctx, from, pass.Session, walletauth.PasswordChange{Current: in.Password, Next: changed})
	checkLocal(t, err)
	_, err = service.ForgotPassword(ctx, from, next, ports.Secret{})
	checkLocal(t, err)
	in.Password = ports.NewSecret(rand.Text())
	_, err = service.ResetPassword(ctx, from, link("mail.resetPassword"), in.Password)
	checkLocal(t, err)
	_ = enter()
	var ok bool
	if checkLocal(t, worker.QueryRow(ctx, "SELECT count(*)=6 FROM wallet_security_cooldowns WHERE uid=$1", session.UID).Scan(&ok)); !ok {
		t.Fatal("a change without a cooldown")
	}
	return in
}

// The rights of the service are enough to save a payout target, to find it again and
// to delete it. The code is given back for whoever comes next.
func testWalletPayees(t *testing.T, owner, worker *pgxpool.Pool, accounts walletauth.Service, vault *postgres.Vault, who walletauth.Session, fund, code ports.Secret, link func(string) ports.Secret) {
	t.Helper()
	ctx, from := t.Context(), walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	aside := func(sql string) {
		t.Helper()
		_, err := owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; "+strings.ReplaceAll(sql, "$1", who.UID)+"; COMMIT")
		checkLocal(t, err)
	}
	aside(`INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id,status) VALUES('issuer','payer','$1','party1','ACTIVE');
		UPDATE wallet_security_cooldowns SET created_at=created_at-interval '25 hours' WHERE uid='$1'`)
	desk, err := walletPayees(&walletSetup{vault: vault, letters: accounts.Letters, payouts: payees.Checks{Country: func(string) bool { return true }}}, accounts, localCluster{trading: worker})
	checkLocal(t, err)
	in := payees.Request{Number: "payee-1", Label: "mine", Target: payees.Target{Rail: "USD_ABA", Holder: "Ann Example", Bank: "First Example Bank", Number: "00123456789", Code: "021000021"}, FundPassword: fund, Code: code}
	_, err = desk.Mail(ctx, from, who, in.Label, in.Target)
	checkLocal(t, err)
	in.Token = ports.NewSecret("another link")
	if _, err = desk.Add(ctx, from, who, in); !errors.Is(err, walletauth.ErrToken) {
		t.Fatal("saved without the link", err)
	}
	in.Token = link("mail.verifyBeneficiary")
	saved, err := desk.Add(ctx, from, who, in)
	checkLocal(t, err)
	again, err := desk.Add(ctx, from, who, in)
	if checkLocal(t, err); again != saved {
		t.Fatal("saved twice")
	}
	in.Label = "another"
	if _, err = desk.Add(ctx, from, who, in); !errors.Is(err, walletauth.ErrConflict) {
		t.Fatal("two targets under one number", err)
	}
	page, err := desk.List(ctx, who, "", 0)
	if checkLocal(t, err); len(page.Items) != 1 || page.Items[0] != saved {
		t.Fatal("wrong list")
	}
	checkLocal(t, desk.Delete(ctx, from, who, saved.ID))
	if gone, err := desk.Lookup(ctx, who, "payee-1"); err != nil || gone.DeletedAt.IsZero() || gone.Label != "mine" {
		t.Fatal("the number is forgotten", err)
	}
	aside("UPDATE wallet_totp_factors SET last_step=last_step-1 WHERE uid='$1' AND status='ACTIVE'")
}

// So they are to freeze the money of a withdrawal, whether a person has to look or not,
// and to look at an order once more.
func testWalletOrders(t *testing.T, owner, worker *pgxpool.Pool, accounts walletauth.Service, vault *postgres.Vault, who walletauth.Session, fund, code ports.Secret) {
	t.Helper()
	ctx, from := t.Context(), walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	aside := func(sql string) {
		t.Helper()
		_, err := owner.Exec(ctx, "BEGIN; SET LOCAL session_replication_role=replica; "+sql+"; COMMIT")
		checkLocal(t, err)
	}
	again := "UPDATE wallet_totp_factors SET last_step=last_step-1 WHERE uid='" + who.UID + "' AND status='ACTIVE'"
	aside(`INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope,balance) VALUES
		 ('issuer','wallet:payer:pool','CUSTODY','payer','main','USDT','WALLET',100),('issuer','wallet:payer','CLIENT','payer','wallet_available','USDT','WALLET',-100),('issuer','wallet:payer:frozen','CLIENT','payer','wallet_withdraw_frozen','USDT','WALLET',0);
		INSERT INTO withdraw_fee_policies(entity_id,revision,rail,fixed_fee,fee_rate,min_amount,max_amount,proposal_id,requested_by,approved_by) VALUES('issuer',1,'TRC20',1,0,10,50,'made-up','policy-a','policy-b');
		INSERT INTO withdraw_auto_policies(entity_id,currency,version,single_limit,client_day_limit,global_hour_limit,global_day_limit,target_cooldown_hours,proposal_id,requested_by,approved_by) VALUES('issuer','USDT',1,50,100,100,100,24,'made-up','policy-a','policy-b');
		INSERT INTO wallet_controls(entity_id,control,halted,proposal_id,requested_by,approved_by,reason) VALUES('issuer','WITHDRAWAL',false,'made-up','policy-a','policy-b','case 1')`)
	in := &walletSetup{vault: vault, letters: accounts.Letters, payouts: payees.Checks{Country: func(string) bool { return true }, Contracts: map[string]string{"TRC20": "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"}}}
	targets, err := walletPayees(in, accounts, localCluster{trading: worker})
	checkLocal(t, err)
	desk, err := walletWithdrawals(in, accounts, targets, localCluster{trading: worker})
	checkLocal(t, err)
	ask := withdrawals.Request{Number: "order-1", Amount: "20", FeeRevision: 1, Target: payees.Target{Rail: "TRC20", Number: "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"}, Contact: "ann@example.test", FundPassword: fund, Code: code}
	if _, err = desk.Submit(ctx, from, who, ask); !errors.Is(err, withdrawals.ErrHalted) {
		t.Fatal("this program pays nobody yet", err)
	}
	desk.Rails = map[string]bool{"TRC20": true}
	if quote, err := desk.Preview(ctx, who, withdrawals.Ask{Rail: "TRC20", Amount: "20"}); err != nil || quote.Net.String() != "19" {
		t.Fatal("nobody tells what it costs", err)
	}
	first, err := desk.Submit(ctx, from, who, ask)
	if checkLocal(t, err); first.Status != "PENDING_REVIEW" {
		t.Fatal("nobody has verified this target", first.Status)
	}
	// Now it is saved, and somebody has verified it.
	aside("UPDATE wallet_beneficiaries SET saved=true,verified_at=now()-interval '2 days',verified_by='lead' WHERE rail='TRC20';" + again)
	ask.Number, ask.Target = "order-2", payees.Target{}
	checkLocal(t, worker.QueryRow(ctx, "SELECT beneficiary_id FROM wallet_withdrawals WHERE client_withdrawal_id='order-1'").Scan(&ask.Payee))
	second, err := desk.Submit(ctx, from, who, ask)
	if checkLocal(t, err); second.Status != "PENDING_PAYOUT" {
		t.Fatal("within every limit", second.Status)
	}
	if found, err := desk.Lookup(ctx, who, "order-2"); err != nil || found != second {
		t.Fatal("the order is lost", err)
	}
	if found, err := desk.Read(ctx, who, second.ID); err != nil || found != second {
		t.Fatal("the order is lost", err)
	}
	var blocks []string
	checkLocal(t, postgres.New(worker).WithinFacts(ctx, func(f *postgres.Facts) (err error) {
		blocks, err = f.WithdrawalBlocks(ctx, issuer, second.ID, withdrawals.ToSend)
		return err
	}))
	if !slices.Equal(blocks, []string{withdrawals.Halted}) {
		t.Fatal("nobody has opened the payments", blocks)
	}
	var ok bool
	if checkLocal(t, worker.QueryRow(ctx, "SELECT (SELECT array_agg(-balance ORDER BY account_key)='{60,40,-100}' FROM ledger_accounts WHERE owner_key='payer') AND (SELECT sum(amount)=20 FROM withdraw_quota_reservations)").Scan(&ok)); !ok {
		t.Fatal("the money is not frozen")
	}
	aside(again)
}

// Two people publish and one stops, with nothing but the rights of the service. The
// tables have no version before that, which is as good as stopped.
func testWalletPolicies(t *testing.T, owner, worker *pgxpool.Pool) {
	t.Helper()
	console := postgres.New(worker)
	ask, agree, halt := walletReviewer(t, owner, console, "policy-a", identity.WalletPolicies), walletReviewer(t, owner, console, "policy-b", identity.WalletPolicies), walletReviewer(t, owner, console, "duty", identity.WalletStops)
	for i, c := range []struct{ kind, key, content string }{
		{walletpolicy.Limits, "USD", "single_limit=1,client_day_limit=2,global_hour_limit=3,global_day_limit=4,target_cooldown_hours=24,review_single_limit"},
		{walletpolicy.Fees, "USD_SWIFT/OUR", "fixed_fee=1,fee_rate=0.001,min_amount=10,max_amount=20"}, {walletpolicy.Control, "PAYOUT", "halted=false"},
		{walletpolicy.Recon, "WALLET", reconLimits},
	} {
		number := fmt.Sprintf("policy-%d", i)
		checkLocal(t, ask(operations.PolicyProposal{OperationID: number, Kind: c.kind, Key: c.key, ExpectedVersion: "0", Content: policyColumns(c.content), Reason: "case 1"}))
		checkLocal(t, agree(operations.PolicyDecision{OperationID: number + "-yes", ProposalID: number, Consent: "AGREE", Reason: "compared"}))
	}
	checkLocal(t, halt(operations.PolicyStop{OperationID: "halt-1", Kind: walletpolicy.Control, Key: "PAYOUT", Reason: "on duty"}))
	checkLocal(t, halt(operations.PolicyStop{OperationID: "halt-2", Kind: walletpolicy.Limits, Key: "USD", Reason: "on duty"}))
	var ok bool
	if checkLocal(t, worker.QueryRow(t.Context(), `SELECT (SELECT array_agg(halted ORDER BY version)=ARRAY[false,true] FROM wallet_control_events) AND (SELECT count(*)=6 FROM wallet_policy_proposals WHERE status='PUBLISHED')
		AND (SELECT count(*)=2 AND bool_or(single_limit=0) FROM withdraw_auto_policies WHERE currency='USD') AND (SELECT charge_bearer='OUR' FROM withdraw_fee_policies WHERE rail='USD_SWIFT') AND (SELECT window_seconds=3600 AND statement_seconds IS NULL FROM wallet_recon_policies)`).Scan(&ok)); !ok {
		t.Fatal("the policies are missing")
	}
}

const reconLimits = "zone=UTC,window_seconds=3600,statement_seconds,health_seconds,kyt_pending_seconds,confirming_lag_seconds,payout_listed_seconds,cost_listed_seconds,return_listed_seconds,booked_ahead_seconds,platform_unclaimed_seconds"

// policyColumns reads what a policy says. A name alone has no value.
func policyColumns(names string) walletpolicy.Columns {
	out := walletpolicy.Columns{}
	for pair := range strings.SplitSeq(names, ",") {
		name, value, decided := strings.Cut(pair, "=")
		if out[name] = nil; decided {
			out[name] = &value
		}
	}
	return out
}

// walletReviewer signs one of the staff in with the rights of the service.
func walletReviewer(t *testing.T, owner *pgxpool.Pool, console *postgres.Store, name, grant string) func(operations.Command) error {
	t.Helper()
	ctx, r := t.Context(), identity.Request{Organization: issuer, Surface: identity.Operations, Address: "127.0.0.1", RequestID: "staff-" + name}
	rules := identity.Rules{Failures: 3, LoginPerMinute: 60, UserPerSecond: 50, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}
	checks, err := password.New(bytes.Repeat([]byte{10}, 32), 4)
	checkLocal(t, err)
	secret, seed := rand.Text(), bytes.Repeat([]byte{7}, 32)
	c, err := checks.Enroll(issuer, name, secret, seed)
	checkLocal(t, err)
	checkLocal(t, postgres.New(owner).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := f.PutIdentity(ctx, r, "admin", postgres.IdentityChange{Profile: identity.Profile{Organization: issuer, Principal: name, Role: identity.Operator, Grants: []string{grant}}, Enabled: true, Credential: c})
		return err
	}))
	mac := hmac.New(sha256.New, seed)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(time.Now().Unix()/30))) //nolint:gosec // The clock is after 1970.
	sum := mac.Sum(nil)
	code := fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[31]%16:])&0x7fffffff%1000000)
	ticket, err := authn.Service{Repository: console, Verifier: checks, Rules: rules}.Login(ctx, r, name, secret, code)
	checkLocal(t, err)
	return func(c operations.Command) error {
		_, err := console.RunOperations(ctx, r, rules, ticket, operations.Request{Command: c})
		return err
	}
}

// walletCode is RFC 6238 written once more, against the seed that was shown.
func walletCode(t *testing.T, seed ports.Secret, at time.Time) ports.Secret {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(seed.Reveal())
	checkLocal(t, err)
	mac := hmac.New(sha1.New, key)
	checkLocal(t, binary.Write(mac, binary.BigEndian, at.Unix()/30))
	sum := mac.Sum(nil)
	return ports.NewSecret(fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1000000))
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
	unnamed(t, owner, func() error { return post("WALLET_DEPOSIT", "after", "wallet:vault", "wallet:client", "100") })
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

// The books of the customers and of the desk before there were conversions. The
// institutional movement leaves one open lot. No deposit explains the money of the customer.
const convertUpgradeSeed = "ALTER TABLE journals DISABLE TRIGGER journals_wallet_deposit;" + walletTablesSeed + `
	SET CONSTRAINTS ALL IMMEDIATE;
	ALTER TABLE journals ENABLE TRIGGER journals_wallet_deposit;
	SET CONSTRAINTS ALL DEFERRED;
	INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES
	 ('issuer','wallet:client','CLIENT','w1','wallet_available','USD','WALLET'),
	 ('issuer','wallet:stock','TRADING','issuer','wallet_inventory','USDT','WALLET'),('issuer','wallet:stock','TRADING','issuer','wallet_inventory','USD','WALLET'),
	 ('issuer','wallet:margin','FEE','issuer','convert_fee_revenue','USD','WALLET');
	INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac,email_hmac_key_version,email_masked,locale,login_revision)
	 VALUES('issuer','u1',decode(repeat('00',40),'hex'),1,sha256('mail'),1,'x***@mail.test','en-US',1);
	INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
	 VALUES('issuer','u1',1,'ARGON2ID',19456,2,1,sha256('salt'),sha256('hash'));
	INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1');
	UPDATE wallet_accounts SET status='ACTIVE';
	INSERT INTO execution_locks VALUES('issuer');
	INSERT INTO execution_controls VALUES('issuer',1,'start','manager','','session-1',false,0,ARRAY['spot-1']);
	INSERT INTO risk_books(entity_id) VALUES('issuer');
	INSERT INTO position_heads(entity_id,instrument) VALUES('issuer','USDT/USD');
	WITH e AS (INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','CLIENT','before',1000,'{}') RETURNING id)
	 INSERT INTO risk_legs SELECT 'issuer','USDT/USD',1,e.id,-30,1,30,0,'',0,0,0,-30,1,30,0 FROM e;
	UPDATE position_heads SET revision=1,net=-30,average=1,open_cost=30;`

// Upgrade a ledger with customers and an open position, then convert, close a
// reconciliation and report a channel with nothing but the worker's rights.
func testWalletConvertUpgrade(t *testing.T) {
	ctx := t.Context()
	owner, worker := upgradeCluster(t, "00042_wallet_convert.sql", convertUpgradeSeed)
	check := func(condition string) {
		t.Helper()
		var ok bool
		checkLocal(t, worker.QueryRow(ctx, "SELECT "+condition).Scan(&ok))
		if !ok {
			t.Fatal("assertion failed:", condition)
		}
	}
	check(`lpmm_check_schema() AND (SELECT count(*)=2 FROM journals) AND (SELECT status='ACTIVE' FROM wallet_accounts)
		AND (SELECT kind='CLIENT' FROM risk_events) AND (SELECT net=-30 AND lot_count=1 FROM position_heads) AND (SELECT quantity=30 AND revision=1 FROM position_lots)`)
	run := func(sql string) {
		t.Helper()
		checkLocal(t, pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }))
	}
	// A service cannot publish terms, so nothing that is deployed starts conversions.
	terms := `INSERT INTO wallet_convert_policies(entity_id,pair,side,version,pricing_mode,spread_rate,fee_rate,min_from,max_from,market_venue,market_pair,max_deviation_bps,min_sources,price_scale,quote_ttl_ms,price_max_age_ms,inventory_limit,warn_rate,enabled,changed_by,reason)
		 VALUES('issuer','USDT/USD','SELL',1,'ANCHORED_FIXED',0,0.1,1,100,'` + feed().Venue + `','BTC/USDT',50,2,5,60000,65000,20,0.5,true,'admin','start')`
	var refused *pgconn.PgError
	if _, err := worker.Exec(ctx, terms); !errors.As(err, &refused) || refused.Code != "42501" {
		t.Fatal("a service published terms for conversions", err)
	}
	store := postgres.New(worker)
	checkLocal(t, postgres.New(owner).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := f.PutSource(ctx, feed(), market.Policy{Enabled: true, Hours: catalog.Calendar{Always: true}, TTL: market.BookTTL, MaxLevels: 5}, 0, "admin")
		return err
	}))
	session, err := store.OpenFeed(ctx, feed())
	checkLocal(t, err)
	_, err = owner.Exec(ctx, terms)
	checkLocal(t, err)
	// The worker writes the market, and the fence moves with its rights.
	book := snapshotOf("testnet", session, quietBook(uint64(session), 1))
	book.Peg = market.Peg{Bid: fixed("1"), Ask: fixed("1"), At: book.At, Until: book.At.Add(market.PegTTL), Version: 1, Sources: "bitstamp,kraken"}
	checkLocal(t, store.PublishBook(ctx, book))
	check("(SELECT array_agg(reason||open ORDER BY version)=ARRAY['POLICYfalse','RESTOREDtrue'] FROM wallet_convert_fences)")
	run(`INSERT INTO wallet_convert_quotes(entity_id,quote_id,wallet_account_id,pair,side,policy_version,halt_version,fence_version,market_generation,market_sequence,price_source,price_version,price_observed_at,reference_price,rate,from_amount,fee_amount,to_amount)
		 SELECT 'issuer','q1','w1','USDT/USD','SELL',1,1,fence_version,market_generation,market_sequence,'peg:bitstamp/kraken','1.1',clock_timestamp(),1,1,50,5,45 FROM wallet_convert_states`)
	value, err := amount.ParseSigned("-45", 2)
	checkLocal(t, err)
	key := risk.Key{Entity: "issuer", Instrument: "USDT/USD"}
	move := risk.Conversion{Key: key, Order: "C1", Quantity: fixed("50"), Value: value, Price: fixed("1"), At: time.Now().Truncate(time.Microsecond),
		Window: risk.Window{Key: key, Revision: 1, LongWait: time.Second, ShortWait: time.Second}}
	convert := func(order string) error {
		return pgx.BeginFunc(ctx, worker, func(tx pgx.Tx) error {
			err := postgres.New(joined{tx}).WithinFacts(ctx, func(f *postgres.Facts) error {
				if _, err := f.Post(ctx, postgres.Journal{Entity: "issuer", Kind: "WALLET_CONVERT", Reference: "C1", Purpose: "convert", Actor: "operator", Lines: []postgres.Entry{
					{Account: "wallet:client", Currency: "USDT", Side: "D", Amount: "50"}, {Account: "wallet:stock", Currency: "USDT", Side: "C", Amount: "50"},
					{Account: "wallet:stock", Currency: "USD", Side: "D", Amount: "50"}, {Account: "wallet:client", Currency: "USD", Side: "C", Amount: "45"},
					{Account: "wallet:margin", Currency: "USD", Side: "C", Amount: "5"}}}); err != nil {
					return err
				}
				_, err := f.ApplyConversion(ctx, move)
				return err
			})
			if err == nil {
				_, err = tx.Exec(ctx, order)
			}
			return err
		})
	}
	if err := convert("SELECT 1"); !errors.As(err, &refused) || refused.Code != "LP016" {
		t.Fatal("money moved without an order", err)
	}
	checkLocal(t, convert(`INSERT INTO wallet_convert_orders(entity_id,order_id,wallet_account_id,client_order_id,intent_hmac,intent_hmac_key_version,quote_id,pair,side,from_amount,fee_amount,to_amount,journal_id,risk_event_id)
		SELECT 'issuer','C1','w1','c1',sha256('intent'),1,'q1','USDT/USD','SELL',50,5,45,j.id,e.id FROM journals j,risk_events e WHERE j.reference='C1' AND e.reference='C1'`))
	check(`(SELECT net=20 AND state=2 FROM wallet_convert_usage('issuer')) AND (SELECT own=0 AND total=20 FROM total_exposure('issuer'))`)
	check(`(SELECT net=20 AND lot_count=1 FROM position_heads) AND (SELECT quantity=20 AND revision=2 FROM position_lots) AND (SELECT consumed_by='C1' FROM wallet_convert_quotes)
		AND (SELECT array_agg(balance::text ORDER BY account_key,currency)=ARRAY['-45','-30','-5','50','-50'] FROM ledger_accounts WHERE business_scope='WALLET' AND account_key<>'wallet:vault')`)
	for _, sql := range []string{
		"INSERT INTO position_lots SELECT * FROM position_lots", "UPDATE position_lots SET quantity=1", "DELETE FROM position_lots",
		"UPDATE wallet_convert_orders SET to_amount=1", "DELETE FROM wallet_convert_orders", "UPDATE wallet_convert_quotes SET expires_at=now()",
		"UPDATE wallet_convert_policies SET enabled=false", "UPDATE wallet_convert_fences SET open=true", "UPDATE wallet_convert_states SET side='BUY'", "DELETE FROM wallet_convert_states", "UPDATE wallet_recon_runs SET cut_at=now()", "UPDATE wallet_recon_items SET state='MATCHED'", "UPDATE channel_day_cuts SET cut_no=1", "UPDATE channel_balance_snapshots SET posted=1",
	} {
		_, err := worker.Exec(ctx, sql)
		if !errors.As(err, &refused) || refused.Code != "42501" {
			t.Errorf("want a permission denial for %s, got %v", sql, err)
		}
	}
	run(`INSERT INTO channel_registrations(entity_id,request,kind,content,requested_by) VALUES('issuer','r1','channel_accounts','{"provider":"sim","environment":"SIMULATED","provider_account":"va-1","reference":"case-1"}','admin');
		UPDATE channel_registrations SET status='APPROVED',decided_by='lead',decided_at=now(),decision_request='r2';
		INSERT INTO channel_accounts(entity_id,provider,environment,provider_account,reference,registration,requested_by,approved_by) VALUES('issuer','sim','SIMULATED','va-1','case-1','r1','admin','lead')`)
	console := postgres.New(worker)
	ask, agree := walletReviewer(t, owner, console, "policy-a", identity.WalletPolicies), walletReviewer(t, owner, console, "policy-b", identity.WalletPolicies)
	checkLocal(t, ask(operations.PolicyProposal{OperationID: "recon-1", Kind: walletpolicy.Recon, Key: "WALLET", ExpectedVersion: "0", Content: policyColumns(reconLimits), Reason: "case 1"}))
	checkLocal(t, agree(operations.PolicyDecision{OperationID: "recon-1-yes", ProposalID: "recon-1", Consent: "AGREE", Reason: "compared"}))
	run(`WITH s AS (INSERT INTO channel_balance_snapshots(entity_id,source,environment,provider,provider_account,currency,posted,cut_no,source_reference,observed_at) VALUES('issuer','BANK','SIMULATED','sim','va-1','USD',10,1,'stmt-1',now()) RETURNING *)
		INSERT INTO channel_balance_heads(entity_id,environment,provider,provider_account,currency,snapshot_id,cut_no,as_of) SELECT entity_id,environment,provider,provider_account,currency,snapshot_id,cut_no,observed_at FROM s`)
	run(`UPDATE channel_balance_heads SET cut_no=2,as_of=now()`)
	run(`SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;
		INSERT INTO wallet_recon_runs(entity_id,business_day,check_code,version,phase,environment,zone,cut_at,policy_version,result,compared,differences,missing,unbooked,items,debts,digest,started_by)
		 SELECT 'issuer',(now() AT TIME ZONE 'UTC')::date,v.*,encode(sha256('x'),'hex'),'job-1' FROM (VALUES ('RECON-W1',1,'INTRADAY','SIMULATED','UTC',now(),1,'MISSING_EXTERNAL',0,0,1,0,1,0),
		  ('RECON-W2',1,'INTRADAY','SIMULATED','UTC',now(),1,'NOT_CONFIGURED',0,0,0,0,0,0),('RECON-W3',1,'INTRADAY','SIMULATED','UTC',now(),1,'MISSING_EXTERNAL',0,0,2,0,2,1)) v;
		INSERT INTO wallet_recon_items(entity_id,business_day,check_code,version,item_no,level,kind,environment,provider,provider_account,currency,book,state,reason,snapshot_id,cut_no,as_of)
		 SELECT entity_id,(now() AT TIME ZONE 'UTC')::date,v.*,environment,provider,provider_account,currency,10,'MISSING','STALE',snapshot_id,cut_no,as_of
		 FROM channel_balance_current,(VALUES ('RECON-W1',1,1,'ACCOUNT',NULL),('RECON-W3',1,1,'INDICATOR','EXISTENCE')) v;
		INSERT INTO wallet_recon_items(entity_id,business_day,check_code,version,item_no,level,kind,currency,book,state,reason) VALUES('issuer',(now() AT TIME ZONE 'UTC')::date,'RECON-W3',1,2,'INDICATOR','COVERAGE','USD',10,'MISSING','POOL_RESULT');
		INSERT INTO wallet_recon_debts(entity_id,business_day,check_code,version,kind,currency,amount,customers,booked) VALUES('issuer',(now() AT TIME ZONE 'UTC')::date,'RECON-W3',1,'OVERPAID','USD',1,1,false);
		INSERT INTO wallet_recon_heads(entity_id,business_day,check_code,phase,version,digest) SELECT entity_id,business_day,check_code,phase,version,digest FROM wallet_recon_runs`)
	run("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;UPDATE wallet_recon_heads SET confirmed_at=now()")
	run(`INSERT INTO channel_health(entity_id,provider,environment,channel,status) VALUES('issuer','sim','SIMULATED','BANK','ONLINE')`)
	run(`UPDATE channel_health SET status='DISCONNECTED',error_code='TIMEOUT'`)
	check(`(SELECT count(*)=3 AND bool_and(confirmed_at>cut_at) FROM wallet_recon_current) AND (SELECT posted=10 AND prior_cut_no=1 FROM channel_balance_current)
		AND (SELECT count(*)>1 AND count(*)=(SELECT count(*) FROM journals WHERE left(event_kind,7)='WALLET_') FROM wallet_recon_journals)
		AND (SELECT count(*)=0 FROM wallet_recon_days) AND (SELECT count(*)=0 FROM wallet_recon_bases) AND (SELECT count(*)=0 FROM wallet_recon_unexplained) AND (SELECT last_success_at<checked_at FROM channel_health)
		AND (SELECT count(*)=0 FROM wallet_held_funds) AND lpmm_check_schema()`)
	// A slow commit moves the fence with the worker's rights as well.
	_, err = owner.Exec(ctx, `CREATE FUNCTION slow_book() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.45); RETURN NULL; END $$;
		CREATE CONSTRAINT TRIGGER zz_slow AFTER INSERT OR UPDATE ON market_books DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION slow_book()`)
	checkLocal(t, err)
	next := snapshotOf("testnet", session, quietBook(uint64(session), 2))
	next.Peg = market.Peg{Bid: fixed("1"), Ask: fixed("1"), At: next.At, Until: next.At.Add(market.PegTTL), Version: 2, Sources: "bitstamp,kraken"}
	checkLocal(t, store.PublishBook(ctx, next))
	check("(SELECT reason='LATE' AND open AND market_sequence=2 FROM wallet_convert_fences ORDER BY version DESC LIMIT 1) AND current_user='lpmm_app'")
	_, err = owner.Exec(ctx, "DROP TRIGGER zz_slow ON market_books;DROP FUNCTION slow_book()")
	checkLocal(t, err)
	testMarketBusy(t, owner, worker)
	testMarketHeld(t, owner, worker)
}

// The exchange pushes a new book five times a second over a real socket. Somebody
// holds what the market waits for, each time for longer than an observation counts.
// The reader is the one of the testnet, with its own limit. Neither the generation
// nor the hedges that run beside it may end.
func testMarketHeld(t *testing.T, owner, worker *pgxpool.Pool) {
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for n := 1; ; n++ {
			if conn.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"stream":"btcusdt@depth5","data":{"lastUpdateId":%d,"bids":[["88.%06d","1"]],"asks":[["99","2"]]}}`, n, n)) != nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}))
	defer exchange.Close()
	grant := filepath.Join(t.TempDir(), "grant.json")
	checkLocal(t, os.WriteFile(grant, fmt.Appendf(nil, `{"Environment":"BINANCE_SPOT_TESTNET","APIKey":%q,"APISecret":%q,"Batch":"drill","MaxUSDT":"1","UID":1,"ExpiresAt":"2000-01-01T00:00:00Z","AllowOrders":false}`,
		strings.Repeat("a", 64), strings.Repeat("b", 64)), 0600))
	client, err := cex.NewSpotTestnet(grant)
	checkLocal(t, err)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, exchange.Listener.Addr().String())
	}
	store := postgres.New(worker)
	r := persistentService{localSites: &localSites{source: localStore{store}}, mode: "testnet", sandbox: newFixture()}
	session, err := store.OpenFeed(t.Context(), feed())
	checkLocal(t, err)
	stored := func() (out [2]int64) {
		t.Helper()
		checkLocal(t, owner.QueryRow(t.Context(), "SELECT generation,sequence_no FROM market_heads WHERE pair='BTC/USDT'").Scan(&out[0], &out[1]))
		return out
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hedging, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- r.streamBooks(ctx, session, func(ctx context.Context) error { close(hedging); <-ctx.Done(); return nil },
			func(ctx context.Context, _ string, id uint64, send func(venue.Book) error) error {
				return client.DepthOver(ctx, dial, silentExchange{}, id, send)
			}, nil)
	}()
	running := func(when string) {
		t.Helper()
		select {
		case err := <-ended:
			t.Fatal("the market and the hedges ended", when, err)
		default:
		}
	}
	select {
	case <-hedging:
	case err := <-ended:
		t.Fatal("nothing was published", err)
	}
	for _, lock := range []string{"SELECT FROM wallet_convert_states FOR UPDATE", "SELECT FROM market_heads WHERE pair='BTC/USDT' FOR UPDATE"} {
		tx, err := owner.Begin(ctx)
		checkLocal(t, err)
		_, err = tx.Exec(ctx, lock)
		checkLocal(t, err)
		before := stored()
		time.Sleep(5 * time.Second)
		running(lock)
		if stored() != before {
			t.Error("stored behind a lock", lock, before, stored())
		}
		checkLocal(t, tx.Rollback(ctx))
		for end := time.Now().Add(3 * time.Second); stored()[1] < before[1]+3; time.Sleep(20 * time.Millisecond) {
			if running(lock); time.Now().After(end) {
				t.Fatal("the market did not go on", lock, before, stored())
			}
		}
		if stored()[0] != session {
			t.Error("another generation", lock, session, stored())
		}
	}
	// The end may come while a book is being written or committed. No other failure is taken for it.
	cancel()
	if err := <-ended; !errors.Is(err, errDepthDisconnected) && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// silentExchange never answers a question, so only the socket brings books.
type silentExchange struct{}

func (silentExchange) RoundTrip(*http.Request) (*http.Response, error) { return nil, errStep }

// Somebody keeps a lock for longer than the worker waits. That book is lost as a whole,
// and the worker goes on with the next one.
func testMarketBusy(t *testing.T, owner, worker *pgxpool.Pool) {
	store := postgres.New(worker)
	r := persistentService{localSites: &localSites{source: localStore{store}}, mode: "testnet", sandbox: newFixture()}
	stored := func() (out [2]int64) {
		t.Helper()
		checkLocal(t, owner.QueryRow(t.Context(), "SELECT h.sequence_no,b.sequence_no FROM market_heads h LEFT JOIN market_books b USING(venue,pair,generation) WHERE h.pair='BTC/USDT'").Scan(&out[0], &out[1]))
		return out
	}
	session, err := store.OpenFeed(t.Context(), feed())
	checkLocal(t, err)
	started := make(chan struct{}, 1)
	read := func(ctx context.Context, _ string, id uint64, send func(venue.Book) error) error {
		if err := send(quietBook(id, 1)); err != nil {
			return err
		}
		for i, lock := range []string{"SELECT FROM market_heads WHERE pair='BTC/USDT' FOR UPDATE", "SELECT FROM wallet_convert_states FOR UPDATE"} {
			tx, err := owner.Begin(ctx)
			if err == nil {
				_, err = tx.Exec(ctx, lock)
			}
			if err != nil {
				return err
			}
			held, before := time.Now(), stored()
			err = send(quietBook(id, 1))
			if waited := time.Since(held); err != nil || waited < time.Second || waited > 2*time.Second || stored() != before {
				t.Error("a book that could not be stored", lock, waited, before, stored(), err)
			}
			checkLocal(t, tx.Rollback(ctx))
			if err = send(quietBook(id, 1)); err != nil {
				return err
			}
			if want := int64(2*i + 3); stored() != [2]int64{want, want} {
				t.Error("the next book is missing", lock, stored(), want)
			}
		}
		return errStep
	}
	err = r.streamBooks(t.Context(), session, func(ctx context.Context) error { started <- struct{}{}; <-ctx.Done(); return nil }, read, nil)
	if !errors.Is(err, errStep) || len(started) != 1 {
		t.Fatal("the worker ended early", err)
	}
}

// The store joins the transaction of the caller.
type joined struct{ pgx.Tx }

func (j joined) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) { return j.Begin(ctx) }

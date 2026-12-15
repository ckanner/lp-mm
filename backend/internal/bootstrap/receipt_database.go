package bootstrap

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/app/receipts"
)

// Local-only importer. No API or worker uses this role. Never grant
// lpmm_app permission to mint a trusted observation or change its policy.
// The Unix socket belongs to one developer: this is process separation,
// not OS-level separation of production identities.
const receiptMaintenance = `
 DO $setup$
 BEGIN
   IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='lpmm_receipt') THEN
     CREATE ROLE lpmm_receipt LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS;
   END IF;
 END $setup$;
 CREATE TABLE IF NOT EXISTS public.lpmm_receipt_policy (
    singleton boolean PRIMARY KEY CHECK(singleton), instance text NOT NULL CHECK(instance ~ '^[a-f0-9]{64}$'),
    policy bytea NOT NULL CHECK(octet_length(policy) BETWEEN 1 AND 4096));
 CREATE TABLE IF NOT EXISTS public.lpmm_receipt_imports (
    digest text PRIMARY KEY CHECK(digest ~ '^[a-f0-9]{64}$'), proof text UNIQUE NOT NULL,
    policy text NOT NULL CHECK(policy ~ '^[a-f0-9]{64}$'), observed timestamptz NOT NULL DEFAULT clock_timestamp());
 CREATE TABLE IF NOT EXISTS public.lpmm_receipt_events (
    occurred timestamptz NOT NULL DEFAULT clock_timestamp(),
    digest text NOT NULL CHECK(digest ~ '^[a-f0-9]{64}$'),
    result text NOT NULL CHECK(result IN ('IMPORTED','REPLAY','REJECTED','AUTHORIZED','DISABLED')));
 REVOKE ALL ON lpmm_receipt_policy,lpmm_receipt_imports,lpmm_receipt_events FROM lpmm_app;
 REVOKE INSERT,UPDATE ON ops_cash_proofs,ops_movement_proofs FROM lpmm_app;
 GRANT UPDATE(entity_id) ON ops_movement_proofs,ops_cash_proofs TO lpmm_app;
 GRANT USAGE ON SCHEMA public TO lpmm_receipt;
 GRANT EXECUTE ON FUNCTION public.lpmm_check_schema() TO lpmm_receipt;
 GRANT SELECT ON lpmm_runtime_versions,lpmm_receipt_policy,lpmm_receipt_imports TO lpmm_receipt;
 GRANT UPDATE(singleton) ON lpmm_receipt_policy TO lpmm_receipt;
 GRANT INSERT ON lpmm_receipt_imports,lpmm_receipt_events,ops_movement_proof_roles TO lpmm_receipt;
 GRANT SELECT,INSERT ON ops_movement_proofs,ops_cash_proofs,ops_payment_aliases TO lpmm_receipt;
 GRANT SELECT(entity_id,id,kind,provider,account_alias,active,revision,created_at) ON registry_externals TO lpmm_receipt;
 GRANT SELECT(entity_id,external_id,account_key,currency,role) ON registry_bindings TO lpmm_receipt;
 GRANT SELECT(entity_id,kind,code,channel_type,active) ON registry_codes TO lpmm_receipt;
 GRANT SELECT(entity_id,account_key,category,owner_key,subaccount,currency,registry_active) ON ledger_accounts TO lpmm_receipt;
 GRANT SELECT(entity_id,id,owner_kind,party,currency,network,channel,target_ref,active,revision,created_at) ON registry_recipients TO lpmm_receipt;
 GRANT SELECT(entity_id,principal) ON access_users TO lpmm_receipt;
 GRANT SELECT(entity_id,institution_id,asset,policy) ON budget_heads TO lpmm_receipt;
 GRANT SELECT,UPDATE(entity_id) ON registry_guards TO lpmm_receipt;
` + receiptReconciliation

const receiptTarget = `SELECT current_database()='postgres' AND current_setting('server_version_num')='190000'
 AND inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
 AND current_setting('lpmm.runtime',true)=$1 AND current_user=$2
 AND public.lpmm_check_schema() AND NOT pg_is_in_recovery()`

const receiptPolicy = `SELECT instance,policy FROM public.lpmm_receipt_policy WHERE singleton FOR SHARE`
const receiptActivate = `INSERT INTO public.lpmm_receipt_policy(singleton,instance,policy) VALUES(true,$1,$2)
 ON CONFLICT(singleton) DO UPDATE SET instance=excluded.instance,policy=excluded.policy`
const receiptDeactivate = `DELETE FROM public.lpmm_receipt_policy WHERE singleton`
const receiptTrace = `INSERT INTO public.lpmm_receipt_events(digest,result) VALUES($1,$2)`
const receiptRecord = `INSERT INTO public.lpmm_receipt_imports(digest,proof,policy) VALUES($1,$2,$3)
 ON CONFLICT DO NOTHING`
const receiptFind = `SELECT proof FROM public.lpmm_receipt_imports WHERE digest=$1`

// An empty policy has no row to lock. Serialize writers in a separate
// statement so a waiting DELETE uses a fresh READ COMMITTED snapshot.
const receiptWriter = "LOCK TABLE public.lpmm_receipt_policy IN SHARE ROW EXCLUSIVE MODE"
const receiptSerial = "SELECT pg_advisory_xact_lock(hashtextextended($1, 936407))"
const receiptGuard = "SAVEPOINT lpmm_import"
const receiptUndo = "ROLLBACK TO SAVEPOINT lpmm_import"

type receiptFacts interface {
	ClockUS(context.Context) (int64, error)
	ImportReceipt(context.Context, mv.Verification) (postgres.Result, error)
	LookupReceipt(context.Context, string, string, string) (bool, error)
}

// The inner savepoint holds the checked evidence and its immutable receipt.
// A definite refusal rolls both back before recording a redacted rejection.
func (j *receiptJob) process(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, receiptSerial, j.digest); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, receiptGuard); err != nil {
		return err
	}
	store := postgres.New(runtimeSeedTx{tx})
	err := store.WithinFacts(ctx, func(f *postgres.Facts) error {
		if j.action != "receipt-import" {
			return j.lookup(ctx, tx, f)
		}
		return j.apply(ctx, tx, f)
	})
	if err == nil || j.action != "receipt-import" || errors.Is(err, postgres.ErrCommitUnknown) {
		return err
	}
	// Do not rely on an implicit rollback or commit a rejection alongside
	// partially written evidence, even if inner savepoint cleanup failed.
	if _, err = tx.Exec(ctx, receiptUndo); err != nil {
		return err
	}
	j.status = "REJECTED"
	_, err = tx.Exec(ctx, receiptTrace, j.digest, j.status)
	return err
}

func (j *receiptJob) lookup(ctx context.Context, tx pgx.Tx, f receiptFacts) error {
	var proof string
	err := tx.QueryRow(ctx, receiptFind, j.digest).Scan(&proof)
	if errors.Is(err, pgx.ErrNoRows) {
		j.status = "NOT_FOUND"
		return nil
	}
	if err != nil {
		return err
	}
	ok, e := f.LookupReceipt(ctx, issuer, "receipt-source", proof)
	if e != nil || !ok {
		return errReceipt
	}
	if j.action == "receipt-reconcile" {
		return j.reconcile(ctx, tx)
	}
	j.status = "RECORDED"
	return nil
}

func (j *receiptJob) apply(ctx context.Context, tx pgx.Tx, f receiptFacts) error {
	var policy []byte
	var instance string
	if err := tx.QueryRow(ctx, receiptPolicy).Scan(&instance, &policy); err != nil {
		return err
	}
	us, err := f.ClockUS(ctx)
	if err != nil {
		return err
	}
	v, err := receipts.Verify(policy, j.raw, instance, time.UnixMicro(us))
	if err != nil || v.Entity != issuer {
		return errReceipt
	}
	proof := v.Legs[0].Leg.Proof
	tag, err := tx.Exec(ctx, receiptRecord, j.digest, proof, keyDigest(policy))
	if err != nil {
		return err
	}
	state := "IMPORTED"
	if tag.RowsAffected() == 0 {
		if j.lookup(ctx, tx, f) != nil || j.status != "RECORDED" {
			return errReceipt
		}
		state = "REPLAY"
	}
	if _, err = tx.Exec(ctx, receiptTrace, j.digest, state); err != nil {
		return err
	}
	if state == "IMPORTED" {
		result, err := f.ImportReceipt(ctx, v)
		if err != nil || result.Replay {
			return errReceipt
		}
	}
	after, err := f.ClockUS(ctx)
	if err != nil || after < us || receipts.Check(policy, instance, time.UnixMicro(after)) != nil {
		return errReceipt
	}
	j.status = state
	return nil
}

package bootstrap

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
 GRANT SELECT(entity_id,principal) ON access_users TO lpmm_receipt;
 GRANT SELECT(entity_id,institution_id,asset,policy) ON budget_heads TO lpmm_receipt;
 GRANT SELECT,UPDATE(entity_id) ON registry_guards TO lpmm_receipt;
`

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

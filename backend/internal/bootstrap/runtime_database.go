package bootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/db"
	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

var embeddedMigrations = sync.OnceValues(db.Migrations)

const runtimeIdentity = `SELECT current_database()='postgres' AND current_setting('server_version_num')='190000'
 AND current_setting('lpmm.runtime',true) LIKE '/%'
 AND CASE WHEN $2::bool THEN current_setting('data_directory')=current_setting('lpmm.runtime',true)||'/data' ELSE true END
 AND current_user = CASE WHEN $2::bool THEN 'lpmm_test' ELSE 'lpmm_app' END
 AND CASE WHEN $3::bool THEN inet_server_addr() IS NOT NULL AND EXISTS(SELECT FROM pg_stat_ssl WHERE pid=pg_backend_pid() AND ssl)
 ELSE inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
  AND current_setting('lpmm.runtime',true)=$1 AND CASE WHEN $2::bool THEN current_setting('unix_socket_directories')=$1 ELSE true END END,
 to_regclass('public.lpmm_runtime_versions') IS NOT NULL`

const emptyRuntimeDB = `SELECT NOT EXISTS (SELECT FROM pg_database WHERE datname NOT IN ('postgres','template0','template1'))
 AND NOT EXISTS(SELECT FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname NOT IN ('public','information_schema'))
 AND NOT EXISTS(SELECT FROM pg_depend WHERE refclassid='pg_namespace'::regclass AND refobjid='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname<>current_user AND (rolcanlogin OR rolname !~ '^pg_'))`

const runtimeInstall = `
 CREATE ROLE lpmm_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
 CREATE TABLE lpmm_runtime_versions(version integer PRIMARY KEY, name text NOT NULL, digest text NOT NULL);
 CREATE TABLE lpmm_runtime_seed(singleton boolean PRIMARY KEY CHECK(singleton), keys_hash text NOT NULL, users_hash text NOT NULL);
 CREATE TABLE lpmm_runtime_signals(name text PRIMARY KEY,observed timestamptz NOT NULL,state text NOT NULL,pending boolean NOT NULL);`

// The service role cannot run DDL, rewrite the migration history or
// directly update account balances or FIFO rows. The corresponding triggers
// apply those deltas. Row locking needs UPDATE on at least one column.
const runtimeGrant = `
 REVOKE CREATE ON SCHEMA public FROM PUBLIC;
 GRANT USAGE ON SCHEMA public TO lpmm_app;
 GRANT SELECT,INSERT,UPDATE ON ALL TABLES IN SCHEMA public TO lpmm_app;
 GRANT DELETE ON access_sessions TO lpmm_app;
 GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA public TO lpmm_app;
 REVOKE INSERT,UPDATE ON lpmm_runtime_versions,lpmm_runtime_seed FROM lpmm_app;
 REVOKE INSERT,UPDATE ON public.position_lots FROM lpmm_app;
 REVOKE UPDATE ON ledger_accounts FROM lpmm_app;
 REVOKE TEMPORARY ON DATABASE postgres FROM PUBLIC,lpmm_app;` + walletGrant + `
 ALTER FUNCTION check_and_post_journal() SET search_path = pg_catalog,public,pg_temp;
 ALTER FUNCTION check_and_post_journal() SECURITY DEFINER;
 REVOKE EXECUTE ON FUNCTION check_and_post_journal() FROM PUBLIC;
 CREATE OR REPLACE FUNCTION public.lpmm_check_schema() RETURNS boolean LANGUAGE sql STABLE
 SECURITY DEFINER SET search_path=pg_catalog,public,pg_temp AS $schema$ ` + localSchema + `
 AND has_table_privilege('lpmm_app','public.position_lots','SELECT')
 AND NOT has_any_column_privilege('lpmm_app','public.position_lots','INSERT,UPDATE')
 AND NOT has_table_privilege('lpmm_app','public.position_lots','DELETE,TRUNCATE')
 AND NOT has_function_privilege('lpmm_app','public.project_position_lots()','EXECUTE')
 AND NOT has_function_privilege('lpmm_app','public.replay_position_lots()','EXECUTE')
 AND NOT has_function_privilege('lpmm_app','public.advance_position_lots(public.risk_legs,bigint,numeric,bigint,numeric)','EXECUTE')` + walletPrivileges + `
 AND current_setting('data_directory')=current_setting('lpmm.runtime',true)||'/data'
 AND CASE WHEN inet_server_addr() IS NULL THEN current_setting('unix_socket_directories')=current_setting('lpmm.runtime',true) ELSE true END $schema$;
 REVOKE EXECUTE ON FUNCTION public.lpmm_check_schema() FROM PUBLIC;
 GRANT EXECUTE ON FUNCTION public.lpmm_check_schema() TO lpmm_app;`

// Customer identity, KYC, channel and cash records. The service role appends
// to all of them and changes only the columns named here, which are the ones
// their triggers let move, digests and sealed values only to a later key that the
// owner has registered. It reads that register and never writes it. Nor does it
// publish terms for conversions, and without terms there is no quote and no
// order: a release cannot start them by itself. The numbers of requests are written by
// a trigger only, with the rights of the owner. Nobody but
// the owner deletes, and no other login role, the receipt importer included,
// reads any of them. No service role makes
// temporary tables: with its own table and trigger it could call the functions
// that write protected history.
const walletGrant = `
 REVOKE INSERT,UPDATE ON wallet_key_versions FROM lpmm_app;
 REVOKE INSERT ON wallet_convert_policies FROM lpmm_app;
 REVOKE INSERT ON channel_requests FROM lpmm_app;
 ALTER FUNCTION channel_request() SECURITY DEFINER;
 REVOKE UPDATE ON
  wallet_rekeys,wallet_users,wallet_login_credentials,wallet_fund_passwords,wallet_totp_factors,wallet_email_tokens,wallet_email_changes,
  wallet_sessions,wallet_devices,wallet_security_cooldowns,wallet_security_events,wallet_login_guards,wallet_recoveries,wallet_recovery_lapses,wallet_mail_outbox,
  kyc_drafts,kyc_applications,kyc_beneficial_owners,kyc_attachments,kyc_application_attachments,kyc_paired_reviews,kyc_review_events,
  kyc_attachment_views,kyc_field_views,wallet_accounts,wallet_provisioning_steps,wallet_virtual_accounts,wallet_crypto_addresses,
  wallet_beneficiaries,channel_webhook_events,channel_webhook_conflicts,channel_lookups,channel_facts,channel_fact_seals,channel_requests,channel_registrations,channel_accounts,channel_own_receivers,channel_cases,channel_transfers,wallet_deposit_policies,wallet_deposits,wallet_hold_actions,
  wallet_deposit_events,wallet_policy_proposals,withdraw_auto_policies,withdraw_fee_policies,wallet_withdrawals,wallet_payouts,wallet_payout_facts,wallet_payout_bounces,wallet_overpayments,wallet_controls,
  wallet_control_events,wallet_withdrawal_events,withdraw_quota_reservations,
  wallet_convert_policies,wallet_convert_fences,wallet_convert_states,wallet_convert_quotes,wallet_convert_orders,
  wallet_recon_policies,wallet_recon_runs,wallet_recon_items,wallet_recon_debts,wallet_recon_heads,wallet_recon_notes,wallet_recon_journals,
  channel_balance_snapshots,channel_balance_heads,channel_day_cuts,channel_day_cut_pools,channel_health FROM lpmm_app;
 GRANT UPDATE(email_cipher,email_key_version,email_hmac,email_hmac_key_version,email_masked,email_verified_at,locale,status,identity_revision,login_revision,fund_revision) ON wallet_users TO lpmm_app;
 GRANT UPDATE(status,last_step,status_at,secret_cipher,secret_key_version) ON wallet_totp_factors TO lpmm_app;
 GRANT UPDATE(consumed_at,voided_at,target_email_hmac,target_email_hmac_key_version) ON wallet_email_tokens TO lpmm_app;
 GRANT UPDATE(old_confirmed_at,new_confirmed_at,status,status_at,old_email_hmac,old_email_hmac_key_version,new_email_cipher,new_email_key_version,
  new_email_hmac,new_email_hmac_key_version) ON wallet_email_changes TO lpmm_app;
 GRANT UPDATE(seen_at,revoked_at) ON wallet_sessions TO lpmm_app;
 GRANT UPDATE(failures,window_from,locked_until,updated_at,subject_hmac,subject_hmac_key_version) ON wallet_login_guards TO lpmm_app;
 GRANT UPDATE(status,reviewed_by,reviewed_at,review_reason,review_request,review_application,review_version,review_approvals,decided_by,decided_at,reason) ON wallet_recoveries TO lpmm_app;
 GRANT UPDATE(status,attempts,due_at,lease_owner,lease_until,last_error,status_at,payload_hmac,payload_hmac_key_version,payload_cipher,payload_key_version) ON wallet_mail_outbox TO lpmm_app;
 GRANT UPDATE(applicant_type,schema_version,revision,payload_cipher,payload_key_version,updated_at) ON kyc_drafts TO lpmm_app;
 GRANT UPDATE(status,status_at,revision,refusal_final,released_by,release_reference,released_at,content_hmac,content_hmac_key_version,payload_cipher,payload_key_version) ON kyc_applications TO lpmm_app;
 GRANT UPDATE(details_cipher,details_key_version) ON kyc_beneficial_owners TO lpmm_app;
 GRANT UPDATE(scan_status,scan_report,scanned_at,detached_at,deleted_at,purged_at,dek_cipher,dek_key_version) ON kyc_attachments TO lpmm_app;
 GRANT UPDATE(status,decided_by,decision_request,decision_code,decision_reference,decision_cipher,decision_key_version,decided_at,reason_cipher,reason_key_version) ON kyc_paired_reviews TO lpmm_app;
 GRANT UPDATE(note_cipher,note_key_version) ON kyc_review_events TO lpmm_app;
 GRANT UPDATE(pages,shown_at) ON kyc_attachment_views TO lpmm_app;
 GRANT UPDATE(status,status_at) ON wallet_accounts TO lpmm_app;
 GRANT UPDATE(provider,environment,level,status,attempts,forgiven,lease_owner,lease_until,searches,due_at,heard_at,external_reference,error_code,status_at) ON wallet_provisioning_steps TO lpmm_app;
 GRANT UPDATE(status,status_at,account_hmac,account_hmac_key_version,details_cipher,details_key_version) ON wallet_virtual_accounts TO lpmm_app;
 GRANT UPDATE(verified_at,verified_by,deleted_at,revoked_at,revoked_by,revoke_reference,intent_hmac,intent_hmac_key_version,target_cipher,target_key_version,target_hmac,target_hmac_key_version) ON wallet_beneficiaries TO lpmm_app;
 GRANT UPDATE(state,attempts,lease_until,due_at,failures,last_error,suspended_at,released_by,release_reference,released_at,
  disposition,reference,unverified,cost_conflict,processed_at,content_hmac,content_hmac_key_version,raw_cipher,raw_key_version,
  evidence_cipher,evidence_key_version,counterparty_cipher,counterparty_key_version) ON channel_webhook_events TO lpmm_app;
 GRANT UPDATE(stage,outcome,progress,registered,unverified,observed_at,cost_asset,cost_amount,cost_at,cost_stage,cost_progress,
  cost_conflicts,source_channel,source_reference,changed_at) ON channel_facts TO lpmm_app;
 GRANT UPDATE(status,decided_by,decision_request,decided_at,return_reason) ON channel_registrations TO lpmm_app;
 GRANT UPDATE(recorded,due_at,triggers,claimed_triggers,claimed_by,claimed_until,attempts,misses,case_ids,ended_at,result) ON channel_lookups TO lpmm_app;
 GRANT UPDATE(seal_hmac,seal_hmac_key_version) ON channel_fact_seals TO lpmm_app;
 GRANT UPDATE(last_seen_at,seen,confirmations,required_confirmations,policy_version,status,decision,asked_movement,grounds,decided_digest,proposed_by,propose_request,proposed_at,approved_by,approve_request,approved_at,due_at,execute_by,attempts,
  recall_by,recall_request,recall_reason,recalled_at,executed_at,closed_at,returned_by,return_reason,replaced_cipher,replaced_key_version,content_hmac,content_hmac_key_version,evidence_cipher,evidence_key_version) ON channel_cases TO lpmm_app;
 GRANT UPDATE(counterparty_cipher,counterparty_key_version,destination,destination_missing,amount,deducted,adopted_case_id) ON channel_transfers TO lpmm_app;
 GRANT UPDATE(wallet_account_id,amount,status,confirmations,required_confirmations,policy_version,kyt_result,name_result,hold_reasons,journal_id,held,returned,released,remaining,reversal_journal_id,reversed,
  recovery_due,recovery_reference,recovery_at,claimed_by,claim_reference,claimed_at,revision,status_at) ON wallet_deposits TO lpmm_app;
 GRANT UPDATE(status,settled,charged_fee,journal_id,status_at) ON wallet_hold_actions TO lpmm_app;
 GRANT UPDATE(settled,charged_fee,released,remaining_frozen,returned,status,failure_reason,revision,status_at,completed_at,intent_hmac,intent_hmac_key_version,request_cipher,request_key_version) ON wallet_withdrawals TO lpmm_app;
 GRANT UPDATE(status,dispatched_at,dispatched_by,resolved_by,resolution_reference,unpaid_fact_no,status_at) ON wallet_payouts TO lpmm_app;
 GRANT UPDATE(returned,released,remaining,changed_at) ON wallet_payout_bounces TO lpmm_app;
 GRANT UPDATE(status,decided_by,decided_at,decision_id,decision_reason,published_version) ON wallet_policy_proposals TO lpmm_app;
 GRANT UPDATE(version,halted,proposal_id,requested_by,approved_by,reason,changed_at) ON wallet_controls TO lpmm_app;
 GRANT UPDATE(released_at) ON withdraw_quota_reservations TO lpmm_app;
 GRANT UPDATE(fence_version,usable_until_us,market_generation,market_sequence) ON wallet_convert_states TO lpmm_app;
 GRANT UPDATE(consumed_by) ON wallet_convert_quotes TO lpmm_app;
 GRANT UPDATE(intent_hmac,intent_hmac_key_version) ON wallet_convert_orders TO lpmm_app;
 GRANT UPDATE(version,digest,confirmed_at) ON wallet_recon_heads TO lpmm_app;
 GRANT UPDATE(snapshot_id,cut_no,as_of,prior_snapshot_id,prior_cut_no,prior_as_of,confirmed_at) ON channel_balance_heads TO lpmm_app;
 GRANT UPDATE(status,error_code,checked_at,last_success_at) ON channel_health TO lpmm_app;`

const walletPrivileges = `
 AND NOT has_any_column_privilege('lpmm_app','public.wallet_key_versions','INSERT,UPDATE')
 AND NOT has_any_column_privilege('lpmm_app','public.wallet_convert_policies','INSERT,UPDATE')
 AND NOT has_any_column_privilege('lpmm_app','public.channel_requests','INSERT,UPDATE')
 AND (SELECT count(*)=74 FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relkind='r'
   AND c.relname ~ '^(wallet|kyc|channel|withdraw)_')
 AND NOT EXISTS (SELECT FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relkind='r'
   AND c.relname ~ '^(wallet|kyc|channel|withdraw)_' AND (
    has_table_privilege('lpmm_app',c.oid,'UPDATE,DELETE,TRUNCATE')
    OR EXISTS (SELECT FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgenabled<>'O')
    OR EXISTS (SELECT FROM pg_roles r WHERE r.rolcanlogin AND NOT r.rolsuper AND r.rolname<>'lpmm_app' AND r.oid<>c.relowner
      AND has_any_column_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))))
 AND NOT EXISTS (SELECT FROM pg_roles r WHERE r.rolcanlogin AND NOT r.rolsuper AND has_database_privilege(r.oid,current_database(),'TEMPORARY'))
 AND NOT EXISTS (SELECT FROM pg_proc p WHERE p.pronamespace='public'::regnamespace AND (p.prosecdef OR p.proname ~ '^(wallet|kyc|channel|withdraw)_')
   AND 'search_path=pg_catalog, public, pg_temp'<>ALL(coalesce(p.proconfig,'{}')))
 AND NOT EXISTS (SELECT FROM pg_proc p WHERE p.pronamespace='public'::regnamespace AND p.prorettype='trigger'::regtype
   AND p.proname ~ '^(wallet|kyc|channel|withdraw)_' AND has_function_privilege('lpmm_app',p.oid,'EXECUTE'))`

const runtimeHistory = `SELECT coalesce(array_agg(version::text||':'||name||':'||digest ORDER BY version),'{}') FROM public.lpmm_runtime_versions`

func checkRuntimeSchema(ctx context.Context, tx pgx.Tx, migrate bool, scripts []db.Migration) error {
	var history []string
	if err := tx.QueryRow(ctx, runtimeHistory).Scan(&history); err != nil {
		return err
	}
	if len(history) > len(scripts) || !migrate && len(history) != len(scripts) {
		return errRuntime
	}
	for i, m := range scripts {
		if i < len(history) {
			if history[i] != fmt.Sprintf("%d:%s:%s", i+1, m.Name, m.Digest) {
				return errRuntime
			}
			continue
		}
		if _, err := tx.Exec(ctx, m.Up); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO public.lpmm_runtime_versions(version,name,digest) VALUES($1,$2,$3)", i+1, m.Name, m.Digest); err != nil {
			return err
		}
	}
	if len(history) < len(scripts) {
		if _, err := tx.Exec(ctx, runtimeGrant); err != nil {
			return err
		}
	}
	var ready bool
	checks := "SELECT public.lpmm_check_schema()"
	if tx.QueryRow(ctx, checks).Scan(&ready) != nil || !ready {
		return errRuntime
	}
	return nil
}

// A separate SQL transaction per maintenance command preserves the previous
// complete schema and seed in case of any pre-commit failure.
func (r Runtime) prepare(ctx context.Context, store postgres.Beginner, deps runtimeDeps) (persistentConfig, error) {
	cfg := persistentConfig{Action: r.Action, Root: r.Root, Merchant: r.Merchant, PlatformAddr: r.PlatformAddr, OpsAddr: r.OpsAddr, PlatformOrigin: r.PlatformOrigin, OpsOrigin: r.OpsOrigin, PlatformProxy: r.PlatformProxy, OpsProxy: r.OpsProxy,
		WalletAddr: r.WalletAddr, WalletOrigin: r.WalletOrigin, WalletProxy: r.WalletProxy, enabled: deps.enabled}
	tx, err := store.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return cfg, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var valid, installed bool
	if tx.QueryRow(ctx, runtimeIdentity, r.Root, r.admin(), r.DatabaseFile != "").Scan(&valid, &installed) != nil || !valid {
		return cfg, errRuntime
	}
	if r.admin() {
		if tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(7101071)").Scan(&valid) != nil || !valid {
			return cfg, errRuntime
		}
	}
	migrate := r.Action == "migrate"
	if !installed {
		if !migrate || tx.QueryRow(ctx, emptyRuntimeDB).Scan(&valid) != nil || !valid {
			return cfg, errRuntime
		}
		if _, err = tx.Exec(ctx, runtimeInstall); err != nil {
			return cfg, err
		}
	}
	scripts, err := embeddedMigrations()
	if err != nil || checkRuntimeSchema(ctx, tx, migrate, scripts) != nil {
		return cfg, errRuntime
	}
	if migrate {
		if _, err = tx.Exec(ctx, runtimeMaintenance); err != nil {
			return cfg, err
		}
	} else {
		if err = r.prepareIdentity(ctx, tx, &cfg, deps.seed); err != nil {
			return cfg, err
		}
	}
	if r.Action == "onboard" {
		if err = importMerchant(ctx, tx, cfg, deps.onboard); err != nil {
			return cfg, err
		}
	}
	if !r.admin() && r.Action != "worker" && !r.background() {
		key := filepath.Join(r.Root, "key")
		if !privateFile(key) {
			return cfg, errConfig
		}
		cfg.Cert, err = tls.LoadX509KeyPair(filepath.Join(r.Root, "crt"), key)
		if err != nil {
			return cfg, err
		}
	}
	return cfg, tx.Commit(ctx)
}

type diskKeys struct {
	Auth, Bank []byte
	Writer     string
	SeedTime   time.Time
	SandboxID  string `json:",omitempty"`
	// Every process derives the same approval from these. None but the seed
	// and the worker can read the venue account itself.
	Testnet testnetTerms `json:",omitzero"`
}

func keyDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func readPrivate(path string) ([]byte, error) {
	if !privateFile(path) {
		return nil, errConfig
	}
	return os.ReadFile(path)
}

// Use a savepoint so the credential receipts and all business facts commit
// once, at the outer transaction boundary.
type runtimeSeedTx struct{ pgx.Tx }

func (t runtimeSeedTx) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return t.Begin(ctx)
}

func (r Runtime) prepareIdentity(ctx context.Context, tx pgx.Tx, cfg *persistentConfig, seed runtimeImport) error {
	cfg.Market = r.Market
	if r.TestnetFile != "" {
		client, e := cex.NewSpotTestnet(r.TestnetFile)
		if e != nil {
			return errConfig
		}
		cfg.Sandbox = client
	}
	var keyHash, userHash string
	err := tx.QueryRow(ctx, "SELECT keys_hash,users_hash FROM public.lpmm_runtime_seed WHERE singleton").Scan(&keyHash, &userHash)
	keyPath, userPath := filepath.Join(r.Root, "keys.json"), filepath.Join(r.Root, "users.json")
	if errors.Is(err, pgx.ErrNoRows) && r.Action == "seed" {
		return createRuntimeSeed(ctx, tx, cfg, r.Root, seed)
	}
	data, readErr := readPrivate(keyPath)
	var keys diskKeys
	if err != nil || readErr != nil || keyDigest(data) != keyHash || json.Unmarshal(data, &keys) != nil ||
		len(keys.Auth) != 32 || len(keys.Bank) != 32 || keys.Writer == "" || keys.SeedTime.IsZero() {
		return errRuntime
	}
	if r.DatabaseFile == "" {
		users, e := readPrivate(userPath)
		if e != nil || keyDigest(users) != userHash {
			return errRuntime
		}
	}
	// A seeded database can never change its testnet batch, even when
	// restarting a worker with a different file. API hosts get no credential.
	if cfg.Sandbox != nil && keys.SandboxID != sandboxID(cfg.Sandbox) || keys.SandboxID != "" && (r.Action == "serve" || (r.Action == "seed" || r.Action == "worker") && cfg.Sandbox == nil) {
		return errConfig
	}
	if keys.SandboxID != "" {
		cfg.Market, cfg.Testnet = "testnet", &keys.Testnet
	}
	cfg.AuthKey, cfg.BankKey, cfg.Writer, cfg.SeedTime = keys.Auth, keys.Bank, keys.Writer, keys.SeedTime
	return nil
}

// Stage files privately until the business callback has completed. Never
// replace either final file, including after a crash or an ambiguous COMMIT.
func createRuntimeSeed(ctx context.Context, tx pgx.Tx, cfg *persistentConfig, root string, seed runtimeImport) error {
	dir, err := os.MkdirTemp(cfg.Root, ".seed-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	k := diskKeys{SandboxID: sandboxID(cfg.Sandbox), Auth: secret(), Bank: secret(), Writer: rand.Text(), SeedTime: time.Now().UTC().Truncate(time.Microsecond)}
	tmp := *cfg
	tmp.Root, tmp.AuthKey, tmp.BankKey, tmp.Writer, tmp.SeedTime, tmp.Testnet = dir, k.Auth, k.Bank, k.Writer, k.SeedTime, &k.Testnet
	if err = seed(ctx, tmp, runtimeSeedTx{tx}); err != nil {
		return err
	}
	// The import has filled in what the venue account reported.
	body, _ := json.Marshal(k)
	users, err := readPrivate(filepath.Join(dir, "users.json"))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO public.lpmm_runtime_seed(singleton,keys_hash,users_hash) VALUES(true,$1,$2)", keyDigest(body), keyDigest(users)); err != nil {
		return err
	}
	return publishSeed(dir, body, root)
}

// publishSeed puts all files in place or none of them.
func publishSeed(dir string, body []byte, root string) error {
	if err := os.WriteFile(filepath.Join(dir, "keys.json"), body, 0600); err != nil {
		return err
	}
	var placed []string
	for _, name := range []string{"keys.json", "users.json", walletStaff} {
		target := filepath.Join(root, name)
		if err := os.Link(filepath.Join(dir, name), target); err != nil {
			for _, path := range placed {
				err = errors.Join(err, os.Remove(path))
			}
			return err
		}
		placed = append(placed, target)
	}
	return nil
}

// Refresh the narrow account registry grant even on an up-to-date schema.
// Only the migration owner sees the onboarding receipt register.
const runtimeMaintenance = `CREATE TABLE IF NOT EXISTS public.lpmm_runtime_merchants(
 merchant text PRIMARY KEY, users_hash text NOT NULL);
 REVOKE ALL PRIVILEGES ON public.lpmm_runtime_merchants FROM lpmm_app;
 REVOKE INSERT,UPDATE ON public.ops_resume_proofs FROM lpmm_app;
 REVOKE INSERT,UPDATE ON ledger_accounts FROM lpmm_app;
 REVOKE UPDATE(id) ON ledger_accounts FROM lpmm_app;
 GRANT INSERT(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) ON ledger_accounts TO lpmm_app;
 GRANT UPDATE(registry_active,registry_revision,registry_updated_at) ON ledger_accounts TO lpmm_app;` + receiptMaintenance

func importMerchant(ctx context.Context, tx pgx.Tx, cfg persistentConfig, onboard runtimeImport) error {
	dest := filepath.Join(cfg.Root, "users-"+cfg.Merchant+".json")
	var digest string
	err := tx.QueryRow(ctx, "SELECT users_hash FROM public.lpmm_runtime_merchants WHERE merchant=$1", cfg.Merchant).Scan(&digest)
	if !errors.Is(err, pgx.ErrNoRows) {
		existing, e := readPrivate(dest)
		if err != nil || e != nil || keyDigest(existing) != digest {
			return errRuntime
		}
		return nil
	}
	dir, err := os.MkdirTemp(cfg.Root, ".merchant-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cfg.Root = dir
	if err = onboard(ctx, cfg, runtimeSeedTx{tx}); err != nil {
		return err
	}
	source := filepath.Join(dir, "users.json")
	data, err := readPrivate(source)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO public.lpmm_runtime_merchants(merchant,users_hash) VALUES($1,$2)", cfg.Merchant, keyDigest(data)); err != nil {
		return err
	}
	return os.Link(source, dest)
}

// Re-check the selected test database on each physical connection, including
// when a pool reconnects after a database restart. Only the original seed
// and migration history may be used by an already running service.
type runtimeQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (r Runtime) verifyTarget(ctx context.Context, q runtimeQuery, fingerprint string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var valid, installed bool
	if q.QueryRow(ctx, runtimeIdentity, r.Root, false, r.DatabaseFile != "").Scan(&valid, &installed) != nil || !valid || !installed {
		return errRuntime
	}
	var bound bool
	if q.QueryRow(ctx, "SELECT keys_hash=$1 AND public.lpmm_check_schema() FROM public.lpmm_runtime_seed WHERE singleton", fingerprint).Scan(&bound) != nil || !bound {
		return errRuntime
	}
	var history []string
	scripts, err := embeddedMigrations()
	if err != nil || q.QueryRow(ctx, runtimeHistory).Scan(&history) != nil || len(scripts) != len(history) {
		return errRuntime
	}
	for i, m := range scripts {
		if history[i] != fmt.Sprintf("%d:%s:%s", i+1, m.Name, m.Digest) {
			return errRuntime
		}
	}
	return nil
}

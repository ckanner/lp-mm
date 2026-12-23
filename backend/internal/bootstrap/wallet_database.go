package bootstrap

// Customer identity, KYC, channel and cash records. The service role appends
// to all of them and changes only the columns named here, which are the ones
// their triggers let move. Nobody but the owner deletes, and no other login
// role, the receipt importer included, reads any of them.
const walletGrant = `
 REVOKE UPDATE ON
  wallet_users,wallet_login_credentials,wallet_fund_passwords,wallet_totp_factors,wallet_email_tokens,wallet_email_changes,
  wallet_sessions,wallet_security_cooldowns,wallet_security_events,wallet_login_guards,wallet_recoveries,wallet_mail_outbox,
  kyc_drafts,kyc_applications,kyc_beneficial_owners,kyc_attachments,kyc_application_attachments,kyc_review_events,
  kyc_attachment_views,wallet_accounts,wallet_provisioning_steps,wallet_virtual_accounts,wallet_crypto_addresses,
  wallet_beneficiaries,channel_webhook_events,channel_webhook_conflicts,channel_transfers,wallet_deposits,wallet_hold_actions,
  wallet_deposit_events,withdraw_auto_policies,wallet_withdrawals,wallet_payouts,wallet_payout_facts,wallet_controls,
  wallet_control_events,wallet_withdrawal_events,withdraw_quota_reservations FROM lpmm_app;
 GRANT UPDATE(email_cipher,email_key_version,email_hmac,email_verified_at,locale,status,identity_revision,login_revision,fund_revision) ON wallet_users TO lpmm_app;
 GRANT UPDATE(status,last_step,status_at) ON wallet_totp_factors TO lpmm_app;
 GRANT UPDATE(consumed_at,voided_at) ON wallet_email_tokens TO lpmm_app;
 GRANT UPDATE(old_confirmed_at,new_confirmed_at,status,status_at) ON wallet_email_changes TO lpmm_app;
 GRANT UPDATE(seen_at,revoked_at) ON wallet_sessions TO lpmm_app;
 GRANT UPDATE(failures,window_from,locked_until,updated_at) ON wallet_login_guards TO lpmm_app;
 GRANT UPDATE(status,reviewed_by,reviewed_at,decided_by,decided_at,reason) ON wallet_recoveries TO lpmm_app;
 GRANT UPDATE(status,attempts,due_at,lease_owner,lease_until,last_error,status_at) ON wallet_mail_outbox TO lpmm_app;
 GRANT UPDATE(applicant_type,revision,payload_cipher,payload_key_version,updated_at) ON kyc_drafts TO lpmm_app;
 GRANT UPDATE(status,status_at) ON kyc_applications TO lpmm_app;
 GRANT UPDATE(scan_status,scanned_at,deleted_at) ON kyc_attachments TO lpmm_app;
 GRANT UPDATE(status,status_at) ON wallet_accounts TO lpmm_app;
 GRANT UPDATE(status,attempts,lease_owner,lease_until,external_reference,error_code,status_at) ON wallet_provisioning_steps TO lpmm_app;
 GRANT UPDATE(status,status_at) ON wallet_virtual_accounts TO lpmm_app;
 GRANT UPDATE(verified_at,verified_by,deleted_at) ON wallet_beneficiaries TO lpmm_app;
 GRANT UPDATE(state,attempts,last_error,disposition,reference,processed_at) ON channel_webhook_events TO lpmm_app;
 GRANT UPDATE(wallet_account_id,status,confirmations,kyt_result,name_result,journal_id,held,returned,released,remaining,claimed_by,
  claim_reference,claimed_at,revision,status_at) ON wallet_deposits TO lpmm_app;
 GRANT UPDATE(status,settled,journal_id,status_at) ON wallet_hold_actions TO lpmm_app;
 GRANT UPDATE(settled,charged_fee,released,remaining_frozen,returned,status,failure_reason,revision,status_at,completed_at) ON wallet_withdrawals TO lpmm_app;
 GRANT UPDATE(status,dispatched_at,dispatched_by,status_at) ON wallet_payouts TO lpmm_app;
 GRANT UPDATE(version,halted,changed_by,reason,changed_at) ON wallet_controls TO lpmm_app;
 GRANT UPDATE(released_at) ON withdraw_quota_reservations TO lpmm_app;`

const walletPrivileges = `
 AND (SELECT count(*)=38 FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relkind='r'
   AND c.relname ~ '^(wallet|kyc|channel|withdraw)_')
 AND NOT EXISTS (SELECT FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relkind='r'
   AND c.relname ~ '^(wallet|kyc|channel|withdraw)_' AND (
    has_table_privilege('lpmm_app',c.oid,'UPDATE,DELETE,TRUNCATE')
    OR EXISTS (SELECT FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgenabled<>'O')
    OR EXISTS (SELECT FROM pg_roles r WHERE r.rolcanlogin AND NOT r.rolsuper AND r.rolname<>'lpmm_app' AND r.oid<>c.relowner
      AND has_any_column_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))))`

-- name: WalletKeyUse :many
-- Rows under another key than the given one. Those in due are still needed and
-- have to move. The rest is history, some of which nobody can compute again.
SELECT held.table_name::text AS table_name, held.due::bigint AS due, held.kept::bigint AS kept FROM (
    SELECT 'wallet_users' AS table_name, count(*) AS due, 0 AS kept FROM wallet_users
        WHERE email_key_version <> sqlc.arg(key_version)::integer OR email_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_email_changes', count(*) FILTER (WHERE status = 'PENDING'), count(*) FILTER (WHERE status <> 'PENDING') FROM wallet_email_changes
        WHERE new_email_key_version <> sqlc.arg(key_version)::integer OR new_email_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_email_tokens', count(*) FILTER (WHERE consumed_at IS NULL AND voided_at IS NULL AND expires_at > clock_timestamp()),
            count(*) FILTER (WHERE consumed_at IS NOT NULL OR voided_at IS NOT NULL OR expires_at <= clock_timestamp()) FROM wallet_email_tokens
        WHERE target_email_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_totp_factors', count(*) FILTER (WHERE status <> 'RETIRED'), count(*) FILTER (WHERE status = 'RETIRED') FROM wallet_totp_factors
        WHERE secret_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_mail_outbox', count(*) FILTER (WHERE status IN ('PENDING', 'SENDING')), count(*) FILTER (WHERE status NOT IN ('PENDING', 'SENDING')) FROM wallet_mail_outbox
        WHERE payload_key_version <> sqlc.arg(key_version)::integer OR payload_hmac_key_version <> sqlc.arg(key_version)::integer
    -- Documents are kept for years, so no row of an application may need an older key.
    UNION ALL SELECT 'kyc_drafts', count(*), 0 FROM kyc_drafts WHERE payload_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_applications', count(*), 0 FROM kyc_applications WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR payload_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_beneficial_owners', count(*), 0 FROM kyc_beneficial_owners WHERE details_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_paired_reviews', count(*), 0 FROM kyc_paired_reviews WHERE reason_key_version <> sqlc.arg(key_version)::integer OR decision_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_review_events', count(*), 0 FROM kyc_review_events WHERE note_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_attachments', count(*), 0 FROM kyc_attachments WHERE dek_key_version <> sqlc.arg(key_version)::integer
    -- So are the payers, and what a case was decided on.
    UNION ALL SELECT 'channel_transfers', count(*), 0 FROM channel_transfers WHERE counterparty_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_cases', count(*), 0 FROM channel_cases WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR evidence_key_version <> sqlc.arg(key_version)::integer
        OR replaced_key_version <> sqlc.arg(key_version)::integer
    -- Withdrawals name a payout target for ever, also a deleted one.
    UNION ALL SELECT 'wallet_beneficiaries', count(*), 0 FROM wallet_beneficiaries WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer OR target_key_version <> sqlc.arg(key_version)::integer
        OR target_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_withdrawals', count(*), 0 FROM wallet_withdrawals WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer OR request_key_version <> sqlc.arg(key_version)::integer
    -- A number is compared with its order however late it comes.
    UNION ALL SELECT 'wallet_convert_orders', count(*), 0 FROM wallet_convert_orders WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer
) held WHERE held.table_name = ANY(sqlc.arg(tables)::text[]) ORDER BY array_position(sqlc.arg(tables)::text[], held.table_name);

-- name: OtherWalletKeys :many
-- Every table with a key that no group replaces. Counters of the sign-in run out
-- and the security log keeps the key it was written with. A test compares this
-- list with the columns of the database.
SELECT other.table_name::text AS table_name, other.rows::bigint AS rows FROM (
    SELECT 'wallet_virtual_accounts' AS table_name, count(*) AS rows FROM wallet_virtual_accounts WHERE details_key_version <> sqlc.arg(key_version)::integer OR account_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_webhook_events', count(*) FROM channel_webhook_events WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR raw_key_version <> sqlc.arg(key_version)::integer OR evidence_key_version <> sqlc.arg(key_version)::integer OR counterparty_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_webhook_conflicts', count(*) FROM channel_webhook_conflicts WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR raw_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_fact_seals', count(*) FROM channel_fact_seals WHERE seal_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_payouts', count(*) FROM wallet_payouts WHERE target_key_version <> sqlc.arg(key_version)::integer
) other WHERE other.rows > 0 ORDER BY other.table_name;

-- name: RegisterWalletKeys :exec
-- Only the owner of the database may do this.
INSERT INTO wallet_key_versions (table_name, key_column, key_version, registered_by, reference)
SELECT split_part(c.name, '.', 1), split_part(c.name, '.', 2), sqlc.arg(key_version)::integer, sqlc.arg(registered_by)::text, sqlc.arg(reference)::text
FROM unnest(sqlc.arg(columns)::text[]) AS c(name) ON CONFLICT DO NOTHING;

-- name: OpenWalletKeys :one
SELECT count(*) AS open, (SELECT coalesce(max(k.rekey_id), 0) FROM wallet_rekeys k)::bigint AS mark FROM wallet_key_versions v
WHERE v.table_name || '.' || v.key_column = ANY(sqlc.arg(columns)::text[]) AND v.key_version = sqlc.arg(key_version) AND v.closed_at IS NULL;

-- name: CloseWalletKeys :exec
UPDATE wallet_key_versions SET closed_at = clock_timestamp()
WHERE table_name || '.' || key_column = ANY(sqlc.arg(columns)::text[]) AND key_version = sqlc.arg(key_version) AND closed_at IS NULL;

-- name: CountWalletRekeys :one
SELECT count(*) FROM wallet_rekeys WHERE rekey_id > sqlc.arg(mark) AND table_name = ANY(sqlc.arg(tables)::text[]);

-- name: NextWalletUserKey :one
-- The user comes before his changes and links, in the order of every use case.
SELECT u.uid, u.email_cipher, u.email_key_version, u.email_hmac, u.email_hmac_key_version FROM wallet_users u
WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid > sqlc.arg(after) AND (least(u.email_hmac_key_version, u.email_key_version) < sqlc.arg(key_version)::integer
    OR EXISTS (SELECT FROM wallet_email_changes c WHERE c.entity_id = u.entity_id AND c.uid = u.uid AND least(c.new_email_hmac_key_version, c.old_email_hmac_key_version, c.new_email_key_version) < sqlc.arg(key_version)::integer)
    OR EXISTS (SELECT FROM wallet_email_tokens t WHERE t.entity_id = u.entity_id AND t.uid = u.uid AND t.target_email_hmac_key_version < sqlc.arg(key_version)))
ORDER BY u.uid LIMIT 1 FOR NO KEY UPDATE;

-- name: WalletChangeKeys :many
SELECT change_id, old_email_hmac, new_email_cipher, new_email_key_version, new_email_hmac, new_email_hmac_key_version FROM wallet_email_changes
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) ORDER BY change_id FOR NO KEY UPDATE;

-- name: WalletTokenKeys :many
SELECT token_hash, target_email_hmac, target_email_hmac_key_version FROM wallet_email_tokens
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND target_email_hmac_key_version < sqlc.arg(key_version) ORDER BY token_hash FOR NO KEY UPDATE;

-- name: NextWalletFactorKey :one
SELECT factor_id, uid, secret_cipher, secret_key_version FROM wallet_totp_factors
WHERE entity_id = sqlc.arg(entity_id) AND factor_id > sqlc.arg(after) AND secret_key_version < sqlc.arg(key_version) ORDER BY factor_id LIMIT 1 FOR NO KEY UPDATE;

-- name: NextWalletMailKey :one
SELECT mail_id, template, payload_hmac, payload_hmac_key_version, payload_cipher, payload_key_version FROM wallet_mail_outbox
WHERE entity_id = sqlc.arg(entity_id) AND mail_id > sqlc.arg(after) AND least(payload_hmac_key_version, payload_key_version) < sqlc.arg(key_version)::integer ORDER BY mail_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyWalletUser :exec
UPDATE wallet_users SET email_cipher = sqlc.arg(email_cipher), email_key_version = sqlc.arg(key_version), email_hmac = sqlc.arg(email_hmac), email_hmac_key_version = sqlc.arg(key_version)
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: RekeyWalletChange :exec
UPDATE wallet_email_changes SET old_email_hmac = sqlc.arg(old_email_hmac), old_email_hmac_key_version = sqlc.arg(key_version), new_email_cipher = sqlc.arg(new_email_cipher),
    new_email_key_version = sqlc.arg(key_version), new_email_hmac = sqlc.arg(new_email_hmac), new_email_hmac_key_version = sqlc.arg(key_version)
WHERE entity_id = sqlc.arg(entity_id) AND change_id = sqlc.arg(change_id);

-- name: RekeyWalletToken :exec
UPDATE wallet_email_tokens SET target_email_hmac = sqlc.arg(target_email_hmac), target_email_hmac_key_version = sqlc.arg(key_version) WHERE token_hash = sqlc.arg(token_hash);

-- name: RekeyWalletFactor :exec
UPDATE wallet_totp_factors SET secret_cipher = sqlc.arg(secret_cipher), secret_key_version = sqlc.arg(key_version) WHERE entity_id = sqlc.arg(entity_id) AND factor_id = sqlc.arg(factor_id);

-- name: RekeyWalletMail :exec
UPDATE wallet_mail_outbox SET payload_hmac = sqlc.arg(payload_hmac), payload_hmac_key_version = sqlc.arg(key_version), payload_cipher = sqlc.arg(payload_cipher), payload_key_version = sqlc.arg(key_version)
WHERE entity_id = sqlc.arg(entity_id) AND mail_id = sqlc.arg(mail_id);

-- name: NextWalletKycKey :one
-- All documents of one customer move together. The user comes first, as in every
-- use case, then the draft, the submitted versions and the documents.
SELECT u.uid FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid > sqlc.arg(after) AND (
    EXISTS (SELECT FROM kyc_drafts d WHERE d.entity_id = u.entity_id AND d.uid = u.uid AND d.payload_key_version < sqlc.arg(key_version))
    OR EXISTS (SELECT FROM kyc_applications a WHERE a.entity_id = u.entity_id AND a.uid = u.uid AND (least(a.payload_key_version, a.content_hmac_key_version) < sqlc.arg(key_version)
        OR EXISTS (SELECT FROM kyc_beneficial_owners o WHERE o.entity_id = a.entity_id AND o.application_id = a.application_id AND o.version = a.version AND o.details_key_version < sqlc.arg(key_version))
        OR EXISTS (SELECT FROM kyc_paired_reviews p WHERE p.entity_id = a.entity_id AND p.application_id = a.application_id AND p.version = a.version
            AND (p.reason_key_version < sqlc.arg(key_version) OR p.decision_key_version < sqlc.arg(key_version)))
        OR EXISTS (SELECT FROM kyc_review_events e WHERE e.entity_id = a.entity_id AND e.application_id = a.application_id AND e.version = a.version AND e.note_key_version < sqlc.arg(key_version))))
    OR EXISTS (SELECT FROM kyc_attachments t WHERE t.entity_id = u.entity_id AND t.uid = u.uid AND t.dek_key_version < sqlc.arg(key_version)))
ORDER BY u.uid LIMIT 1 FOR NO KEY UPDATE;

-- name: KycDraftKeys :many
SELECT application_id, revision, applicant_type, schema_version, payload_cipher, payload_key_version FROM kyc_drafts
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND payload_key_version < sqlc.arg(key_version) FOR NO KEY UPDATE;

-- name: KycApplicationKeys :many
SELECT application_id, version, applicant_type, schema_version, content_hmac, content_hmac_key_version, payload_cipher, payload_key_version FROM kyc_applications
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND least(payload_key_version, content_hmac_key_version) < sqlc.arg(key_version)::integer ORDER BY application_id, version FOR NO KEY UPDATE;

-- name: KycOwnerKeys :many
SELECT o.application_id, o.version, o.owner_id, o.principal, coalesce(o.ownership_percent::text, '')::text AS percent, o.controls, o.details_cipher, o.details_key_version
FROM kyc_beneficial_owners o JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE o.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND o.details_key_version < sqlc.arg(key_version) ORDER BY o.application_id, o.version, o.owner_id FOR NO KEY UPDATE OF o;

-- name: KycNoteKeys :many
SELECT e.event_id, e.application_id, e.version, e.revision, e.actor, e.source, e.from_status, e.to_status, e.reason_code, e.customer_reason,
    coalesce(e.request_id, '')::text AS request_id, coalesce(e.reference, '')::text AS reference, e.note_cipher, e.note_key_version::integer AS note_key_version
FROM kyc_review_events e JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE e.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND e.note_key_version < sqlc.arg(key_version)::integer ORDER BY e.event_id FOR NO KEY UPDATE OF e;

-- name: KycPairKeys :many
SELECT p.review_id, p.application_id, p.version, p.kind, p.revision, p.proposed_by, p.reason_code, p.reference, p.reason_cipher, p.reason_key_version, p.status, coalesce(p.decided_by, '')::text AS decided_by,
    coalesce(p.decision_request, '')::text AS decision_request, coalesce(p.decision_code, '')::text AS decision_code, coalesce(p.decision_reference, '')::text AS decision_reference,
    p.decision_cipher, coalesce(p.decision_key_version, 0)::integer AS decision_key_version
FROM kyc_paired_reviews p JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE p.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND (p.reason_key_version < sqlc.arg(key_version) OR p.decision_key_version < sqlc.arg(key_version)) ORDER BY p.review_id FOR NO KEY UPDATE OF p;

-- name: KycDocumentKeys :many
SELECT attachment_id, slot, coalesce(owner_id, '')::text AS owner_id, media_type, size_bytes, content_sha256, object_key, dek_cipher, dek_key_version FROM kyc_attachments
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND dek_key_version < sqlc.arg(key_version) ORDER BY attachment_id FOR NO KEY UPDATE;

-- name: RekeyKycDraft :exec
UPDATE kyc_drafts SET payload_cipher = sqlc.arg(payload_cipher), payload_key_version = sqlc.arg(key_version) WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id);

-- name: RekeyKycApplication :exec
UPDATE kyc_applications SET content_hmac = sqlc.arg(content_hmac), content_hmac_key_version = sqlc.arg(key_version), payload_cipher = sqlc.arg(payload_cipher), payload_key_version = sqlc.arg(key_version)
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version);

-- name: RekeyKycOwner :exec
UPDATE kyc_beneficial_owners SET details_cipher = sqlc.arg(details_cipher), details_key_version = sqlc.arg(key_version)
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND owner_id = sqlc.arg(owner_id);

-- name: RekeyKycNote :exec
UPDATE kyc_review_events SET note_cipher = sqlc.arg(note_cipher), note_key_version = sqlc.arg(key_version)::integer WHERE event_id = sqlc.arg(event_id);

-- name: RekeyKycPair :exec
-- Either text may have the key already. Then nothing is given for it.
UPDATE kyc_paired_reviews SET reason_cipher = coalesce(sqlc.arg(reason_cipher), reason_cipher), reason_key_version = CASE WHEN sqlc.arg(reason_cipher)::bytea IS NULL THEN reason_key_version ELSE sqlc.arg(key_version)::integer END,
    decision_cipher = coalesce(sqlc.arg(decision_cipher), decision_cipher), decision_key_version = CASE WHEN sqlc.arg(decision_cipher)::bytea IS NULL THEN decision_key_version ELSE sqlc.arg(key_version)::integer END
WHERE entity_id = sqlc.arg(entity_id) AND review_id = sqlc.arg(review_id);

-- name: RekeyKycDocument :exec
UPDATE kyc_attachments SET dek_cipher = sqlc.arg(dek_cipher), dek_key_version = sqlc.arg(key_version) WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND attachment_id = sqlc.arg(attachment_id);

-- name: NextChannelTransferKey :one
SELECT transfer_id, counterparty_cipher, counterparty_key_version::integer AS counterparty_key_version FROM channel_transfers
WHERE entity_id = sqlc.arg(entity_id) AND transfer_id > sqlc.arg(after) AND counterparty_key_version < sqlc.arg(key_version)::integer ORDER BY transfer_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyChannelTransfer :exec
UPDATE channel_transfers SET counterparty_cipher = sqlc.arg(counterparty_cipher), counterparty_key_version = sqlc.arg(key_version)::integer
WHERE entity_id = sqlc.arg(entity_id) AND transfer_id = sqlc.arg(transfer_id);

-- name: NextChannelCaseKey :one
SELECT case_id, kind, subject, content_hmac, content_hmac_key_version, evidence_cipher, evidence_key_version, replaced_cipher, coalesce(replaced_key_version, 0)::integer AS replaced_key_version FROM channel_cases
WHERE entity_id = sqlc.arg(entity_id) AND case_id > sqlc.arg(after) AND least(content_hmac_key_version, evidence_key_version, replaced_key_version) < sqlc.arg(key_version)::integer ORDER BY case_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyChannelCase :exec
-- Only an adopted report has replaced something.
UPDATE channel_cases SET content_hmac = sqlc.arg(content_hmac), content_hmac_key_version = sqlc.arg(key_version)::integer, evidence_cipher = sqlc.arg(evidence_cipher), evidence_key_version = sqlc.arg(key_version)::integer,
    replaced_cipher = sqlc.narg(replaced_cipher)::bytea, replaced_key_version = CASE WHEN sqlc.narg(replaced_cipher)::bytea IS NOT NULL THEN sqlc.arg(key_version)::integer END
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: NextWalletPayeeKey :one
-- One that a withdrawal has saved along the way has no intent.
SELECT beneficiary_id, wallet_account_id, rail, display_target, intent_hmac, coalesce(intent_hmac_key_version, 0)::integer AS intent_hmac_key_version, target_cipher, target_key_version, target_hmac, target_hmac_key_version
FROM wallet_beneficiaries WHERE entity_id = sqlc.arg(entity_id) AND beneficiary_id > sqlc.arg(after)
    AND least(intent_hmac_key_version, target_key_version, target_hmac_key_version) < sqlc.arg(key_version)::integer ORDER BY beneficiary_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyWalletPayee :exec
UPDATE wallet_beneficiaries SET target_cipher = sqlc.arg(target_cipher), target_key_version = sqlc.arg(key_version)::integer, target_hmac = sqlc.arg(target_hmac), target_hmac_key_version = sqlc.arg(key_version)::integer,
    intent_hmac = sqlc.narg(intent_hmac)::bytea, intent_hmac_key_version = CASE WHEN sqlc.narg(intent_hmac)::bytea IS NOT NULL THEN sqlc.arg(key_version)::integer END
WHERE entity_id = sqlc.arg(entity_id) AND beneficiary_id = sqlc.arg(beneficiary_id);

-- name: NextWalletOrderKey :one
SELECT withdrawal_id, wallet_account_id, intent_hmac, intent_hmac_key_version, request_cipher, request_key_version FROM wallet_withdrawals
WHERE entity_id = sqlc.arg(entity_id) AND withdrawal_id > sqlc.arg(after) AND least(intent_hmac_key_version, request_key_version) < sqlc.arg(key_version)::integer ORDER BY withdrawal_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyWalletOrder :exec
UPDATE wallet_withdrawals SET intent_hmac = sqlc.arg(intent_hmac), intent_hmac_key_version = sqlc.arg(key_version)::integer, request_cipher = sqlc.arg(request_cipher), request_key_version = sqlc.arg(key_version)::integer
WHERE entity_id = sqlc.arg(entity_id) AND withdrawal_id = sqlc.arg(withdrawal_id);

-- name: NextConvertOrderKey :one
SELECT order_id, wallet_account_id, client_order_id, quote_id, intent_hmac, intent_hmac_key_version FROM wallet_convert_orders
WHERE entity_id = sqlc.arg(entity_id) AND order_id > sqlc.arg(after) AND intent_hmac_key_version < sqlc.arg(key_version) ORDER BY order_id LIMIT 1 FOR NO KEY UPDATE;

-- name: RekeyConvertOrder :exec
UPDATE wallet_convert_orders SET intent_hmac = sqlc.arg(intent_hmac), intent_hmac_key_version = sqlc.arg(key_version) WHERE entity_id = sqlc.arg(entity_id) AND order_id = sqlc.arg(order_id);

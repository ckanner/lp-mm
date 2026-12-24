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
) held WHERE held.table_name = ANY(sqlc.arg(tables)::text[]) ORDER BY array_position(sqlc.arg(tables)::text[], held.table_name);

-- name: OtherWalletKeys :many
-- Every table with a key that no group replaces. Counters of the sign-in run out
-- and the security log keeps the key it was written with. A test compares this
-- list with the columns of the database.
SELECT other.table_name::text AS table_name, other.rows::bigint AS rows FROM (
    SELECT 'kyc_drafts' AS table_name, count(*) AS rows FROM kyc_drafts WHERE payload_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_applications', count(*) FROM kyc_applications WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR payload_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_beneficial_owners', count(*) FROM kyc_beneficial_owners WHERE details_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_attachments', count(*) FROM kyc_attachments WHERE key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'kyc_review_events', count(*) FROM kyc_review_events WHERE note_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_virtual_accounts', count(*) FROM wallet_virtual_accounts WHERE details_key_version <> sqlc.arg(key_version)::integer OR account_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_beneficiaries', count(*) FROM wallet_beneficiaries WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer OR target_key_version <> sqlc.arg(key_version)::integer OR target_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_webhook_events', count(*) FROM channel_webhook_events WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR raw_key_version <> sqlc.arg(key_version)::integer OR evidence_key_version <> sqlc.arg(key_version)::integer OR counterparty_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_webhook_conflicts', count(*) FROM channel_webhook_conflicts WHERE content_hmac_key_version <> sqlc.arg(key_version)::integer OR raw_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_fact_seals', count(*) FROM channel_fact_seals WHERE seal_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'channel_transfers', count(*) FROM channel_transfers WHERE counterparty_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_withdrawals', count(*) FROM wallet_withdrawals WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_payouts', count(*) FROM wallet_payouts WHERE target_key_version <> sqlc.arg(key_version)::integer
    UNION ALL SELECT 'wallet_convert_orders', count(*) FROM wallet_convert_orders WHERE intent_hmac_key_version <> sqlc.arg(key_version)::integer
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
WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid > sqlc.arg(after) AND (u.email_hmac_key_version < sqlc.arg(key_version)
    OR EXISTS (SELECT FROM wallet_email_changes c WHERE c.entity_id = u.entity_id AND c.uid = u.uid AND c.new_email_hmac_key_version < sqlc.arg(key_version))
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
WHERE entity_id = sqlc.arg(entity_id) AND mail_id > sqlc.arg(after) AND payload_hmac_key_version < sqlc.arg(key_version) ORDER BY mail_id LIMIT 1 FOR NO KEY UPDATE;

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

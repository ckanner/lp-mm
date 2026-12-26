-- The payout targets that customers keep. Whoever writes locks the user first, so
-- that one number, one target, one link and one code are each used once.

-- name: WalletPayer :one
-- Whether the customer may keep targets, at one moment of the database clock.
SELECT coalesce((SELECT a.wallet_account_id FROM wallet_accounts a WHERE a.entity_id = u.entity_id AND a.uid = u.uid), '')::text AS account,
    coalesce((SELECT a.status FROM wallet_accounts a WHERE a.entity_id = u.entity_id AND a.uid = u.uid), '')::text AS status,
    (u.fund_revision IS NOT NULL)::boolean AS fund_password,
    EXISTS (SELECT FROM wallet_totp_factors f WHERE f.entity_id = u.entity_id AND f.uid = u.uid AND f.status = 'ACTIVE')::boolean AS two_factor,
    (SELECT max(c.created_at + c.hours * interval '1 hour') FROM wallet_security_cooldowns c WHERE c.entity_id = u.entity_id AND c.uid = u.uid
        AND c.created_at + c.hours * interval '1 hour' > clock_timestamp())::timestamptz AS cooldown_until
FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid = sqlc.arg(uid);

-- name: WalletPayeeByNumber :one
-- What an earlier request with this number has saved, also when it is deleted.
SELECT b.wallet_account_id, b.beneficiary_id, b.client_beneficiary_id, b.rail, b.target_cipher, b.target_key_version, b.display_target, b.created_at, (b.verified_at IS NOT NULL)::boolean AS verified, b.deleted_at,
    b.intent_hmac, b.intent_hmac_key_version::integer AS intent_hmac_key_version
FROM wallet_beneficiaries b JOIN wallet_accounts a USING (entity_id, wallet_account_id)
WHERE b.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND b.client_beneficiary_id = sqlc.arg(client_beneficiary_id)::text;

-- name: WalletPayees :many
-- The newest first. The cursor is the last one of the page before, deleted or not. Whether
-- the staff have closed the place of one is not known here: its other digests are needed.
SELECT b.wallet_account_id, b.beneficiary_id, b.client_beneficiary_id, b.rail, b.target_cipher, b.target_key_version, b.display_target, b.created_at, (b.verified_at IS NOT NULL)::boolean AS verified
FROM wallet_beneficiaries b JOIN wallet_accounts a USING (entity_id, wallet_account_id)
WHERE b.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND b.saved AND b.deleted_at IS NULL
    AND (sqlc.arg(after)::text = '' OR (b.created_at, b.beneficiary_id) < (SELECT l.created_at, l.beneficiary_id FROM wallet_beneficiaries l
        WHERE l.entity_id = b.entity_id AND l.wallet_account_id = b.wallet_account_id AND l.beneficiary_id = sqlc.arg(after)))
ORDER BY b.created_at DESC, b.beneficiary_id DESC LIMIT sqlc.arg(most);

-- name: WalletPayeePlace :one
-- The target that this customer has saved for the same place. Nobody hears that somebody
-- else has it too. One place has another digest under every key, and a target under a key
-- that this process has not got might be the same one.
SELECT coalesce(max(b.beneficiary_id) FILTER (WHERE b.target_hmac = ANY(sqlc.arg(digests)::bytea[])), '')::text AS saved,
    coalesce(max(b.target_hmac_key_version) FILTER (WHERE b.target_hmac_key_version <> ALL(sqlc.arg(held)::bigint[])), 0)::integer AS unreadable
FROM wallet_beneficiaries b
WHERE b.entity_id = sqlc.arg(entity_id) AND b.wallet_account_id = sqlc.arg(wallet_account_id) AND b.saved AND b.deleted_at IS NULL;

-- name: HoldWalletPlace :exec
-- Every target of one place, whichever customer has it, and one by its own number, in case
-- it has just got another digest. Whoever closes one of them waits.
SELECT FROM wallet_beneficiaries b WHERE b.entity_id = sqlc.arg(entity_id) AND (b.target_hmac = ANY(sqlc.arg(digests)::bytea[]) OR b.beneficiary_id = sqlc.arg(own)::text) ORDER BY b.beneficiary_id FOR SHARE;

-- name: WalletPlacesClosed :one
-- Which of these digests the staff have closed, for everybody. After locks it sees what
-- they have waited for. A closed one under a key that is not at hand might be any of them.
SELECT coalesce(array_agg(DISTINCT b.target_hmac) FILTER (WHERE b.target_hmac = ANY(sqlc.arg(digests)::bytea[])), '{}')::bytea[] AS closed,
    coalesce(max(b.target_hmac_key_version) FILTER (WHERE b.target_hmac_key_version <> ALL(sqlc.arg(held)::bigint[])), 0)::integer AS unreadable
FROM wallet_beneficiaries b WHERE b.entity_id = sqlc.arg(entity_id) AND b.revoked_at IS NOT NULL;

-- name: AddWalletPayee :one
-- One that a withdrawal has written has no number of the customer.
INSERT INTO wallet_beneficiaries (entity_id, beneficiary_id, wallet_account_id, saved, client_beneficiary_id, intent_hmac, intent_hmac_key_version, currency, rail,
    target_cipher, target_key_version, target_hmac, target_hmac_key_version, display_target)
VALUES (sqlc.arg(entity_id), sqlc.arg(beneficiary_id), sqlc.arg(wallet_account_id), sqlc.arg(saved), sqlc.narg(client_beneficiary_id)::text, sqlc.narg(intent_hmac)::bytea,
    CASE WHEN sqlc.narg(intent_hmac)::bytea IS NOT NULL THEN sqlc.arg(key_version)::integer END, sqlc.arg(currency), sqlc.arg(rail),
    sqlc.arg(target_cipher), sqlc.arg(key_version)::integer, sqlc.arg(target_hmac), sqlc.arg(key_version)::integer, sqlc.arg(display_target))
RETURNING created_at;

-- name: DeleteWalletPayee :execrows
UPDATE wallet_beneficiaries b SET deleted_at = clock_timestamp() FROM wallet_accounts a
WHERE a.entity_id = b.entity_id AND a.wallet_account_id = b.wallet_account_id AND b.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid)
    AND b.beneficiary_id = sqlc.arg(beneficiary_id) AND b.saved AND b.deleted_at IS NULL;

-- name: WalletPayeeDeleted :one
SELECT EXISTS (SELECT FROM wallet_beneficiaries b JOIN wallet_accounts a USING (entity_id, wallet_account_id)
    WHERE b.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND b.beneficiary_id = sqlc.arg(beneficiary_id) AND b.deleted_at IS NOT NULL)::boolean AS deleted;

-- name: WalletTargetToken :one
-- Which target a link confirms that this customer can still use.
SELECT coalesce((SELECT t.subject_id FROM wallet_email_tokens t WHERE t.token_hash = sqlc.arg(token_hash) AND t.entity_id = sqlc.arg(entity_id) AND t.uid = sqlc.arg(uid)
    AND t.purpose = 'VERIFY_BENEFICIARY' AND t.identity_revision = sqlc.arg(identity_revision) AND t.consumed_at IS NULL AND t.voided_at IS NULL AND t.expires_at > clock_timestamp()), '')::text AS subject;

-- name: WalletCodeFresh :one
SELECT EXISTS (SELECT FROM wallet_totp_factors WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND factor_id = sqlc.arg(factor_id) AND status = 'ACTIVE' AND last_step < sqlc.arg(step)::bigint)::boolean AS fresh;

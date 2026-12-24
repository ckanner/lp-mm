-- name: PrepareWalletGuard :exec
-- While two digest keys are in use, the row under either of them is the one.
INSERT INTO wallet_login_guards (entity_id, kind, subject_hmac, subject_hmac_key_version)
SELECT sqlc.arg(entity_id)::text, sqlc.arg(kind)::text, sqlc.arg(subject_hmac)::bytea, sqlc.arg(key_version)::integer
WHERE NOT EXISTS (SELECT FROM wallet_login_guards g WHERE g.entity_id = sqlc.arg(entity_id) AND g.kind = sqlc.arg(kind) AND g.subject_hmac = ANY(sqlc.arg(digests)::bytea[]))
ON CONFLICT DO NOTHING;

-- name: CountWalletAttempt :one
-- A lock ends when it was going to end. One that is running counts one attempt
-- too many at its start and two afterwards, so its start is seen once.
WITH counted AS (
    UPDATE wallet_login_guards g SET
        failures = CASE WHEN g.locked_until > statement_timestamp() THEN sqlc.arg(allowed)::integer + 2
            WHEN g.window_from <= statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond' THEN 1 ELSE g.failures + 1 END,
        window_from = CASE WHEN g.locked_until > statement_timestamp() OR g.window_from > statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond'
            THEN g.window_from ELSE clock_timestamp() END,
        locked_until = CASE WHEN g.locked_until > statement_timestamp() THEN g.locked_until
            WHEN g.window_from > statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond' AND g.failures >= sqlc.arg(allowed)::integer
            THEN clock_timestamp() + sqlc.arg(window_us)::bigint * interval '1 microsecond' END
    WHERE g.entity_id = sqlc.arg(entity_id) AND g.kind = sqlc.arg(kind) AND g.subject_hmac = ANY(sqlc.arg(digests)::bytea[])
    RETURNING g.failures, g.locked_until
)
SELECT coalesce(max(locked_until), 'epoch')::timestamptz AS locked_until, coalesce(bool_or(locked_until IS NOT NULL AND failures <= sqlc.arg(allowed)::integer + 1), false)::boolean AS began
FROM counted;

-- name: ReturnWalletAttempt :exec
-- The right password clears its own pair. Everything else gives one attempt back.
UPDATE wallet_login_guards SET failures = CASE WHEN sqlc.arg(clear)::boolean THEN 0 ELSE greatest(failures - 1, 0) END
WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject_hmac = ANY(sqlc.arg(digests)::bytea[])
    AND (locked_until IS NULL OR locked_until <= clock_timestamp());

-- name: TakeWalletTurn :execrows
UPDATE wallet_login_guards SET failures = 1, window_from = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject_hmac = ANY(sqlc.arg(digests)::bytea[])
    AND (failures = 0 OR window_from <= statement_timestamp() - sqlc.arg(gap_us)::bigint * interval '1 microsecond');

-- name: WalletTurnEnds :one
SELECT (max(window_from) + sqlc.arg(gap_us)::bigint * interval '1 microsecond')::timestamptz AS ends
FROM wallet_login_guards WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject_hmac = ANY(sqlc.arg(digests)::bytea[]);

-- name: LockWalletAddresses :exec
-- One registration at a time. Processes may hold different keys, so there is no
-- digest that all of them would lock for one address.
SELECT pg_advisory_xact_lock(hashtextextended('wallet_users/' || sqlc.arg(entity_id)::text, 0));

-- name: UnknownWalletKey :one
-- An address under a key that this process cannot read might be the one it is
-- about to register again. One look at the index for each gap between the keys
-- that it has, and for what lies beyond the last one.
SELECT EXISTS (SELECT FROM (SELECT h.v AS held, lead(h.v, 1, 2147483648) OVER (ORDER BY h.v) AS following FROM unnest(array_append(sqlc.arg(held)::bigint[], 0)) AS h(v)) k
    CROSS JOIN LATERAL (SELECT u.uid FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.email_hmac_key_version > k.held AND u.email_hmac_key_version < k.following LIMIT 1) other)::boolean AS found;

-- name: ReturnWalletTurn :exec
UPDATE wallet_login_guards SET failures = 0 WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject_hmac = ANY(sqlc.arg(digests)::bytea[]);

-- name: NextWalletTurn :one
-- Never before the end of a turn that has begun by now.
SELECT (clock_timestamp() + sqlc.arg(gap_us)::bigint * interval '1 microsecond')::timestamptz AS ends;

-- name: KnownWalletDevice :one
SELECT EXISTS (SELECT FROM wallet_devices d JOIN wallet_users u ON u.entity_id = d.entity_id AND u.uid = d.uid
    WHERE d.device_hash = sqlc.arg(device_hash) AND d.entity_id = sqlc.arg(entity_id) AND d.identity_revision = u.identity_revision
        AND d.expires_at > clock_timestamp() AND u.status = 'ACTIVE' AND u.email_hmac = ANY(sqlc.arg(digests)::bytea[]))::boolean AS known;

-- name: AddWalletDevice :exec
INSERT INTO wallet_devices (device_hash, entity_id, uid, identity_revision, expires_at)
VALUES (sqlc.arg(device_hash), sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(identity_revision), clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond');

-- name: FindWalletUser :one
SELECT u.uid, u.status, u.identity_revision, u.login_revision, c.salt, c.password_hash, c.memory_kib, c.iterations, c.parallelism,
    EXISTS (SELECT FROM wallet_totp_factors f WHERE f.entity_id = u.entity_id AND f.uid = u.uid AND f.status = 'ACTIVE')::boolean AS two_factor
FROM wallet_users u JOIN wallet_login_credentials c ON c.entity_id = u.entity_id AND c.uid = u.uid AND c.revision = u.login_revision
WHERE u.entity_id = sqlc.arg(entity_id) AND u.email_hmac = ANY(sqlc.arg(digests)::bytea[]);

-- name: WalletAddressTaken :one
SELECT coalesce((SELECT u.uid FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.email_hmac = ANY(sqlc.arg(digests)::bytea[]) LIMIT 1), '')::text AS uid;

-- name: AddWalletUser :exec
INSERT INTO wallet_users (entity_id, uid, email_cipher, email_key_version, email_hmac, email_hmac_key_version, locale, login_revision)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(email_cipher), sqlc.arg(key_version), sqlc.arg(email_hmac), sqlc.arg(key_version), sqlc.arg(locale), 1);

-- name: AddWalletCredential :exec
INSERT INTO wallet_login_credentials (entity_id, uid, revision, algorithm, memory_kib, iterations, parallelism, salt, password_hash)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(revision), 'ARGON2ID', sqlc.arg(memory_kib), sqlc.arg(iterations), sqlc.arg(parallelism), sqlc.arg(salt), sqlc.arg(password_hash));

-- name: AddWalletToken :exec
-- The link goes to the address that the user has at this moment.
INSERT INTO wallet_email_tokens (token_hash, entity_id, uid, purpose, target_email_hmac, target_email_hmac_key_version, identity_revision, expires_at)
SELECT sqlc.arg(token_hash)::bytea, u.entity_id, u.uid, sqlc.arg(purpose)::text, u.email_hmac, u.email_hmac_key_version, u.identity_revision,
    clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond'
FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid = sqlc.arg(uid);

-- name: AddWalletMail :exec
INSERT INTO wallet_mail_outbox (entity_id, mail_id, uid, idempotency_key, template, payload_hmac, payload_hmac_key_version, payload_cipher, payload_key_version, max_attempts)
VALUES (sqlc.arg(entity_id), sqlc.arg(mail_id), sqlc.arg(uid), sqlc.arg(idempotency_key), sqlc.arg(template), sqlc.arg(payload_hmac), sqlc.arg(key_version), sqlc.arg(payload_cipher), sqlc.arg(key_version), sqlc.arg(max_attempts));

-- name: AddWalletEvent :exec
INSERT INTO wallet_security_events (entity_id, uid, kind, succeeded, reason_code, email_hmac, email_hmac_key_version, ip_hmac, ip_hmac_key_version, request_id)
VALUES (sqlc.arg(entity_id), nullif(sqlc.arg(uid)::text, ''), sqlc.arg(kind), sqlc.arg(reason_code)::text = '', sqlc.arg(reason_code), sqlc.arg(email_hmac), sqlc.narg(email_hmac_key_version), sqlc.arg(ip_hmac), sqlc.arg(ip_hmac_key_version), sqlc.arg(request_id));

-- name: LockWalletUser :one
SELECT status, identity_revision, login_revision, (email_verified_at IS NOT NULL)::boolean AS verified FROM wallet_users
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) FOR NO KEY UPDATE;

-- name: AddWalletSession :exec
INSERT INTO wallet_sessions (session_hash, entity_id, uid, csrf_hash, scope, identity_revision, expires_at)
VALUES (sqlc.arg(session_hash), sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(csrf_hash), sqlc.arg(scope), sqlc.arg(identity_revision),
    coalesce(sqlc.narg(expires_at)::timestamptz, clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond'));

-- name: ReadWalletSession :one
-- Nothing is cached: a session is alive only while its user is active and still
-- has the identity that it was opened for.
SELECT u.uid, u.email_cipher, u.email_key_version, (u.email_verified_at IS NOT NULL)::boolean AS verified, u.locale, u.identity_revision, u.registered_at,
    (u.fund_revision IS NOT NULL)::boolean AS fund_password, s.scope, s.expires_at, (s.seen_at <= clock_timestamp() - interval '1 minute')::boolean AS unseen,
    EXISTS (SELECT FROM wallet_totp_factors f WHERE f.entity_id = u.entity_id AND f.uid = u.uid AND f.status = 'ACTIVE')::boolean AS two_factor,
    coalesce((SELECT a.status FROM wallet_accounts a WHERE a.entity_id = u.entity_id AND a.uid = u.uid AND a.status <> 'PROVISIONING'),
        (SELECT k.status FROM kyc_applications k WHERE k.entity_id = u.entity_id AND k.uid = u.uid ORDER BY k.submitted_at DESC, k.version DESC LIMIT 1), 'UNSUBMITTED')::text AS kyc_status,
    (SELECT max(c.created_at + c.hours * interval '1 hour') FROM wallet_security_cooldowns c WHERE c.entity_id = u.entity_id AND c.uid = u.uid
        AND c.created_at + c.hours * interval '1 hour' > clock_timestamp())::timestamptz AS cooldown_until
FROM wallet_sessions s JOIN wallet_users u ON u.entity_id = s.entity_id AND u.uid = s.uid
WHERE s.session_hash = sqlc.arg(session_hash) AND s.csrf_hash = sqlc.arg(csrf_hash) AND s.entity_id = sqlc.arg(entity_id) AND s.revoked_at IS NULL AND s.expires_at > clock_timestamp()
    AND s.seen_at > clock_timestamp() - sqlc.arg(idle_us)::bigint * interval '1 microsecond' AND u.status = 'ACTIVE' AND u.identity_revision = s.identity_revision;

-- name: TouchWalletSession :exec
UPDATE wallet_sessions SET seen_at = clock_timestamp() WHERE session_hash = sqlc.arg(session_hash) AND revoked_at IS NULL;

-- name: RevokeWalletSession :one
WITH ended AS (
    UPDATE wallet_sessions SET revoked_at = clock_timestamp()
    WHERE session_hash = sqlc.arg(session_hash) AND csrf_hash = sqlc.arg(csrf_hash) AND entity_id = sqlc.arg(entity_id) AND revoked_at IS NULL RETURNING uid
)
SELECT coalesce((SELECT uid FROM ended), '')::text AS uid;

-- name: WalletTokenOwner :one
SELECT coalesce((SELECT t.uid FROM wallet_email_tokens t WHERE t.token_hash = sqlc.arg(token_hash) AND t.entity_id = sqlc.arg(entity_id) AND t.purpose = sqlc.arg(purpose)), '')::text AS uid;

-- name: UseWalletToken :execrows
UPDATE wallet_email_tokens SET consumed_at = clock_timestamp()
WHERE token_hash = sqlc.arg(token_hash) AND purpose = sqlc.arg(purpose) AND identity_revision = sqlc.arg(identity_revision)
    AND consumed_at IS NULL AND voided_at IS NULL AND expires_at > clock_timestamp();

-- name: VoidWalletTokens :exec
UPDATE wallet_email_tokens SET voided_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND purpose = sqlc.arg(purpose) AND consumed_at IS NULL AND voided_at IS NULL;

-- name: VerifyWalletAddress :exec
UPDATE wallet_users SET email_verified_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: DropWalletMail :exec
-- The last attempt never reported. The letter may have arrived.
UPDATE wallet_mail_outbox SET status = 'FAILED', lease_owner = NULL, lease_until = NULL, last_error = 'INTERRUPTED'
WHERE entity_id = sqlc.arg(entity_id) AND status = 'SENDING' AND lease_until <= clock_timestamp() AND attempts >= max_attempts;

-- name: ClaimWalletMail :one
UPDATE wallet_mail_outbox m SET status = 'SENDING', attempts = m.attempts + 1, lease_owner = sqlc.arg(owner),
    lease_until = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond'
WHERE m.entity_id = sqlc.arg(entity_id) AND m.mail_id = (
    SELECT d.mail_id FROM wallet_mail_outbox d WHERE d.entity_id = sqlc.arg(entity_id) AND d.attempts < d.max_attempts
        AND (d.status = 'PENDING' AND d.due_at <= clock_timestamp() OR d.status = 'SENDING' AND d.lease_until <= clock_timestamp())
    ORDER BY d.due_at, d.mail_id LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING m.mail_id, m.template, m.payload_cipher, m.payload_key_version, m.attempts,
    -- The letter is numbered by the digest of its token.
    EXISTS (SELECT FROM wallet_email_tokens t JOIN wallet_users u ON u.entity_id = t.entity_id AND u.uid = t.uid
        WHERE t.entity_id = m.entity_id AND t.uid = m.uid AND encode(t.token_hash, 'hex') = m.idempotency_key AND t.consumed_at IS NULL AND t.voided_at IS NULL
            AND t.expires_at > clock_timestamp() AND t.identity_revision = u.identity_revision AND u.status = 'ACTIVE')::boolean AS usable;

-- name: SettleWalletMail :execrows
UPDATE wallet_mail_outbox SET status = CASE WHEN sqlc.arg(status)::text = 'PENDING' AND attempts >= max_attempts THEN 'FAILED' ELSE sqlc.arg(status)::text END,
    lease_owner = NULL, lease_until = NULL, last_error = sqlc.arg(last_error), due_at = clock_timestamp() + sqlc.arg(delay_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND mail_id = sqlc.arg(mail_id) AND status = 'SENDING' AND lease_owner = sqlc.arg(owner) AND attempts = sqlc.arg(attempt);

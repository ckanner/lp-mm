-- name: PrepareWalletGuard :exec
-- While two digest keys are in use, the row under either of them is the one.
INSERT INTO wallet_login_guards (entity_id, kind, subject_hmac, subject_hmac_key_version)
SELECT sqlc.arg(entity_id)::text, sqlc.arg(kind)::text, sqlc.arg(subject_hmac)::bytea, sqlc.arg(key_version)::integer
WHERE NOT EXISTS (SELECT FROM wallet_login_guards g WHERE g.entity_id = sqlc.arg(entity_id) AND g.kind = sqlc.arg(kind) AND g.subject_hmac = ANY(sqlc.arg(digests)::bytea[]))
ON CONFLICT DO NOTHING;

-- name: CountWalletAttempt :one
-- A lock ends when it was going to end. One that is running counts one attempt
-- too many at its start and two afterwards, so its start is seen once. The lock
-- of a day lasts for the rest of that day only.
WITH counted AS (
    UPDATE wallet_login_guards g SET
        failures = CASE WHEN g.locked_until > statement_timestamp() THEN sqlc.arg(allowed)::integer + 2
            WHEN g.window_from <= statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond' THEN 1 ELSE g.failures + 1 END,
        window_from = CASE WHEN g.locked_until > statement_timestamp() OR g.window_from > statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond'
            THEN g.window_from ELSE clock_timestamp() END,
        locked_until = CASE WHEN g.locked_until > statement_timestamp() THEN g.locked_until
            WHEN g.window_from > statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond' AND g.failures >= sqlc.arg(allowed)::integer
            THEN CASE WHEN sqlc.arg(rest)::boolean THEN g.window_from ELSE clock_timestamp() END + sqlc.arg(window_us)::bigint * interval '1 microsecond' END
    WHERE g.entity_id = sqlc.arg(entity_id) AND g.kind = sqlc.arg(kind) AND g.subject_hmac = ANY(sqlc.arg(digests)::bytea[])
    RETURNING g.failures, g.locked_until, g.window_from
)
SELECT coalesce(max(locked_until), 'epoch')::timestamptz AS locked_until, coalesce(bool_or(locked_until IS NOT NULL AND failures <= sqlc.arg(allowed)::integer + 1), false)::boolean AS began,
    coalesce(max(failures), 0)::integer AS failures, coalesce(max(window_from) + sqlc.arg(window_us)::bigint * interval '1 microsecond', 'epoch')::timestamptz AS ends
FROM counted;

-- name: WalletAttemptsEnd :one
-- Until when the next attempt would be refused. Nothing is counted.
SELECT coalesce(max(CASE WHEN g.locked_until > statement_timestamp() THEN g.locked_until
    WHEN g.failures >= sqlc.arg(allowed)::integer AND g.window_from > statement_timestamp() - sqlc.arg(window_us)::bigint * interval '1 microsecond'
    THEN g.window_from + sqlc.arg(window_us)::bigint * interval '1 microsecond' END), 'epoch')::timestamptz AS ends
FROM wallet_login_guards g WHERE g.entity_id = sqlc.arg(entity_id) AND g.kind = sqlc.arg(kind) AND g.subject_hmac = ANY(sqlc.arg(digests)::bytea[]);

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

-- name: WalletEvidence :one
-- Everything that a request of this user is checked against, at one moment. An
-- enrolment that has not proved itself in time does not exist any more.
SELECT u.status, u.locale, u.email_cipher, u.email_key_version, (u.email_verified_at IS NOT NULL)::boolean AS verified,
    u.identity_revision, u.login_revision, coalesce(u.fund_revision, 0)::bigint AS fund_revision,
    c.salt, c.password_hash, c.memory_kib, c.iterations, c.parallelism,
    p.salt AS fund_salt, p.password_hash AS fund_hash, p.memory_kib AS fund_memory_kib, p.iterations AS fund_iterations, p.parallelism AS fund_parallelism,
    coalesce(a.factor_id, '')::text AS factor_id, a.secret_cipher, coalesce(a.secret_key_version, 0)::integer AS secret_key_version,
    coalesce(n.factor_id, '')::text AS pending_id, n.secret_cipher AS pending_cipher, coalesce(n.secret_key_version, 0)::integer AS pending_key_version,
    clock_timestamp()::timestamptz AS seen_at
FROM wallet_users u JOIN wallet_login_credentials c ON c.entity_id = u.entity_id AND c.uid = u.uid AND c.revision = u.login_revision
LEFT JOIN wallet_fund_passwords p ON p.entity_id = u.entity_id AND p.uid = u.uid AND p.revision = u.fund_revision
LEFT JOIN wallet_totp_factors a ON a.entity_id = u.entity_id AND a.uid = u.uid AND a.status = 'ACTIVE'
LEFT JOIN wallet_totp_factors n ON n.entity_id = u.entity_id AND n.uid = u.uid AND n.status = 'ENROLLING'
    AND n.created_at > clock_timestamp() - sqlc.arg(enrol_us)::bigint * interval '1 microsecond'
WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid = sqlc.arg(uid);

-- name: WalletAddressTaken :one
SELECT coalesce((SELECT u.uid FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.email_hmac = ANY(sqlc.arg(digests)::bytea[]) LIMIT 1), '')::text AS uid;

-- name: AddWalletUser :exec
INSERT INTO wallet_users (entity_id, uid, email_cipher, email_key_version, email_hmac, email_hmac_key_version, locale, login_revision)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(email_cipher), sqlc.arg(key_version), sqlc.arg(email_hmac), sqlc.arg(key_version), sqlc.arg(locale), 1);

-- name: AddWalletCredential :exec
INSERT INTO wallet_login_credentials (entity_id, uid, revision, algorithm, memory_kib, iterations, parallelism, salt, password_hash)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(revision), 'ARGON2ID', sqlc.arg(memory_kib), sqlc.arg(iterations), sqlc.arg(parallelism), sqlc.arg(salt), sqlc.arg(password_hash));

-- name: AddWalletToken :exec
-- The link goes to the address that the user has at this moment. The subject is the
-- payout target that it confirms, by digest.
INSERT INTO wallet_email_tokens (token_hash, entity_id, uid, purpose, subject_id, target_email_hmac, target_email_hmac_key_version, identity_revision, expires_at)
SELECT sqlc.arg(token_hash)::bytea, u.entity_id, u.uid, sqlc.arg(purpose)::text, nullif(sqlc.arg(subject)::text, ''), u.email_hmac, u.email_hmac_key_version, u.identity_revision,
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
        (SELECT k.status FROM kyc_applications k WHERE k.entity_id = u.entity_id AND k.uid = u.uid AND k.purpose = 'OPENING' ORDER BY k.submitted_at DESC, k.version DESC LIMIT 1), 'UNSUBMITTED')::text AS kyc_status,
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

-- name: LiveWalletToken :one
-- Nothing is decided here. UseWalletToken asks again under the lock of the user.
SELECT coalesce((SELECT t.uid FROM wallet_email_tokens t JOIN wallet_users u ON u.entity_id = t.entity_id AND u.uid = t.uid
    WHERE t.token_hash = sqlc.arg(token_hash) AND t.entity_id = sqlc.arg(entity_id) AND t.purpose = sqlc.arg(purpose) AND t.identity_revision = u.identity_revision
        AND u.status = 'ACTIVE' AND t.consumed_at IS NULL AND t.voided_at IS NULL AND t.expires_at > clock_timestamp()), '')::text AS uid;

-- name: UseWalletToken :execrows
-- A link for a payout target is of use to nobody who does not name that target.
UPDATE wallet_email_tokens SET consumed_at = clock_timestamp()
WHERE token_hash = sqlc.arg(token_hash) AND uid = sqlc.arg(uid) AND purpose = sqlc.arg(purpose) AND identity_revision = sqlc.arg(identity_revision)
    AND (purpose <> 'VERIFY_BENEFICIARY' OR subject_id = sqlc.arg(subject)::text)
    AND consumed_at IS NULL AND voided_at IS NULL AND expires_at > clock_timestamp();

-- name: VoidWalletTokens :exec
UPDATE wallet_email_tokens SET voided_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND purpose = sqlc.arg(purpose) AND consumed_at IS NULL AND voided_at IS NULL;

-- name: VerifyWalletAddress :exec
UPDATE wallet_users SET email_verified_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: SpendWalletCode :execrows
-- The window of a code is used once, whoever comes first.
UPDATE wallet_totp_factors SET last_step = sqlc.arg(step)::bigint
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND factor_id = sqlc.arg(factor_id) AND status = 'ACTIVE' AND last_step < sqlc.arg(step)::bigint;

-- name: DropWalletEnrolment :exec
UPDATE wallet_totp_factors SET status = 'RETIRED' WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND status = 'ENROLLING';

-- name: AddWalletFactor :one
INSERT INTO wallet_totp_factors (entity_id, factor_id, uid, secret_cipher, secret_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(factor_id), sqlc.arg(uid), sqlc.arg(secret_cipher), sqlc.arg(key_version))
RETURNING (created_at + sqlc.arg(enrol_us)::bigint * interval '1 microsecond')::timestamptz AS expires_at;

-- name: WalletEnrolment :one
SELECT coalesce((SELECT f.factor_id FROM wallet_totp_factors f WHERE f.entity_id = sqlc.arg(entity_id) AND f.uid = sqlc.arg(uid) AND f.status = 'ENROLLING'
    AND f.created_at > clock_timestamp() - sqlc.arg(enrol_us)::bigint * interval '1 microsecond'), '')::text AS factor_id;

-- name: RetireWalletFactor :exec
UPDATE wallet_totp_factors SET status = 'RETIRED' WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND status = 'ACTIVE';

-- name: ActivateWalletFactor :exec
-- The code that proves the new authenticator is spent with it.
UPDATE wallet_totp_factors SET status = 'ACTIVE', last_step = sqlc.arg(step) WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND factor_id = sqlc.arg(factor_id);

-- name: AddWalletFundPassword :one
INSERT INTO wallet_fund_passwords (entity_id, uid, revision, algorithm, memory_kib, iterations, parallelism, salt, password_hash)
SELECT sqlc.arg(entity_id)::text, sqlc.arg(uid)::text, coalesce(max(p.revision), 0) + 1, 'ARGON2ID', sqlc.arg(memory_kib)::integer, sqlc.arg(iterations)::integer, sqlc.arg(parallelism)::integer,
    sqlc.arg(salt)::bytea, sqlc.arg(password_hash)::bytea
FROM wallet_fund_passwords p WHERE p.entity_id = sqlc.arg(entity_id) AND p.uid = sqlc.arg(uid)
RETURNING revision;

-- name: MoveWalletUser :one
UPDATE wallet_users SET login_revision = coalesce(sqlc.narg(login_revision)::bigint, login_revision), fund_revision = coalesce(sqlc.narg(fund_revision)::bigint, fund_revision),
    identity_revision = identity_revision + 1
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) RETURNING identity_revision;

-- name: EndWalletIdentity :exec
-- Whatever was issued to the identity that has just ended: links, the change of
-- the address, a request for recovery, an enrolment and every session.
WITH links AS (
    UPDATE wallet_email_tokens t SET voided_at = clock_timestamp() WHERE t.entity_id = sqlc.arg(entity_id) AND t.uid = sqlc.arg(uid) AND t.consumed_at IS NULL AND t.voided_at IS NULL
), changes AS (
    UPDATE wallet_email_changes c SET status = 'CANCELLED' WHERE c.entity_id = sqlc.arg(entity_id) AND c.uid = sqlc.arg(uid) AND c.status = 'PENDING'
), requests AS (
    UPDATE wallet_recoveries r SET status = 'REJECTED', decided_by = 'system:identity-change', decided_at = clock_timestamp(), reason = 'the identity has changed since the request'
    WHERE r.entity_id = sqlc.arg(entity_id) AND r.uid = sqlc.arg(uid) AND r.status = 'PENDING_REVIEW'
), factors AS (
    UPDATE wallet_totp_factors f SET status = 'RETIRED' WHERE f.entity_id = sqlc.arg(entity_id) AND f.uid = sqlc.arg(uid) AND f.status = 'ENROLLING'
)
UPDATE wallet_sessions s SET revoked_at = clock_timestamp() WHERE s.entity_id = sqlc.arg(entity_id) AND s.uid = sqlc.arg(uid) AND s.revoked_at IS NULL;

-- name: AddWalletCooldown :exec
INSERT INTO wallet_security_cooldowns (entity_id, cooldown_id, uid, reason, hours)
VALUES (sqlc.arg(entity_id), sqlc.arg(cooldown_id), sqlc.arg(uid), sqlc.arg(reason), sqlc.arg(hours));

-- name: SetWalletLocale :exec
UPDATE wallet_users SET locale = sqlc.arg(locale) WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: CloseWalletEmailChange :execrows
WITH links AS (
    UPDATE wallet_email_tokens t SET voided_at = clock_timestamp() WHERE t.entity_id = sqlc.arg(entity_id) AND t.uid = sqlc.arg(uid) AND t.purpose = 'CHANGE_EMAIL' AND t.consumed_at IS NULL AND t.voided_at IS NULL
)
UPDATE wallet_email_changes c SET status = CASE WHEN c.expires_at <= clock_timestamp() THEN 'EXPIRED' ELSE 'CANCELLED' END
WHERE c.entity_id = sqlc.arg(entity_id) AND c.uid = sqlc.arg(uid) AND c.status = 'PENDING';

-- name: AddWalletEmailChange :exec
-- Both digests use the key of the address that the user has now, because the
-- table compares them.
INSERT INTO wallet_email_changes (entity_id, change_id, uid, old_email_hmac, old_email_hmac_key_version, new_email_cipher, new_email_key_version, new_email_hmac, new_email_hmac_key_version,
    old_required, identity_revision, expires_at)
SELECT u.entity_id, sqlc.arg(change_id)::text, u.uid, u.email_hmac, u.email_hmac_key_version, sqlc.arg(new_email_cipher)::bytea, sqlc.arg(key_version)::integer,
    (sqlc.arg(digests)::bytea[])[array_position(sqlc.arg(versions)::integer[], u.email_hmac_key_version)], u.email_hmac_key_version,
    u.email_verified_at IS NOT NULL, u.identity_revision, clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond'
FROM wallet_users u WHERE u.entity_id = sqlc.arg(entity_id) AND u.uid = sqlc.arg(uid);

-- name: AddWalletChangeToken :exec
-- Both links end together with the change.
INSERT INTO wallet_email_tokens (token_hash, entity_id, uid, purpose, subject_id, target_email_hmac, target_email_hmac_key_version, identity_revision, expires_at)
SELECT sqlc.arg(token_hash)::bytea, c.entity_id, c.uid, 'CHANGE_EMAIL', c.change_id, CASE WHEN sqlc.arg(old_side)::boolean THEN c.old_email_hmac ELSE c.new_email_hmac END,
    c.new_email_hmac_key_version, c.identity_revision, c.expires_at
FROM wallet_email_changes c WHERE c.entity_id = sqlc.arg(entity_id) AND c.change_id = sqlc.arg(change_id);

-- name: WalletEmailChange :one
SELECT change_id, new_email_cipher, new_email_key_version, old_required, (old_confirmed_at IS NOT NULL)::boolean AS old_confirmed, (new_confirmed_at IS NOT NULL)::boolean AS new_confirmed,
    (CASE WHEN status = 'PENDING' AND expires_at <= clock_timestamp() THEN 'EXPIRED' ELSE status END)::text AS status, expires_at,
    (created_at + sqlc.arg(gap_us)::bigint * interval '1 microsecond')::timestamptz AS resend_at
FROM wallet_email_changes WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) ORDER BY created_at DESC LIMIT 1;

-- name: WalletChangeOfLink :one
SELECT c.uid, c.change_id, c.new_email_cipher, c.new_email_key_version, (t.target_email_hmac = c.old_email_hmac)::boolean AS old_side
FROM wallet_email_tokens t JOIN wallet_email_changes c ON c.entity_id = t.entity_id AND c.uid = t.uid AND c.change_id = t.subject_id
WHERE t.token_hash = sqlc.arg(token_hash) AND t.entity_id = sqlc.arg(entity_id) AND t.purpose = 'CHANGE_EMAIL';

-- name: ConfirmWalletOldAddress :one
UPDATE wallet_email_changes SET old_confirmed_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity_id) AND change_id = sqlc.arg(change_id) AND status = 'PENDING'
RETURNING (new_confirmed_at IS NOT NULL)::boolean AS complete;

-- name: ConfirmWalletNewAddress :one
UPDATE wallet_email_changes SET new_confirmed_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity_id) AND change_id = sqlc.arg(change_id) AND status = 'PENDING'
RETURNING (old_confirmed_at IS NOT NULL OR NOT old_required)::boolean AS complete;

-- name: CompleteWalletChange :exec
UPDATE wallet_email_changes SET status = 'COMPLETED' WHERE entity_id = sqlc.arg(entity_id) AND change_id = sqlc.arg(change_id);

-- name: MoveWalletAddress :exec
-- Its own link has verified the new address.
UPDATE wallet_users u SET email_cipher = c.new_email_cipher, email_key_version = c.new_email_key_version, email_hmac = c.new_email_hmac, email_hmac_key_version = c.new_email_hmac_key_version,
    email_verified_at = clock_timestamp(), identity_revision = u.identity_revision + 1
FROM wallet_email_changes c WHERE c.entity_id = sqlc.arg(entity_id) AND c.change_id = sqlc.arg(change_id) AND u.entity_id = c.entity_id AND u.uid = c.uid;

-- name: LockWalletDocument :one
-- Its owner sent it for this purpose, and nobody has refused, replaced or removed it.
SELECT attachment_id FROM kyc_attachments WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND attachment_id = sqlc.arg(attachment_id) AND slot = 'recoveryIdentity'
    AND detached_at IS NULL AND scan_status <> 'REJECTED' FOR SHARE;

-- name: AddWalletRecovery :exec
INSERT INTO wallet_recoveries (entity_id, recovery_id, uid, kind, attachment_id, fund_revision, identity_revision)
VALUES (sqlc.arg(entity_id), sqlc.arg(recovery_id), sqlc.arg(uid), sqlc.arg(kind), sqlc.narg(attachment_id), sqlc.narg(fund_revision), sqlc.arg(identity_revision));

-- name: WalletRecovery :one
-- A request that nobody decided in time is over, also before anything says so.
SELECT r.recovery_id, r.kind, (CASE WHEN o.over THEN 'REJECTED' ELSE r.status END)::text AS status, r.created_at, (CASE WHEN o.over THEN o.ends ELSE r.decided_at END)::timestamptz AS decided_at
FROM wallet_recoveries r CROSS JOIN LATERAL (SELECT e.ends, r.status = 'PENDING_REVIEW' AND e.ends <= clock_timestamp() AS over
    FROM (SELECT r.created_at + sqlc.arg(life_us)::bigint * interval '1 microsecond' AS ends) e) o
WHERE r.entity_id = sqlc.arg(entity_id) AND r.uid = sqlc.arg(uid) ORDER BY r.created_at DESC LIMIT 1;

-- name: EndWalletRecovery :execrows
UPDATE wallet_recoveries SET status = 'REJECTED', decided_by = 'system:expired', decided_at = clock_timestamp(), reason = 'nobody has decided in time'
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND status = 'PENDING_REVIEW'
    AND created_at <= clock_timestamp() - sqlc.arg(life_us)::bigint * interval '1 microsecond';

-- name: WalletRecoveryOwner :one
SELECT coalesce((SELECT r.uid FROM wallet_recoveries r WHERE r.entity_id = sqlc.arg(entity_id) AND r.recovery_id = sqlc.arg(recovery_id)), '')::text AS uid;

-- name: ReadWalletRecovery :one
-- Read under the lock of its user, which every change of it takes first. A
-- document counts once it has passed the scanner.
SELECT kind, status, fund_revision, identity_revision, coalesce(reviewed_by, '')::text AS reviewed_by, (attachment_id IS NULL OR EXISTS (
    SELECT FROM kyc_attachments a WHERE a.entity_id = r.entity_id AND a.uid = r.uid AND a.attachment_id = r.attachment_id AND a.scan_status = 'CLEAN'))::boolean AS checked
FROM wallet_recoveries r WHERE r.entity_id = sqlc.arg(entity_id) AND r.recovery_id = sqlc.arg(recovery_id);

-- name: ReviewWalletRecovery :exec
UPDATE wallet_recoveries SET reviewed_by = sqlc.arg(reviewer), reviewed_at = clock_timestamp(), review_reason = sqlc.arg(reason) WHERE entity_id = sqlc.arg(entity_id) AND recovery_id = sqlc.arg(recovery_id);

-- name: DecideWalletRecovery :exec
UPDATE wallet_recoveries SET status = sqlc.arg(status), decided_by = sqlc.arg(reviewer), decided_at = clock_timestamp(), reason = sqlc.arg(reason)
WHERE entity_id = sqlc.arg(entity_id) AND recovery_id = sqlc.arg(recovery_id);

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
    -- A letter with a link is numbered by the digest of its token.
    (m.template = 'mail.accountExists' OR EXISTS (SELECT FROM wallet_email_tokens t JOIN wallet_users u ON u.entity_id = t.entity_id AND u.uid = t.uid
        WHERE t.entity_id = m.entity_id AND t.uid = m.uid AND encode(t.token_hash, 'hex') = m.idempotency_key AND t.consumed_at IS NULL AND t.voided_at IS NULL
            AND t.expires_at > clock_timestamp() AND t.identity_revision = u.identity_revision AND u.status = 'ACTIVE'))::boolean AS usable;

-- name: SettleWalletMail :execrows
UPDATE wallet_mail_outbox SET status = CASE WHEN sqlc.arg(status)::text = 'PENDING' AND attempts >= max_attempts THEN 'FAILED' ELSE sqlc.arg(status)::text END,
    lease_owner = NULL, lease_until = NULL, last_error = sqlc.arg(last_error), due_at = clock_timestamp() + sqlc.arg(delay_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND mail_id = sqlc.arg(mail_id) AND status = 'SENDING' AND lease_owner = sqlc.arg(owner) AND attempts = sqlc.arg(attempt);

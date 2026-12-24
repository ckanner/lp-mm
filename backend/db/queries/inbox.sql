-- name: StoreChannelEvent :execrows
INSERT INTO channel_webhook_events (provider, delivery_event_id, entity_id, kind, subject, content_hmac, content_hmac_key_version,
    raw_cipher, raw_key_version, detail, evidence_cipher, evidence_key_version, counterparty_cipher, counterparty_key_version, occurred_at)
VALUES (sqlc.arg(provider), sqlc.arg(event_id), sqlc.arg(entity_id), sqlc.arg(kind), sqlc.arg(subject), sqlc.arg(content_hmac), sqlc.arg(key_version),
    sqlc.arg(raw_cipher), sqlc.arg(key_version), sqlc.arg(detail), sqlc.arg(evidence_cipher), sqlc.arg(key_version), sqlc.narg(counterparty_cipher), sqlc.narg(counterparty_key_version),
    sqlc.narg(occurred_at))
ON CONFLICT DO NOTHING;

-- name: LockChannelEvent :one
SELECT kind, subject, content_hmac, content_hmac_key_version, raw_cipher, raw_key_version, evidence_cipher, evidence_key_version,
    counterparty_cipher, coalesce(counterparty_key_version, 0)::integer AS counterparty_key_version, occurred_at,
    state, attempts, failures, coalesce(lease_until > clock_timestamp(), false)::boolean AS busy,
    coalesce(disposition, '') AS disposition, coalesce(reference, '') AS reference, coalesce(unverified, false) AS unverified, coalesce(cost_conflict, '') AS cost_conflict
FROM channel_webhook_events WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id)
FOR UPDATE;

-- name: StoreChannelConflict :exec
INSERT INTO channel_webhook_conflicts (provider, delivery_event_id, content_hmac, content_hmac_key_version, raw_cipher, raw_key_version)
VALUES (sqlc.arg(provider), sqlc.arg(event_id), sqlc.arg(content_hmac), sqlc.arg(content_hmac_key_version), sqlc.arg(raw_cipher), sqlc.arg(raw_key_version))
ON CONFLICT DO NOTHING;

-- name: BeginChannelAttempt :exec
-- Counted before it starts. If the process dies, the event is due again once
-- both the lease and the delay are over.
UPDATE channel_webhook_events SET attempts = attempts + 1, failures = failures + 1,
    lease_until = statement_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond',
    due_at = statement_timestamp() + greatest(sqlc.arg(lease_us)::bigint, sqlc.arg(delay_us)::bigint) * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id);

-- name: FailChannelAttempt :one
-- Only the latest attempt may report, and only once: its lease ends with the
-- report, with Release and with the next attempt.
UPDATE channel_webhook_events SET lease_until = NULL, last_error = sqlc.arg(code), failures = failures - sqlc.arg(refund)::integer,
    due_at = clock_timestamp() + sqlc.arg(delay_us)::bigint * interval '1 microsecond',
    state = CASE WHEN failures - sqlc.arg(refund)::integer >= sqlc.arg(failure_limit)::integer THEN 'SUSPENDED' ELSE state END,
    suspended_at = CASE WHEN failures - sqlc.arg(refund)::integer >= sqlc.arg(failure_limit)::integer THEN clock_timestamp() END
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id)
    AND attempts = sqlc.arg(attempt) AND lease_until IS NOT NULL
RETURNING state;

-- name: SuspendChannelEvent :exec
-- The row is locked, and the last attempt has never come back.
UPDATE channel_webhook_events SET state = 'SUSPENDED', lease_until = NULL, last_error = 'INTERRUPTED', suspended_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id);

-- name: FinishChannelEvent :exec
UPDATE channel_webhook_events SET state = 'PROCESSED', lease_until = NULL, last_error = '', disposition = sqlc.arg(disposition)::text,
    reference = nullif(sqlc.arg(reference)::text, ''), unverified = sqlc.arg(unverified)::boolean, cost_conflict = nullif(sqlc.arg(cost_conflict)::text, ''), processed_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id);

-- name: ReleaseChannelEvent :exec
UPDATE channel_webhook_events SET state = 'RECEIVED', failures = 0, lease_until = NULL, due_at = clock_timestamp(), suspended_at = NULL,
    released_by = sqlc.arg(released_by)::text, release_reference = sqlc.arg(release_reference)::text, released_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND delivery_event_id = sqlc.arg(event_id);

-- name: PendingChannelEvents :many
SELECT provider, delivery_event_id FROM channel_webhook_events WHERE entity_id = sqlc.arg(entity_id) AND state = 'RECEIVED'
ORDER BY attempts, received_at, provider, delivery_event_id LIMIT sqlc.arg(page);

-- name: ClaimChannelEvents :many
-- An event whose row is locked is being consumed or claimed right now. One with a
-- live lease is not due either: see BeginChannelAttempt.
WITH due AS MATERIALIZED (
    SELECT w.provider, w.delivery_event_id FROM channel_webhook_events w
    WHERE w.entity_id = sqlc.arg(entity_id) AND w.state = 'RECEIVED' AND w.due_at <= clock_timestamp()
    ORDER BY w.attempts, w.received_at, w.provider, w.delivery_event_id LIMIT sqlc.arg(page) FOR UPDATE SKIP LOCKED
), taken AS (
    UPDATE channel_webhook_events e SET due_at = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond'
    FROM due WHERE e.provider = due.provider AND e.delivery_event_id = due.delivery_event_id
    RETURNING e.provider, e.delivery_event_id, e.attempts, e.received_at
)
SELECT provider, delivery_event_id FROM taken ORDER BY attempts, received_at, provider, delivery_event_id;

-- name: ChannelBacklog :one
SELECT count(*) FILTER (WHERE state = 'RECEIVED') AS waiting, count(*) FILTER (WHERE state = 'RECEIVED' AND last_error = 'KEY_MISSING') AS key_missing,
    count(*) FILTER (WHERE state = 'SUSPENDED') AS suspended, min(received_at)::timestamptz AS oldest
FROM channel_webhook_events WHERE entity_id = sqlc.arg(entity_id) AND state <> 'PROCESSED';

-- name: OpenChannelFact :exec
INSERT INTO channel_facts (entity_id, subject) VALUES (sqlc.arg(entity_id), sqlc.arg(subject))
ON CONFLICT DO NOTHING;

-- name: LockChannelFact :one
SELECT stage, outcome, trim_scale(progress)::text AS progress, registered, unverified, observed_at,
    coalesce(cost_asset, '') AS cost_asset, coalesce(trim_scale(cost_amount)::text, '0')::text AS cost_amount, cost_at,
    coalesce(cost_stage, 'NONE') AS cost_stage, coalesce(trim_scale(cost_progress)::text, '0')::text AS cost_progress, cost_conflicts,
    coalesce(source_channel, '') AS source_channel, coalesce(source_reference, '') AS source_reference
FROM channel_facts WHERE entity_id = sqlc.arg(entity_id) AND subject = sqlc.arg(subject) FOR UPDATE;

-- name: ChannelFactSeals :many
-- After the lock, or it would show what was there before the wait.
SELECT name, seal_hmac, seal_hmac_key_version FROM channel_fact_seals WHERE entity_id = sqlc.arg(entity_id) AND subject = sqlc.arg(subject);

-- name: SaveChannelFact :execrows
UPDATE channel_facts SET stage = sqlc.arg(stage), outcome = sqlc.arg(outcome), progress = sqlc.arg(progress)::text::numeric, registered = sqlc.arg(registered), unverified = sqlc.arg(unverified),
    observed_at = sqlc.narg(observed_at), cost_asset = nullif(sqlc.arg(cost_asset)::text, ''),
    cost_amount = CASE WHEN sqlc.arg(cost_asset)::text <> '' THEN sqlc.arg(cost_amount)::text::numeric END, cost_at = sqlc.narg(cost_at),
    cost_stage = CASE WHEN sqlc.arg(cost_asset)::text <> '' THEN sqlc.arg(cost_stage)::text END,
    cost_progress = CASE WHEN sqlc.arg(cost_asset)::text <> '' THEN sqlc.arg(cost_progress)::text::numeric END, cost_conflicts = sqlc.arg(cost_conflicts)::text[],
    source_channel = sqlc.arg(source_channel)::text, source_reference = nullif(sqlc.arg(source_reference)::text, '')
WHERE entity_id = sqlc.arg(entity_id) AND subject = sqlc.arg(subject);

-- name: SaveChannelSeal :exec
-- A later key replaces an equal seal only while the owner has it registered.
-- Until then the old seal stays, which is as good. Another digest under the same
-- key is a contradiction, and the table refuses it.
INSERT INTO channel_fact_seals AS s (entity_id, subject, name, seal_hmac, seal_hmac_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(subject), sqlc.arg(name), sqlc.arg(seal_hmac), sqlc.arg(key_version))
ON CONFLICT (entity_id, subject, name) DO UPDATE SET seal_hmac = excluded.seal_hmac, seal_hmac_key_version = excluded.seal_hmac_key_version
WHERE s.seal_hmac <> excluded.seal_hmac AND (s.seal_hmac_key_version = excluded.seal_hmac_key_version
    OR s.seal_hmac_key_version < excluded.seal_hmac_key_version AND EXISTS (SELECT FROM wallet_key_versions v
        WHERE v.table_name = 'channel_fact_seals' AND v.key_column = 'seal_hmac_key_version' AND v.key_version = excluded.seal_hmac_key_version AND v.closed_at IS NULL));

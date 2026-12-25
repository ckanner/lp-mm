-- Questions to the providers. A row is the last thing that a transaction changes,
-- after the guard, the facts, the business records and the ledger.

-- name: GuardChannel :exec
-- One transaction at a time for everything about this name.
SELECT pg_advisory_xact_lock(hashtextextended('channel/' || sqlc.arg(entity_id)::text || '/' || sqlc.arg(name)::text, 0));

-- name: AskChannelLookup :execrows
-- A message counts as one trigger, and a question of our own as none. An open
-- question only becomes due sooner, and never at once after the last one about the
-- same thing, also if that has ended. No row means that there is no room.
INSERT INTO channel_lookups AS l (entity_id, provider, environment, kind, reference, recorded, triggers, case_ids, due_at,
    provider_account, asset, network, external_tx_id, line_index)
SELECT sqlc.arg(entity_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(kind), sqlc.arg(reference), sqlc.arg(recorded)::boolean, sqlc.arg(triggers)::integer, coalesce(sqlc.arg(case_ids)::bigint[], '{}'),
    greatest(clock_timestamp() + sqlc.arg(wait_us)::bigint * interval '1 microsecond', (SELECT max(o.asked_at) FROM channel_lookups o WHERE o.entity_id = sqlc.arg(entity_id)
        AND o.provider = sqlc.arg(provider) AND o.environment = sqlc.arg(environment) AND o.kind = sqlc.arg(kind) AND o.reference = sqlc.arg(reference)) + sqlc.arg(gap_us)::bigint * interval '1 microsecond'),
    sqlc.narg(provider_account)::text, sqlc.narg(asset)::text, sqlc.narg(network)::text, sqlc.narg(external_tx_id)::text, sqlc.narg(line_index)::integer
WHERE sqlc.arg(recorded)::boolean
    OR EXISTS (SELECT FROM channel_lookups o WHERE o.entity_id = sqlc.arg(entity_id) AND o.provider = sqlc.arg(provider) AND o.environment = sqlc.arg(environment)
        AND o.kind = sqlc.arg(kind) AND o.reference = sqlc.arg(reference) AND o.ended_at IS NULL)
    OR (SELECT count(*) FROM channel_lookups o WHERE o.entity_id = sqlc.arg(entity_id) AND o.provider = sqlc.arg(provider) AND o.environment = sqlc.arg(environment)
        AND o.kind = sqlc.arg(kind) AND NOT o.recorded AND o.ended_at IS NULL) < sqlc.arg(room)::integer
ON CONFLICT (entity_id, provider, environment, kind, reference) WHERE ended_at IS NULL
DO UPDATE SET triggers = l.triggers + excluded.triggers, recorded = l.recorded OR excluded.recorded, case_ids = l.case_ids || excluded.case_ids, due_at = least(l.due_at, excluded.due_at);

-- name: NextChannelLookup :one
-- What has a record of ours comes first, and then what has waited longest. The
-- caller may ask for one of the two only, to give each a pace of its own.
SELECT lookup_id, reference, recorded, coalesce(provider_account, '') AS provider_account, coalesce(asset, '') AS asset, coalesce(network, '') AS network,
    coalesce(external_tx_id, '') AS external_tx_id, coalesce(line_index, 0)::integer AS line_index
FROM channel_lookups
WHERE entity_id = sqlc.arg(entity_id) AND provider = sqlc.arg(provider) AND environment = sqlc.arg(environment) AND kind = sqlc.arg(kind)
    AND ended_at IS NULL AND due_at <= clock_timestamp() AND (claimed_until IS NULL OR claimed_until <= clock_timestamp())
    AND recorded = coalesce(sqlc.narg(recorded)::boolean, recorded)
ORDER BY recorded DESC, due_at, lookup_id LIMIT 1 FOR UPDATE SKIP LOCKED;

-- name: ClaimChannelLookup :one
-- The caller has locked the row and found it due, without a lease that still runs.
UPDATE channel_lookups SET claimed_by = sqlc.arg(claimed_by)::text, claimed_until = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond',
    claimed_triggers = triggers, attempts = attempts + 1
WHERE lookup_id = sqlc.arg(lookup_id) RETURNING attempts, claimed_until, misses, case_ids;

-- name: SettleChannelLookup :execrows
-- The last statement with an answer. No row means that somebody else has the
-- question by now, and then nothing of the answer may stay. Without a result the
-- question goes on after the wait. A message in the meantime asks again as soon as
-- the gap allows. The cases in returned are open again and wait for nothing more.
UPDATE channel_lookups SET claimed_by = NULL, claimed_until = NULL, misses = misses + sqlc.arg(missed)::boolean::integer,
    case_ids = ARRAY(SELECT c FROM unnest(case_ids) c WHERE c <> ALL (coalesce(sqlc.arg(returned)::bigint[], '{}'))),
    result = CASE WHEN triggers = claimed_triggers THEN sqlc.narg(result)::text END,
    ended_at = CASE WHEN triggers = claimed_triggers AND sqlc.narg(result)::text IS NOT NULL THEN clock_timestamp() END,
    due_at = CASE WHEN triggers = claimed_triggers THEN clock_timestamp() + sqlc.arg(wait_us)::bigint * interval '1 microsecond'
        ELSE greatest(clock_timestamp(), asked_at + sqlc.arg(gap_us)::bigint * interval '1 microsecond') END
WHERE lookup_id = sqlc.arg(lookup_id) AND claimed_by = sqlc.arg(claimed_by)::text AND attempts = sqlc.arg(attempt) AND ended_at IS NULL;

-- name: CloseChannelLookup :exec
-- Nobody needs the answer any more, also if somebody is asking right now.
UPDATE channel_lookups SET claimed_by = NULL, claimed_until = NULL, claimed_triggers = triggers, result = 'CLOSED', ended_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND reference = sqlc.arg(reference) AND ended_at IS NULL;

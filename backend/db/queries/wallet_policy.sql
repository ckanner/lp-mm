-- What two people decide about the wallet and one may stop. A version is written from
-- its proposal, and the trigger of its table publishes the proposal with it.

-- name: WalletPolicies :many
-- The versions that apply: of one series, or of all without a kind.
SELECT DISTINCT ON (x.kind, x.key) x.kind::text AS kind, x.key::text AS key, x.version::bigint AS version,
    wallet_policy_content(x.fact, x.count, x.series)::jsonb AS content, p.proposal_id, p.stop, p.reason, p.requested_by,
    coalesce(p.decided_by, '')::text AS decided_by, (extract(epoch FROM p.decided_at) * 1000000)::bigint AS decided_us
FROM (
    SELECT 'WITHDRAW_LIMITS' AS kind, l.currency AS key, l.version, to_jsonb(l) AS fact, 'version' AS count, '{currency}'::text[] AS series, l.entity_id, l.proposal_id
    FROM withdraw_auto_policies l
    UNION ALL
    SELECT 'WITHDRAW_FEES', concat_ws('/', f.rail, f.charge_bearer), f.revision, to_jsonb(f), 'revision', '{rail,charge_bearer}', f.entity_id, f.proposal_id
    FROM withdraw_fee_policies f
    UNION ALL
    SELECT 'WALLET_CONTROL', c.control, c.version, to_jsonb(c), 'version', '{control}', c.entity_id, c.proposal_id
    FROM wallet_controls c
    UNION ALL
    SELECT 'RECON_LIMITS', r.scope, r.version, to_jsonb(r), 'version', '{scope}', r.entity_id, r.proposal_id
    FROM wallet_recon_policies r
) x JOIN wallet_policy_proposals p USING (entity_id, proposal_id)
WHERE x.entity_id = sqlc.arg(entity)::text AND (sqlc.arg(kind)::text = '' OR x.kind = sqlc.arg(kind) AND x.key = sqlc.arg(key)::text)
ORDER BY x.kind, x.key, x.version DESC;

-- name: ProposeWalletPolicy :exec
INSERT INTO wallet_policy_proposals (entity_id, proposal_id, kind, key, expected_version, content, reason, requested_by, expires_at)
VALUES (sqlc.arg(entity), sqlc.arg(proposal_id), sqlc.arg(kind), sqlc.arg(key), sqlc.arg(expected), sqlc.arg(content), sqlc.arg(reason), sqlc.arg(actor),
    clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond');

-- name: StopWalletPolicy :exec
-- One person stops, so this is the proposal and the decision.
INSERT INTO wallet_policy_proposals (entity_id, proposal_id, kind, key, expected_version, content, stop, reason, requested_by, expires_at,
    decided_by, decided_at, decision_id, decision_reason)
VALUES (sqlc.arg(entity), sqlc.arg(proposal_id), sqlc.arg(kind), sqlc.arg(key), sqlc.arg(expected), sqlc.arg(content), true, sqlc.arg(reason)::text, sqlc.arg(actor)::text,
    clock_timestamp() + sqlc.arg(life_us)::bigint * interval '1 microsecond', sqlc.arg(actor)::text, clock_timestamp(), sqlc.arg(proposal_id), sqlc.arg(reason)::text);

-- name: EndWalletProposals :exec
-- A stop ends every proposal of the series that is still open, also where it changes
-- nothing itself. Whoever approves one later is told that it is overtaken.
UPDATE wallet_policy_proposals SET status = 'STALE', decided_by = sqlc.arg(actor)::text, decided_at = clock_timestamp(), decision_id = sqlc.arg(decision_id)::text, decision_reason = sqlc.arg(reason)::text
WHERE entity_id = sqlc.arg(entity) AND kind = sqlc.arg(kind) AND key = sqlc.arg(key) AND status = 'PROPOSED';

-- name: WalletProposalSeries :one
-- What to lock before the proposal itself. It never changes.
SELECT kind, key FROM wallet_policy_proposals WHERE entity_id = sqlc.arg(entity) AND proposal_id = sqlc.arg(proposal_id);

-- name: LockWalletProposal :one
SELECT kind, key, expected_version, content, status, requested_by
FROM wallet_policy_proposals WHERE entity_id = sqlc.arg(entity) AND proposal_id = sqlc.arg(proposal_id) FOR UPDATE;

-- name: DecideWalletProposal :one
-- An approved one stays open until its version is written. Whether this was in time goes
-- by the moment that is recorded with it, which is also what the version is checked by.
UPDATE wallet_policy_proposals SET status = sqlc.arg(status), decided_by = sqlc.arg(actor)::text, decided_at = clock_timestamp(), decision_id = sqlc.arg(decision_id)::text, decision_reason = sqlc.arg(reason)::text
WHERE entity_id = sqlc.arg(entity) AND proposal_id = sqlc.arg(proposal_id)
RETURNING (expires_at > decided_at)::boolean AS in_time;

-- name: PublishWithdrawLimits :one
INSERT INTO withdraw_auto_policies (entity_id, currency, version, single_limit, client_day_limit, global_hour_limit, global_day_limit, target_cooldown_hours, review_single_limit,
    proposal_id, requested_by, approved_by)
SELECT p.entity_id, p.key, p.expected_version + 1, (p.content->>'single_limit')::numeric, (p.content->>'client_day_limit')::numeric, (p.content->>'global_hour_limit')::numeric,
    (p.content->>'global_day_limit')::numeric, (p.content->>'target_cooldown_hours')::integer, (p.content->>'review_single_limit')::numeric,
    p.proposal_id, p.requested_by, CASE WHEN NOT p.stop THEN p.decided_by END
FROM wallet_policy_proposals p WHERE p.entity_id = sqlc.arg(entity) AND p.proposal_id = sqlc.arg(proposal_id)
RETURNING version;

-- name: PublishWithdrawFees :one
-- All fees share one count.
INSERT INTO withdraw_fee_policies (entity_id, revision, rail, charge_bearer, fixed_fee, fee_rate, min_amount, max_amount, proposal_id, requested_by, approved_by)
SELECT p.entity_id, (SELECT coalesce(max(f.revision), 0) + 1 FROM withdraw_fee_policies f WHERE f.entity_id = p.entity_id), split_part(p.key, '/', 1), nullif(split_part(p.key, '/', 2), ''),
    (p.content->>'fixed_fee')::numeric, (p.content->>'fee_rate')::numeric, (p.content->>'min_amount')::numeric, (p.content->>'max_amount')::numeric,
    p.proposal_id, p.requested_by, p.decided_by
FROM wallet_policy_proposals p WHERE p.entity_id = sqlc.arg(entity) AND p.proposal_id = sqlc.arg(proposal_id)
RETURNING revision;

-- name: PublishReconLimits :one
INSERT INTO wallet_recon_policies (entity_id, scope, version, zone, window_seconds, statement_seconds, health_seconds, kyt_pending_seconds, confirming_lag_seconds,
    payout_listed_seconds, cost_listed_seconds, return_listed_seconds, booked_ahead_seconds, platform_unclaimed_seconds, proposal_id, requested_by, approved_by)
SELECT p.entity_id, p.key, p.expected_version + 1, p.content->>'zone', (p.content->>'window_seconds')::integer, (p.content->>'statement_seconds')::integer,
    (p.content->>'health_seconds')::integer, (p.content->>'kyt_pending_seconds')::integer, (p.content->>'confirming_lag_seconds')::integer,
    (p.content->>'payout_listed_seconds')::integer, (p.content->>'cost_listed_seconds')::integer, (p.content->>'return_listed_seconds')::integer,
    (p.content->>'booked_ahead_seconds')::integer, (p.content->>'platform_unclaimed_seconds')::integer,
    p.proposal_id, p.requested_by, p.decided_by
FROM wallet_policy_proposals p WHERE p.entity_id = sqlc.arg(entity) AND p.proposal_id = sqlc.arg(proposal_id)
RETURNING version;

-- name: StartWalletControl :one
INSERT INTO wallet_controls (entity_id, control, version, halted, proposal_id, requested_by, approved_by, reason)
SELECT p.entity_id, p.key, 1, (p.content->>'halted')::boolean, p.proposal_id, p.requested_by, p.decided_by, p.reason
FROM wallet_policy_proposals p WHERE p.entity_id = sqlc.arg(entity) AND p.proposal_id = sqlc.arg(proposal_id)
RETURNING version;

-- name: MoveWalletControl :one
UPDATE wallet_controls c SET version = c.version + 1, halted = (p.content->>'halted')::boolean, proposal_id = p.proposal_id, requested_by = p.requested_by,
    approved_by = CASE WHEN NOT p.stop THEN p.decided_by END, reason = p.reason
FROM wallet_policy_proposals p WHERE p.entity_id = sqlc.arg(entity) AND p.proposal_id = sqlc.arg(proposal_id) AND c.entity_id = p.entity_id AND c.control = p.key
RETURNING c.version;

-- name: WalletProposals :many
-- The newest first. Being overtaken or too late follows from the current version and
-- from the clock, unless a stop has ended it already, and whoever refuses his own proposal takes it back.
SELECT x.* FROM (
    SELECT p.proposal_id, p.kind, p.key, p.expected_version, p.content, p.stop, p.reason, p.requested_by, (extract(epoch FROM p.requested_at) * 1000000)::bigint AS requested_us,
        (extract(epoch FROM p.expires_at) * 1000000)::bigint AS expires_us, coalesce(p.decided_by, '')::text AS decided_by, coalesce(p.decision_reason, '')::text AS decision_reason,
        coalesce(extract(epoch FROM p.decided_at) * 1000000, 0)::bigint AS decided_us, coalesce(p.published_version, 0)::bigint AS published_version, now.version AS current_version,
        (CASE WHEN p.status = 'REJECTED' AND p.decided_by = p.requested_by THEN 'WITHDRAWN' WHEN p.status <> 'PROPOSED' THEN p.status
            WHEN now.version <> p.expected_version THEN 'STALE' WHEN p.expires_at <= clock_timestamp() THEN 'EXPIRED' ELSE p.status END)::text AS state
    FROM wallet_policy_proposals p CROSS JOIN LATERAL (
        SELECT coalesce(max(q.published_version), 0)::bigint AS version FROM wallet_policy_proposals q
        WHERE q.entity_id = p.entity_id AND q.kind = p.kind AND q.key = p.key AND q.status = 'PUBLISHED') now
    WHERE p.entity_id = sqlc.arg(entity)::text AND (sqlc.arg(kind)::text = '' OR p.kind = sqlc.arg(kind)) AND (sqlc.arg(key)::text = '' OR p.key = sqlc.arg(key))
) x
WHERE (sqlc.arg(state)::text = '' OR x.state = sqlc.arg(state)) AND (x.requested_us, x.proposal_id) < (sqlc.arg(before_us)::bigint, sqlc.arg(before_id)::text)
ORDER BY x.requested_us DESC, x.proposal_id DESC LIMIT sqlc.arg(max_rows)::integer;

-- What a person has to look at. Whoever files about a movement holds its guard.

-- name: ChannelCasesAbout :many
SELECT case_id, status, coalesce(decision, '') AS decision, content_hmac, content_hmac_key_version FROM channel_cases
WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject = sqlc.arg(subject) ORDER BY case_id FOR UPDATE;

-- name: SeeChannelCase :exec
-- The report may have become final since. Its first count stays.
UPDATE channel_cases SET seen = seen + 1, last_seen_at = clock_timestamp(), confirmations = coalesce(confirmations, sqlc.narg(confirmations)),
    required_confirmations = coalesce(required_confirmations, sqlc.narg(required_confirmations)), policy_version = CASE WHEN confirmations IS NULL THEN sqlc.narg(policy_version) ELSE policy_version END
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: AddChannelCase :one
INSERT INTO channel_cases (entity_id, provider, environment, provider_account, kind, subject, transfer_id, source_channel, source_reference, content_hmac, content_hmac_key_version, evidence_cipher, evidence_key_version,
    confirmations, required_confirmations, policy_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(provider_account), sqlc.arg(kind), sqlc.arg(subject), nullif(sqlc.arg(transfer_id)::text, ''), sqlc.arg(source_channel),
    sqlc.arg(source_reference), sqlc.arg(content_hmac), sqlc.arg(key_version), sqlc.arg(evidence_cipher), sqlc.arg(key_version), sqlc.narg(confirmations), sqlc.narg(required_confirmations), sqlc.narg(policy_version))
RETURNING case_id;

-- name: ChannelCase :one
-- What never changes about a case, but for the keys.
SELECT provider, environment, provider_account, kind, subject, coalesce(transfer_id, '') AS transfer_id, source_channel, source_reference, evidence_cipher, evidence_key_version
FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: LockChannelCase :one
SELECT status, coalesce(decision, '') AS decision, coalesce(asked_movement, '') AS asked_movement, coalesce(grounds, '') AS grounds, decided_digest,
    coalesce(proposed_by, '') AS proposed_by, coalesce(propose_request, '') AS propose_request, coalesce(approved_by, '') AS approved_by, coalesce(approve_request, '') AS approve_request, rounds, attempts,
    confirmations, required_confirmations, policy_version,
    coalesce(due_at <= clock_timestamp(), false)::boolean AS due, coalesce(execute_by < clock_timestamp(), false)::boolean AS overdue
FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id) FOR UPDATE;

-- name: ChannelCaseBasis :one
-- What a decision about a case is made on: the facts, the movement, its deposit and the
-- other cases about it. Whether the account of the customer is active is not part of
-- it, because that is looked at when the decision is carried out. Nor is how often the
-- report has come again and how far it is by now, because its content is the same. No
-- personal data is in it.
SELECT jsonb_build_array(
    (SELECT jsonb_agg(jsonb_build_array(f.subject, f.stage, f.outcome) ORDER BY f.subject COLLATE "C") FROM channel_facts f WHERE f.entity_id = c.entity_id AND f.stage <> 'NONE'
        AND f.subject IN ('transfer:' || c.provider || ':' || c.transfer_id, 'screening:' || c.provider || ':' || c.transfer_id)),
    (SELECT jsonb_build_array(trim_scale(t.amount)::text, t.destination, t.counterparty_cipher IS NOT NULL, t.adopted_case_id) FROM channel_transfers t WHERE t.entity_id = c.entity_id AND t.transfer_id = c.transfer_id),
    (SELECT jsonb_build_array(d.status, d.revision) FROM wallet_deposits d WHERE d.entity_id = c.entity_id AND d.transfer_id = c.transfer_id),
    (SELECT jsonb_agg(jsonb_build_array(o.case_id, o.status = 'CLOSED') ORDER BY o.case_id) FROM channel_cases o WHERE o.entity_id = c.entity_id AND o.transfer_id = c.transfer_id AND o.case_id <> c.case_id))::text AS basis
FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.case_id = sqlc.arg(case_id);

-- name: ProposeChannelCase :execrows
UPDATE channel_cases SET status = 'PROPOSED', decision = sqlc.arg(decision)::text, asked_movement = nullif(sqlc.arg(asked_movement)::text, ''), grounds = sqlc.arg(grounds)::text, decided_digest = sqlc.arg(decided_digest),
    proposed_by = sqlc.arg(proposed_by)::text, propose_request = sqlc.arg(propose_request)::text, proposed_at = clock_timestamp(), returned_by = NULL, return_reason = NULL
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: ApproveChannelCase :execrows
UPDATE channel_cases SET status = 'APPROVED', approved_by = sqlc.arg(approved_by)::text, approve_request = sqlc.arg(approve_request)::text, approved_at = clock_timestamp(),
    due_at = clock_timestamp(), execute_by = clock_timestamp() + sqlc.arg(term_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: ReturnChannelCase :execrows
-- The table keeps the proposal among the earlier rounds.
UPDATE channel_cases SET status = 'OPEN', decision = NULL, asked_movement = NULL, grounds = NULL, decided_digest = NULL, proposed_by = NULL, propose_request = NULL, proposed_at = NULL, approved_by = NULL,
    approve_request = NULL, approved_at = NULL, due_at = NULL, execute_by = NULL, attempts = 0, returned_by = sqlc.arg(returned_by)::text, return_reason = sqlc.arg(return_reason)::text
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: CloseChannelCase :execrows
UPDATE channel_cases SET status = 'CLOSED', attempts = attempts + 1, executed_at = clock_timestamp(), closed_at = clock_timestamp(), replaced_cipher = sqlc.narg(replaced_cipher),
    replaced_key_version = sqlc.narg(replaced_key_version)
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: PostponeChannelCase :execrows
UPDATE channel_cases SET attempts = attempts + 1, due_at = clock_timestamp() + sqlc.arg(wait_us)::bigint * interval '1 microsecond' WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: DueChannelCases :many
SELECT case_id FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND status = 'APPROVED' AND due_at <= clock_timestamp() ORDER BY due_at, case_id LIMIT sqlc.arg(page);

-- name: OwnReceiver :one
SELECT provider, environment, provider_account, coalesce(network, '') AS network, location, asset, vault, pool_key, coalesce(ended_receiver_id, '') AS ended_receiver_id, requested_by, approved_by, reference
FROM channel_own_receivers WHERE entity_id = sqlc.arg(entity_id) AND receiver_id = sqlc.arg(receiver_id);

-- name: AddOwnReceiver :exec
INSERT INTO channel_own_receivers (entity_id, receiver_id, provider, environment, provider_account, network, location, asset, vault, pool_key, ended_receiver_id, requested_by, approved_by, reference)
VALUES (sqlc.arg(entity_id), sqlc.arg(receiver_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(provider_account), nullif(sqlc.arg(network)::text, ''), sqlc.arg(location), sqlc.arg(asset), sqlc.arg(vault),
    sqlc.arg(pool_key), nullif(sqlc.arg(ended_receiver_id)::text, ''), sqlc.arg(requested_by), sqlc.arg(approved_by), sqlc.arg(reference));

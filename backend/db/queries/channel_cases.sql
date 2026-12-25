-- What a person has to look at. Whoever files about a movement holds its guard.

-- name: ChannelCasesAbout :many
-- The cases about exactly this report, by its digest under every key at hand. Nothing
-- else about the subject is locked.
SELECT c.case_id, c.status, coalesce(c.decision, '') AS decision, (c.confirmations IS NOT NULL)::boolean AS final,
    EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = c.entity_id AND d.transfer_id = c.transfer_id AND d.journal_id IS NULL AND d.status <> 'REVERSED')::boolean AS unbooked
FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.kind = sqlc.arg(kind) AND c.subject = sqlc.arg(subject) AND c.content_hmac = ANY (sqlc.arg(digests)::bytea[]) ORDER BY c.case_id FOR UPDATE;

-- name: ChannelCaseKeys :one
-- Whether there is a case about the subject under a key that is not at hand: older than
-- the first one, newer than the last one, or in between.
SELECT (EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.kind = sqlc.arg(kind) AND c.subject = sqlc.arg(subject) AND c.content_hmac_key_version < sqlc.arg(first)::integer)
    OR EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.kind = sqlc.arg(kind) AND c.subject = sqlc.arg(subject) AND c.content_hmac_key_version > sqlc.arg(last)::integer)
    OR EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.kind = sqlc.arg(kind) AND c.subject = sqlc.arg(subject) AND c.content_hmac_key_version = ANY (sqlc.arg(gaps)::integer[])))::boolean AS missing;

-- name: SeeChannelCase :exec
-- The report may have become final since, or is so no longer.
UPDATE channel_cases SET seen = seen + 1, last_seen_at = clock_timestamp(), confirmations = sqlc.narg(confirmations), required_confirmations = sqlc.narg(required_confirmations), policy_version = sqlc.narg(policy_version)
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
SELECT environment, kind, subject, status, coalesce(decision, '') AS decision, coalesce(asked_movement, '') AS asked_movement, coalesce(grounds, '') AS grounds, decided_digest,
    coalesce(proposed_by, '') AS proposed_by, coalesce(propose_request, '') AS propose_request, coalesce(approved_by, '') AS approved_by, coalesce(approve_request, '') AS approve_request,
    coalesce(recall_by, '') AS recall_by, coalesce(recall_request, '') AS recall_request, coalesce(recall_reason, '') AS recall_reason, rounds, attempts,
    confirmations, required_confirmations, policy_version,
    coalesce(due_at <= clock_timestamp(), false)::boolean AS due, coalesce(execute_by < clock_timestamp(), false)::boolean AS overdue
FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id) FOR UPDATE;

-- name: ChannelCaseBasis :one
-- What a decision about a case is made on, together with ChannelCaseReports: the
-- movement, its deposit and the other cases about it, and whether the report of this
-- one is final by now. Whether the account of the customer is active is not part of it,
-- because that is looked at when the decision is carried out. Nor is how often the
-- report has come again. No personal data is in it.
SELECT jsonb_build_array(c.confirmations IS NOT NULL,
    (SELECT jsonb_build_array(trim_scale(t.amount)::text, trim_scale(t.deducted)::text, t.destination, t.counterparty_cipher IS NOT NULL, t.adopted_case_id) FROM channel_transfers t WHERE t.entity_id = c.entity_id AND t.transfer_id = c.transfer_id),
    (SELECT jsonb_build_array(d.status, d.revision) FROM wallet_deposits d WHERE d.entity_id = c.entity_id AND d.transfer_id = c.transfer_id),
    (SELECT jsonb_agg(jsonb_build_array(o.case_id, o.status = 'CLOSED') ORDER BY o.case_id) FROM channel_cases o WHERE o.entity_id = c.entity_id AND o.transfer_id = c.transfer_id AND o.case_id <> c.case_id))::text AS basis
FROM channel_cases c WHERE c.entity_id = sqlc.arg(entity_id) AND c.case_id = sqlc.arg(case_id);

-- name: ChannelCaseReports :many
-- The first report about the movement, under the number 0, and every one that
-- contradicts it or names the other network: whether it is final, and how it was
-- screened. That of another network is never final here, see its own case.
SELECT r.case_id::bigint AS case_id, coalesce(t.stage = 'FINAL', false)::boolean AS final, coalesce(s.outcome, '')::text AS risk
FROM channel_cases c CROSS JOIN LATERAL (SELECT 0 AS case_id, '' AS under UNION ALL SELECT o.case_id, 'case-' || o.case_id || '-' FROM channel_cases o
        WHERE o.entity_id = c.entity_id AND o.transfer_id = c.transfer_id AND o.kind IN ('TRANSFER_DIVERGENT', 'SECOND_SPELLING')) r
    LEFT JOIN channel_facts t ON t.entity_id = c.entity_id AND t.subject = r.under || 'transfer:' || c.provider || ':' || c.transfer_id
    LEFT JOIN channel_facts s ON s.entity_id = c.entity_id AND s.subject = r.under || 'screening:' || c.provider || ':' || c.transfer_id
WHERE c.entity_id = sqlc.arg(entity_id) AND c.case_id = sqlc.arg(case_id) AND c.transfer_id IS NOT NULL ORDER BY r.case_id;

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
    approve_request = NULL, approved_at = NULL, due_at = NULL, execute_by = NULL, attempts = 0, recall_by = NULL, recall_request = NULL, recall_reason = NULL, recalled_at = NULL, returned_by = sqlc.arg(returned_by)::text, return_reason = sqlc.arg(return_reason)::text
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: RecallChannelCase :execrows
UPDATE channel_cases SET recall_by = sqlc.arg(recall_by)::text, recall_request = sqlc.arg(recall_request)::text, recall_reason = sqlc.arg(recall_reason)::text, recalled_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: CloseChannelCase :execrows
UPDATE channel_cases SET status = 'CLOSED', attempts = attempts + 1, executed_at = clock_timestamp(), closed_at = clock_timestamp(), replaced_cipher = sqlc.narg(replaced_cipher),
    replaced_key_version = sqlc.narg(replaced_key_version)
WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: PostponeChannelCase :execrows
UPDATE channel_cases SET attempts = attempts + 1, due_at = clock_timestamp() + sqlc.arg(wait_us)::bigint * interval '1 microsecond' WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: DueChannelCases :many
SELECT case_id FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND status = 'APPROVED' AND due_at <= clock_timestamp() ORDER BY due_at, case_id LIMIT sqlc.arg(page);

-- name: WaitingChannelCases :many
-- Nobody has decided about them for so long, oldest first.
SELECT case_id, kind, subject FROM channel_cases WHERE entity_id = sqlc.arg(entity_id) AND status IN ('OPEN', 'PROPOSED') AND first_seen_at < clock_timestamp() - sqlc.arg(age_us)::bigint * interval '1 microsecond'
ORDER BY first_seen_at, case_id LIMIT sqlc.arg(page);

-- name: WaitingRegistrations :many
-- Nobody has decided about them for so long, oldest first.
SELECT request, kind FROM channel_registrations WHERE entity_id = sqlc.arg(entity_id) AND status = 'PROPOSED' AND requested_at < clock_timestamp() - sqlc.arg(age_us)::bigint * interval '1 microsecond'
ORDER BY requested_at, request LIMIT sqlc.arg(page);

-- name: OwnReceiver :one
SELECT provider, environment, provider_account, coalesce(network, '') AS network, location, asset, vault, pool_key
FROM channel_own_receivers WHERE entity_id = sqlc.arg(entity_id) AND receiver_id = sqlc.arg(receiver_id);

-- name: AddChannelRegistration :execrows
-- Under a number that is used already nothing is written, and the caller compares.
INSERT INTO channel_registrations (entity_id, request, kind, content, requested_by)
VALUES (sqlc.arg(entity_id), sqlc.arg(request), sqlc.arg(kind), sqlc.arg(content)::text::jsonb, sqlc.arg(requested_by)) ON CONFLICT (entity_id, request) DO NOTHING;

-- name: LockChannelRegistration :one
SELECT kind, content::text AS content, status, requested_by, coalesce(decided_by, '') AS decided_by, coalesce(decision_request, '') AS decision_request, coalesce(return_reason, '') AS return_reason,
    (content = sqlc.arg(same)::text::jsonb)::boolean AS same
FROM channel_registrations WHERE entity_id = sqlc.arg(entity_id) AND request = sqlc.arg(request) FOR UPDATE;

-- name: DecideChannelRegistration :execrows
UPDATE channel_registrations SET status = sqlc.arg(status), decided_by = sqlc.arg(decided_by)::text, decision_request = sqlc.arg(decision_request)::text, decided_at = clock_timestamp(),
    return_reason = nullif(sqlc.arg(return_reason)::text, '')
WHERE entity_id = sqlc.arg(entity_id) AND request = sqlc.arg(request);

-- The rows come from the approved content, and the tables compare them with it.

-- name: ApplyChannelAccount :execrows
INSERT INTO channel_accounts (entity_id, provider, environment, provider_account, reference, registration, requested_by, approved_by)
SELECT r.entity_id, r.content ->> 'provider', r.content ->> 'environment', r.content ->> 'provider_account', r.content ->> 'reference', r.request, r.requested_by, r.decided_by
FROM channel_registrations r WHERE r.entity_id = sqlc.arg(entity_id) AND r.request = sqlc.arg(request);

-- name: ApplyOwnReceiver :execrows
INSERT INTO channel_own_receivers (entity_id, receiver_id, provider, environment, provider_account, network, location, asset, vault, pool_key, ended_receiver_id, reference, registration, requested_by, approved_by)
SELECT r.entity_id, r.content ->> 'receiver_id', r.content ->> 'provider', r.content ->> 'environment', r.content ->> 'provider_account', r.content ->> 'network', r.content ->> 'location', r.content ->> 'asset',
    r.content ->> 'vault', r.content ->> 'pool_key', r.content ->> 'ended_receiver_id', r.content ->> 'reference', r.request, r.requested_by, r.decided_by
FROM channel_registrations r WHERE r.entity_id = sqlc.arg(entity_id) AND r.request = sqlc.arg(request);

-- name: ApplyDepositPolicy :execrows
INSERT INTO wallet_deposit_policies (entity_id, network, version, finality, confirmations, minimum, recheck_hours, registration, requested_by, approved_by)
SELECT r.entity_id, r.content ->> 'network', (r.content ->> 'version')::bigint, r.content ->> 'finality', (r.content ->> 'confirmations')::integer, (r.content ->> 'minimum')::numeric,
    (r.content ->> 'recheck_hours')::integer, r.request, r.requested_by, r.decided_by
FROM channel_registrations r WHERE r.entity_id = sqlc.arg(entity_id) AND r.request = sqlc.arg(request);

-- name: UnmatchedAtReceiver :many
-- Money that was put on hold for nobody although the place is ours, as is known now.
SELECT d.transfer_id FROM channel_own_receivers r JOIN wallet_deposits d ON d.entity_id = r.entity_id JOIN channel_transfers t ON t.entity_id = d.entity_id AND t.transfer_id = d.transfer_id
WHERE r.entity_id = sqlc.arg(entity_id) AND r.receiver_id = sqlc.arg(receiver_id) AND r.ended_receiver_id IS NULL AND d.wallet_account_id IS NULL AND d.status NOT IN ('RETURNED', 'REVERSED')
    AND channel_place(CASE WHEN t.asset <> 'USD' THEN t.network END, t.provider, t.destination) = channel_place(r.network, r.provider, r.location) ORDER BY d.transfer_id;

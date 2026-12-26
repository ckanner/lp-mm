-- How an application moves on. Lock order: the event of the inbox, the guard of
-- the request number, the fact, the application, its step, the wallet account and
-- at last the question. A review by two people comes right behind the application. Whoever waits for a lock reads the row again afterwards.

-- name: LockKycApplication :one
SELECT a.uid, a.applicant_type, a.purpose, a.status, a.revision, a.refusal_final, (a.released_at IS NOT NULL)::boolean AS released, u.locale
FROM kyc_applications a JOIN wallet_users u USING (entity_id, uid)
WHERE a.entity_id = sqlc.arg(entity_id) AND a.application_id = sqlc.arg(application_id) AND a.version = sqlc.arg(version) FOR UPDATE OF a;

-- name: KycReviewRequest :one
-- What an earlier request with this number has decided.
SELECT a.uid, e.application_id, e.version, e.revision, e.actor, e.from_status, e.to_status, e.reason_code, e.customer_reason, e.reference::text AS reference, coalesce(e.paired_review, '')::text AS paired_review,
    e.note_cipher, coalesce(e.note_key_version, 0)::integer AS note_key_version, e.created_at,
    coalesce(e.checklist_version, 0)::bigint AS checklist_version, coalesce(e.checklist_items, '')::text AS checklist_items
FROM kyc_review_events e JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE e.entity_id = sqlc.arg(entity_id) AND e.request_id = sqlc.arg(request_id)::text;

-- name: MoveKycApplication :exec
UPDATE kyc_applications SET revision = revision + 1, status = sqlc.arg(status), refusal_final = sqlc.arg(refusal_final),
    released_by = sqlc.narg(released_by), release_reference = sqlc.narg(release_reference), released_at = CASE WHEN sqlc.narg(released_by)::text IS NOT NULL THEN clock_timestamp() END
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version);

-- name: AddKycReview :one
INSERT INTO kyc_review_events (entity_id, application_id, version, revision, actor, source, from_status, to_status, reason_code, customer_reason, request_id, reference,
    note_cipher, note_key_version, paired_review, checklist_version, checklist_items)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), sqlc.arg(revision), sqlc.arg(actor), sqlc.arg(source), sqlc.arg(from_status), sqlc.arg(to_status),
    sqlc.arg(reason_code), sqlc.arg(customer_reason), nullif(sqlc.arg(request_id)::text, ''), nullif(sqlc.arg(reference)::text, ''),
    sqlc.arg(note_cipher), CASE WHEN sqlc.arg(note_cipher)::bytea IS NOT NULL THEN sqlc.arg(key_version)::integer END, nullif(sqlc.arg(paired_review)::text, ''),
    nullif(sqlc.arg(checklist_version)::bigint, 0), nullif(sqlc.arg(checklist_items)::text, ''))
RETURNING created_at;

-- name: AddKycPair :one
-- The first of two people. The application is locked, and stands where they want to change it.
INSERT INTO kyc_paired_reviews (entity_id, review_id, application_id, version, kind, revision, proposed_by, reason_code, reference, reason_cipher, reason_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(review_id), sqlc.arg(application_id), sqlc.arg(version), sqlc.arg(kind), sqlc.arg(revision), sqlc.arg(proposed_by), sqlc.arg(reason_code), sqlc.arg(reference),
    sqlc.arg(reason_cipher), sqlc.arg(key_version))
RETURNING created_at;

-- name: LockKycPair :one
-- By its number, or without one the review that waits. A week after it was opened nobody can agree on it any more.
SELECT review_id, application_id, version, kind, revision, status, proposed_by, reason_code, reference, (clock_timestamp() >= created_at + interval '168 hours')::boolean AS expired
FROM kyc_paired_reviews
WHERE entity_id = sqlc.arg(entity_id) AND CASE WHEN sqlc.arg(review_id)::text <> '' THEN review_id = sqlc.arg(review_id)::text
    ELSE application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND kind = sqlc.arg(kind) AND status = 'PENDING' END FOR UPDATE;

-- name: EndKycPair :one
UPDATE kyc_paired_reviews SET status = sqlc.arg(status), decided_by = sqlc.arg(decided_by)::text, decision_request = nullif(sqlc.arg(decision_request)::text, ''), decision_code = nullif(sqlc.arg(decision_code)::text, ''),
    decision_reference = nullif(sqlc.arg(decision_reference)::text, ''), decision_cipher = sqlc.arg(decision_cipher), decision_key_version = CASE WHEN sqlc.arg(decision_cipher)::bytea IS NOT NULL THEN sqlc.arg(key_version)::integer END,
    decided_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND review_id = sqlc.arg(review_id)
RETURNING decided_at::timestamptz AS decided_at;

-- name: KycPairRequest :one
-- What an earlier request with this number has opened or ended.
SELECT a.uid, p.review_id, p.application_id, p.version, p.kind, p.revision, p.status, p.proposed_by, p.reason_code, p.reference, p.reason_cipher, p.reason_key_version, p.created_at,
    coalesce(p.decided_by, '')::text AS decided_by, coalesce(p.decision_request, '')::text AS decision_request, coalesce(p.decision_code, '')::text AS decision_code, coalesce(p.decision_reference, '')::text AS decision_reference,
    p.decision_cipher, coalesce(p.decision_key_version, 0)::integer AS decision_key_version, coalesce(p.decided_at, p.created_at)::timestamptz AS decided_at
FROM kyc_paired_reviews p JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE p.entity_id = sqlc.arg(entity_id) AND (p.review_id = sqlc.arg(request_id)::text OR p.decision_request = sqlc.arg(request_id)::text);

-- name: SetWalletAccountStatus :execrows
UPDATE wallet_accounts SET status = sqlc.arg(status) WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: KycBankOpen :one
SELECT EXISTS (SELECT FROM wallet_accounts w JOIN wallet_virtual_accounts v USING (entity_id, wallet_account_id)
    WHERE w.entity_id = sqlc.arg(entity_id) AND w.uid = sqlc.arg(uid) AND v.status = 'ACTIVE')::boolean;

-- name: AddKycStep :exec
INSERT INTO wallet_provisioning_steps (entity_id, application_id, version, step, request_id)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), 'KYC_SUBMIT', sqlc.arg(request_id));

-- name: KycStepsOpen :one
SELECT EXISTS (SELECT FROM wallet_provisioning_steps WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version)
    AND status IN ('SENDING', 'UNKNOWN'))::boolean;

-- name: KycDisputed :one
-- The provider contradicts itself about this customer, in whichever version, and
-- nobody has settled that.
SELECT EXISTS (SELECT FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
    WHERE a.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND a.status <> 'CLOSED' AND s.step = 'KYC_SUBMIT' AND s.error_code = 'DIVERGENT')::boolean;

-- name: ResendKycStep :exec
-- The same request, under its number. A person also forgives the attempts so far. What
-- the provider has said about it stays, and is looked into first.
UPDATE wallet_provisioning_steps SET status = 'PENDING', error_code = '', forgiven = sqlc.arg(forgiven), due_at = clock_timestamp() + sqlc.arg(wait_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT';

-- name: DueKycStep :one
-- What has to be sent or looked up, and has waited longest. Whoever holds the application or the step
-- right now is about to change it, so it is left alone. Without sends nothing that would go out is given.
SELECT s.application_id, s.version, s.request_id, s.status, s.attempts, coalesce(s.external_reference, '')::text AS external_reference, coalesce(s.level, '')::text AS level, s.sent_at,
    (s.heard_at IS NOT NULL)::boolean AS heard, a.uid, a.applicant_type, a.purpose, a.status AS stands, a.revision
FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE s.entity_id = sqlc.arg(entity_id) AND s.step = 'KYC_SUBMIT' AND s.status <> 'DONE' AND s.due_at <= clock_timestamp() AND a.applicant_type = ANY (sqlc.arg(applicant_types)::text[])
    AND (s.attempts = 0 OR s.provider = sqlc.arg(provider)::text AND s.environment = sqlc.arg(environment)::text)
    AND (a.status = 'PENDING_KYC_VENDOR' OR a.status = 'APPROVED_INTERNAL' AND s.status = 'PENDING')
    AND (sqlc.arg(sends)::boolean OR s.status <> 'PENDING' OR s.heard_at IS NOT NULL)
ORDER BY s.due_at LIMIT 1 FOR UPDATE OF a, s SKIP LOCKED;

-- name: DueKycLookup :one
-- The decision that has to be asked for next. A message can also ask about an
-- application that is decided or closed.
SELECT l.lookup_id, s.application_id, s.version, s.request_id, s.external_reference::text AS external_reference, s.level::text AS level, a.applicant_type
FROM channel_lookups l JOIN wallet_provisioning_steps s ON s.entity_id = l.entity_id AND s.request_id = l.reference AND s.provider = l.provider AND s.environment = l.environment
    JOIN kyc_applications a ON a.entity_id = s.entity_id AND a.application_id = s.application_id AND a.version = s.version
WHERE l.entity_id = sqlc.arg(entity_id) AND l.provider = sqlc.arg(provider) AND l.environment = sqlc.arg(environment) AND l.kind = 'DECISION' AND l.ended_at IS NULL
    AND l.due_at <= clock_timestamp() AND (l.claimed_until IS NULL OR l.claimed_until <= clock_timestamp())
    AND s.step = 'KYC_SUBMIT' AND s.status = 'DONE' AND a.applicant_type = ANY (sqlc.arg(applicant_types)::text[])
ORDER BY l.recorded DESC, l.due_at LIMIT 1 FOR UPDATE OF a, s, l SKIP LOCKED;

-- name: ClaimKycStep :one
-- The first request fixes the level. Later ones keep to it.
UPDATE wallet_provisioning_steps SET status = 'SENDING', provider = sqlc.arg(provider)::text, environment = sqlc.arg(environment)::text, level = coalesce(level, sqlc.arg(level)::text), attempts = attempts + 1, error_code = '',
    lease_owner = sqlc.arg(lease_owner)::text, lease_until = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT'
RETURNING attempts, due_at, level::text AS level;

-- name: ReserveKycStep :one
-- For a search. Its number is also the proof of who may write what it finds.
UPDATE wallet_provisioning_steps SET status = 'UNKNOWN', searches = searches + 1, heard_at = NULL,
    error_code = CASE WHEN status = 'SENDING' AND error_code <> 'DIVERGENT' THEN 'INTERRUPTED' ELSE error_code END,
    lease_owner = sqlc.arg(lease_owner)::text, lease_until = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT'
RETURNING searches, due_at;

-- name: LockKycStep :one
SELECT status, provider, environment, attempts, forgiven, coalesce(lease_owner, '')::text AS lease_owner, searches, searched_at, (heard_at IS NOT NULL)::boolean AS heard, sent_at, coalesce(external_reference, '')::text AS external_reference, error_code,
    clock_timestamp()::timestamptz AS now
FROM wallet_provisioning_steps
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT' FOR UPDATE;

-- name: RenewKycStep :one
UPDATE wallet_provisioning_steps SET lease_until = clock_timestamp() + sqlc.arg(lease_us)::bigint * interval '1 microsecond',
    external_reference = coalesce(external_reference, nullif(sqlc.arg(external_reference)::text, ''))
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT'
RETURNING due_at;

-- name: SettleKycStep :exec
-- Without a wait nobody looks at it again by itself.
UPDATE wallet_provisioning_steps SET status = sqlc.arg(status), error_code = sqlc.arg(error_code), lease_owner = NULL, lease_until = NULL,
    heard_at = CASE WHEN sqlc.arg(status) = 'FAILED' THEN heard_at END, external_reference = coalesce(external_reference, nullif(sqlc.arg(external_reference)::text, '')),
    due_at = clock_timestamp() + sqlc.narg(wait_us)::bigint * interval '1 microsecond'
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT';

-- name: KnowsKycRequest :one
-- A row if this provider has ever been sent the request. It is open if a process
-- will ask about it, now or after the attempt that is under way.
SELECT (s.status = 'DONE' OR a.status = 'PENDING_KYC_VENDOR' AND s.status <> 'FAILED' AND (s.status, s.error_code) <> ('PENDING', 'DIVERGENT'))::boolean AS open, s.level::text AS level
FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE s.entity_id = sqlc.arg(entity_id) AND s.request_id = sqlc.arg(request_id) AND s.step = 'KYC_SUBMIT' AND s.provider = sqlc.arg(provider)::text AND s.environment = sqlc.arg(environment)::text;

-- name: HurryKycStep :exec
-- The provider has it after all, so the search comes sooner, but not at once after
-- the last one. Whoever is sending it or looking for it keeps it. The mark tells
-- him that the search has to be repeated. What waits to go out again keeps its time,
-- and is then looked up instead.
UPDATE wallet_provisioning_steps SET heard_at = clock_timestamp(),
    due_at = CASE WHEN status = 'UNKNOWN' THEN least(due_at, greatest(clock_timestamp(), searched_at + sqlc.arg(gap_us)::bigint * interval '1 microsecond')) ELSE due_at END
WHERE entity_id = sqlc.arg(entity_id) AND request_id = sqlc.arg(request_id) AND step = 'KYC_SUBMIT' AND status <> 'DONE';

-- name: DisputeKycStep :exec
-- The mark stays, also when the application is closed. What has failed or waits
-- to go out again does not go out by itself any more.
UPDATE wallet_provisioning_steps SET error_code = 'DIVERGENT', due_at = CASE WHEN status IN ('SENDING', 'UNKNOWN') THEN due_at END
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT'
    AND provider = sqlc.arg(provider)::text;

-- name: DoubtKycStep :execrows
-- The provider has the request, and its last answer was of no use to anybody. A
-- useful one takes the mark away. One row means that this is news.
UPDATE wallet_provisioning_steps SET error_code = sqlc.arg(error_code)
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND step = 'KYC_SUBMIT'
    AND status = 'DONE' AND error_code NOT IN ('DIVERGENT', sqlc.arg(error_code));

-- name: KycBacklog :one
-- For the monitor. An application that was closed needs nobody any more, unless
-- the provider speaks of it afterwards. A contradiction needs somebody even after
-- the decision. What was heard about a request that nobody asks about has no
-- question, so it is counted here.
SELECT count(*) FILTER (WHERE (s.status IN ('SENDING', 'UNKNOWN') OR s.status = 'PENDING' AND s.error_code <> 'DIVERGENT') AND a.status = 'PENDING_KYC_VENDOR')::bigint AS waiting,
    count(*) FILTER (WHERE s.status = 'DONE' AND s.error_code = '')::bigint AS reviewing,
    count(*) FILTER (WHERE a.status = 'APPROVED_INTERNAL')::bigint AS unsent,
    count(*) FILTER (WHERE s.status = 'FAILED' AND s.error_code NOT IN ('REFERENCE_LOST', 'DIVERGENT') AND a.status <> 'CLOSED')::bigint AS failed,
    count(*) FILTER (WHERE s.error_code = 'REFERENCE_LOST' AND a.status <> 'CLOSED')::bigint AS lost,
    count(*) FILTER (WHERE (s.status = 'DONE' AND s.error_code NOT IN ('', 'REFERENCE_LOST', 'DIVERGENT') OR s.error_code = 'APPLICANT_HIDDEN') AND a.status = 'PENDING_KYC_VENDOR')::bigint AS doubtful,
    count(*) FILTER (WHERE s.error_code = 'DIVERGENT' AND a.status <> 'CLOSED')::bigint AS divergent,
    count(*) FILTER (WHERE s.heard_at IS NOT NULL AND (s.status = 'FAILED' OR s.status = 'PENDING' AND (s.error_code = 'DIVERGENT' OR a.status = 'CLOSED')))::bigint AS heard,
    count(*) FILTER (WHERE (s.status = 'UNKNOWN' OR s.status = 'PENDING' AND s.heard_at IS NOT NULL) AND s.searches > sqlc.arg(most_searches)::integer AND a.status = 'PENDING_KYC_VENDOR')::bigint AS endless,
    min(s.created_at)::timestamptz AS oldest
FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
WHERE s.entity_id = sqlc.arg(entity_id) AND s.step = 'KYC_SUBMIT' AND (a.status IN ('APPROVED_INTERNAL', 'PENDING_KYC_VENDOR') OR s.error_code = 'DIVERGENT' AND a.status <> 'CLOSED'
    OR a.status = 'CLOSED' AND s.status IN ('FAILED', 'PENDING') AND s.heard_at > a.status_at);

-- name: KycDossier :one
-- What a version says, for the request that takes it to the provider.
SELECT uid, applicant_type, schema_version, payload_cipher, payload_key_version FROM kyc_applications
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version);

-- name: KycDossierPapers :many
-- The documents that the version was submitted with, whatever the customer has
-- done with them since.
SELECT a.uid, a.attachment_id, a.slot, coalesce(a.owner_id, '')::text AS owner_id, a.media_type, a.size_bytes, a.content_sha256, a.object_key, a.dek_cipher, a.dek_key_version
FROM kyc_application_attachments b JOIN kyc_attachments a USING (entity_id, uid, attachment_id)
WHERE b.entity_id = sqlc.arg(entity_id) AND b.application_id = sqlc.arg(application_id) AND b.version = sqlc.arg(version) AND a.scan_status = 'CLEAN' ORDER BY a.attachment_id;

-- name: ViewKycPaper :exec
INSERT INTO kyc_attachment_views (entity_id, uid, attachment_id, application_id, version, viewer, purpose, request_id)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(attachment_id), sqlc.arg(application_id)::text, sqlc.arg(version)::bigint, sqlc.arg(viewer), 'KYC_SUBMIT', sqlc.arg(request_id));

-- name: MarkChannel :exec
-- The last look at a channel. The database adds the time.
INSERT INTO channel_health (entity_id, provider, environment, channel, status, error_code) VALUES (sqlc.arg(entity_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(channel), sqlc.arg(status), nullif(sqlc.arg(error_code)::text, ''))
ON CONFLICT (entity_id, provider, environment, channel) DO UPDATE SET status = excluded.status, error_code = excluded.error_code;

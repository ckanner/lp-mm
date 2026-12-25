-- What a customer fills in to open an account. Whoever writes locks the user
-- first, so that nobody submits, changes keys or stops the user meanwhile.

-- name: KycUnderWay :one
-- The same condition as the index kyc_one_in_flight. A renewal is none of the
-- customer's: the account stays open whatever becomes of it.
SELECT EXISTS (SELECT FROM kyc_applications WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND purpose = 'OPENING'
    AND (status NOT IN ('REJECTED_INTERNAL', 'REJECTED_KYC_VENDOR', 'REJECTED_VA_PROVIDER', 'CLOSED', 'RENEWED') OR refusal_final AND released_at IS NULL))::boolean;

-- name: KycDraft :one
SELECT application_id, revision, applicant_type, schema_version, payload_cipher, payload_key_version, updated_at FROM kyc_drafts
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid);

-- name: SaveKycDraft :one
INSERT INTO kyc_drafts (entity_id, application_id, uid, applicant_type, schema_version, revision, payload_cipher, payload_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(uid), sqlc.arg(applicant_type), sqlc.arg(schema_version), sqlc.arg(revision), sqlc.arg(payload_cipher), sqlc.arg(payload_key_version))
ON CONFLICT (entity_id, application_id) DO UPDATE SET applicant_type = EXCLUDED.applicant_type, schema_version = EXCLUDED.schema_version, revision = EXCLUDED.revision,
    payload_cipher = EXCLUDED.payload_cipher, payload_key_version = EXCLUDED.payload_key_version
RETURNING updated_at;

-- name: KycPapers :many
-- The current documents of an application. The one of a recovery is none of them.
SELECT attachment_id, slot, coalesce(owner_id, '')::text AS owner_id, media_type, size_bytes, content_sha256, scan_status, created_at FROM kyc_attachments
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND detached_at IS NULL AND slot <> 'recoveryIdentity' ORDER BY slot, owner_id;

-- name: KycSubmission :one
-- What an earlier request with this number has submitted.
SELECT application_id, version, applicant_type, draft_revision, submitted_at FROM kyc_applications
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND client_submission_id = sqlc.arg(client_submission_id);

-- name: KycStanding :one
SELECT application_id, version, applicant_type, status, submitted_at FROM kyc_applications
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND purpose = 'OPENING' ORDER BY version DESC LIMIT 1;

-- name: KycReviews :many
-- Only what the customer may read. The note, who decided and what has changed no
-- status stay inside.
SELECT to_status, customer_reason, created_at FROM kyc_review_events
WHERE entity_id = sqlc.arg(entity_id) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND from_status <> to_status ORDER BY revision;

-- name: AddKycApplication :one
INSERT INTO kyc_applications (entity_id, application_id, version, uid, applicant_type, schema_version, client_submission_id, content_hmac, content_hmac_key_version,
    draft_revision, payload_cipher, payload_key_version, owner_count, attachment_count)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), sqlc.arg(uid), sqlc.arg(applicant_type), sqlc.arg(schema_version), sqlc.arg(client_submission_id),
    sqlc.arg(content_hmac), sqlc.arg(key_version), sqlc.arg(draft_revision), sqlc.arg(payload_cipher), sqlc.arg(key_version), sqlc.arg(owner_count), sqlc.arg(attachment_count))
RETURNING submitted_at;

-- name: AddKycOwner :exec
INSERT INTO kyc_beneficial_owners (entity_id, application_id, version, owner_id, details_cipher, details_key_version, principal, ownership_percent, controls)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), sqlc.arg(owner_id), sqlc.arg(details_cipher), sqlc.arg(key_version), sqlc.arg(principal),
    nullif(sqlc.arg(percent)::text, '')::numeric, sqlc.arg(controls));

-- name: BindKycPapers :exec
INSERT INTO kyc_application_attachments (entity_id, application_id, version, uid, attachment_id)
SELECT sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), sqlc.arg(uid), unnest(sqlc.arg(attachments)::text[]);

-- name: AddKycSubmitted :exec
-- The first event of a version. All later ones belong to the review.
INSERT INTO kyc_review_events (entity_id, application_id, version, revision, actor, source, from_status, to_status)
VALUES (sqlc.arg(entity_id), sqlc.arg(application_id), sqlc.arg(version), 1, sqlc.arg(uid), 'CUSTOMER', 'UNSUBMITTED', 'PENDING_INTERNAL');

-- What a customer fills in to open an account. Whoever writes locks the user
-- first, so that nobody submits, changes keys or stops the user meanwhile.

-- name: KycUnderWay :one
SELECT EXISTS (SELECT FROM kyc_applications WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid)
    AND status NOT IN ('REJECTED_INTERNAL', 'REJECTED_KYC_VENDOR', 'REJECTED_VA_PROVIDER'))::boolean;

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

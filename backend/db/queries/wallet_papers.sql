-- name: KycPaper :one
SELECT slot, coalesce(owner_id, '')::text AS owner_id, media_type, size_bytes, content_sha256, scan_status, created_at, (detached_at IS NOT NULL)::boolean AS detached FROM kyc_attachments
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND attachment_id = sqlc.arg(attachment_id);

-- name: KycPapersFull :one
-- When the oldest of so many documents within a day no longer counts. No row means
-- that another one may come.
SELECT (created_at + interval '1 day')::timestamptz AS free_at FROM kyc_attachments
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND (slot = 'recoveryIdentity') = sqlc.arg(proof)::boolean AND created_at > clock_timestamp() - interval '1 day'
ORDER BY created_at DESC OFFSET sqlc.arg(others)::integer LIMIT 1;

-- name: DetachKycPaper :many
UPDATE kyc_attachments SET detached_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND slot = sqlc.arg(slot) AND coalesce(owner_id, '') = sqlc.arg(owner_id)::text AND detached_at IS NULL
RETURNING attachment_id;

-- name: DeleteKycPaper :exec
-- What an application or a recovery refers to stays. A trigger would refuse it.
UPDATE kyc_attachments a SET deleted_at = clock_timestamp()
WHERE a.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND a.attachment_id = sqlc.arg(attachment_id)
    AND NOT EXISTS (SELECT FROM kyc_application_attachments b WHERE b.entity_id = a.entity_id AND b.uid = a.uid AND b.attachment_id = a.attachment_id)
    AND NOT EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = a.entity_id AND r.uid = a.uid AND r.attachment_id = a.attachment_id);

-- name: AddKycPaper :one
INSERT INTO kyc_attachments (entity_id, uid, attachment_id, slot, owner_id, media_type, size_bytes, content_sha256, object_key, dek_cipher, dek_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(uid), sqlc.arg(attachment_id), sqlc.arg(slot), sqlc.narg(owner_id), sqlc.arg(media_type), sqlc.arg(size_bytes), sqlc.arg(content_sha256),
    sqlc.arg(object_key), sqlc.arg(dek_cipher), sqlc.arg(dek_key_version))
RETURNING created_at;

-- name: NextUncheckedPaper :one
SELECT uid, attachment_id, slot, coalesce(owner_id, '')::text AS owner_id, media_type, size_bytes, content_sha256, object_key, dek_cipher, dek_key_version FROM kyc_attachments
WHERE entity_id = sqlc.arg(entity_id) AND (uid, attachment_id) > (sqlc.arg(after_uid)::text, sqlc.arg(after_id)::text) AND scan_status = 'QUARANTINED' AND deleted_at IS NULL
ORDER BY uid, attachment_id LIMIT 1;

-- name: DecideKycPaper :execrows
UPDATE kyc_attachments SET scan_status = sqlc.arg(scan_status), scan_report = sqlc.arg(scan_report), scanned_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND attachment_id = sqlc.arg(attachment_id) AND scan_status = 'QUARANTINED' AND deleted_at IS NULL;

-- name: StaleKycProof :one
SELECT uid, attachment_id FROM kyc_attachments a
WHERE a.entity_id = sqlc.arg(entity_id) AND a.slot = 'recoveryIdentity' AND a.detached_at IS NULL AND a.created_at < clock_timestamp() - interval '7 days'
    AND NOT EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = a.entity_id AND r.uid = a.uid AND r.attachment_id = a.attachment_id)
ORDER BY uid, attachment_id LIMIT 1;

-- name: RetireKycProof :exec
-- Its customer is locked, as in the use of a proof. So nobody uses it meanwhile.
UPDATE kyc_attachments a SET detached_at = clock_timestamp(), deleted_at = clock_timestamp()
WHERE a.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND a.attachment_id = sqlc.arg(attachment_id) AND a.detached_at IS NULL
    AND NOT EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = a.entity_id AND r.uid = a.uid AND r.attachment_id = a.attachment_id);

-- name: NextUselessPaper :one
-- Taken back by the customer, or harmful for a week. Whatever was submitted stays,
-- also if it is harmful.
SELECT a.uid, a.attachment_id, a.slot, coalesce(a.owner_id, '')::text AS owner_id, a.media_type, a.size_bytes, a.content_sha256, a.object_key, a.dek_cipher, a.dek_key_version FROM kyc_attachments a
WHERE a.entity_id = sqlc.arg(entity_id) AND (a.uid, a.attachment_id) > (sqlc.arg(after_uid)::text, sqlc.arg(after_id)::text) AND a.purged_at IS NULL
    AND (a.deleted_at IS NOT NULL OR a.scan_status = 'REJECTED' AND a.scanned_at < clock_timestamp() - interval '7 days')
    AND NOT EXISTS (SELECT FROM kyc_application_attachments b WHERE b.entity_id = a.entity_id AND b.uid = a.uid AND b.attachment_id = a.attachment_id)
    AND NOT EXISTS (SELECT FROM wallet_recoveries r WHERE r.entity_id = a.entity_id AND r.uid = a.uid AND r.attachment_id = a.attachment_id)
ORDER BY a.uid, a.attachment_id LIMIT 1;

-- name: PurgeKycPaper :exec
UPDATE kyc_attachments SET purged_at = clock_timestamp()
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND attachment_id = sqlc.arg(attachment_id) AND purged_at IS NULL;

-- name: NeededKycObjects :many
-- Of every legal entity. Once a document has passed the scan nobody reads its
-- object in quarantine, and one that is harmful has none in the other area.
SELECT object_key FROM kyc_attachments
WHERE object_key = ANY(sqlc.arg(objects)::text[]) AND purged_at IS NULL AND scan_status <> CASE WHEN sqlc.arg(clean)::boolean THEN 'REJECTED' ELSE 'CLEAN' END;

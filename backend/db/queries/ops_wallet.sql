-- What the operator console shows of the wallet customers. No statement here
-- selects an address. Of a note or a reason a page shows only that there is one.
-- Whoever wants to read it asks for that, and leaves a record.

-- name: WalletCustomers :many
-- A customer once, with the last version of the application that opens his
-- account. A renewal does not change where he stands.
SELECT u.uid, (extract(epoch FROM u.registered_at) * 1000000)::bigint AS registered_us, u.email_masked,
    coalesce(d.application_id, '')::text AS application_id, coalesce(a.version, 0)::bigint AS version, coalesce(a.applicant_type, d.applicant_type, '')::text AS applicant_type,
    coalesce(a.schema_version, 0)::integer AS schema_version, coalesce(a.status, 'UNSUBMITTED')::text AS status, a.payload_cipher, coalesce(a.payload_key_version, 0)::integer AS payload_key_version,
    -- What the customer has is a credit. Nothing at all means no account, or nobody may see it.
    CASE WHEN sqlc.arg(balances)::boolean AND w.uid IS NOT NULL THEN trim_scale(coalesce(-b.balance, 0))::text ELSE '' END::text AS balance
FROM wallet_users u
    LEFT JOIN kyc_drafts d ON d.entity_id = u.entity_id AND d.uid = u.uid
    LEFT JOIN LATERAL (SELECT * FROM kyc_applications v WHERE v.entity_id = u.entity_id AND v.uid = u.uid AND v.purpose = 'OPENING' ORDER BY v.version DESC LIMIT 1) a ON true
    LEFT JOIN wallet_accounts w ON w.entity_id = u.entity_id AND w.uid = u.uid
    LEFT JOIN ledger_accounts b ON b.entity_id = w.entity_id AND b.category = 'CLIENT' AND b.owner_key = w.wallet_account_id AND b.subaccount = 'wallet_available' AND b.currency = 'USD' AND b.business_scope = 'WALLET'
WHERE u.entity_id = sqlc.arg(entity)
    AND (sqlc.arg(statuses)::text[] IS NULL OR coalesce(a.status, 'UNSUBMITTED') = ANY (sqlc.arg(statuses)::text[]))
    AND (sqlc.arg(kind)::text = '' OR coalesce(a.applicant_type, d.applicant_type) = sqlc.arg(kind)::text)
    AND (sqlc.arg(search)::text = '' OR u.uid = sqlc.arg(search)::text OR d.application_id = sqlc.arg(search)::text)
    AND (extract(epoch FROM u.registered_at) * 1000000)::bigint >= sqlc.arg(since_us)::bigint AND (extract(epoch FROM u.registered_at) * 1000000)::bigint < sqlc.arg(until_us)::bigint
    AND ((extract(epoch FROM u.registered_at) * 1000000)::bigint, u.uid) < (sqlc.arg(before_us)::bigint, sqlc.arg(before_uid)::text)
ORDER BY registered_us DESC, u.uid DESC LIMIT sqlc.arg(max_rows)::integer;

-- name: WalletApplication :one
-- One version, or the last one, and everything that has happened to it, as of one
-- moment. While a review waits for its second person, its reasons stay here.
SELECT (extract(epoch FROM statement_timestamp()) * 1000000)::bigint AS now_us, a.uid, a.version, a.applicant_type, a.schema_version, a.purpose, a.status, a.revision, a.refusal_final, (a.released_at IS NOT NULL)::boolean AS released,
    (extract(epoch FROM a.submitted_at) * 1000000)::bigint AS submitted_us, (extract(epoch FROM a.status_at) * 1000000)::bigint AS status_us, a.payload_cipher, a.payload_key_version,
    (extract(epoch FROM u.registered_at) * 1000000)::bigint AS registered_us, u.email_masked, u.status AS user_status, coalesce(w.status, '')::text AS account_status,
    (SELECT max(v.version) FROM kyc_applications v WHERE v.entity_id = a.entity_id AND v.application_id = a.application_id)::bigint AS latest,
    (SELECT jsonb_agg(jsonb_build_object('Revision', e.revision, 'At', (extract(epoch FROM e.created_at) * 1000000)::bigint, 'Actor', e.actor, 'Source', e.source, 'From', e.from_status, 'To', e.to_status,
            'Code', e.reason_code, 'Reference', coalesce(e.reference, ''), 'Reason', e.customer_reason, 'Note', e.note_cipher IS NOT NULL, 'Pair', coalesce(e.paired_review, ''),
            'Checklist', coalesce(e.checklist_version, 0), 'Checked', coalesce(e.checklist_items, '')) ORDER BY e.revision)
        FROM kyc_review_events e WHERE e.entity_id = a.entity_id AND e.application_id = a.application_id AND e.version = a.version)::jsonb AS events,
    (SELECT coalesce(jsonb_agg(jsonb_build_object('ID', p.review_id, 'Kind', p.kind, 'Status', CASE WHEN p.status = 'PENDING' AND now.at >= p.created_at + interval '168 hours' THEN 'EXPIRED' ELSE p.status END,
            'Revision', p.revision, 'By', p.proposed_by, 'At', (extract(epoch FROM p.created_at) * 1000000)::bigint, 'Due', (extract(epoch FROM p.created_at + interval '168 hours') * 1000000)::bigint,
            'Code', CASE WHEN p.status = 'PENDING' THEN '' ELSE p.reason_code END, 'Reference', CASE WHEN p.status = 'PENDING' THEN '' ELSE p.reference END,
            'Decider', coalesce(p.decided_by, ''), 'Decided', coalesce(extract(epoch FROM p.decided_at) * 1000000, 0)::bigint, 'DecisionCode', coalesce(p.decision_code, ''), 'DecisionReference', coalesce(p.decision_reference, ''))
            ORDER BY p.created_at DESC, p.review_id), '[]')
        FROM kyc_paired_reviews p WHERE p.entity_id = a.entity_id AND p.application_id = a.application_id AND p.version = a.version)::jsonb AS reviews,
    (SELECT coalesce(jsonb_agg(jsonb_build_object('Step', s.step, 'Status', s.status, 'Attempts', s.attempts, 'External', coalesce(s.external_reference, ''), 'Code', s.error_code,
            'Sent', coalesce(extract(epoch FROM s.sent_at) * 1000000, 0)::bigint, 'Next', coalesce(extract(epoch FROM s.due_at) * 1000000, 0)::bigint) ORDER BY s.created_at, s.step), '[]')
        FROM wallet_provisioning_steps s WHERE s.entity_id = a.entity_id AND s.application_id = a.application_id AND s.version = a.version)::jsonb AS steps
FROM kyc_applications a JOIN wallet_users u USING (entity_id, uid) LEFT JOIN wallet_accounts w USING (entity_id, uid) CROSS JOIN (SELECT clock_timestamp() AS at) now
WHERE a.entity_id = sqlc.arg(entity) AND a.application_id = sqlc.arg(application_id) AND (a.version = sqlc.arg(version)::bigint OR sqlc.arg(version)::bigint = 0)
ORDER BY a.version DESC LIMIT 1;

-- name: WalletOwners :many
SELECT owner_id, principal, coalesce(ownership_percent::text, '')::text AS percent, controls, details_cipher, details_key_version
FROM kyc_beneficial_owners WHERE entity_id = sqlc.arg(entity) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) ORDER BY created_at, owner_id;

-- name: WalletPapers :many
-- The documents of the version, whatever has become of them. Where they are kept,
-- under which key and with which digest is nobody's business.
SELECT a.attachment_id, a.slot, coalesce(a.owner_id, '')::text AS owner_id, a.media_type, a.size_bytes, CASE WHEN a.purged_at IS NOT NULL THEN 'PURGED' ELSE a.scan_status END::text AS state,
    (extract(epoch FROM a.created_at) * 1000000)::bigint AS uploaded_us, coalesce(extract(epoch FROM a.scanned_at) * 1000000, 0)::bigint AS scanned_us, coalesce(extract(epoch FROM a.purged_at) * 1000000, 0)::bigint AS purged_us
FROM kyc_application_attachments b JOIN kyc_attachments a USING (entity_id, uid, attachment_id)
WHERE b.entity_id = sqlc.arg(entity) AND b.application_id = sqlc.arg(application_id) AND b.version = sqlc.arg(version) ORDER BY a.slot, a.owner_id NULLS FIRST, a.attachment_id;

-- name: WalletRecoveries :many
-- Whoever sees this list learns that somebody has agreed, but not who or why. A
-- request that nobody has decided in time is over, also before anything says so.
SELECT r.recovery_id, r.uid, u.email_masked, r.kind, s.state, (r.reviewed_by IS NOT NULL)::boolean AS agreed, (extract(epoch FROM r.created_at) * 1000000)::bigint AS submitted_us,
    ((extract(epoch FROM r.created_at) * 1000000)::bigint + sqlc.arg(life_us)::bigint)::bigint AS due_us, coalesce(extract(epoch FROM r.decided_at) * 1000000, 0)::bigint AS decided_us
FROM wallet_recoveries r JOIN wallet_users u USING (entity_id, uid) CROSS JOIN LATERAL (SELECT CASE WHEN r.decided_by = 'system:expired' OR r.status = 'PENDING_REVIEW' AND r.created_at + sqlc.arg(life_us)::bigint * interval '1 microsecond' <= clock_timestamp() THEN 'EXPIRED'
    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS state) s
WHERE r.entity_id = sqlc.arg(entity)
    AND (sqlc.arg(status)::text = '' OR s.state = sqlc.arg(status)::text) AND (sqlc.arg(kind)::text = '' OR r.kind = sqlc.arg(kind)::text)
    AND (sqlc.arg(search)::text = '' OR r.uid = sqlc.arg(search)::text OR r.recovery_id = sqlc.arg(search)::text)
    AND (extract(epoch FROM r.created_at) * 1000000)::bigint >= sqlc.arg(since_us)::bigint AND (extract(epoch FROM r.created_at) * 1000000)::bigint < sqlc.arg(until_us)::bigint
    AND ((extract(epoch FROM r.created_at) * 1000000)::bigint, r.recovery_id) < (sqlc.arg(before_us)::bigint, sqlc.arg(before_id)::text)
ORDER BY submitted_us DESC, r.recovery_id DESC LIMIT sqlc.arg(max_rows)::integer;

-- name: WalletRecoveryCase :one
-- A decision reads it under the lock of the user, which every change of it takes
-- first. While it waits, the reason of the first person stays here. The document
-- of the request is compared with the last version that passed the internal review,
-- by those documents of it that are left and that the provider has not refused or
-- contradicted when it last decided about the same file of this customer, whatever
-- its number and version. The number of versions that have ever passed the internal
-- review only grows, whatever the provider says of them afterwards. So does the
-- number of agreements, with those that do not hold any more.
SELECT (extract(epoch FROM statement_timestamp()) * 1000000)::bigint AS now_us, r.uid, u.email_masked, u.status AS user_status, (u.identity_revision = r.identity_revision)::boolean AS current, r.kind, r.status, r.fund_revision,
    CASE WHEN r.decided_by = 'system:expired' OR r.status = 'PENDING_REVIEW' AND r.created_at + sqlc.arg(life_us)::bigint * interval '1 microsecond' <= clock_timestamp() THEN 'EXPIRED'
    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS progress,
    (extract(epoch FROM r.created_at) * 1000000)::bigint AS submitted_us, ((extract(epoch FROM r.created_at) * 1000000)::bigint + sqlc.arg(life_us)::bigint)::bigint AS due_us,
    coalesce(r.reviewed_by, '')::text AS reviewed_by, coalesce(extract(epoch FROM r.reviewed_at) * 1000000, 0)::bigint AS reviewed_us, coalesce(r.review_request, '')::text AS review_request,
    coalesce(r.review_application, '')::text AS review_application, coalesce(r.review_version, 0)::bigint AS review_version, coalesce(r.review_approvals, 0)::bigint AS review_approvals,
    ((SELECT count(*) FROM wallet_recovery_lapses l WHERE l.entity_id = r.entity_id AND l.recovery_id = r.recovery_id) + (r.reviewed_by IS NOT NULL)::integer)::bigint AS agreements,
    (SELECT count(*) FROM kyc_review_events e JOIN kyc_applications v USING (entity_id, application_id, version) WHERE v.entity_id = r.entity_id AND v.uid = r.uid AND e.to_status = 'APPROVED_INTERNAL')::bigint AS approvals, CASE WHEN r.status = 'PENDING_REVIEW' THEN '' ELSE r.review_reason END::text AS review_reason,
    coalesce(r.decided_by, '')::text AS decided_by, coalesce(extract(epoch FROM r.decided_at) * 1000000, 0)::bigint AS decided_us, r.reason,
    coalesce(a.attachment_id, '')::text AS attachment_id, coalesce(a.slot, '')::text AS slot, coalesce(a.media_type, '')::text AS media_type, coalesce(a.size_bytes, 0)::integer AS size_bytes,
    CASE WHEN a.purged_at IS NOT NULL THEN 'PURGED' ELSE coalesce(a.scan_status, '') END::text AS state, coalesce(extract(epoch FROM a.created_at) * 1000000, 0)::bigint AS uploaded_us,
    coalesce(extract(epoch FROM a.scanned_at) * 1000000, 0)::bigint AS scanned_us, coalesce(extract(epoch FROM a.purged_at) * 1000000, 0)::bigint AS purged_us,
    coalesce(k.application_id, '')::text AS application_id, coalesce(k.version, 0)::bigint AS version, coalesce(k.status, '')::text AS application_status, coalesce(k.papers, '{}')::text[] AS papers
FROM wallet_recoveries r JOIN wallet_users u USING (entity_id, uid)
    LEFT JOIN kyc_attachments a ON a.entity_id = r.entity_id AND a.uid = r.uid AND a.attachment_id = r.attachment_id
    LEFT JOIN LATERAL (SELECT v.application_id, v.version, v.status, p.papers FROM kyc_applications v CROSS JOIN LATERAL (
            SELECT array_agg(p.attachment_id ORDER BY p.attachment_id COLLATE "C") AS papers FROM kyc_application_attachments b JOIN kyc_attachments p USING (entity_id, uid, attachment_id)
            WHERE b.entity_id = v.entity_id AND b.application_id = v.application_id AND b.version = v.version AND p.slot = ANY (sqlc.arg(slots)::text[]) AND p.purged_at IS NULL
                AND coalesce((SELECT c.good FROM kyc_application_attachments x JOIN kyc_attachments d USING (entity_id, uid, attachment_id) CROSS JOIN LATERAL (
                        SELECT e.to_status = 'APPROVED_KYC_VENDOR' AS good, e.created_at AS decided_at FROM kyc_review_events e
                        WHERE e.entity_id = x.entity_id AND e.application_id = x.application_id AND e.version = x.version AND e.source = 'KYC_VENDOR'
                        UNION ALL SELECT false, s.status_at FROM wallet_provisioning_steps s
                        WHERE s.entity_id = x.entity_id AND s.application_id = x.application_id AND s.version = x.version AND s.step = 'KYC_SUBMIT' AND s.error_code = 'DIVERGENT') c
                    WHERE x.entity_id = p.entity_id AND x.uid = p.uid AND d.content_sha256 = p.content_sha256 ORDER BY c.decided_at DESC, c.good LIMIT 1), true)) p
        WHERE v.entity_id = r.entity_id AND v.uid = r.uid AND p.papers IS NOT NULL
            AND EXISTS (SELECT FROM kyc_review_events e WHERE e.entity_id = v.entity_id AND e.application_id = v.application_id AND e.version = v.version AND e.to_status = 'APPROVED_INTERNAL')
        ORDER BY v.submitted_at DESC, v.version DESC LIMIT 1) k ON true
WHERE r.entity_id = sqlc.arg(entity) AND r.recovery_id = sqlc.arg(recovery_id);

-- name: SameRecoveryReason :one
-- Whether exactly this was said with this number, by whoever has decided or by one
-- who has agreed first. It never leaves the database.
SELECT (coalesce(l.review_reason, CASE WHEN r.review_request = sqlc.arg(request)::text THEN r.review_reason ELSE r.reason END) = sqlc.arg(reason)::text)::boolean AS same
FROM wallet_recoveries r LEFT JOIN wallet_recovery_lapses l ON l.entity_id = r.entity_id AND l.review_request = sqlc.arg(request)::text
WHERE r.entity_id = sqlc.arg(entity) AND r.recovery_id = sqlc.arg(recovery_id);

-- name: WalletVersion :one
-- Whose version this is and where it stands, and whether it came with the document.
SELECT a.uid, a.status, EXISTS (SELECT FROM kyc_application_attachments b WHERE b.entity_id = a.entity_id AND b.application_id = a.application_id AND b.version = a.version
    AND b.attachment_id = sqlc.arg(attachment_id)::text)::boolean AS bound
FROM kyc_applications a WHERE a.entity_id = sqlc.arg(entity) AND a.application_id = sqlc.arg(application_id) AND a.version = sqlc.arg(version);

-- name: WalletPaper :one
-- A document with its place in the store and its sealed key. It is not cleared before
-- the record of whoever opens it is there.
SELECT a.uid, a.attachment_id, a.slot, coalesce(a.owner_id, '')::text AS owner_id, a.media_type, a.size_bytes, a.content_sha256, a.object_key, a.dek_cipher, a.dek_key_version
FROM kyc_attachments a WHERE a.entity_id = sqlc.arg(entity) AND a.uid = sqlc.arg(uid) AND a.attachment_id = sqlc.arg(attachment_id) AND a.scan_status = 'CLEAN' AND a.purged_at IS NULL FOR SHARE;

-- name: WalletNotes :many
-- What the staff has written down about one version, still sealed. The columns are
-- those that belong to the seal.
SELECT event_id, application_id, version, revision, actor, source, from_status, to_status, reason_code, customer_reason,
    coalesce(request_id, '')::text AS request_id, coalesce(reference, '')::text AS reference, note_cipher, coalesce(note_key_version, 0)::integer AS note_key_version
FROM kyc_review_events WHERE entity_id = sqlc.arg(entity) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND note_cipher IS NOT NULL ORDER BY revision;

-- name: WalletReasons :many
-- The same for the reviews by two people. One that still waits is not among them,
-- because the second person comes to an own view.
SELECT review_id, application_id, version, kind, revision, proposed_by, reason_code, reference, reason_cipher, reason_key_version, status, coalesce(decided_by, '')::text AS decided_by,
    coalesce(decision_request, '')::text AS decision_request, coalesce(decision_code, '')::text AS decision_code, coalesce(decision_reference, '')::text AS decision_reference,
    decision_cipher, coalesce(decision_key_version, 0)::integer AS decision_key_version
FROM kyc_paired_reviews WHERE entity_id = sqlc.arg(entity) AND application_id = sqlc.arg(application_id) AND version = sqlc.arg(version) AND status <> 'PENDING' ORDER BY created_at, review_id;

-- name: HoldViewer :exec
-- One look of a person after the other, or two would count the same.
SELECT pg_advisory_xact_lock(hashtextextended('kyc-views:' || sqlc.arg(entity)::text || ':' || sqlc.arg(viewer)::text, 0));

-- name: AddPaperView :one
INSERT INTO kyc_attachment_views (entity_id, uid, attachment_id, application_id, version, recovery_id, viewer, purpose, request_id, reference, page)
VALUES (sqlc.arg(entity), sqlc.arg(uid), sqlc.arg(attachment_id), nullif(sqlc.arg(application_id)::text, ''), nullif(sqlc.arg(version)::bigint, 0), nullif(sqlc.arg(recovery_id)::text, ''),
    sqlc.arg(viewer), sqlc.arg(purpose), sqlc.arg(request_id), sqlc.arg(reference)::text, sqlc.arg(page)::integer)
RETURNING view_id;

-- name: AddFieldView :one
INSERT INTO kyc_field_views (entity_id, application_id, version, owner_id, section, viewer, purpose, request_id, reference)
VALUES (sqlc.arg(entity), sqlc.arg(application_id), sqlc.arg(version), nullif(sqlc.arg(owner_id)::text, ''), sqlc.arg(section), sqlc.arg(viewer), sqlc.arg(purpose), sqlc.arg(request_id), sqlc.arg(reference))
RETURNING (extract(epoch FROM created_at) * 1000000)::bigint AS viewed_us;

-- name: WalletViews :one
-- How often somebody has looked within an hour and a day. The pages of a document
-- are one look, however many they are. Another look at the same page is another one.
-- What was not drawn within a minute never will be, and nobody has seen it.
WITH pages AS (
    SELECT v.attachment_id, v.page, count(*) FILTER (WHERE v.created_at > clock_timestamp() - interval '1 hour') AS hour, count(*) AS day
    FROM kyc_attachment_views v WHERE v.entity_id = sqlc.arg(entity) AND v.viewer = sqlc.arg(viewer) AND v.operation_id IS NOT NULL AND v.created_at > clock_timestamp() - interval '24 hours'
        AND (v.shown_at IS NOT NULL OR v.created_at > clock_timestamp() - interval '1 minute')
    GROUP BY v.attachment_id, v.page
), looks AS (
    SELECT max(p.hour) AS hour, max(p.day) AS day FROM pages p GROUP BY p.attachment_id
    UNION ALL SELECT count(*) FILTER (WHERE v.created_at > clock_timestamp() - interval '1 hour'), count(*)
    FROM kyc_field_views v WHERE v.entity_id = sqlc.arg(entity) AND v.viewer = sqlc.arg(viewer) AND v.created_at > clock_timestamp() - interval '24 hours'
)
SELECT coalesce(sum(l.hour), 0)::bigint AS hour, coalesce(sum(l.day), 0)::bigint AS day FROM looks l;

-- name: PaperShown :execrows
-- The page was drawn. Whoever asked for it can see it now. After a minute the look
-- counts no more, so nobody may get anything out of it either.
UPDATE kyc_attachment_views SET pages = sqlc.arg(pages)::integer, shown_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity) AND view_id = sqlc.arg(view_id) AND shown_at IS NULL AND created_at > clock_timestamp() - interval '1 minute';

-- name: UnseenPapers :many
-- Which of these documents somebody has not seen in full, for this version or for
-- this recovery.
SELECT p.id::text AS attachment_id FROM unnest(sqlc.arg(papers)::text[]) AS p(id)
WHERE NOT coalesce((SELECT count(DISTINCT v.page) >= max(v.pages) FROM kyc_attachment_views v
    WHERE v.entity_id = sqlc.arg(entity) AND v.uid = sqlc.arg(uid) AND v.attachment_id = p.id AND v.viewer = sqlc.arg(viewer) AND v.shown_at IS NOT NULL
        AND CASE WHEN sqlc.arg(recovery_id)::text = '' THEN v.purpose = 'INITIAL_REVIEW' AND v.application_id = sqlc.arg(application_id)::text AND v.version = sqlc.arg(version)::bigint
            ELSE v.recovery_id = sqlc.arg(recovery_id)::text END), false)
ORDER BY p.id COLLATE "C";

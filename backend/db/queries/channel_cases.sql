-- What a person has to look at. Whoever files about a movement holds its guard.

-- name: ChannelCasesAbout :many
SELECT case_id, status, coalesce(decision, '') AS decision, content_hmac, content_hmac_key_version FROM channel_cases
WHERE entity_id = sqlc.arg(entity_id) AND kind = sqlc.arg(kind) AND subject = sqlc.arg(subject) ORDER BY case_id FOR UPDATE;

-- name: SeeChannelCase :exec
UPDATE channel_cases SET seen = seen + 1, last_seen_at = clock_timestamp() WHERE entity_id = sqlc.arg(entity_id) AND case_id = sqlc.arg(case_id);

-- name: AddChannelCase :exec
INSERT INTO channel_cases (entity_id, provider, environment, provider_account, kind, subject, transfer_id, source_channel, source_reference, content_hmac, content_hmac_key_version, evidence_cipher, evidence_key_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(provider_account), sqlc.arg(kind), sqlc.arg(subject), nullif(sqlc.arg(transfer_id)::text, ''), sqlc.arg(source_channel),
    sqlc.arg(source_reference), sqlc.arg(content_hmac), sqlc.arg(key_version), sqlc.arg(evidence_cipher), sqlc.arg(key_version));

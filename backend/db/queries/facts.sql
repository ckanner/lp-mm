-- name: ClaimHold :one
INSERT INTO capacity_holds (entity_id, institution_id, reference, currency, amount)
VALUES ($1, $2, $3, $4, sqlc.arg(amount_text)::text::numeric)
ON CONFLICT (entity_id, institution_id, reference) DO NOTHING
RETURNING id;

-- name: MatchHold :one
SELECT id FROM capacity_holds
WHERE entity_id = $1 AND institution_id = $2 AND reference = $3
  AND currency = $4 AND amount = sqlc.arg(amount_text)::text::numeric;

-- name: AuditHold :exec
INSERT INTO audit_events (entity_id, actor, hold_id) VALUES ($1, $2, sqlc.arg(hold_id)::bigint);

-- name: ClaimJournal :one
INSERT INTO journals (entity_id, event_kind, reference, purpose, content_hash, line_count)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (entity_id, event_kind, reference, purpose) DO NOTHING
RETURNING id;

-- name: MatchJournal :one
SELECT id FROM journals
WHERE entity_id = $1 AND event_kind = $2 AND reference = $3 AND purpose = $4 AND content_hash = $5;

-- name: WriteEntries :execrows
INSERT INTO entries (entity_id, journal_id, line_count, line_no, account_key, currency, side, amount)
SELECT sqlc.arg(entity_id)::text, sqlc.arg(journal_id)::bigint, sqlc.arg(line_count)::int, n::int,
       line->>'Account', line->>'Currency', line->>'Side', (line->>'Amount')::numeric
FROM jsonb_array_elements(sqlc.arg(lines)::jsonb) WITH ORDINALITY AS batch(line,n)
ORDER BY n;

-- name: ClaimReversal :one
INSERT INTO journals (entity_id, event_kind, reference, purpose, content_hash, line_count, reverses_journal_id)
SELECT src.entity_id, 'REVERSAL', sqlc.arg(reference)::text, 'reverse', sqlc.arg(content_hash)::bytea,
       src.line_count, src.id
FROM journals AS src
WHERE src.entity_id = sqlc.arg(entity_id)::text AND src.id = sqlc.arg(original_id)::bigint
  AND src.reverses_journal_id IS NULL
ON CONFLICT DO NOTHING
RETURNING id;

-- name: ReverseEntries :execrows
INSERT INTO entries (entity_id, journal_id, line_count, line_no, account_key, currency, side, amount)
SELECT src.entity_id, sqlc.arg(journal_id)::bigint, src.line_count, src.line_no,
       src.account_key, src.currency, CASE src.side WHEN 'D' THEN 'C' ELSE 'D' END, src.amount
FROM entries AS src
WHERE src.entity_id = sqlc.arg(entity_id)::text AND src.journal_id = sqlc.arg(original_id)::bigint;

-- name: AuditJournal :exec
INSERT INTO audit_events (entity_id, actor, journal_id) VALUES ($1, $2, sqlc.arg(journal_id)::bigint);

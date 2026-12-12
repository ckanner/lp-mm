-- name: AppendInstrument :execrows
INSERT INTO instrument_versions (entity_id, institution_id, pair, revision, definition, actor)
SELECT sqlc.arg(entity)::text, sqlc.arg(institution)::text, sqlc.arg(symbol)::text,
       sqlc.arg(expected)::bigint + 1, sqlc.arg(payload)::jsonb, sqlc.arg(actor)::text
WHERE sqlc.arg(expected)::bigint = COALESCE((
    SELECT max(v.revision) FROM instrument_versions v WHERE v.entity_id=sqlc.arg(entity)
        AND v.institution_id=sqlc.arg(institution) AND v.pair=sqlc.arg(symbol)
), 0)
ON CONFLICT DO NOTHING;

-- name: AppendFiat :execrows
INSERT INTO fiat_versions (entity_id, currency, revision, enabled, actor)
SELECT sqlc.arg(entity)::text, sqlc.arg(currency)::text, sqlc.arg(expected)::bigint + 1,
       sqlc.arg(enabled)::boolean, sqlc.arg(actor)::text
WHERE sqlc.arg(expected)::bigint = COALESCE((
    SELECT max(v.revision) FROM fiat_versions v WHERE v.entity_id=sqlc.arg(entity)
        AND v.currency=sqlc.arg(currency)
), 0)
ON CONFLICT DO NOTHING;

-- name: CurrentInstrument :one
SELECT i.revision, i.definition, COALESCE(f.revision,0)::bigint AS fiat_revision,
       COALESCE(f.enabled,false)::boolean AS fiat_enabled,
       (extract(epoch FROM clock_timestamp()) * 1000000)::bigint AS db_time
FROM instrument_versions i
LEFT JOIN LATERAL (
    SELECT v.revision, v.enabled FROM fiat_versions v
    WHERE v.entity_id=i.entity_id AND v.currency=split_part(i.pair, '/', 2)
    ORDER BY v.revision DESC LIMIT 1
) f ON true
WHERE i.entity_id=sqlc.arg(entity) AND i.institution_id=sqlc.arg(institution)
    AND i.pair=sqlc.arg(symbol)
ORDER BY i.revision DESC LIMIT 1;

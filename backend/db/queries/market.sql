-- name: ConfigureMarket :execrows
WITH changed AS (
    INSERT INTO market_source_versions (venue, pair, revision, definition, actor)
    SELECT sqlc.arg(venue)::text, sqlc.arg(symbol)::text, sqlc.arg(expected)::bigint + 1,
           sqlc.arg(payload)::jsonb, sqlc.arg(actor)::text
    WHERE sqlc.arg(expected)::bigint = COALESCE((
        SELECT max(v.revision) FROM market_source_versions v
        WHERE v.venue=sqlc.arg(venue) AND v.pair=sqlc.arg(symbol)
    ), 0)
    ON CONFLICT DO NOTHING
    RETURNING venue,pair,revision
)
INSERT INTO market_heads (venue,pair,revision)
SELECT venue,pair,revision FROM changed
ON CONFLICT (venue,pair) DO UPDATE SET revision=excluded.revision,active=false;

-- name: LimitMarket :exec
-- Whoever reads the exchange gives an observation up after a few seconds. No lock
-- on the way to the commit, or in it, may take as long as that.
SELECT set_config('lock_timeout', sqlc.arg(waiting)::text, true);

-- name: OpenMarket :one
UPDATE market_heads h
SET generation=h.generation+1, active=true, sequence_no=0, captured_us=0,
    opened_us=(extract(epoch FROM clock_timestamp())*1000000)::bigint
FROM market_source_versions c
WHERE h.venue=sqlc.arg(venue) AND h.pair=sqlc.arg(symbol)
  AND (c.venue,c.pair,c.revision)=(h.venue,h.pair,h.revision)
RETURNING h.generation, h.opened_us, c.definition;

-- name: AdvanceMarket :one
UPDATE market_heads h SET sequence_no=sqlc.arg(seq), captured_us=sqlc.arg(captured)
FROM market_source_versions c
WHERE h.venue=sqlc.arg(venue) AND h.pair=sqlc.arg(symbol)
  AND h.generation=sqlc.arg(generation) AND h.active
  AND h.sequence_no<sqlc.arg(seq) AND h.captured_us<=sqlc.arg(captured)
  AND (c.venue,c.pair,c.revision)=(h.venue,h.pair,h.revision)
RETURNING h.opened_us, c.definition,
          (extract(epoch FROM clock_timestamp())*1000000)::bigint AS db_time;

-- name: WriteMarketBook :one
-- The answer says whether there were ever any terms for conversions. The market is
-- locked by now, so none can begin to depend on it before this book is stored. The
-- table takes up no room until the first ones, and an older schema has none.
INSERT INTO market_books (venue,pair,generation,sequence_no,levels)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (venue,pair) DO UPDATE SET
    generation=excluded.generation, sequence_no=excluded.sequence_no, levels=excluded.levels
RETURNING coalesce(pg_relation_size(to_regclass('wallet_convert_states')), 0) > 0 AS watched;

-- name: ReadMarketBook :one
SELECT h.revision,h.generation,h.sequence_no,h.captured_us,h.opened_us,c.definition,b.levels,
       (extract(epoch FROM clock_timestamp())*1000000)::bigint AS db_time
FROM market_heads h
JOIN market_source_versions c USING (venue,pair,revision)
JOIN market_books b USING (venue,pair,generation,sequence_no)
WHERE h.venue=sqlc.arg(venue) AND h.pair=sqlc.arg(symbol)
  AND h.generation=sqlc.arg(generation) AND h.active AND h.sequence_no>0;

-- name: CloseMarket :exec
UPDATE market_heads SET active=false
WHERE venue=sqlc.arg(venue) AND pair=sqlc.arg(symbol)
  AND generation=sqlc.arg(generation) AND active;

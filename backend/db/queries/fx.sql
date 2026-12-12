-- name: BindFX :one
-- Reconnect advances the market generation but never resets the FIX sequence.
-- Unlike an always-on spot feed, an FX source needs explicit trading sessions.
WITH live AS (
    SELECT h.venue,h.pair,h.generation FROM market_heads h
    JOIN market_source_versions c USING(venue,pair,revision)
    WHERE h.venue=sqlc.arg(venue) AND h.pair=sqlc.arg(symbol)
      AND h.active AND h.generation=sqlc.arg(generation) AND h.sequence_no=0
      AND c.definition #>> '{Hours,Always}' = 'false'
    FOR UPDATE OF h
)
INSERT INTO fx_receive_heads (venue,pair,generation,sender,target)
SELECT venue,pair,generation,sqlc.arg(sender)::text,sqlc.arg(target)::text FROM live
ON CONFLICT(venue,pair) DO UPDATE SET generation=excluded.generation,logged_on=false
WHERE fx_receive_heads.generation<excluded.generation
    AND fx_receive_heads.sender=excluded.sender AND fx_receive_heads.target=excluded.target
RETURNING next_in;

-- name: RecordFX :one
WITH live AS (
    SELECT m.venue,m.pair,m.generation FROM market_heads m
    WHERE m.venue=sqlc.arg(venue) AND m.pair=sqlc.arg(symbol)
      AND m.active AND m.generation=sqlc.arg(generation)
      AND opened_us<=sqlc.arg(sent_us)::bigint AND sqlc.arg(sent_us)::bigint<=extract(epoch FROM clock_timestamp())*1000000
    FOR UPDATE
), moved AS (
    UPDATE fx_receive_heads h
    SET next_in=sqlc.arg(next_in)::bigint, logged_on=(sqlc.arg(kind)::text<>'5')
    FROM live
    WHERE (h.venue,h.pair,h.generation)=(live.venue,live.pair,live.generation)
      AND h.sender=sqlc.arg(sender) AND h.target=sqlc.arg(target)
      AND h.next_in=sqlc.arg(sequence_no)::bigint
      AND h.logged_on=(sqlc.arg(kind)::text NOT IN ('A','4'))
    RETURNING h.venue,h.pair,h.generation,h.next_in
)
INSERT INTO fx_receive_events (venue,pair,generation,next_in,sequence_no,kind,sent_us)
SELECT venue,pair,generation,next_in,sqlc.arg(sequence_no)::bigint,sqlc.arg(kind)::text,sqlc.arg(sent_us)::bigint
FROM moved RETURNING next_in;

-- name: ConvertPrice :one
-- The range, the row of the market that it came from and the fence, all from one
-- snapshot. Read one after the other, a price from before a break could be
-- stored with the fence that began after it. So the fence is read from its table
-- here and never through a function, which would look at a later snapshot. No row
-- means that nothing can be quoted now, and closed terms are never usable.
SELECT p.version, c.revision AS halt_version, s.fence_version, h.generation, h.sequence_no, p.price_scale, p.spread_rate::text AS spread_rate, p.fee_rate::text AS fee_rate,
    p.min_from::text AS min_from, p.max_from::text AS max_from, (b.levels->'Peg')::jsonb AS peg
FROM wallet_convert_states s
JOIN LATERAL (SELECT * FROM wallet_convert_policies t WHERE (t.entity_id, t.pair, t.side) = (s.entity_id, s.pair, s.side) ORDER BY t.version DESC LIMIT 1) p ON true
JOIN LATERAL (SELECT e.revision, e.halted FROM execution_controls e WHERE e.entity_id = s.entity_id ORDER BY e.revision DESC LIMIT 1) c ON NOT c.halted
JOIN market_heads h ON (h.venue, h.pair) = (p.market_venue, p.market_pair) AND h.active AND (h.generation, h.sequence_no) = (s.market_generation, s.market_sequence)
JOIN market_books b ON (b.venue, b.pair, b.generation, b.sequence_no) = (h.venue, h.pair, h.generation, h.sequence_no)
WHERE (s.entity_id, s.pair, s.side) = (sqlc.arg(entity_id)::text, sqlc.arg(pair)::text, sqlc.arg(side)::text)
    AND s.usable_until_us > (extract(epoch FROM clock_timestamp()) * 1000000)::bigint;

-- name: MarkMarketLate :one
-- A commit that took this long may have left the row before it usable for some
-- time after it had ended. The answer is how many fences began.
SELECT wallet_convert_watch(sqlc.arg(venue)::text, sqlc.arg(symbol)::text, 'LATE')::integer AS moved;

-- name: AppendStatement :one
INSERT INTO statement_pages(entity_id,venue,venue_account,profile,proof,actor,seq,previous,page_cursor,amends,cut_id,cut_us,observed_us,complete,items)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchStatement :one
SELECT id FROM statement_pages WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND profile=$4 AND proof=$5 AND actor=$6
 AND seq=$7 AND previous=$8 AND page_cursor=$9 AND amends=$10 AND cut_id=$11 AND cut_us=$12 AND observed_us=$13
 AND complete=$14 AND items=$15;

-- name: StatementHead :one
SELECT profile,proof,seq,previous,page_cursor,amends,cut_id,cut_us,observed_us,complete FROM statement_pages
WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 ORDER BY seq DESC LIMIT 1;

-- name: StatementRows :one
WITH target AS (
 SELECT z.entity_id,z.venue,z.venue_account,z.cut_id,z.cut_us,z.seq FROM statement_pages z
 WHERE z.entity_id=$1 AND z.venue=$2 AND z.venue_account=$3 AND z.cut_id=$4 AND z.page_cursor=$5 AND z.complete
), items AS (
 SELECT p.seq,cell,cell-'Value'-'EffectiveUS' AS k FROM target t
 JOIN statement_pages p USING(entity_id,venue,venue_account,cut_id)
 CROSS JOIN LATERAL jsonb_array_elements(p.items) cell WHERE p.seq<=t.seq
), latest AS (
 SELECT DISTINCT ON (k) k,cell FROM items ORDER BY k,seq DESC
)
SELECT t.cut_us,(SELECT jsonb_agg(cell ORDER BY k) FROM latest)::jsonb AS cells FROM target t;

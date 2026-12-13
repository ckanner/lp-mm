-- name: OpsTradeAuditEvents :one
-- The audit reference is a quote ID only for QUOTE. Rejections may reuse the
-- same value for a request, a quote or an order. Never join them to prices.
WITH events AS (
 SELECT (extract(epoch FROM a.recorded_at)*1000000)::bigint AS stamp,
  'T'||a.id AS row_id, a.actor,a.channel,a.institution_id,a.subject_id,a.reference AS resource_id,
  CASE WHEN a.event='QUOTE' THEN 'QUOTE_ADJUSTED' ELSE a.event END AS kind,
  q.quote_id
 FROM trading_audit a
 LEFT JOIN order_quotes q ON a.event='QUOTE' AND a.channel='TRADER'
  AND (q.entity_id,q.institution_id,q.subject_id,q.actor,q.channel,q.auth_revision,q.quote_id)
     =(a.entity_id,a.institution_id,a.subject_id,a.actor,a.channel,a.auth_revision,a.reference)
  AND q.parent_id IS NOT NULL
 WHERE a.entity_id=sqlc.arg(entity)::text AND (q.quote_id IS NOT NULL OR starts_with(a.event,'REJECT_'))
  AND (sqlc.arg(actor)::text='' OR a.actor=sqlc.arg(actor))
  AND (sqlc.arg(party)::text='' OR a.institution_id=sqlc.arg(party))
  AND (sqlc.arg(resource)::text='' OR a.reference=sqlc.arg(resource) OR q.parent_id=sqlc.arg(resource))
), matching AS (
 SELECT e.*, (count(*) OVER ())::text || ':' ||
  (bit_xor(hashtextextended(e.row_id,0)) OVER ())::text AS mark
 FROM events e
 WHERE (sqlc.arg(kind)::text='' OR e.kind=sqlc.arg(kind))
  AND e.stamp<=sqlc.arg(cut)::bigint AND e.stamp>=sqlc.arg(since_us)::bigint AND e.stamp<sqlc.arg(until_us)::bigint
), windowed AS (
 SELECT * FROM matching m
 WHERE (m.stamp,m.row_id)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::text)
 ORDER BY m.stamp DESC,m.row_id DESC LIMIT sqlc.arg(max_rows)::int
)
-- Read immutable snapshots only for this page. PriorPrice is the actual
-- original tier at adjustment, not the first tier or a live recalculation.
SELECT coalesce(jsonb_agg(to_jsonb(page) ORDER BY page.stamp DESC,page.row_id DESC),'[]'::jsonb)::jsonb AS items
FROM (
 SELECT w.stamp,w.row_id,w.mark,w.actor,w.kind,w.resource_id,
  'trading'::text AS section,'UNKNOWN'::text AS address,
  CASE WHEN w.quote_id IS NULL THEN 'DENIED' ELSE 'SUCCESS' END AS result,
  coalesce(q.reason,substr(w.kind,8)) AS reason,
  jsonb_strip_nulls(jsonb_build_object(
   'eventId',w.row_id,'party',w.institution_id,'subject',w.subject_id,'channel',w.channel,
   'adjustment',CASE WHEN q.quote_id IS NOT NULL THEN jsonb_build_object(
    'parentId',q.parent_id,'pair',q.pair,'side',q.side,'quantity',q.snapshot#>>'{Levels,0,Quantity}',
    'priorPrice',q.snapshot->>'PriorPrice','price',q.snapshot#>>'{Levels,0,Price}') END)) AS trade
 FROM windowed w LEFT JOIN order_quotes q ON q.quote_id=w.quote_id AND q.entity_id=sqlc.arg(entity)::text
) page;

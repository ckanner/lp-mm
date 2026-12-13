-- name: OpsTrace :one
-- Each child edge is pinned by stable keys. A matching symbol by itself
-- never attributes a portfolio hedge to a customer.
WITH scope AS (
 SELECT r.trade_id,r.fill_id,r.entity_id,r.quote_id,r.receipt,r.filled_us,r.institution_id,
   b.id AS obligation,b.journal_id,e.payload
 FROM order_receipts r JOIN obligations b USING(entity_id,trade_id)
 JOIN risk_events e ON e.entity_id=r.entity_id AND e.id=r.fill_id
 WHERE r.entity_id=sqlc.arg(entity)::text
), legs AS (
 SELECT s.trade_id,l.entity_id,l.instrument,l.revision,trim_scale(abs(l.quantity))::text AS qty,trim_scale(l.price)::text AS price,
   CASE WHEN split_part(l.instrument,'/',1)=split_part(s.receipt->>'Pair','/',1) THEN 'SPOT' ELSE 'FX' END AS kind
 FROM scope s JOIN risk_legs l ON l.entity_id=s.entity_id AND l.event_id=s.fill_id
 UNION ALL
 SELECT trade_id,entity_id,(payload->>'AnchorAsset')||'/USD',0,trim_scale(abs((payload->>'AnchorQuantity')::numeric))::text,
   payload->>'AnchorRate','ANCHOR' FROM scope WHERE payload->>'AnchorAsset'<>''
), routed AS (
 SELECT l.trade_id,l.instrument,o.id AS oid,o.entity_id,o.venue,o.side,o.quantity,o.filled,o.in_flight,o.state,NULL::bigint AS fx_head,false AS fx_blocked
 FROM legs l JOIN hedge_plans p ON p.entity_id=l.entity_id AND p.instrument=l.instrument AND p.position_revision=l.revision
 JOIN venue_orders o ON o.entity_id=p.entity_id AND o.plan_id=p.id WHERE sqlc.arg(external_read)::boolean
 UNION ALL
 -- The immutable action names one (entity, instrument, position revision).
 -- Neither a matching currency pair nor a free-form trigger is attribution.
 SELECT l.trade_id,l.instrument,o.id,o.entity_id,o.venue,o.side,o.quantity,o.filled,o.in_flight,o.state,d.head_id,
   -- A blocked account, unconfirmed Logon or pending sequence gap makes
   -- open work unverified. It is not an event on this or any older order.
   o.in_flight>0 AND (h.review OR h.logon_seq=0 OR h.next_in<=h.logon_seq)
 FROM legs l JOIN risk_actions a ON a.entity_id=l.entity_id AND a.instrument=l.instrument AND a.revision=l.revision
 JOIN fx_dispatches d ON d.entity_id=a.entity_id AND d.action_id=a.id
 JOIN fx_trade_heads h ON h.entity_id=d.entity_id AND h.id=d.head_id AND h.pair=l.instrument
 JOIN venue_orders o ON o.entity_id=d.entity_id AND o.id=d.order_id AND o.fx_reference IS NOT NULL
  AND o.venue=h.venue AND o.venue_account=h.venue_account AND o.pair=h.pair
 WHERE sqlc.arg(external_read)::boolean AND l.kind='FX'
-- Resolve the order-scoped proof once per fill before joining journals.
-- With fresh statistics absent the planner can otherwise join every proof
-- to every position in the entity before looking up the fill itself.
), proved AS MATERIALIZED (
 SELECT r.trade_id,r.entity_id,r.oid,f.id,f.trade_id AS fill,f.quantity,f.price,f.executed_at,src.evidence_ref,f.pair
 FROM routed r JOIN venue_fills f ON f.entity_id=r.entity_id AND f.order_id=r.oid
 JOIN external_fill_proofs src ON src.entity_id=f.entity_id AND src.order_id=f.order_id AND src.trade_id=f.trade_id
 WHERE r.fx_head IS NULL AND src.entity_id=sqlc.arg(entity)::text
 UNION ALL
 -- FIX-<id> identifies a locally recorded inbound message, not a broker
 -- certificate. Recovery can deliver it on a later session generation.
 SELECT r.trade_id,r.entity_id,r.oid,f.id,f.trade_id,f.quantity,f.price,f.executed_at,'FIX-'||m.id,f.pair
 FROM routed r JOIN venue_fills f ON f.entity_id=r.entity_id AND f.order_id=r.oid
 JOIN fx_trade_received m ON m.head_id=r.fx_head AND m.order_id=r.oid AND m.execution_key=f.trade_id
 WHERE m.outcome='APPLIED' AND m.event_type='F'
), performed AS MATERIALIZED (
 SELECT f.*,z.journal_id FROM proved f
 JOIN position_events z ON z.entity_id=f.entity_id AND z.venue_fill_id=f.id
 WHERE z.entity_id=sqlc.arg(entity)::text
), settled AS (
 SELECT s.trade_id,s.entity_id,a.journal_id,e.journal_id AS original,e.currency,e.amount,p.proof,s.obligation AS obligation,
   c.journal_id AS corrected
 FROM scope s JOIN settlement_actions a ON a.entity_id=s.entity_id AND a.obligation_id=s.obligation
 JOIN cash_evidence e ON e.entity_id=s.entity_id AND e.id=a.evidence_id
 LEFT JOIN ops_cash_state p ON p.entity_id=e.entity_id AND p.evidence=e.id
 LEFT JOIN cash_corrections c ON c.entity_id=e.entity_id AND c.evidence_id=e.id
 WHERE sqlc.arg(cash_read)::boolean
), journals_for_trade AS MATERIALIZED (
 SELECT trade_id,entity_id,journal_id,'O'||trade_id AS origin FROM scope WHERE sqlc.arg(cash_read)
 UNION SELECT trade_id,entity_id,journal_id,fill FROM performed WHERE sqlc.arg(cash_read)
 UNION SELECT trade_id,entity_id,journal_id,'J-CASH-'||original FROM settled
 UNION SELECT trade_id,entity_id,original,'J-CASH-'||original FROM settled
 UNION SELECT trade_id,entity_id,corrected,'J-CASH-'||original FROM settled WHERE corrected IS NOT NULL
), lines AS (
 SELECT j.trade_id,'J-'||d.journal_id||CASE WHEN least(d.line_no,c.line_no)=1 THEN '' ELSE '-'||least(d.line_no,c.line_no) END AS id,
    d.currency AS asset,trim_scale(d.amount)::text AS amount,d.account_key AS debit,c.account_key AS credit,j.origin AS source
 FROM journals_for_trade j JOIN entries d ON d.entity_id=j.entity_id AND d.journal_id=j.journal_id AND d.side='D'
 JOIN entries c ON c.entity_id=d.entity_id AND c.journal_id=d.journal_id AND c.currency=d.currency AND c.side='C'
   AND c.amount=d.amount AND (c.line_no-1)/2=(d.line_no-1)/2
), vouchers AS (
 SELECT trade_id,'V-'||id AS id,fill AS source,split_part(pair,'/',1) AS asset,trim_scale(quantity)::text AS amount FROM performed
 UNION SELECT trade_id,'J-CASH-'||original,'S-'||obligation,currency,trim_scale(amount)::text FROM settled
), batches AS (
 SELECT s.trade_id,r.id,c.captured_us FROM scope s JOIN recon_cuts c ON c.entity_id=s.entity_id
   AND c.material->'Trades' @> jsonb_build_array(jsonb_build_object('id',s.trade_id))
 JOIN recon_runs r ON r.entity_id=c.entity_id AND r.cut_id=c.id WHERE sqlc.arg(recon_read)::boolean
), refs AS (
 SELECT trade_id FROM scope WHERE sqlc.arg(reference)::text IN ('O'||trade_id,quote_id,'S-'||obligation)
 UNION ALL SELECT trade_id FROM legs WHERE 'L-'||trade_id||'-'||kind=sqlc.arg(reference)::text
 UNION ALL SELECT trade_id FROM routed WHERE 'H-'||oid=sqlc.arg(reference)::text
 UNION ALL SELECT trade_id FROM performed WHERE fill=sqlc.arg(reference)::text
 UNION ALL SELECT trade_id FROM lines WHERE id=sqlc.arg(reference)::text
 UNION ALL SELECT trade_id FROM vouchers WHERE id=sqlc.arg(reference)::text
 UNION ALL SELECT trade_id FROM batches WHERE 'B-'||id=sqlc.arg(reference)::text
), wanted AS MATERIALIZED (SELECT DISTINCT trade_id FROM refs LIMIT 2),
 target AS MATERIALIZED (SELECT s.* FROM scope s JOIN wanted w USING(trade_id) LIMIT 1),
 booked AS (
 SELECT r.trade_id,r.instrument,'H-'||r.oid AS id,(coalesce(hr.id,fr.id,0)+1)::text AS revision,r.venue,r.side,
  trim_scale(r.quantity)::text AS requested,trim_scale(r.filled)::text AS confirmed,trim_scale(r.in_flight)::text AS held,
  CASE WHEN hr.review OR q.manual OR r.fx_blocked OR fr.review OR (r.state='SENDING' AND fr.id IS NULL) THEN 'UNVERIFIED' WHEN r.state IN ('REJECTED','CANCELED') THEN 'CANCELLED'
    WHEN r.state='FILLED' THEN 'FILLED' ELSE 'OPEN' END AS state,
  to_char(coalesce(hr.received_at,fr.recorded_at) AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS "lastEvent",
  coalesce((SELECT jsonb_agg(jsonb_build_object('fillId',f.fill,'quantity',trim_scale(f.quantity)::text,'price',trim_scale(f.price)::text,
       'at',to_char(f.executed_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),'proof',f.evidence_ref) ORDER BY f.id)
    FROM performed f WHERE f.oid=r.oid),'[]'::jsonb) AS fills
 FROM target t JOIN routed r ON r.trade_id=t.trade_id
 LEFT JOIN LATERAL(SELECT h.id,h.received_at,h.review FROM hedge_reports h WHERE r.fx_head IS NULL AND h.entity_id=r.entity_id AND h.order_id=r.oid ORDER BY h.id DESC LIMIT 1) hr ON true
 LEFT JOIN LATERAL(SELECT m.id,m.recorded_at,m.outcome='CONFLICT' AS review FROM fx_trade_received m
   WHERE m.head_id=r.fx_head AND m.order_id=r.oid AND m.outcome IN ('APPLIED','STATUS','CONFLICT')
   ORDER BY m.id DESC LIMIT 1) fr ON true
 LEFT JOIN hedge_recovery_queue q ON q.entity_id=r.entity_id AND q.order_id=r.oid
)
SELECT (SELECT count(*) FROM wanted)::bigint AS matches,
 (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 (extract(epoch FROM clock_timestamp())*1000000)::bigint AS server_us,t.receipt,t.institution_id,t.obligation,
 coalesce((SELECT jsonb_agg(jsonb_build_object('id','L-'||l.trade_id||'-'||l.kind,'type',l.kind,'pair',l.instrument,'quantity',l.qty,'price',l.price,
   'external',coalesce((SELECT jsonb_agg(to_jsonb(v) ORDER BY v.id) FROM booked v WHERE v.instrument=l.instrument),'[]'::jsonb))
   ORDER BY l.kind) FROM legs l WHERE l.trade_id=t.trade_id),'[]'::jsonb)::jsonb AS legs,
 coalesce((SELECT jsonb_agg(to_jsonb(v) ORDER BY v.id) FROM lines v WHERE v.trade_id=t.trade_id),'[]'::jsonb)::jsonb AS entries,
 coalesce((SELECT jsonb_agg(to_jsonb(v) ORDER BY v.id) FROM vouchers v WHERE v.trade_id=t.trade_id),'[]'::jsonb)::jsonb AS evidence,
 coalesce((SELECT b.id FROM batches b WHERE b.trade_id=t.trade_id ORDER BY ('B-'||b.id=sqlc.arg(reference)::text) DESC,
  b.captured_us DESC,b.id DESC LIMIT 1),0)::bigint AS batch
FROM target t;

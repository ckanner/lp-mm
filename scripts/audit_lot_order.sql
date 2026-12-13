-- Read-only transition check for non-flat positions after a late execution.
-- Replay only the current direction, beginning at the most recent flip/flat.
-- Ignore fees here: risk_legs.quantity already stores the net base movement.
-- This checks batch aging only, not balances, P&L or the completeness of inputs.
WITH RECURSIVE current_side AS MATERIALIZED (
  SELECT p.entity_id,p.instrument,p.revision,p.net,p.lots,
    coalesce((SELECT max(l.revision) FROM risk_legs l
      WHERE (l.entity_id,l.instrument)=(p.entity_id,p.instrument)
        AND sign(l.net)<>sign(p.net)),0) AS previous
  FROM positions p WHERE p.net<>0
), moves AS MATERIALIZED (
  SELECT l.entity_id,l.instrument,l.revision,l.event_id,e.confirmed_us AS opened,
    e.confirmed_us+CASE WHEN l.window_revision=0 THEN 0 WHEN p.net>0 THEN l.long_us ELSE l.short_us END AS due,
    CASE WHEN l.revision=p.previous+1 THEN abs(l.net)
         ELSE sign(p.net)*l.quantity END AS qty
  FROM current_side p JOIN risk_legs l USING(entity_id,instrument)
  JOIN risk_events e ON (e.entity_id,e.id)=(l.entity_id,l.event_id)
  WHERE l.revision>p.previous
), clocks AS (
  SELECT *,max(opened) FILTER (WHERE qty>0) OVER (
      PARTITION BY entity_id,instrument ORDER BY revision ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
    ) AS latest,
    max(revision) FILTER (WHERE qty<0) OVER (PARTITION BY entity_id,instrument)>revision AS reduced
  FROM moves
), candidates AS (
  -- Bound the size of the recursive working history. Longer candidates
  -- are reported explicitly for an independent replay, never deemed clear.
  SELECT p.*,p.revision-p.previous>1024 AS extended
  FROM current_side p WHERE EXISTS (SELECT FROM clocks c
    WHERE (c.entity_id,c.instrument)=(p.entity_id,p.instrument)
      AND c.qty>0 AND c.opened<c.latest AND c.reduced)
), replay(entity_id,instrument,revision,lots) AS (
  SELECT entity_id,instrument,previous,'[]'::jsonb FROM candidates WHERE NOT extended
  UNION ALL
  SELECT r.entity_id,r.instrument,m.revision,
    CASE WHEN m.qty>0 THEN r.lots || jsonb_build_object(
       'ID',m.event_id,'Opened',m.opened,'Due',m.due,'Quantity',trim_scale(m.qty)::text)
    ELSE (
      -- Apply the reduction oldest first, then put survivors back in booking order.
      SELECT coalesce(jsonb_agg(jsonb_set(lot,'{Quantity}',to_jsonb(trim_scale(left_qty)::text))
                                ORDER BY pos) FILTER (WHERE left_qty>0),'[]'::jsonb)
      FROM (
        SELECT lot,pos,(lot->>'Quantity')::numeric-greatest(0::numeric,
          -m.qty-coalesce(sum((lot->>'Quantity')::numeric) OVER (
            ORDER BY (lot->>'Opened')::bigint,pos ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING),0))
          AS left_qty
        FROM jsonb_array_elements(r.lots) WITH ORDINALITY ordered(lot,pos)
      ) adjusted
    ) END
  FROM replay r JOIN moves m ON (m.entity_id,m.instrument,m.revision)=(r.entity_id,r.instrument,r.revision+1)
)
SELECT p.entity_id,p.instrument,p.revision,
  CASE WHEN p.extended OR r.revision IS NULL THEN 'LOT_REPLAY_REQUIRED' ELSE 'LOT_ORDER_MISMATCH' END AS issue
FROM candidates p LEFT JOIN replay r USING(entity_id,instrument,revision)
WHERE p.extended OR p.lots IS DISTINCT FROM r.lots ORDER BY p.entity_id,p.instrument;

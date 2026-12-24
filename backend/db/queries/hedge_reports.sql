-- name: LockDispatch :one
-- The plan was already locked in a preceding statement. All channels now
-- observe the winner's committed report and the same coarse order state.
SELECT o.id AS order_id,COALESCE(r.id,0)::bigint AS version,
 COALESCE(r.trusted_seq,0)::bigint AS seq,COALESCE(r.remote_id,'')::text AS remote,
 COALESCE(r.announced,0)::text AS announced,COALESCE(r.terminal,'')::text AS terminal,
 COALESCE(r.review,false)::boolean AS review,COALESCE(r.applied_state,'')::text AS applied,
 o.filled::text AS booked
FROM venue_orders o JOIN hedge_dispatches d ON (d.entity_id,d.order_id)=(o.entity_id,o.id)
LEFT JOIN LATERAL (SELECT * FROM hedge_reports h WHERE h.entity_id=o.entity_id AND h.order_id=o.id
                   ORDER BY h.id DESC LIMIT 1) r ON TRUE
WHERE o.entity_id=$1 AND o.plan_id=sqlc.arg(plan)::bigint
FOR UPDATE OF o;

-- name: BookedTrades :many
SELECT f.trade_id,f.quantity::text AS qty,f.price::text AS price,f.executed_at,c.fee::text AS fee,c.asset
FROM venue_fills f JOIN hedge_fill_costs c ON (c.entity_id,c.fill_id)=(f.entity_id,f.id)
WHERE f.entity_id=$1 AND f.order_id=$2 ORDER BY f.id;

-- name: OtherTradeOwner :one
SELECT EXISTS (SELECT FROM venue_fills WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND pair=$4
   AND order_id<>$5 AND trade_id=ANY(sqlc.arg(trades)::text[])) AS conflict;

-- name: PostHedgeCost :exec
INSERT INTO hedge_fill_costs(entity_id,fill_id,risk_event_id,asset,fee)
VALUES ($1,$2,$3,$4,sqlc.arg(fee_text)::text::numeric);

-- name: DebitHedgeStock :one
-- Known fills consume actual spend. A better execution price releases only
-- the surplus. Acquired funds require a fresh external stock observation.
WITH previous AS (
 SELECT h.* FROM hedge_holds h
 WHERE h.entity_id=sqlc.arg(entity) AND h.plan_id=sqlc.arg(plan) AND h.asset=sqlc.arg(asset)
 FOR UPDATE
), moved AS (
 UPDATE hedge_holds h SET held=sqlc.arg(held)::text::numeric,spent=sqlc.arg(spent)::text::numeric
 FROM previous b
 WHERE (h.entity_id,h.plan_id,h.asset)=(b.entity_id,b.plan_id,b.asset)
  AND sqlc.arg(held)::text::numeric<=b.held AND sqlc.arg(spent)::text::numeric>=b.spent
 RETURNING h.entity_id,h.plan_id,h.asset,h.venue,h.venue_account,h.spent,h.spent-b.spent AS debit
), facts AS (
 INSERT INTO hedge_stock_debits(entity_id,plan_id,asset,observed_revision,before_debit,debit,spent,refresh_required)
 SELECT m.entity_id,m.plan_id,m.asset,i.revision,i.available,m.debit,m.spent,
    i.refresh_required OR (m.debit>0 AND (i.revision<>c.stock_revision OR i.available<m.debit))
 FROM moved m JOIN hedge_dispatch_cuts c USING(entity_id,plan_id,asset)
 JOIN hedge_inventory i USING(entity_id,venue,venue_account,asset)
 RETURNING entity_id,plan_id,asset,debit,refresh_required
)
UPDATE hedge_inventory i SET refresh_required=m.refresh_required,
 available=CASE WHEN m.refresh_required THEN i.available ELSE trim_scale(i.available-m.debit) END,
 changed_us=GREATEST(i.changed_us,(extract(epoch FROM clock_timestamp())*1000000)::bigint)
FROM facts m JOIN moved h USING(entity_id,plan_id,asset)
WHERE (i.entity_id,i.venue,i.venue_account,i.asset)=(h.entity_id,h.venue,h.venue_account,h.asset)
RETURNING i.revision;

-- name: RecordHedgeReport :one
INSERT INTO hedge_reports(entity_id,order_id,actor,evidence_ref,channel,input_seq,proof_hash,outcome,reason,
 trusted_seq,remote_id,announced,terminal,review,applied_state,booked)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,sqlc.arg(announced_text)::text::numeric,
 sqlc.arg(terminal),sqlc.arg(review),sqlc.arg(applied_state),sqlc.arg(booked_text)::text::numeric)
RETURNING id;

-- name: WakeHedgePosition :one
UPDATE positions SET wake_us=LEAST(NULLIF(wake_us,0),(extract(epoch FROM clock_timestamp())*1000000)::bigint)
WHERE entity_id=$1 AND instrument=$2 RETURNING revision;

-- name: HedgeResumption :one
-- The caller holds the order lock. No row means that this order never ended
-- short. Everybody who ever entered evidence by hand is a party to it.
SELECT (r.outcome IN ('APPLIED','DUPLICATE'))::boolean AS settled,(e.command_id IS NOT NULL)::boolean AS confirmed,
 ARRAY(SELECT DISTINCT m.actor FROM hedge_reports m
  WHERE m.entity_id=e.entity_id AND m.order_id=e.order_id AND m.channel='MANUAL')::text[] AS reviewers
FROM hedge_endings e JOIN hedge_reports r ON r.entity_id=e.entity_id AND r.order_id=e.order_id
WHERE e.entity_id=$1 AND e.order_id=$2 AND r.id=sqlc.arg(report_id);

-- name: ConfirmHedgeEnding :one
-- The receipt follows in the same transaction. Commit fails without it.
UPDATE hedge_endings e SET command_id=c.id FROM ops_commands c
WHERE e.entity_id=$1 AND e.order_id=$2 AND e.command_id IS NULL
 AND c.entity_id=e.entity_id AND c.operation_id=sqlc.arg(operation) RETURNING e.order_id;

-- name: RestoreHedgeEndings :many
-- Admission only asks whether an unconfirmed row is there. Triggers write and
-- keep those rows, and each start puts back what was removed behind them. This
-- alone reads the whole history. An order that late fills completed did end
-- short before that.
INSERT INTO hedge_endings(entity_id,order_id) SELECT o.entity_id,o.id FROM venue_orders o
WHERE o.entity_id=$1 AND o.plan_id IS NOT NULL AND (o.state IN ('CANCELED','REJECTED')
  OR o.state='FILLED' AND EXISTS(SELECT FROM hedge_reports r WHERE r.entity_id=o.entity_id AND r.order_id=o.id
   AND r.outcome='APPLIED' AND r.applied_state IN ('CANCELED','REJECTED')))
 AND NOT EXISTS(SELECT FROM hedge_endings e WHERE e.entity_id=o.entity_id AND e.order_id=o.id)
ORDER BY o.id ON CONFLICT DO NOTHING RETURNING order_id;

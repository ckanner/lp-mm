-- name: ClaimCustomerTrade :one
INSERT INTO customer_trades (entity_id, institution_id, client_order_id, quote_id, pair, side, quantity, price)
VALUES ($1,$2,$3,$4,$5,$6,sqlc.arg(qty)::text::numeric,sqlc.arg(price_text)::text::numeric)
ON CONFLICT (entity_id,institution_id,client_order_id) DO NOTHING RETURNING id;

-- name: ExistingCustomerTrade :one
SELECT id FROM customer_trades WHERE entity_id=$1 AND institution_id=$2 AND client_order_id=$3;

-- name: PositionAndTask :exec
WITH appended AS (
    INSERT INTO position_events (entity_id,asset,delta,customer_trade_id,venue_fill_id,hold_id,journal_id)
    VALUES ($1,$2,sqlc.arg(delta_text)::text::numeric,NULLIF(sqlc.arg(trade_id)::bigint,0),
        NULLIF(sqlc.arg(fill_id)::bigint,0),NULLIF(sqlc.arg(hold_id)::bigint,0),sqlc.arg(journal_id)::bigint)
    RETURNING id, entity_id, asset
)
INSERT INTO hedge_tasks(entity_id, asset, position_id) SELECT entity_id, asset, id FROM appended;

-- name: QueueVenueOrder :one
INSERT INTO venue_orders (entity_id,task_id,venue,venue_account,client_order_id,pair,side,
                            quantity,limit_price,trading_account,inventory_account)
SELECT t.entity_id,t.id,sqlc.arg(venue)::text,sqlc.arg(venue_account)::text,sqlc.arg(client_order_id)::text,
    sqlc.arg(pair)::text,sqlc.arg(side)::text,sqlc.arg(qty)::text::numeric,sqlc.arg(price_text)::text::numeric,
    sqlc.arg(trading_account)::text,sqlc.arg(inventory_account)::text
FROM hedge_tasks t WHERE t.entity_id=sqlc.arg(entity_id) AND t.id=sqlc.arg(task_id) AND t.asset=sqlc.arg(asset)
  AND NOT EXISTS (SELECT FROM venue_orders o WHERE o.entity_id=t.entity_id AND split_part(o.pair,'/',1)=t.asset
      AND o.state IN ('PENDING_SEND','SENDING','PARTIAL'))
  AND (SELECT COALESCE(sum(p.delta),0) FROM position_events p
      WHERE p.entity_id=t.entity_id AND p.asset=t.asset)
      * CASE WHEN sqlc.arg(side)::text='BUY' THEN -1 ELSE 1 END >= sqlc.arg(qty)::text::numeric
RETURNING id;

-- name: ClaimVenueSend :one
UPDATE venue_orders SET state='SENDING', sending_at=clock_timestamp()
WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND client_order_id=$4 AND pair=$5 AND side=$6
  AND quantity=sqlc.arg(qty)::text::numeric AND limit_price=sqlc.arg(price_text)::text::numeric
  AND state='PENDING_SEND'
RETURNING id;

-- name: LockVenueOrder :one
SELECT id FROM venue_orders
WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND client_order_id=$4 AND pair=$5 AND side=$6
  AND quantity=sqlc.arg(qty)::text::numeric AND limit_price=sqlc.arg(price_text)::text::numeric
  AND state<>'PENDING_SEND' AND (external_id IS NULL OR external_id=sqlc.arg(external_id)::text)
  AND trading_account=sqlc.arg(trading_account) AND inventory_account=sqlc.arg(inventory_account)
FOR UPDATE;

-- name: ClaimVenueFill :one
-- Only an order that hedges by a plan takes fills after its end. The plan is
-- read through jsonb because the first schemas have no such column.
INSERT INTO venue_fills (entity_id,order_id,venue,venue_account,pair,trade_id,quantity,price,executed_at)
SELECT o.entity_id,o.id,o.venue,o.venue_account,o.pair,sqlc.arg(trade_id)::text,
       sqlc.arg(qty)::text::numeric,sqlc.arg(price_text)::text::numeric,sqlc.arg(executed_at)::timestamptz
FROM venue_orders o
WHERE o.entity_id=sqlc.arg(entity_id) AND o.id=sqlc.arg(order_id)
    AND (o.state IN ('SENDING','PARTIAL') OR to_jsonb(o)->>'plan_id' IS NOT NULL AND o.state IN ('CANCELED','REJECTED'))
ON CONFLICT (entity_id, venue, venue_account, pair, trade_id) DO NOTHING RETURNING id;

-- name: MatchVenueFill :one
SELECT id FROM venue_fills
WHERE entity_id=sqlc.arg(entity_id) AND order_id=sqlc.arg(order_id) AND trade_id=sqlc.arg(trade_id)
    AND quantity=sqlc.arg(qty)::text::numeric AND price=sqlc.arg(price_text)::text::numeric
    AND executed_at=sqlc.arg(executed_at)::timestamptz;

-- name: ConfirmVenueOrder :one
UPDATE venue_orders o SET state=sqlc.arg(next_state)::text, filled=sqlc.arg(total)::text::numeric,
    external_id=NULLIF(sqlc.arg(external_id)::text,'')
WHERE o.entity_id=sqlc.arg(entity_id) AND o.id=sqlc.arg(order_id)
    AND (o.state IN ('SENDING','PARTIAL')
        OR to_jsonb(o)->>'plan_id' IS NOT NULL AND o.state IN ('CANCELED','REJECTED') AND o.filled<sqlc.arg(total)::text::numeric)
    AND (o.state<>sqlc.arg(next_state)::text OR o.filled<>sqlc.arg(total)::text::numeric)
    AND sqlc.arg(total)::text::numeric=(
        SELECT COALESCE(sum(f.quantity),0) FROM venue_fills f
        WHERE f.entity_id=o.entity_id AND f.order_id=o.id)
RETURNING o.id;

-- name: MatchVenueOrder :one
SELECT o.id FROM venue_orders o WHERE o.entity_id=sqlc.arg(entity_id) AND o.id=sqlc.arg(order_id)
    AND state=sqlc.arg(next_state)::text AND filled=sqlc.arg(total)::text::numeric
    AND external_id=sqlc.arg(external_id)::text
    AND filled=(SELECT COALESCE(sum(f.quantity),0) FROM venue_fills f
        WHERE f.entity_id=o.entity_id AND f.order_id=o.id);

-- name: RecomputeResidual :exec
INSERT INTO hedge_tasks (entity_id,asset,terminal_order_id) VALUES ($1,$2,sqlc.arg(order_id)::bigint);

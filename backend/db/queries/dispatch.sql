-- name: LockHedgePlan :one
SELECT id,position_revision,config_revision,route_revision,venue,venue_account,client_order_id,
    side,quantity::text AS qty,limit_price::text AS price,fee_rate::text AS rate,fee_cap::text AS fee,
    trading_account,inventory_account,expense_account,mode,generation,sequence_no,policy_revision,planned_us,fee_basis
FROM hedge_plans WHERE entity_id=$1 AND instrument=$2 AND trigger_ref=$3 FOR UPDATE;

-- name: CheckUnsent :one
-- A new READ COMMITTED snapshot after the row lock sees a waiting winner.
SELECT id FROM hedge_plans p
WHERE p.entity_id=$1 AND p.id=$2
 AND NOT EXISTS(SELECT FROM hedge_withdrawals w WHERE w.entity_id=p.entity_id AND w.plan_id=p.id)
 AND NOT EXISTS(SELECT FROM venue_orders o WHERE o.entity_id=p.entity_id AND o.plan_id=p.id)
 AND EXISTS(SELECT FROM hedge_holds h WHERE h.entity_id=p.entity_id AND h.plan_id=p.id AND h.held>0)
 AND NOT EXISTS(SELECT FROM hedge_holds h WHERE h.entity_id=p.entity_id AND h.plan_id=p.id AND h.held<>h.original);

-- name: WithdrawHedge :one
WITH saved AS (
 INSERT INTO hedge_withdrawals(entity_id,plan_id,actor,reason)
 SELECT p.entity_id,p.id,sqlc.arg(actor),sqlc.arg(reason) FROM hedge_plans p
 WHERE p.entity_id=sqlc.arg(entity) AND p.id=sqlc.arg(plan_id)
 AND NOT EXISTS(SELECT FROM venue_orders o WHERE o.entity_id=p.entity_id AND o.plan_id=p.id)
 ON CONFLICT DO NOTHING RETURNING entity_id,plan_id
), released AS (
 UPDATE hedge_holds h SET held=0 FROM saved s WHERE h.entity_id=s.entity_id AND h.plan_id=s.plan_id
  AND h.held=h.original RETURNING h.plan_id
)
SELECT plan_id FROM saved WHERE EXISTS(SELECT FROM released);

-- name: MatchWithdrawal :one
SELECT plan_id FROM hedge_withdrawals WHERE entity_id=$1 AND plan_id=$2 AND actor=$3 AND reason=$4;

-- name: TakeHedgeSlot :one
INSERT INTO hedge_send_slots(entity_id,venue,venue_account,next_us)
VALUES (sqlc.arg(entity),sqlc.arg(venue),sqlc.arg(account),sqlc.arg(at_us)::bigint+sqlc.arg(interval_us)::bigint)
ON CONFLICT(entity_id,venue,venue_account) DO UPDATE SET next_us=excluded.next_us
WHERE hedge_send_slots.next_us<=sqlc.arg(at_us)::bigint
RETURNING next_us;

-- name: EnqueueHedgeOrder :one
INSERT INTO venue_orders(entity_id,plan_id,venue,venue_account,client_order_id,pair,side,quantity,limit_price,trading_account,inventory_account)
SELECT p.entity_id,p.id,p.venue,p.venue_account,p.client_order_id,p.instrument,p.side,p.quantity,p.limit_price,p.trading_account,p.inventory_account
FROM hedge_plans p WHERE p.entity_id=$1 AND p.id=$2
RETURNING id;

-- name: RegisterDispatch :one
WITH sent AS (
INSERT INTO hedge_dispatches(entity_id,plan_id,order_id,action_id,generation,sequence_no,claimed_us,deadline_us,next_us)
SELECT p.entity_id,p.id,o.id,r.id,sqlc.arg(generation),sqlc.arg(seq),r.at_us,sqlc.arg(deadline)::bigint,sqlc.arg(next_us)
FROM hedge_plans p JOIN venue_orders o ON o.entity_id=p.entity_id AND o.plan_id=p.id
JOIN risk_actions r ON r.entity_id=p.entity_id AND r.instrument=p.instrument AND r.revision=p.position_revision
WHERE p.entity_id=sqlc.arg(entity) AND p.id=sqlc.arg(plan_id) AND o.id=sqlc.arg(order_id)
 AND r.id=sqlc.arg(action_id) AND r.config_revision=p.config_revision AND r.reason='ELIGIBLE'
 AND o.state='SENDING' AND extract(epoch FROM clock_timestamp())*1000000<sqlc.arg(deadline)::bigint
RETURNING entity_id,plan_id,order_id
), cuts AS (
 INSERT INTO hedge_dispatch_cuts(entity_id,plan_id,asset,stock_revision)
 SELECT s.entity_id,s.plan_id,h.asset,i.revision FROM sent s
 JOIN hedge_holds h USING(entity_id,plan_id)
 JOIN hedge_inventory i USING(entity_id,venue,venue_account,asset)
 WHERE NOT i.refresh_required
 RETURNING asset
)
SELECT s.order_id FROM sent s
WHERE (SELECT count(*) FROM cuts)>0 AND
 (SELECT count(*) FROM cuts)=(SELECT count(*) FROM hedge_holds h WHERE h.entity_id=s.entity_id AND h.plan_id=s.plan_id);

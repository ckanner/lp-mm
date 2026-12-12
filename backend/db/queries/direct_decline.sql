-- name: VerifyDirectClaim :one
-- This runs after locking the plan, order, position and inventory. Lock the
-- recovery row before checking its first attempt and recheck the wall clock.
SELECT d.order_id FROM hedge_dispatches d JOIN hedge_recovery_queue q USING(entity_id,order_id)
 JOIN venue_orders o ON (o.entity_id,o.id)=(d.entity_id,d.order_id)
WHERE d.entity_id=sqlc.arg(entity) AND d.plan_id=sqlc.arg(plan) AND d.order_id=sqlc.arg(order_id)
  AND d.claimed_us=sqlc.arg(claimed) AND d.deadline_us=sqlc.arg(deadline) AND d.action_id=sqlc.arg(action)
  AND d.claimed_us<=sqlc.arg(received)::bigint AND sqlc.arg(received)::bigint<d.deadline_us
  AND sqlc.arg(received)::bigint<=extract(epoch FROM clock_timestamp())*1000000
  AND extract(epoch FROM clock_timestamp())*1000000<d.deadline_us
  AND o.state='SENDING' AND o.filled=0 AND o.external_id IS NULL
  AND q.attempt=0 AND NOT q.closed AND NOT q.manual
  AND NOT EXISTS(SELECT FROM hedge_reports h WHERE h.entity_id=d.entity_id AND h.order_id=d.order_id)
FOR UPDATE OF q;

-- name: ReadOriginalOrder :one
-- Recover against the persisted identity after a complete adapter restart.
SELECT side,quantity::text AS qty,limit_price::text AS price FROM venue_orders
 WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND pair=$4 AND client_order_id=$5
 AND state<>'PENDING_SEND' AND NOT (state='REJECTED' AND external_id IS NULL);

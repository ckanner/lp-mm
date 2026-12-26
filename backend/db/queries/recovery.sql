-- name: HasOpenProbes :one
-- The condition of TradingPlan: an unresolved order stops the desk whose
-- instrument it moves, wherever it was sent, and whoever shares its account.
SELECT EXISTS (
  SELECT 1 FROM hedge_recovery_queue q JOIN venue_orders o ON (o.entity_id,o.id)=(q.entity_id,q.order_id)
  WHERE q.entity_id=sqlc.arg(entity) AND NOT q.closed
   AND ((o.pair='USDT/USD')=sqlc.arg(conversion)::boolean OR o.venue||' '||o.venue_account=ANY(sqlc.arg(accounts)::text[]))
);

-- name: UnsentHedges :many
SELECT p.id,p.instrument,p.trigger_ref FROM hedge_plans p
WHERE p.entity_id=sqlc.arg(entity) AND p.id>sqlc.arg(after_id) AND p.venue||' '||p.venue_account=ANY(sqlc.arg(accounts)::text[])
 AND NOT EXISTS(SELECT FROM hedge_withdrawals w WHERE w.entity_id=p.entity_id AND w.plan_id=p.id)
 AND NOT EXISTS(SELECT FROM hedge_dispatches d WHERE d.entity_id=p.entity_id AND d.plan_id=p.id)
ORDER BY p.id LIMIT sqlc.arg(page_size);

-- name: ClaimProbe :one
WITH due AS (
 SELECT q.entity_id,q.order_id,(extract(epoch FROM clock_timestamp())*1000000)::bigint AS at_us
 FROM hedge_recovery_queue q JOIN venue_orders o ON (o.entity_id,o.id)=(q.entity_id,q.order_id)
 WHERE q.entity_id=sqlc.arg(entity) AND o.venue||' '||o.venue_account=ANY(sqlc.arg(accounts)::text[])
  AND NOT q.closed AND q.due_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
 ORDER BY q.due_us,q.order_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
), moved AS (
 UPDATE hedge_recovery_queue q SET due_us=w.at_us+sqlc.arg(lease)::bigint,attempt=q.attempt+1
 FROM due w WHERE (q.entity_id,q.order_id)=(w.entity_id,w.order_id)
 RETURNING q.entity_id,q.order_id,q.due_us,q.attempt,w.at_us
), saved AS (
 INSERT INTO hedge_probes(entity_id,order_id,worker,attempt,started_us,lease_us)
 SELECT entity_id,order_id,sqlc.arg(worker),attempt,at_us,due_us FROM moved
 RETURNING id,entity_id,order_id,attempt,started_us,lease_us
)
SELECT s.id,s.order_id,s.attempt,s.started_us,s.lease_us,d.claimed_us,
 p.instrument,p.trigger_ref,p.venue,p.venue_account,p.client_order_id,p.side,
 p.quantity::text AS qty,p.limit_price::text AS price
FROM saved s JOIN hedge_dispatches d USING(entity_id,order_id)
 JOIN hedge_plans p ON (p.entity_id,p.id)=(d.entity_id,d.plan_id);

-- name: FinishProbe :one
-- Updating the queue at the end of the same transaction as a T22 report
-- preserves plan -> order -> risk -> stock -> queue lock order.
WITH moved AS (
 UPDATE hedge_recovery_queue q SET
   due_us=(extract(epoch FROM clock_timestamp())*1000000)::bigint+sqlc.arg(delay_us)::bigint,
   manual=NOT q.closed AND (q.manual OR sqlc.arg(escalated)::boolean)
 FROM hedge_probes x JOIN hedge_reports r ON (r.entity_id,r.order_id)=(x.entity_id,x.order_id)
 WHERE x.id=sqlc.arg(probe_id) AND x.entity_id=sqlc.arg(entity) AND x.worker=sqlc.arg(worker)
  AND x.order_id=sqlc.arg(order_id) AND r.id=sqlc.arg(report_id)
  AND (q.entity_id,q.order_id,q.attempt,q.due_us)=(x.entity_id,x.order_id,x.attempt,x.lease_us)
  AND x.lease_us>(extract(epoch FROM clock_timestamp())*1000000)::bigint
  AND NOT EXISTS(SELECT FROM hedge_probe_results z WHERE z.probe_id=x.id)
 RETURNING q.due_us,q.manual
)
INSERT INTO hedge_probe_results(probe_id,report_id,reason,manual,next_us)
 SELECT sqlc.arg(probe_id),sqlc.arg(report_id),sqlc.arg(reason),manual,due_us FROM moved
RETURNING manual,next_us;

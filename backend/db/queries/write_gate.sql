-- name: CheckHedgeWrite :one
-- Consult the primary just before a claim and again at the last write
-- boundary. The second call verifies the exact committed order and all
-- current fences. No locks here can queue operator controls behind submits.
SELECT p.id
FROM execution_controls c
JOIN hedge_plans p ON p.entity_id=c.entity_id AND p.planned_us>c.changed_us
JOIN positions r ON (r.entity_id,r.instrument,r.revision)=(p.entity_id,p.instrument,p.position_revision)
WHERE c.entity_id=sqlc.arg(entity) AND c.command_id=sqlc.arg(command) AND NOT c.halted
 AND c.revision=sqlc.arg(revision) AND c.writer=sqlc.arg(writer) AND sqlc.arg(node_id)::text=ANY(c.required)
 AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
 AND NOT EXISTS(SELECT FROM hedge_review_accounts a WHERE (a.entity_id,a.venue,a.venue_account)=(p.entity_id,p.venue,p.venue_account))
 AND EXISTS (SELECT FROM risk_books rb WHERE rb.entity_id=r.entity_id AND
     (to_jsonb(rb)->>'ops_policy' IS NULL OR (
      to_jsonb(rb)#>>'{ops_policy,Blocked}'='false'
      AND (to_jsonb(rb)#>>'{ops_policy,Revision}')::bigint=r.config_revision
      AND extract(epoch FROM clock_timestamp())*1000000>=(to_jsonb(rb)#>>'{ops_policy,FromUS}')::bigint
      AND extract(epoch FROM clock_timestamp())*1000000<(to_jsonb(rb)#>>'{ops_policy,UntilUS}')::bigint)))
 AND p.instrument=sqlc.arg(instrument) AND p.trigger_ref=sqlc.arg(trigger_ref)
 AND (sqlc.arg(order_id)::bigint=0 OR (
     EXISTS(
        SELECT FROM hedge_dispatches d
        JOIN venue_orders o ON (o.entity_id,o.id)=(d.entity_id,d.order_id)
        JOIN market_heads m ON m.venue=o.venue AND m.pair=o.pair AND m.active
          AND (m.generation,m.sequence_no)=(d.generation,d.sequence_no)
        WHERE d.entity_id=p.entity_id AND d.plan_id=p.id AND d.order_id=sqlc.arg(order_id)::bigint
         AND r.control_id=d.action_id AND d.action_id=sqlc.arg(action_id)
         AND d.deadline_us=sqlc.arg(deadline) AND d.claimed_us=sqlc.arg(claimed)
         AND extract(epoch FROM clock_timestamp())*1000000<d.deadline_us
         AND p.route_revision=sqlc.arg(route_revision) AND o.state='SENDING'
         AND o.venue=sqlc.arg(venue) AND o.venue_account=sqlc.arg(account) AND o.client_order_id=sqlc.arg(client_id)
         AND o.side=sqlc.arg(side) AND o.quantity::text=sqlc.arg(qty)::text AND o.limit_price::text=sqlc.arg(price)::text
         AND NOT EXISTS(SELECT FROM hedge_reports e WHERE e.entity_id=d.entity_id AND e.order_id=d.order_id)
     ) AND EXISTS(SELECT FROM hedge_holds h WHERE h.entity_id=p.entity_id AND h.plan_id=p.id AND h.held>0)
       AND NOT EXISTS (
        SELECT FROM hedge_holds h
        JOIN hedge_inventory i USING(entity_id,venue,venue_account,asset)
        LEFT JOIN hedge_dispatch_cuts cut USING(entity_id,plan_id,asset)
        JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
        WHERE h.entity_id=p.entity_id AND h.plan_id=p.id AND
         (i.refresh_required OR cut.stock_revision IS DISTINCT FROM i.revision OR
          i.expires_us<=extract(epoch FROM clock_timestamp())*1000000 OR h.held<>h.original OR
          LEAST(i.available,a.balance)<(SELECT sum(z.held) FROM hedge_holds z
              WHERE (z.entity_id,z.venue,z.venue_account,z.asset)=(i.entity_id,i.venue,i.venue_account,i.asset) AND z.held>0))
       )
 ));

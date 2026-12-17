-- name: LockDecisionPosition :one
-- A valid decision cannot predate the latest open. Only deadlines beyond
-- that bound can still switch from pending to expired. Preserve the two
-- earliest deadlines separately because zero bands ignore immediate lots.
SELECT p.revision,p.net::text,p.average::text,p.open_cost::text,p.realized::text,
 p.stopped,p.control_id,p.excess_us,p.config_revision,p.route_blocked,
 coalesce((SELECT b.ops_policy::text FROM risk_books b WHERE b.entity_id=p.entity_id),'')::text AS profile,
 p.lot_count,trim_scale(p.lot_total)::text AS total,
 coalesce(t.last_opened,0)::bigint AS last_opened,
 coalesce((SELECT l.opened_us FROM position_lots l
    WHERE l.entity_id=p.entity_id AND l.instrument=p.instrument AND l.due_us=l.opened_us
    ORDER BY l.opened_us,l.revision LIMIT 1),0)::bigint AS first_immediate,
 coalesce((SELECT l.due_us FROM position_lots l
    WHERE l.entity_id=p.entity_id AND l.instrument=p.instrument AND l.due_us<>l.opened_us
    ORDER BY l.due_us,l.revision LIMIT 1),0)::bigint AS first_delayed,
 coalesce((SELECT jsonb_agg(jsonb_build_object('ID',l.event_id,'Opened',l.opened_us,
    'Due',l.due_us,'Quantity',trim_scale(l.quantity)::text) ORDER BY l.due_us,l.revision)
    FROM position_lots l WHERE l.entity_id=p.entity_id AND l.instrument=p.instrument
     AND l.due_us<>l.opened_us AND l.due_us>t.last_opened),'[]'::jsonb)::jsonb AS pending
FROM position_heads p LEFT JOIN LATERAL (
    SELECT x.opened_us AS last_opened FROM position_lots x
    WHERE x.entity_id=p.entity_id AND x.instrument=p.instrument
    ORDER BY x.opened_us DESC,x.revision DESC LIMIT 1
) t ON true
WHERE p.entity_id=$1 AND p.instrument=$2 FOR UPDATE OF p;

-- name: SavePositionLeg :one
WITH next_leg AS (
 INSERT INTO risk_legs(entity_id,instrument,revision,event_id,quantity,price,counter_value,fee,fee_currency,
                        window_revision,long_us,short_us,net,average,open_cost,realized)
 VALUES (sqlc.arg(entity),sqlc.arg(instrument),sqlc.arg(revision),sqlc.arg(event_id),
         sqlc.arg(qty)::text::numeric,sqlc.arg(price)::text::numeric,sqlc.arg(counter_value)::text::numeric,
         sqlc.arg(fee)::text::numeric,sqlc.arg(fee_currency),sqlc.arg(window_revision),sqlc.arg(long_us),sqlc.arg(short_us),
         sqlc.arg(net)::text::numeric,sqlc.arg(average)::text::numeric,sqlc.arg(cost)::text::numeric,sqlc.arg(realized)::text::numeric)
 RETURNING *
)
UPDATE position_heads p SET revision=l.revision,net=l.net,average=l.average,open_cost=l.open_cost,realized=l.realized,
    route_blocked=(p.route_blocked AND sign(p.net)=sign(l.net)),
    excess_us=sqlc.arg(excess_us),wake_us=sqlc.arg(wake_us),reason='RECALCULATE'
FROM next_leg l
WHERE p.entity_id=l.entity_id AND p.instrument=l.instrument AND p.revision=l.revision-1
RETURNING p.revision;

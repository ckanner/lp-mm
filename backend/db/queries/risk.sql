-- name: EnsureRiskBook :exec
INSERT INTO risk_books(entity_id) VALUES($1) ON CONFLICT DO NOTHING;

-- name: LockRiskBook :one
-- Detect the representation on the locked connection, including historical
-- replay schemas. Never retry a failed incremental write via the old path.
SELECT CASE WHEN EXISTS (SELECT FROM pg_catalog.pg_class
 WHERE oid=to_regclass('positions') AND relkind='v') THEN 2 ELSE 1 END::bigint AS locked
FROM risk_books WHERE entity_id=$1 FOR UPDATE;

-- name: EnsurePosition :exec
INSERT INTO positions(entity_id,instrument) VALUES($1,$2) ON CONFLICT DO NOTHING;

-- name: LockRiskPosition :one
SELECT revision,net::text,average::text,open_cost::text,realized::text,lots::jsonb AS lots,stopped,control_id,excess_us,config_revision,route_blocked,
 coalesce((SELECT to_jsonb(b)->>'ops_policy' FROM risk_books b WHERE b.entity_id=p.entity_id),'')::text AS profile
FROM positions p WHERE p.entity_id=$1 AND p.instrument=$2 FOR UPDATE OF p;

-- name: AddRiskEvent :one
INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT DO NOTHING RETURNING id;

-- name: ReplayRiskEvent :one
SELECT id FROM risk_events WHERE entity_id=$1 AND kind=$2 AND reference=$3 AND confirmed_us=$4 AND payload=$5;

-- name: SaveRiskLeg :one
WITH next_leg AS (
 INSERT INTO risk_legs(entity_id,instrument,revision,event_id,quantity,price,counter_value,fee,fee_currency,
                        window_revision,long_us,short_us,net,average,open_cost,realized)
 VALUES (sqlc.arg(entity),sqlc.arg(instrument),sqlc.arg(revision),sqlc.arg(event_id),
         sqlc.arg(qty)::text::numeric,sqlc.arg(price)::text::numeric,sqlc.arg(counter_value)::text::numeric,
         sqlc.arg(fee)::text::numeric,sqlc.arg(fee_currency),sqlc.arg(window_revision),sqlc.arg(long_us),sqlc.arg(short_us),
         sqlc.arg(net)::text::numeric,sqlc.arg(average)::text::numeric,sqlc.arg(cost)::text::numeric,sqlc.arg(realized)::text::numeric)
 RETURNING *
)
UPDATE positions p SET revision=l.revision,net=l.net,average=l.average,open_cost=l.open_cost,realized=l.realized,
    route_blocked=(p.route_blocked AND sign(p.net)=sign(l.net)),
    lots=sqlc.arg(lots)::jsonb,excess_us=sqlc.arg(excess_us),wake_us=sqlc.arg(wake_us),reason='RECALCULATE'
FROM next_leg l
WHERE p.entity_id=l.entity_id AND p.instrument=l.instrument AND p.revision=l.revision-1
RETURNING p.revision;

-- name: OtherRiskPositions :many
SELECT instrument,net::text AS quantity
FROM positions WHERE entity_id=$1 AND instrument<>$2 AND net<>0 ORDER BY instrument;

-- name: RecordRiskAction :one
WITH action AS (
 INSERT INTO risk_actions(entity_id,instrument,revision,config_revision,reason,actor,at_us,detail)
 VALUES(sqlc.arg(entity),sqlc.arg(instrument),sqlc.arg(revision),sqlc.arg(config_revision),
        sqlc.arg(reason),sqlc.arg(actor),sqlc.arg(at_us),sqlc.arg(detail)::jsonb || coalesce((
    -- A projection hint only. Never change the current control ID or the
    -- original evidence. Carry a transition across repeated evaluations
    -- with a single indexed lookup of the already locked position's head.
    SELECT CASE
     WHEN p.stopped<>sqlc.arg(stopped)::boolean THEN '{"stop_origin":"SELF"}'::jsonb
     WHEN p.control_id=0 THEN '{"stop_origin":0}'::jsonb
     WHEN a.detail->'stop_origin'='"SELF"'::jsonb THEN jsonb_build_object('stop_origin',a.id)
     WHEN jsonb_typeof(a.detail->'stop_origin')='number' AND pg_input_is_valid(a.detail->>'stop_origin','bigint')
      THEN jsonb_build_object('stop_origin',a.detail->'stop_origin')
     ELSE '{}'::jsonb END
    FROM positions p LEFT JOIN risk_actions a ON a.id=p.control_id
     AND a.entity_id=p.entity_id AND a.instrument=p.instrument
    WHERE p.entity_id=sqlc.arg(entity) AND p.instrument=sqlc.arg(instrument)
     AND p.control_id=sqlc.arg(previous_control)
   ),'{}'::jsonb))
 RETURNING *
)
UPDATE positions p SET stopped=sqlc.arg(stopped),control_id=a.id,reason=a.reason,
       config_revision=a.config_revision,route_blocked=sqlc.arg(route_blocked),
       excess_us=sqlc.arg(excess_us),wake_us=sqlc.arg(wake_us)
FROM action a
WHERE p.entity_id=a.entity_id AND p.instrument=a.instrument AND p.revision=a.revision
 AND p.control_id=sqlc.arg(previous_control)
 AND p.config_revision<=a.config_revision
 AND NOT EXISTS(SELECT FROM risk_actions before_action WHERE before_action.id=p.control_id AND
     before_action.at_us>a.at_us)
RETURNING p.control_id;

-- name: RiskDue :many
SELECT instrument,wake_us
FROM positions WHERE entity_id=sqlc.arg(entity) AND wake_us>0 AND wake_us<=sqlc.arg(through_us) AND (instrument='USDT/USD')=sqlc.arg(conversion)::boolean
 AND (wake_us,instrument)>(sqlc.arg(after_us)::bigint,sqlc.arg(after_instrument)::text)
ORDER BY wake_us,instrument LIMIT sqlc.arg(max_rows);

-- name: RiskMovements :many
SELECT l.revision,l.event_id,l.quantity::text,l.counter_value::text,l.window_revision,l.long_us,l.short_us,e.confirmed_us
FROM risk_legs l JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
WHERE l.entity_id=$1 AND l.instrument=$2 ORDER BY l.revision;

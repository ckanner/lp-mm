-- name: ExternalIntent :one
SELECT p.instrument,p.trigger_ref FROM hedge_plans p JOIN hedge_dispatches d
 ON (d.entity_id,d.plan_id)=(p.entity_id,p.id) WHERE d.entity_id=$1 AND d.order_id=$2;

-- name: ExternalSummary :one
SELECT o.state, trim_scale(o.in_flight)::text AS pending,
 COALESCE(r.reason,'PENDING_CHECK')::text AS reason,
 COALESCE((extract(epoch FROM r.received_at)*1000000)::bigint,0)::bigint AS last_report_us,
 COALESCE(v.proof_ref,'')::text AS proof,
 COALESCE((extract(epoch FROM v.verified_at)*1000000)::bigint,0)::bigint AS verified_us,
 COALESCE(q.manual,false)::boolean AS manual,
 (extract(epoch FROM statement_timestamp())*1000000)::bigint AS as_of_us, v.evidence
FROM venue_orders o
 LEFT JOIN hedge_reports r ON r.entity_id=o.entity_id AND r.order_id=o.id AND r.id=sqlc.arg(report_id)
 LEFT JOIN hedge_recovery_queue q ON q.entity_id=o.entity_id AND q.order_id=o.id
 LEFT JOIN LATERAL(SELECT x.proof_ref,x.verified_at,x.evidence FROM external_proofs x
     WHERE x.entity_id=o.entity_id AND x.order_id=o.id AND x.observed_version=sqlc.arg(report_id)
     ORDER BY x.id DESC LIMIT 1) v ON TRUE
WHERE o.entity_id=sqlc.arg(entity) AND o.id=sqlc.arg(order_id);

-- name: ExternalSources :many
SELECT trade_id,evidence_ref FROM external_fill_proofs WHERE entity_id=$1 AND order_id=$2;

-- name: ExternalHolds :many
SELECT asset,held::text,spent::text FROM hedge_holds WHERE entity_id=$1 AND plan_id=$2 ORDER BY asset;

-- name: SaveExternalProof :one
INSERT INTO external_proofs(entity_id,order_id,proof_ref,verifier,observed_version,evidence)
VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchExternalProof :one
SELECT id FROM external_proofs WHERE entity_id=$1 AND order_id=$2 AND proof_ref=$3 AND verifier=$4 AND evidence=$5;

-- name: LatestExternalProof :one
SELECT x.proof_ref,x.verifier,x.evidence FROM external_proofs x
WHERE x.entity_id=$1 AND x.order_id=$2 AND x.observed_version=$3 ORDER BY x.id DESC LIMIT 1;

-- name: CaptureRecon :one
INSERT INTO recon_cuts(entity_id,reference,actor,owner_key,zone,captured_us,snapshot,brokers,material)
SELECT sqlc.arg(entity)::text,sqlc.arg(reference)::text,sqlc.arg(actor)::text,sqlc.arg(owner)::text,sqlc.arg(zone)::text,
 (extract(epoch FROM statement_timestamp())*1000000)::bigint,pg_current_snapshot()::text,
 sqlc.arg(brokers)::jsonb,recon_spot_net(sqlc.arg(entity),recon_material(sqlc.arg(entity),sqlc.arg(brokers)))
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchReconCut :one
SELECT id FROM recon_cuts WHERE entity_id=$1 AND reference=$2 AND actor=$3 AND owner_key=$4 AND zone=$5 AND brokers=$6;

-- name: ReadReconCut :one
SELECT entity_id,id,zone,captured_us,snapshot,material FROM recon_cuts WHERE entity_id=$1 AND id=$2;

-- name: SaveReconRun :one
INSERT INTO recon_runs(entity_id,reference,actor,owner_key,cut_id,evidence,result)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchReconRun :one
SELECT id FROM recon_runs WHERE entity_id=$1 AND reference=$2 AND actor=$3 AND owner_key=$4 AND cut_id=$5 AND evidence=$6 AND result=$7;

-- name: ReadReconRun :one
SELECT r.result, coalesce((SELECT jsonb_agg(jsonb_build_object('Actor',n.actor,'Proof',n.proof,'Reason',n.reason,
 'Entity',n.entity_id,'OperationID',n.operation_id,'ReportID',n.run_id,'FindingID',n.finding_id,'Expected',n.revision-1,
 'At',to_char(n.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) ORDER BY n.id)
 FROM recon_notes n WHERE n.entity_id=r.entity_id AND n.run_id=r.id),'[]'::jsonb)::jsonb AS notes
FROM recon_runs r WHERE r.entity_id=$1 AND r.id=$2;

-- name: AddReconNote :one
INSERT INTO recon_notes(entity_id,operation_id,actor,run_id,finding_id,revision,proof,reason)
SELECT r.entity_id,sqlc.arg(operation)::text,sqlc.arg(actor)::text,r.id,sqlc.arg(finding)::bigint,sqlc.arg(expected)::bigint+1,
 sqlc.arg(proof)::text,sqlc.arg(reason)::text
FROM recon_runs r WHERE r.entity_id=sqlc.arg(entity)::text AND r.id=sqlc.arg(batch)::bigint
 AND sqlc.arg(finding) BETWEEN 1 AND jsonb_array_length(r.result->'Findings')
 AND sqlc.arg(expected)=coalesce((SELECT max(n.revision) FROM recon_notes n
   WHERE n.entity_id=r.entity_id AND n.run_id=r.id AND n.finding_id=sqlc.arg(finding)),1)
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchReconNote :one
SELECT id FROM recon_notes WHERE entity_id=$1 AND operation_id=$2 AND actor=$3 AND run_id=$4 AND finding_id=$5
 AND revision=sqlc.arg(expected)::bigint+1 AND proof=sqlc.arg(proof)::text AND reason=sqlc.arg(reason)::text;

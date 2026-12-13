-- name: ClaimOperation :one
INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint,request_id,peer)
VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING RETURNING id,(extract(epoch FROM started_at)*1000000)::bigint AS started_us,
 (to_regclass('ops_payment_aliases') IS NOT NULL)::boolean AS payment_book;

-- name: ReadOperation :one
SELECT c.action,c.fingerprint,c.auth_revision,r.party,r.subject_id,r.account_key,r.global_access,
 -- Historical review receipts did not have a query timestamp. Use the
 -- original receipt time, not today's read time. Never rewrite the evidence.
 CASE WHEN c.action='EXTERNAL_REVIEW' AND jsonb_typeof(r.receipt->'current')='object'
      AND NOT (r.receipt->'current' ? 'asOf')
   THEN jsonb_set(r.receipt,'{current,asOf}',to_jsonb(to_char(r.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')))
   ELSE r.receipt END::jsonb AS receipt,
 (to_regclass('ops_payment_aliases') IS NOT NULL)::boolean AS payment_book
FROM ops_commands c JOIN ops_receipts r ON c.entity_id=r.entity_id AND c.id=r.command_id
WHERE c.entity_id=$1 AND c.actor=$2 AND c.operation_id=$3;

-- name: OriginalFollowupFinding :one
-- Historical operation receipts lack Kind and Field. Resolve the immutable
-- finding through this actor's original note, never through today's version.
SELECT n.run_id,n.finding_id,n.revision,n.proof,r.owner_key,
 (r.result->'Findings'->((n.finding_id-1)::integer))::jsonb AS original
FROM recon_notes n JOIN recon_runs r ON r.entity_id=n.entity_id AND r.id=n.run_id
WHERE n.entity_id=$1 AND n.actor=$2 AND n.operation_id=$3
 AND r.result->'Cut'->>'Entity'=n.entity_id
 AND n.finding_id<=jsonb_array_length(r.result->'Findings');

-- name: SaveOperation :exec
INSERT INTO ops_receipts(entity_id,command_id,party,subject_id,account_key,global_access,receipt) VALUES($1,$2,$3,$4,$5,$6,$7);

-- name: OperationResource :one
-- Only archived schemas preceding BG05 lack the signed policy tables.
SELECT (to_jsonb(r)||jsonb_build_object('managed',to_regclass('ops_policy_versions') IS NOT NULL))::jsonb AS resource FROM ops_resources r WHERE r.entity_id=$1 AND r.resource_id=sqlc.arg(resource_id)::text;

-- name: ListResources :one
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us,
 coalesce(jsonb_agg(to_jsonb(a) ORDER BY a.changed_us DESC,a.resource_id),'[]'::jsonb)::jsonb AS resources
FROM (
 SELECT r.*, to_regclass('ops_policy_versions') IS NOT NULL AS managed,last_change.latest_audit,
   coalesce(last_change.changed_us,1) AS changed_us
 FROM ops_resources r
 LEFT JOIN LATERAL (
   SELECT log.receipt->'audit' AS latest_audit,(extract(epoch FROM c.started_at)*1000000)::bigint AS changed_us
   FROM ops_commands c JOIN ops_receipts log ON c.entity_id=log.entity_id AND c.id=log.command_id
   WHERE c.entity_id=r.entity_id AND c.action=r.resource_id
   ORDER BY c.started_at DESC,c.id DESC LIMIT 1
 ) AS last_change ON true
 WHERE r.entity_id=sqlc.arg(entity)::text AND r.section=sqlc.arg(section)::text
  AND (sqlc.arg(global_access)::boolean OR (r.party=ANY(sqlc.arg(parties)::text[]) AND (r.subject='' OR r.subject=ANY(sqlc.arg(parties)))))
  AND (r.account='' OR sqlc.arg(all_accounts)::boolean OR r.account=ANY(sqlc.arg(accounts)::text[]))
  AND (coalesce(last_change.changed_us,1)<sqlc.arg(before_us)::bigint OR
       (coalesce(last_change.changed_us,1)=sqlc.arg(before_us)::bigint AND r.resource_id>sqlc.arg(after_id)::text))
 ORDER BY changed_us DESC,r.resource_id LIMIT sqlc.arg(max_rows)::integer
) a;

-- name: ListReconReports :one
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us,
 coalesce(jsonb_agg(jsonb_build_object('ID',q.id,'Body',q.result-'Findings','Count',jsonb_array_length(q.result->'Findings'))
   ORDER BY q.captured_us DESC,q.id DESC),'[]'::jsonb)::jsonb AS reports
FROM (SELECT r.id,r.result,c.captured_us FROM recon_runs r JOIN recon_cuts c ON r.entity_id=c.entity_id AND r.cut_id=c.id
 WHERE r.entity_id=sqlc.arg(entity)::text AND (c.captured_us,r.id)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::bigint)
 ORDER BY c.captured_us DESC,r.id DESC LIMIT sqlc.arg(max_rows)::integer) q;

-- name: LatestReconProblems :one
SELECT coalesce((SELECT jsonb_build_object('id',r.id,'count',jsonb_array_length(r.result->'Findings'),
 'items',CASE WHEN jsonb_array_length(r.result->'Findings')<=100 THEN r.result->'Findings' ELSE '[]'::jsonb END)
 FROM recon_runs r JOIN recon_cuts c ON r.entity_id=c.entity_id AND r.cut_id=c.id
 WHERE r.entity_id=sqlc.arg(entity)::text ORDER BY c.captured_us DESC,r.id DESC LIMIT 1),'{}'::jsonb)::jsonb AS issues;

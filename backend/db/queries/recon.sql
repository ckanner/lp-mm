-- name: CaptureRecon :one
-- Cut, order identities and FIX evidence share a statement snapshot. Only
-- the material about to be inserted is enriched; existing cuts never join
-- live reports. An ACK does not advance venue_orders or release a hold.
WITH frame AS MATERIALIZED (
 SELECT sqlc.arg(entity)::text AS org,sqlc.arg(reference)::text AS ref,sqlc.arg(actor)::text AS actor,
   sqlc.arg(owner)::text AS owner_key,sqlc.arg(zone)::text AS zone,sqlc.arg(brokers)::jsonb AS brokers,
   recon_spot_net(sqlc.arg(entity),recon_material(sqlc.arg(entity),sqlc.arg(brokers))) AS material
), lines AS MATERIALIZED (
 SELECT item.m,item.seq FROM frame c
 CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') WITH ORDINALITY AS item(m,seq)
), replies AS (
 SELECT 'H'||o.id AS trace,o.venue,o.venue_account,o.pair,o.client_order_id,
   CASE WHEN r.outcome<>'CONFLICT' THEN r.remote_id END AS accepted,r.outcome='CONFLICT' AS review
 FROM venue_orders o
 JOIN fx_dispatches d ON d.entity_id=o.entity_id AND d.order_id=o.id
 JOIN fx_trade_heads h ON h.entity_id=d.entity_id AND h.id=d.head_id
  AND h.venue=o.venue AND h.venue_account=o.venue_account AND h.pair=o.pair
 JOIN fx_trade_received r ON r.head_id=d.head_id AND r.order_id=d.order_id
 WHERE o.entity_id=sqlc.arg(entity) AND o.fx_reference IS NOT NULL
  AND r.kind='8' AND r.recorded_at<=statement_timestamp()
  AND (r.outcome='CONFLICT' OR (o.state='SENDING' AND r.state='ACCEPTED' AND r.filled=0 AND r.remote_id<>''
    AND ((r.outcome='APPLIED' AND r.event_type='0') OR (r.outcome='STATUS' AND r.event_type='I'))))
), facts AS MATERIALIZED (
 -- A status reply may confirm the same order many times, including after
 -- reconnect. Conflicts belong only to their recorded order, not its peers.
 SELECT trace,venue,venue_account,pair,client_order_id,
   CASE WHEN min(accepted)=max(accepted) THEN min(accepted) END AS remote,bool_or(review) AS review
 FROM replies GROUP BY trace,venue,venue_account,pair,client_order_id
)
INSERT INTO recon_cuts(entity_id,reference,actor,owner_key,zone,captured_us,snapshot,brokers,material)
SELECT c.org,c.ref,c.actor,c.owner_key,c.zone,
 (extract(epoch FROM statement_timestamp())*1000000)::bigint,pg_current_snapshot()::text,c.brokers,
 CASE WHEN EXISTS (SELECT FROM facts) OR EXISTS (
   SELECT FROM venue_orders o WHERE o.entity_id=c.org AND o.state='SENDING'
 ) THEN jsonb_set(c.material,'{Metrics}',(
   SELECT jsonb_agg(CASE WHEN a.remote IS NOT NULL AND m->>'field' IN ('STATE','REMOTE_ID')
      THEN jsonb_set(m,'{value}',to_jsonb(CASE WHEN m->>'field'='STATE' THEN 'ACCEPTED' ELSE a.remote END))
      -- UNKNOWN is itself a legal venue id. Only a still-unconfirmed
      -- order gets a marker outside the allowed venue id alphabet.
      WHEN m->>'Check'='RECON-02' AND m->>'kind'='ORDER' AND m->>'field'='REMOTE_ID'
       AND m->>'value'='UNKNOWN' AND m->>'trace' IN (
         SELECT s.m->>'trace' FROM lines s WHERE s.m->>'Check'='RECON-02' AND s.m->>'kind'='ORDER'
          AND s.m->>'field'='STATE' AND s.m->>'value'='SENDING')
       THEN jsonb_set(m,'{value}','"[UNCONFIRMED]"'::jsonb)
      ELSE m END ORDER BY seq)
   FROM lines items
   LEFT JOIN facts a ON m->>'Check'='RECON-02' AND m->>'kind'='ORDER' AND m->>'trace'=a.trace
    AND m->>'venue'=a.venue AND m->>'account'=a.venue_account AND m->>'asset'=a.pair AND m->>'reference'=a.client_order_id
 ) || coalesce((
   SELECT jsonb_agg(jsonb_build_object('Check','RECON-02','trace',trace,'asset',pair,'field','REVIEW',
       'value','CLEAR','compare','OPEN','venue','','account','','kind','LOCAL','reference',trace) ORDER BY trace)
   FROM facts WHERE review
 ),'[]'::jsonb)) ELSE c.material END
FROM frame c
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

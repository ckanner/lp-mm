-- name: SaveBoardScope :one
INSERT INTO ops_recon_scopes(entity_id,zone,business_day,verifier,proof,no_banks,limits)
VALUES(sqlc.arg(entity)::text,sqlc.arg(zone)::text,sqlc.arg(day)::text::date,sqlc.arg(verifier)::text,
 sqlc.arg(proof)::text,sqlc.arg(no_banks)::boolean,sqlc.arg(limits)::jsonb)
ON CONFLICT DO NOTHING RETURNING id;

-- name: LockReconBoard :one
SELECT c.id FROM recon_runs r JOIN recon_cuts c ON c.entity_id=r.entity_id AND c.id=r.cut_id
WHERE r.entity_id=$1 AND r.id=$2 FOR UPDATE OF c,r;

-- name: ReadReconBoard :one
SELECT jsonb_build_object(
 'RunID',r.id,'Report',r.result,'Metrics',c.material->'Metrics','BankSnapshot',c.material->'BankSnapshot',
 'Trades',coalesce((SELECT jsonb_agg(jsonb_build_object('ID',t->'id','Pair',t->'pair') ORDER BY n)
 FROM jsonb_array_elements(c.material->'Trades') WITH ORDINALITY trades(t,n)),'[]'::jsonb),
 'Versions',coalesce((SELECT jsonb_object_agg('D-'||r.id||'-'||v.finding_id,v.rev) FROM
    (SELECT n.finding_id,max(n.revision) AS rev FROM recon_notes n
     WHERE n.entity_id=r.entity_id AND n.run_id=r.id GROUP BY n.finding_id) v),'{}'::jsonb),
 'Observations',coalesce((SELECT jsonb_agg(to_jsonb(q) ORDER BY q."Account",q."Asset") FROM
   (SELECT DISTINCT ON (account_key,currency) account_key AS "Account",currency AS "Asset",revision AS "Revision",
    trim_scale(amount)::text AS "Amount",actor AS "Actor",proof AS "Proof",
    to_char(recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS "At"
    FROM ops_recon_banks b WHERE b.entity_id=c.entity_id AND b.cut_id=c.id
    ORDER BY account_key,currency,revision DESC) q),'[]'::jsonb),
 'Verified',coalesce((SELECT jsonb_object_agg(x.finding_key||'/'||x.revision,jsonb_build_object(
   'actor',x.actor,'reason',x.reason,'proof',x.proof,'journalId',coalesce('J-CASH-'||x.journal_id,''),
   'at',to_char(x.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) ORDER BY x.id)
   FROM ops_live_recon_explanations x WHERE x.entity_id=r.entity_id AND x.run_id=r.id),'{}'::jsonb)
)::jsonb AS board
FROM recon_runs r JOIN recon_cuts c ON c.entity_id=r.entity_id AND c.id=r.cut_id
WHERE r.entity_id=$1 AND r.id=$2;

-- name: SaveBankObservation :one
INSERT INTO ops_recon_banks(entity_id,cut_id,account_key,currency,revision,amount,proof,actor,reason,operation_id)
VALUES($1,$2,$3,$4,$5,sqlc.arg(raw)::text::numeric,$6,$7,$8,$9)
ON CONFLICT DO NOTHING RETURNING id;

-- name: SaveReconCorrection :one
INSERT INTO ops_recon_corrections(entity_id,run_id,finding_key,revision,proof,verifier,binding)
VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT DO NOTHING RETURNING id;

-- name: SaveReconExplanation :one
WITH cmd AS (
 SELECT sqlc.arg(entity)::text AS org,sqlc.arg(batch)::bigint AS batch,sqlc.arg(finding)::text AS finding,
 sqlc.arg(revision)::bigint AS revision,sqlc.arg(proof)::text AS proof,sqlc.arg(actor)::text AS actor,
 sqlc.arg(reason)::text AS reason,sqlc.arg(operation)::text AS operation,sqlc.arg(journal)::bigint AS journal
)
INSERT INTO ops_recon_explanations(entity_id,run_id,finding_key,revision,proof,actor,reason,operation_id,journal_id)
SELECT org,batch,finding,revision,proof,actor,reason,operation,nullif(journal,0)
 FROM cmd c WHERE NOT EXISTS (
   SELECT FROM ops_live_recon_explanations done WHERE done.entity_id=c.org AND done.run_id=c.batch
    AND done.finding_key=c.finding AND done.revision=c.revision
    AND (done.journal_id IS NULL OR NOT sqlc.arg(frozen)::boolean))
 AND ((journal=0 AND EXISTS(SELECT FROM ops_recon_corrections x
   WHERE x.entity_id=c.org AND x.run_id=c.batch AND x.finding_key=c.finding AND x.revision=c.revision
   AND x.proof=c.proof AND x.verifier<>c.actor AND x.binding=sqlc.arg(binding)::text))
 OR (journal>0 AND EXISTS(
   SELECT FROM ops_receipts p JOIN recon_runs r ON r.entity_id=p.entity_id AND r.id=c.batch
   JOIN recon_cuts t ON t.entity_id=r.entity_id AND t.id=r.cut_id
   WHERE p.entity_id=c.org AND
     ((p.receipt->'journal'->>'id'='J-CASH-'||c.journal AND p.receipt->'journal'->>'proof'=c.proof
       AND EXISTS(SELECT FROM ops_cash_state old
         WHERE old.entity_id=c.org AND old.account_key=sqlc.arg(account)::text
          AND old.source->>'asset'=sqlc.arg(asset)::text AND old.observed_us<=t.captured_us
          AND ((old.original=c.journal AND old.proof=c.proof) OR (old.correction=c.journal AND old.reversal=c.proof))))
       OR (p.receipt->'current'->>'journalId'='J-CASH-'||c.journal AND EXISTS(
         SELECT FROM ops_recon_movement_proofs v WHERE v.entity_id=c.org AND v.journal_id=c.journal
          AND v.account_key=sqlc.arg(account)::text AND v.currency=sqlc.arg(asset)::text AND v.proof=c.proof
          AND v.occurred_us<=t.captured_us)))
   -- A correction must remove a posting that the cut actually contained.
   -- Never offset an earlier shortfall with both sides of a later round trip.
   AND NOT EXISTS (SELECT FROM journals rev WHERE rev.entity_id=c.org AND rev.id=c.journal
      AND rev.reverses_journal_id IS NOT NULL AND NOT EXISTS (
        SELECT FROM ops_receipts prior WHERE prior.entity_id=c.org
          AND coalesce(prior.receipt->'journal'->>'id',prior.receipt->'current'->>'journalId')='J-CASH-'||rev.reverses_journal_id
          AND CASE WHEN prior.recon_xid IS NULL THEN extract(epoch FROM prior.recorded_at)*1000000<=t.captured_us
                   ELSE pg_visible_in_snapshot(prior.recon_xid,t.snapshot::pg_snapshot) END))
   AND CASE WHEN p.recon_xid IS NULL THEN extract(epoch FROM p.recorded_at)*1000000>t.captured_us
            ELSE NOT pg_visible_in_snapshot(p.recon_xid,t.snapshot::pg_snapshot) END
   AND (SELECT sum(CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END)
        FROM entries e WHERE e.entity_id=c.org AND e.journal_id=c.journal
         AND e.account_key=sqlc.arg(account)::text AND e.currency=sqlc.arg(asset)::text)=nullif(sqlc.arg(delta)::text,'')::numeric
   AND NOT EXISTS(SELECT FROM journals j WHERE j.entity_id=c.org AND j.reverses_journal_id=c.journal))))
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchBoardScope :one
SELECT id FROM ops_recon_scopes WHERE entity_id=sqlc.arg(entity)::text AND zone=sqlc.arg(zone)::text
 AND business_day=sqlc.arg(day)::text::date AND verifier=sqlc.arg(verifier)::text AND proof=sqlc.arg(proof)::text
 AND no_banks=sqlc.arg(no_banks)::boolean AND limits=sqlc.arg(limits)::jsonb;

-- name: MatchReconCorrection :one
SELECT id FROM ops_recon_corrections WHERE entity_id=$1 AND run_id=$2 AND finding_key=$3
 AND revision=$4 AND proof=$5 AND verifier=$6 AND binding=$7;

-- name: LockBoardJournal :one
-- Serializes an explanation with a concurrent reversal and its FK check.
-- SaveReconExplanation then evaluates the committed result afresh.
SELECT id FROM journals WHERE entity_id=$1 AND id=$2 FOR UPDATE;

-- name: ReconOrderSources :one
-- One bounded set of IDs from the sealed local metrics, never IDs from an
-- external-only finding. Only immutable dispatch identity is relevant here.
WITH candidates AS MATERIALIZED (
 SELECT o.entity_id,o.id,o.venue,o.venue_account,o.pair,o.client_order_id,o.plan_id,o.fx_reference
 FROM venue_orders o
 WHERE o.entity_id=sqlc.arg(entity)::text AND o.id=ANY(sqlc.arg(orders)::bigint[])
), dispatched AS MATERIALIZED (
 SELECT c.entity_id,c.id,c.venue,c.venue_account,c.pair,c.client_order_id,'SPOT'::text AS route
 FROM candidates c JOIN hedge_dispatches d ON d.entity_id=c.entity_id AND d.order_id=c.id AND d.plan_id=c.plan_id
 JOIN hedge_plans p ON p.entity_id=d.entity_id AND p.id=d.plan_id
  AND (p.venue,p.venue_account,p.instrument,p.client_order_id)=(c.venue,c.venue_account,c.pair,c.client_order_id)
 UNION ALL
 SELECT c.entity_id,c.id,c.venue,c.venue_account,c.pair,c.client_order_id,'FX'
 FROM candidates c JOIN fx_dispatches x ON x.entity_id=c.entity_id AND x.order_id=c.id
 JOIN fx_trade_heads h ON h.entity_id=x.entity_id AND h.id=x.head_id
  AND (h.venue,h.venue_account,h.pair)=(c.venue,c.venue_account,c.pair)
 WHERE c.fx_reference IS NOT NULL
), origins AS (
 SELECT 'H'||d.id AS trace,d.route,d.venue,d.venue_account,d.pair,'ORDER'::text AS kind,d.client_order_id AS ref
 FROM dispatched d
 UNION ALL
 SELECT 'H'||d.id||'/F'||f.id,d.route,d.venue,d.venue_account,d.pair,'FILL',f.trade_id
 FROM dispatched d JOIN venue_fills f ON f.entity_id=d.entity_id AND f.order_id=d.id
  AND (f.venue,f.venue_account,f.pair)=(d.venue,d.venue_account,d.pair)
 WHERE f.id=ANY(sqlc.arg(fills)::bigint[])
)
SELECT coalesce(jsonb_object_agg(z.trace,jsonb_build_object(
 'OrderKind',z.route,'Kind',z.kind,'Pair',z.pair,'Venue',z.venue,'Account',z.venue_account,'Reference',z.ref
)), '{}'::jsonb)::jsonb AS sources FROM origins z;

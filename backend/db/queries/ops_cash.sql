-- name: TrustCash :one
INSERT INTO ops_cash_proofs(entity_id,verifier,event_id,institution_id,account_key,counter_key,asset_class,statement_id,detail_id,proof,observed_us,source)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING RETURNING id;

-- name: SameTrustCash :one
SELECT id FROM ops_cash_proofs WHERE entity_id=$1 AND verifier=$2 AND counter_key=$3 AND asset_class=$4 AND event_id=$5 AND source=$6;

-- name: TrustCorrection :one
INSERT INTO ops_correction_proofs(entity_id,verifier,proof,original_id)
SELECT e.entity_id,sqlc.arg(verifier)::text,sqlc.arg(proof)::text,e.original
FROM ops_cash_state e WHERE e.entity_id=sqlc.arg(entity)::text AND e.original=sqlc.arg(original)::bigint AND e.correction=0
 AND e.source->>'proof'<>sqlc.arg(proof) ON CONFLICT DO NOTHING RETURNING id;

-- name: SameTrustCorrection :one
SELECT id FROM ops_correction_proofs WHERE entity_id=$1 AND verifier=$2 AND proof=$3 AND original_id=$4;

-- name: LockOpsCash :one
SELECT p.event_id FROM ops_cash_proofs p WHERE p.entity_id=sqlc.arg(entity)::text AND
 (p.event_id=sqlc.arg(event)::text OR (sqlc.arg(original)::bigint>0 AND EXISTS(
 SELECT FROM ops_cash_state src WHERE src.entity_id=p.entity_id AND src.event_id=p.event_id AND src.original=sqlc.arg(original))))
FOR UPDATE OF p;

-- name: OpsCash :one
SELECT to_jsonb(s)::jsonb AS details FROM ops_cash_state s WHERE s.entity_id=$1 AND s.event_id=$2;

-- name: OpsJournal :one
SELECT e.journal_id,coalesce(c.journal_id,0)::bigint AS correction,
 (extract(epoch FROM coalesce(c.recorded_at,e.recorded_at))*1000000)::bigint AS at_us
FROM cash_evidence e LEFT JOIN cash_corrections c ON c.entity_id=e.entity_id AND c.evidence_id=e.id
WHERE e.entity_id=$1 AND e.id=$2;

-- name: ListOpsCash :one
-- Only include authorized sources in the version check. All four input
-- facts are immutable, so late commits also invalidate a continuation.
WITH visible AS NOT MATERIALIZED (
 SELECT c.* FROM ops_cash_state c
 WHERE (to_regclass('ops_payment_aliases') IS NULL OR c.original > 0)
  AND c.entity_id=sqlc.arg(entity)::text AND (sqlc.arg(party)::text='' OR c.institution_id=sqlc.arg(party))
  AND (sqlc.arg(all_parties)::boolean OR c.institution_id=ANY(sqlc.arg(parties)::text[]))
  AND (sqlc.arg(all_accounts)::boolean OR c.account_key=ANY(sqlc.arg(accounts)::text[]))
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 (SELECT count(*) + count(*) FILTER(WHERE x.evidence>0) + count(*) FILTER (WHERE x.correction>0)
     + count(*) FILTER (WHERE x.reversal<>'') FROM visible x)::bigint AS watermark,
 coalesce(jsonb_agg(to_jsonb(page_row) ORDER BY page_row.observed_us DESC,page_row.event_id DESC),'[]'::jsonb)::jsonb AS items
FROM (SELECT c.*,
   (SELECT r.receipt->'journal' FROM ops_receipts r WHERE r.entity_id=c.entity_id AND r.receipt ? 'journal'
         AND r.receipt->'journal'->>'id'='J-CASH-'||c.original) AS booked,
   (SELECT r.receipt->'journal' FROM ops_receipts r WHERE r.entity_id=c.entity_id AND r.receipt ? 'journal'
         AND r.receipt->'journal'->>'id'='J-CASH-'||c.correction) AS corrected
 FROM visible c
 WHERE (c.observed_us,c.event_id)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::text)
 ORDER BY c.observed_us DESC,c.event_id DESC LIMIT sqlc.arg(max_rows)::integer
) page_row;

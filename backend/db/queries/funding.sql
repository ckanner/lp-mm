-- name: CheckCashAccount :one
SELECT id FROM ledger_accounts a WHERE entity_id=$1 AND account_key=$2 AND currency=$3 AND category=$4
  AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
  AND (sqlc.arg(owner)::text='' OR owner_key=sqlc.arg(owner))
  AND (sqlc.arg(sub)::text='' OR subaccount=sqlc.arg(sub));

-- name: AddCashEvidence :one
INSERT INTO cash_evidence(entity_id,institution_id,operation_id,actor,kind,statement_id,detail_id,
                          observed_us,account_key,counter_key,currency,amount,journal_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,sqlc.arg(cash)::text::numeric,$12)
RETURNING id;

-- name: ReplayCashEvidence :one
SELECT e.id FROM cash_evidence e WHERE e.entity_id=$1 AND e.institution_id=$2 AND e.journal_id=$3
  AND e.observed_us=$4 AND e.kind=$5 AND e.account_key=$6 AND e.statement_id=$7 AND e.detail_id=$8
  AND NOT EXISTS(SELECT FROM cash_evidence duplicate WHERE duplicate.entity_id=e.entity_id
                 AND duplicate.operation_id=sqlc.arg(operation_id) AND duplicate.id<>e.id);

-- name: BookDepositLot :exec
INSERT INTO deposit_lots(entity_id,institution_id,journal_id,line_no) VALUES($1,$2,$3,2);

-- name: LockCashEvidence :one
SELECT e.journal_id,e.kind,e.currency,e.counter_key,e.amount::text
FROM cash_evidence e JOIN journals j ON j.entity_id=e.entity_id AND j.id=e.journal_id
WHERE e.entity_id=$1 AND e.institution_id=$2 AND e.id=$3 FOR NO KEY UPDATE OF j;

-- name: AddCashCorrection :one
INSERT INTO cash_corrections(entity_id,institution_id,evidence_id,journal_id,operation_id,actor,reason)
VALUES($1,$2,$3,$4,$5,$6,$7)
RETURNING id;

-- name: ReplayCashCorrection :one
SELECT id FROM cash_corrections WHERE entity_id=$1 AND institution_id=$2 AND evidence_id=$3
 AND journal_id=$4 AND operation_id=$5 AND reason=$6;

-- name: AddDepositFreeze :one
INSERT INTO deposit_freezes(entity_id,institution_id,evidence_id,operation_id,actor,delta)
VALUES($1,$2,$3,$4,$5,sqlc.arg(change)::text::numeric)
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchDepositFreeze :one
SELECT id FROM deposit_freezes WHERE entity_id=$1 AND institution_id=$2 AND evidence_id=$3 AND operation_id=$4
 AND delta=sqlc.arg(change)::text::numeric;

-- name: AdjustFrozen :one
UPDATE deposit_lots l SET frozen=trim_scale(l.frozen+sqlc.arg(change)::text::numeric)
WHERE l.entity_id=$1 AND l.journal_id=$2 AND NOT EXISTS(
 SELECT FROM cash_corrections c JOIN cash_evidence e ON e.entity_id=c.entity_id AND e.id=c.evidence_id
 WHERE e.entity_id=l.entity_id AND e.journal_id=l.journal_id)
RETURNING l.journal_id;

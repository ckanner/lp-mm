-- name: OpenObligation :one
-- Pin the unique order and its linked journal before matching the two
-- accounting sides. Bound join planning without a session-wide planner change.
WITH booked AS MATERIALIZED (
 SELECT t.entity_id,t.institution_id,t.client_order_id,t.id AS trade_id,t.side,t.pair,t.quantity,
        b.id AS decision_id,b.hold_id,b.evidence,p.journal_id
FROM customer_trades t
JOIN budget_claims c USING(entity_id,institution_id,client_order_id)
JOIN budget_decisions b ON b.entity_id=t.entity_id AND b.id=c.id AND b.institution_id=t.institution_id
JOIN position_events p ON p.entity_id=t.entity_id AND p.customer_trade_id=t.id AND p.hold_id=b.hold_id
WHERE t.entity_id=sqlc.arg(entity)::text AND t.institution_id=sqlc.arg(institution)::text AND t.client_order_id=sqlc.arg(order_ref)::text
 AND (sqlc.arg(journal_id)::bigint=0 OR p.journal_id=sqlc.arg(journal_id))
 AND b.evidence->>'Pair'=t.pair AND b.evidence->>'Side'=t.side AND abs(b.signed_quantity)=t.quantity
 AND sqlc.arg(due_us)>(extract(epoch FROM b.valued_at)*1000000)::bigint
 AND NOT EXISTS(SELECT FROM journals j WHERE j.entity_id=t.entity_id AND j.reverses_journal_id=p.journal_id)
)
INSERT INTO obligations(entity_id,institution_id,client_order_id,actor,trade_id,decision_id,journal_id,hold_id,
 receive_account,receive_currency,receivable,pay_account,pay_currency,payable,due_us)
SELECT t.entity_id,t.institution_id,t.client_order_id,sqlc.arg(actor)::text,t.trade_id,t.decision_id,t.journal_id,t.hold_id,
 er.account_key,er.currency,er.amount,ep.account_key,ep.currency,ep.amount,sqlc.arg(due_us)::bigint
FROM booked t
JOIN entries er ON er.entity_id=t.entity_id AND er.journal_id=t.journal_id AND er.side='D'
 AND er.account_key=sqlc.arg(receive_account)::text AND er.currency=sqlc.arg(receive_currency)::text AND er.amount=sqlc.arg(receivable)::text::numeric
JOIN entries ep ON ep.entity_id=t.entity_id AND ep.journal_id=t.journal_id AND ep.side='C'
 AND ep.account_key=sqlc.arg(pay_account)::text AND ep.currency=sqlc.arg(pay_currency)::text AND ep.amount=sqlc.arg(payable)::text::numeric
JOIN ledger_accounts ar ON ar.entity_id=t.entity_id AND ar.account_key=er.account_key AND ar.currency=er.currency
JOIN ledger_accounts ap ON ap.entity_id=t.entity_id AND ap.account_key=ep.account_key AND ap.currency=ep.currency
WHERE ar.category='CLIENT' AND ar.owner_key=t.institution_id AND ar.subaccount<>'UNALLOCATED'
 AND ap.category='CLIENT' AND ap.owner_key=t.institution_id AND ap.subaccount<>'UNALLOCATED'
 AND coalesce(to_jsonb(ar)->>'business_scope','OTC')='OTC'
 AND coalesce(to_jsonb(ap)->>'business_scope','OTC')='OTC'
 AND CASE WHEN t.side='BUY' THEN
    t.pair=ep.currency||'/'||er.currency AND ep.amount=t.quantity AND er.amount=(t.evidence->>'Cash')::numeric
 ELSE
    t.pair=er.currency||'/'||ep.currency AND er.amount=t.quantity AND ep.amount=(t.evidence->>'Cash')::numeric
 END
ON CONFLICT DO NOTHING RETURNING id;

-- name: MatchObligation :one
SELECT id FROM obligations WHERE entity_id=sqlc.arg(entity)::text AND institution_id=sqlc.arg(institution)::text
 AND client_order_id=sqlc.arg(order_ref)::text AND due_us=sqlc.arg(due_us)::bigint
 AND (sqlc.arg(journal_id)::bigint=0 OR journal_id=sqlc.arg(journal_id))
 AND receive_account=sqlc.arg(receive_account)::text AND receive_currency=sqlc.arg(receive_currency)::text AND receivable=sqlc.arg(receivable)::text::numeric
 AND pay_account=sqlc.arg(pay_account)::text AND pay_currency=sqlc.arg(pay_currency)::text AND payable=sqlc.arg(payable)::text::numeric;

-- name: ReadSettlement :one
SELECT s.revision,s.receive_account,s.receive_currency,s.receivable::text AS owed,s.pay_account,s.pay_currency,
 s.payable::text AS due,s.received::text AS collected,s.delivered::text AS delivered,s.due_us,s.released,s.review,
 b.notional::text AS notional,(b.evidence->>'Currency')::text AS capacity_currency,
 (extract(epoch FROM budget_now())*1000000)::bigint AS now_us
FROM settlement_status s JOIN budget_decisions b ON b.entity_id=s.entity_id AND b.id=s.decision_id
WHERE s.entity_id=$1 AND s.institution_id=$2 AND s.id=$3;

-- name: LockObligation :one
SELECT id FROM obligations WHERE entity_id=$1 AND institution_id=$2 AND id=$3 FOR NO KEY UPDATE;

-- name: ExistingAllocation :one
SELECT id,fingerprint FROM settlement_actions WHERE entity_id=$1 AND operation_id=$2;

-- name: AvailablePayment :one
SELECT trim_scale(e.amount-coalesce(l.frozen,0)-coalesce(
 (SELECT sum(a.delta) FROM settlement_actions a WHERE a.entity_id=e.entity_id AND a.evidence_id=e.id),0))::text AS remaining
FROM cash_evidence e LEFT JOIN deposit_lots l ON l.entity_id=e.entity_id AND l.journal_id=e.journal_id
WHERE e.entity_id=$1 AND e.id=$2 AND NOT EXISTS(SELECT FROM cash_corrections c WHERE c.entity_id=e.entity_id AND c.evidence_id=e.id);

-- name: UseDeposit :one
UPDATE deposit_lots SET paid=trim_scale(paid+sqlc.arg(change)::text::numeric)
WHERE entity_id=$1 AND journal_id=$2 AND institution_id=$3 RETURNING journal_id;

-- name: RecordAllocation :one
INSERT INTO settlement_actions(entity_id,institution_id,obligation_id,revision,operation_id,actor,fingerprint,
 action,evidence_id,delta,journal_id,corrects_id,reason,review,effect,released)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF(sqlc.arg(source)::bigint,0),sqlc.arg(change)::text::numeric,
 NULLIF(sqlc.arg(journal_id)::bigint,0),NULLIF(sqlc.arg(corrects_id)::bigint,0),$9,$10,$11,$12)
RETURNING id;

-- name: ActiveAllocations :many
SELECT a.id,a.obligation_id,a.action,a.delta::text AS quantity,a.journal_id::bigint AS journal_id
FROM settlement_actions a WHERE a.entity_id=$1 AND a.institution_id=$2 AND a.evidence_id=sqlc.arg(source)::bigint
 AND a.delta>0 AND NOT EXISTS(SELECT FROM settlement_actions b WHERE b.entity_id=a.entity_id AND b.corrects_id=a.id)
ORDER BY a.obligation_id,a.id;

-- name: SettlementHeld :one
SELECT count(*)::bigint FROM settlement_status s WHERE s.entity_id=$1 AND s.institution_id=$2
 AND NOT s.released AND (s.review<>'' OR s.due_us<=(extract(epoch FROM budget_now())*1000000)::bigint);

-- name: AllocationOriginal :one
SELECT a.action,a.delta::text AS quantity,a.journal_id::bigint AS journal_id
FROM settlement_actions a WHERE a.entity_id=$1 AND a.institution_id=$2 AND a.obligation_id=$3
 AND a.evidence_id=sqlc.arg(source)::bigint AND a.id=sqlc.arg(allocation)::bigint AND a.delta>0
 AND NOT EXISTS(SELECT FROM settlement_actions b WHERE b.entity_id=a.entity_id AND b.corrects_id=a.id);

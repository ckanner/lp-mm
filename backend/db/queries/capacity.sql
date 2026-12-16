-- name: SetBudget :execrows
INSERT INTO budget_heads(entity_id,institution_id,asset,revision,actor,policy)
SELECT sqlc.arg(entity)::text,sqlc.arg(institution)::text,sqlc.arg(symbol)::text,
       sqlc.arg(expected)::bigint+1,sqlc.arg(actor)::text,sqlc.arg(definition)::jsonb
WHERE (sqlc.arg(expected)=0 OR EXISTS (
    SELECT FROM budget_heads h WHERE h.entity_id=sqlc.arg(entity)
        AND h.institution_id=sqlc.arg(institution) AND h.asset=sqlc.arg(symbol)::text
        AND h.revision=sqlc.arg(expected)))
AND (sqlc.arg(institution)<>'' OR timezone(sqlc.arg(definition)::jsonb->>'Zone',clock_timestamp()) IS NOT NULL)
ON CONFLICT (entity_id,institution_id,asset) DO UPDATE
SET revision=excluded.revision,actor=excluded.actor,policy=excluded.policy
WHERE budget_heads.revision=sqlc.arg(expected)
  AND (budget_heads.policy->>'Currency') IS NOT DISTINCT FROM (excluded.policy->>'Currency')
  AND (budget_heads.policy->>'Zone') IS NOT DISTINCT FROM (excluded.policy->>'Zone');

-- name: InitCapacity :execrows
INSERT INTO capacity_usage(entity_id,institution_id,currency,ceiling)
VALUES ($1,$2,$3,0)
ON CONFLICT (entity_id,institution_id) DO UPDATE SET ceiling=0
WHERE capacity_usage.currency=excluded.currency;

-- name: LockBudget :one
SELECT revision,policy,trim_scale(net_qty)::text AS net
FROM budget_heads WHERE entity_id=$1 AND institution_id=$2 AND asset=$3 FOR UPDATE;

-- name: LockCapacity :one
SELECT trim_scale(used)::text AS used_text,currency,trim_scale(ceiling)::text AS ceiling_text
FROM capacity_usage WHERE entity_id=$1 AND institution_id=$2 FOR UPDATE;

-- name: ReadEligible :one
SELECT COALESCE(jsonb_agg(jsonb_build_object(
 'Reference',l.journal_id::text,'Currency',e.currency,'Principal',trim_scale(e.amount)::text,
 'Paid',trim_scale(l.paid)::text,'Frozen',trim_scale(l.frozen)::text,'Verified',true)
 ORDER BY l.journal_id),'[]'::jsonb)::jsonb AS lots
FROM deposit_lots l
JOIN entries e USING (entity_id,journal_id,line_no)
JOIN journals j ON (j.entity_id,j.id)=(l.entity_id,l.journal_id)
JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(l.entity_id,e.account_key,e.currency)
WHERE l.entity_id=sqlc.arg(entity)::text AND l.institution_id=sqlc.arg(institution)::text
  AND j.event_kind='DEPOSIT' AND j.purpose='verified' AND e.side='C'
  AND a.category='MARGIN' AND a.owner_key=l.institution_id
  AND NOT EXISTS(SELECT FROM journals r WHERE r.entity_id=l.entity_id AND r.reverses_journal_id=l.journal_id);

-- name: UpdateCeiling :execrows
UPDATE capacity_usage SET ceiling=sqlc.arg(ceiling_value)::text::numeric
WHERE entity_id=sqlc.arg(entity) AND institution_id=sqlc.arg(institution)
  AND currency=sqlc.arg(currency) AND used=sqlc.arg(expected)::text::numeric;

-- name: BeginBudget :one
INSERT INTO budget_claims(entity_id,institution_id,client_order_id)
VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING id;

-- name: ExistingBudget :one
SELECT id FROM budget_claims WHERE entity_id=$1 AND institution_id=$2 AND client_order_id=$3;

-- name: ReadBusinessDay :one
WITH stamp AS MATERIALIZED (SELECT budget_now()::timestamptz AS ts)
SELECT (extract(epoch FROM s.ts)*1000000)::bigint AS at_us,
       to_char(s.ts AT TIME ZONE sqlc.arg(tz)::text,'YYYY-MM-DD')::text AS today,
       trim_scale(coalesce(l.consumed,0))::text AS daily_used
FROM stamp s LEFT JOIN daily_limits l ON l.entity_id=sqlc.arg(entity)
    AND l.business_day=(s.ts AT TIME ZONE sqlc.arg(tz)::text)::date;

-- name: RecordLimit :one
WITH claim AS (
 SELECT c.id,c.entity_id,c.institution_id, h.id AS hold_id,h.amount AS n
 FROM budget_claims c
 JOIN capacity_holds h USING(entity_id,institution_id)
 WHERE c.id=sqlc.arg(claim_id)::bigint AND h.id=sqlc.arg(hold_id)::bigint
   AND h.reference='admission:'||c.id::text AND h.amount=sqlc.arg(obligation)::text::numeric
), applied AS (
 UPDATE budget_heads h SET net_qty=trim_scale(h.net_qty+sqlc.arg(qty)::text::numeric)
 FROM claim c
 WHERE h.entity_id=c.entity_id AND h.institution_id=c.institution_id AND h.asset=sqlc.arg(symbol)::text
    AND h.net_qty=sqlc.arg(expected_qty)::text::numeric
 RETURNING c.id,c.entity_id,c.institution_id,c.hold_id,c.n,h.asset
), booked AS (
 INSERT INTO daily_limits(entity_id,business_day,consumed)
 SELECT a.entity_id,sqlc.arg(day_key)::text::date,a.n FROM applied a
 ON CONFLICT (entity_id,business_day) DO UPDATE
 SET consumed=trim_scale(daily_limits.consumed+excluded.consumed)
 WHERE daily_limits.consumed=sqlc.arg(expected_day)::text::numeric
 RETURNING entity_id,business_day,consumed
)
INSERT INTO budget_decisions(id,entity_id,institution_id,hold_id,asset,business_day,valued_at,signed_quantity,notional,evidence)
SELECT a.id,a.entity_id,a.institution_id,a.hold_id,a.asset,b.business_day,
    timestamptz 'epoch' + sqlc.arg(micros)::bigint * interval '1 microsecond',
    sqlc.arg(qty)::text::numeric,a.n,sqlc.arg(proof)::jsonb
FROM applied a JOIN booked b USING(entity_id)
WHERE b.consumed=sqlc.arg(next_day)::text::numeric
RETURNING id,entity_id,institution_id,hold_id,(extract(epoch FROM valued_at)*1000000)::bigint AS filled_us;

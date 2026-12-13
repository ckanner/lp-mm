-- name: MonitorAccess :one
-- Use the settlement clock once for all debt and policy boundaries.
SELECT profile,(extract(epoch FROM budget_now())*1000000)::bigint AS at_us
FROM access_users
WHERE entity_id=$1 AND principal=$2 AND revision=$3 AND enabled AND NOT locked;

-- name: MonitorFacts :one
-- Take one extra row per source. A truncated list must never be interpreted
-- as recovery. No principal, credential or request metadata leaves SQL.
WITH
 parties AS (
   SELECT b.institution_id AS party, b.policy, trim_scale(u.used)::text AS used
   FROM budget_heads b LEFT JOIN capacity_usage u USING(entity_id,institution_id)
   WHERE b.entity_id=sqlc.arg(entity)::text AND b.asset='' AND b.institution_id<>''
   ORDER BY b.institution_id LIMIT sqlc.arg(batch)::int
 ),
 -- Same verified, unreversed principal and deductions as OpsCapacity.
 lots AS (
   SELECT l.institution_id AS party, l.journal_id::text AS reference, e.currency,
       trim_scale(e.amount)::text AS principal, trim_scale(l.paid)::text AS paid,
       trim_scale(l.frozen)::text AS frozen, true AS verified
   FROM deposit_lots l JOIN entries e USING(entity_id,journal_id,line_no)
   JOIN journals j ON j.entity_id=l.entity_id AND j.id=l.journal_id
   JOIN ledger_accounts ac ON ac.entity_id=e.entity_id AND ac.account_key=e.account_key AND ac.currency=e.currency
   JOIN parties p ON p.party=l.institution_id AND p.policy->>'Mode'='DEPOSIT'
   WHERE l.entity_id=sqlc.arg(entity)::text AND j.event_kind='DEPOSIT' AND j.purpose='verified'
      AND e.side='C' AND ac.category='MARGIN' AND ac.owner_key=l.institution_id
      AND NOT EXISTS(SELECT FROM journals r WHERE r.entity_id=l.entity_id AND r.reverses_journal_id=l.journal_id)
   ORDER BY l.journal_id LIMIT sqlc.arg(batch)::int
 ),
 overdue AS (
   SELECT id, receivable>received AS receive, payable>delivered AS deliver
   FROM settlement_status
   WHERE entity_id=sqlc.arg(entity)::text AND NOT released AND due_us<=sqlc.arg(at_us)::bigint
     AND (receivable>received OR payable>delivered)
   ORDER BY id LIMIT sqlc.arg(batch)::int
 ),
 locked AS (
   SELECT (SELECT e.id FROM access_events e WHERE e.entity_id=u.entity_id AND e.principal=u.principal
        AND e.alert AND e.action='LOGIN' ORDER BY e.id DESC LIMIT 1) AS id
   FROM access_users u WHERE u.entity_id=sqlc.arg(entity)::text AND u.locked
   ORDER BY u.principal LIMIT sqlc.arg(batch)::int
 ),
 history AS (
   SELECT id,(extract(epoch FROM occurred_at)*1000000)::bigint AS at_us
   FROM access_events WHERE entity_id=sqlc.arg(entity)::text AND alert AND action='LOGIN'
      AND (extract(epoch FROM occurred_at)*1000000)::bigint>=sqlc.arg(since_us)::bigint
   ORDER BY id LIMIT sqlc.arg(batch)::int
 )
SELECT
 coalesce((SELECT jsonb_agg(p ORDER BY p.party) FROM parties p),'[]')::jsonb AS parties,
 coalesce((SELECT jsonb_agg(l ORDER BY l.reference) FROM lots l),'[]')::jsonb AS lots,
 coalesce((SELECT jsonb_agg(o ORDER BY o.id) FROM overdue o),'[]')::jsonb AS overdue,
 coalesce((SELECT jsonb_agg(k.id ORDER BY k.id) FROM locked k),'[]')::jsonb AS locked,
 coalesce((SELECT jsonb_agg(h ORDER BY h.id) FROM history h),'[]')::jsonb AS history,
 coalesce((SELECT c.revision FROM execution_controls c WHERE c.entity_id=sqlc.arg(entity)::text
            ORDER BY c.revision DESC LIMIT 1),0)::bigint AS control;

-- name: OpsCapacity :one
WITH moment AS MATERIALIZED (SELECT budget_now()::timestamptz AS at)
SELECT b.policy,b.revision,b.cash_version,trim_scale(b.used)::text AS used,(extract(epoch FROM m.at)*1000000)::bigint AS at_us,
 trim_scale(coalesce((SELECT sum(a.notional) FROM budget_decisions a WHERE a.entity_id=b.entity_id AND a.institution_id=b.institution_id
   AND a.business_day=(m.at AT TIME ZONE (g.policy->>'Zone'))::date),0))::text AS daily,
 EXISTS(SELECT FROM settlement_status s WHERE s.entity_id=b.entity_id AND s.institution_id=b.institution_id
    AND NOT s.released AND (s.review<>'' OR s.due_us<=(extract(epoch FROM m.at)*1000000)::bigint))::boolean AS blocked,
 coalesce((SELECT jsonb_agg(jsonb_build_object('Reference',l.journal_id::text,'Currency',e.currency,
  'Principal',trim_scale(e.amount)::text,'Paid',trim_scale(l.paid)::text,'Frozen',trim_scale(l.frozen)::text,'Verified',true)
   ORDER BY l.journal_id)
 FROM deposit_lots l JOIN entries e USING(entity_id,journal_id,line_no)
 JOIN journals j ON j.entity_id=l.entity_id AND j.id=l.journal_id
 JOIN ledger_accounts ac ON ac.entity_id=e.entity_id AND ac.account_key=e.account_key AND ac.currency=e.currency
 WHERE l.entity_id=b.entity_id AND l.institution_id=b.institution_id AND j.event_kind='DEPOSIT' AND j.purpose='verified'
  AND e.side='C' AND ac.category='MARGIN' AND ac.owner_key=l.institution_id
  AND NOT EXISTS(SELECT FROM journals r WHERE r.entity_id=l.entity_id AND r.reverses_journal_id=l.journal_id)),'[]'::jsonb)::jsonb AS lots
FROM ops_party_state b JOIN budget_heads g ON g.entity_id=b.entity_id AND g.institution_id='' AND g.asset='' CROSS JOIN moment m
WHERE b.entity_id=$1 AND b.institution_id=$2;

-- name: OpsObligation :one
WITH moment AS MATERIALIZED (SELECT (extract(epoch FROM budget_now())*1000000)::bigint AS at_us),
 selected AS MATERIALIZED (
 SELECT s.*,p.cash_version,p.revision AS policy_version,trim_scale(d.notional)::text AS reserve,m.at_us
 FROM settlement_status s JOIN ops_party_state p USING(entity_id,institution_id)
 JOIN budget_decisions d ON d.entity_id=s.entity_id AND d.id=s.decision_id CROSS JOIN moment m
 WHERE s.entity_id=sqlc.arg(entity)::text AND s.id=sqlc.arg(obligation)::bigint
  AND (sqlc.arg(all_parties)::boolean OR s.institution_id=ANY(sqlc.arg(parties)::text[]))
 ), source_page AS MATERIALIZED (
 SELECT c.*,s.id AS obligation FROM selected s JOIN ops_cash_state c USING(entity_id,institution_id)
 WHERE c.evidence>0 AND (sqlc.arg(all_accounts)::boolean OR c.account_key=ANY(sqlc.arg(accounts)::text[]))
   AND (sqlc.arg(target)::text='' OR c.event_id=sqlc.arg(target))
   AND c.event_id>sqlc.arg(after_id)::text AND c.source->>'asset'=
     CASE WHEN c.source->>'direction'='IN' THEN s.receive_currency ELSE s.pay_currency END
 ORDER BY c.event_id LIMIT sqlc.arg(max_rows)::integer
 )
SELECT s.institution_id,s.hold_id,s.revision,s.cash_version,s.policy_version,s.reserve,s.at_us,
 s.receive_currency,trim_scale(s.receivable)::text AS receivable,trim_scale(s.received)::text AS received,
 s.pay_currency,trim_scale(s.payable)::text AS payable,trim_scale(s.delivered)::text AS delivered,s.due_us,s.released,s.review,
 coalesce((SELECT jsonb_agg(to_jsonb(src) ORDER BY src.event_id) FROM source_page src),'[]'::jsonb)::jsonb AS sources,
 coalesce((SELECT jsonb_agg(jsonb_build_object('Actor',a.actor,'OperationID',a.operation_id,'Source',p.event_id,
   'Journal','J-'||a.journal_id,'Amount',trim_scale(a.delta)::text) ORDER BY a.id)
 FROM settlement_actions a JOIN source_page p ON a.entity_id=p.entity_id AND a.evidence_id=p.evidence AND p.obligation=a.obligation_id
 WHERE a.delta>0 AND NOT EXISTS(SELECT FROM settlement_actions r WHERE r.entity_id=a.entity_id AND r.corrects_id=a.id)
 ),'[]'::jsonb)::jsonb AS assigned
FROM selected s;

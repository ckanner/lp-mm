-- name: OpsContext :one
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us,
 revision,coalesce(policy->>'Zone','')::text AS business_zone
FROM budget_heads WHERE entity_id=$1 AND institution_id='' AND asset='';

-- name: LockOpsStaff :one
SELECT u.profile,u.revision,u.enabled,u.locked FROM access_users u
WHERE u.entity_id=$1 AND u.principal=$2 AND u.profile->>'Role' IN ('operator','ops-reader','dealer')
FOR UPDATE;

-- name: OpsStaff :one
SELECT coalesce(jsonb_agg(to_jsonb(staff) ORDER BY staff.stamp DESC,staff.principal DESC),'[]'::jsonb)::jsonb AS items
FROM (
 SELECT u.principal,u.profile,u.revision,u.enabled,u.locked,
  (extract(epoch FROM v.recorded_at)*1000000)::bigint AS stamp
 FROM access_users u JOIN access_revisions v USING(entity_id,principal,revision)
 WHERE u.entity_id=sqlc.arg(entity)::text AND u.profile->>'Role' IN ('operator','ops-reader','dealer')
 AND (extract(epoch FROM v.recorded_at)*1000000)::bigint<=sqlc.arg(cut)::bigint
 AND ((extract(epoch FROM v.recorded_at)*1000000)::bigint,u.principal)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::text)
 ORDER BY v.recorded_at DESC,u.principal DESC LIMIT sqlc.arg(max_rows)::int
) staff;

-- name: OpsAuditEvents :one
-- Keep an admitted but rolled back action as a rejection. A new successful
-- command has a richer immutable receipt. Do not duplicate it in access_events.
WITH events AS (
 -- RULE_MANAGE uses the board's post-lock clock. Legacy receipts already
 -- record admission there. Other events keep their original ordering.
 SELECT (extract(epoch FROM CASE WHEN c.action='RULE_MANAGE'
         THEN coalesce(nullif(r.receipt#>>'{audit,effectiveAt}','')::timestamptz,c.started_at)
         ELSE c.started_at END)*1000000)::bigint AS stamp,'C'||c.id AS row_id,
 c.actor,c.operation_id,coalesce(nullif(c.peer,''),'UNKNOWN') AS address,r.receipt#>>'{audit,section}' AS section,
 r.receipt#>>'{audit,kind}' AS kind,r.receipt#>>'{audit,resourceId}' AS resource_id,
 -- Recording a quarantine or an outstanding check is not a successful
 -- review. Keep its outcome and the operator's original reason separately.
 CASE WHEN r.receipt->>'status' IN ('EXECUTION_MISMATCH','VERIFY') THEN r.receipt->>'status'
      -- One of two reviewers has done his part, whatever comes of it. So has whoever
      -- proposes, publishes, refuses or stops a policy.
      WHEN r.receipt->>'status' IN ('APPLIED','ACK','DUPLICATE','SECOND_REVIEW_AWAITED','SECOND_REVIEW_REFUSED','SECOND_REVIEW_EXPIRED','PROPOSED','PUBLISHED','REJECTED','UNCHANGED') THEN 'SUCCESS' ELSE 'FAILED' END AS result,
 r.receipt#>>'{audit,reason}' AS reason,
 r.receipt#>>'{audit,oldValue}' AS old_value,r.receipt#>>'{audit,newValue}' AS new_value
 FROM ops_commands c JOIN ops_receipts r ON (c.entity_id,c.id)=(r.entity_id,r.command_id)
 WHERE c.entity_id=sqlc.arg(entity)::text
 UNION ALL
 SELECT (extract(epoch FROM a.occurred_at)*1000000)::bigint,'A'||a.id,
 a.principal,'',a.peer,'access',a.action,coalesce(nullif(a.resource,''),a.target),
 CASE WHEN a.outcome='OK' THEN 'SUCCESS' WHEN a.outcome IN ('DENIED','LOCKED','LIMITED','EXPIRED') THEN 'DENIED' ELSE 'FAILED' END,
 a.outcome,'',''
 FROM access_events a WHERE a.entity_id=sqlc.arg(entity)::text AND a.site='ops'
 AND a.outcome<>'ADMITTED' AND a.action<>'LOGIN_ATTEMPT' AND sqlc.arg(scope)::text='operations'
 AND NOT (a.outcome='OK' AND EXISTS (SELECT FROM ops_commands c
    WHERE c.entity_id=a.entity_id AND c.actor=a.principal AND c.request_id<>'' AND c.request_id=a.request_id))
), matching AS (
 -- Measure the whole filtered set before the keyset predicate. An insert
 -- admitted before the cut but committed between requests requires a restart.
 -- IDs are immutable. Also detect switches between access and receipt rows.
 SELECT e.*, (count(*) OVER ())::text || ':' ||
   (bit_xor(hashtextextended(e.row_id,0)) OVER ())::text AS mark
 FROM events e
 WHERE (sqlc.arg(scope)::text='operations' OR
        (e.kind<>'BANK_REVEAL' AND e.section IN ('parties','settings','prices','risk','pairs','positions','venues','registry','beneficiaries','controls','dictionaries','accounts','externals','recipients','wallet-policy')))
 AND (sqlc.arg(actor)::text='' OR e.actor=sqlc.arg(actor))
 AND (sqlc.arg(kind)::text='' OR e.kind=sqlc.arg(kind))
 AND (sqlc.arg(resource)::text='' OR e.resource_id=sqlc.arg(resource))
 AND e.stamp<=sqlc.arg(cut)::bigint AND e.stamp>=sqlc.arg(since_us)::bigint AND e.stamp<sqlc.arg(until_us)::bigint
)
SELECT coalesce(jsonb_agg(to_jsonb(page) ORDER BY page.stamp DESC,page.row_id DESC),'[]'::jsonb)::jsonb AS items
FROM (
 SELECT * FROM matching e
 WHERE (e.stamp,e.row_id)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::text)
 ORDER BY e.stamp DESC,e.row_id DESC LIMIT sqlc.arg(max_rows)::int
) page;

-- name: OpsKycHealth :one
-- The last look at the provider of identity reviews, whichever it was, and what
-- it does not show or does not know any more. Those are single applications, so
-- they leave the state of the channel alone.
SELECT h.status, coalesce(h.error_code, '')::text AS error_code, h.checked_at, h.last_success_at, coalesce(x.hidden, 0)::bigint AS hidden, coalesce(x.lost, 0)::bigint AS lost
FROM channel_health h LEFT JOIN LATERAL (
    SELECT count(*) FILTER (WHERE s.error_code = 'APPLICANT_HIDDEN') AS hidden, count(*) FILTER (WHERE s.error_code = 'REFERENCE_LOST') AS lost
    FROM wallet_provisioning_steps s JOIN kyc_applications a USING (entity_id, application_id, version)
    WHERE s.entity_id = h.entity_id AND s.step = 'KYC_SUBMIT' AND s.provider = h.provider AND a.status = 'PENDING_KYC_VENDOR'
) x ON true
WHERE h.entity_id = sqlc.arg(entity) AND h.channel = 'KYC' ORDER BY h.checked_at DESC LIMIT 1;

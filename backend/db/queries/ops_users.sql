-- name: OpsCustomers :one
-- Credentials, TOTP counters and session material never leave this table.
SELECT coalesce(jsonb_agg(to_jsonb(c)-'saved_us' ORDER BY c.saved_us DESC,c.principal DESC),'[]'::jsonb)::jsonb AS items,
       (extract(epoch FROM statement_timestamp())*1000000)::bigint AS as_of_us,
       coalesce((array_agg(c.saved_us ORDER BY c.saved_us DESC,c.principal DESC))[sqlc.arg(max_rows)::integer-1],0)::bigint AS last_us
FROM (
 SELECT u.principal, u.profile->>'Account' AS party, u.profile->>'Role' AS role,
        u.enabled,u.locked,u.revision::text AS version,
        (extract(epoch FROM r.recorded_at)*1000000)::bigint AS saved_us
 FROM access_users u JOIN access_revisions r ON r.entity_id=u.entity_id AND r.principal=u.principal AND r.revision=u.revision
 WHERE u.entity_id=sqlc.arg(entity)::text AND u.profile->>'Account'=sqlc.arg(party)::text
  AND u.principal<>sqlc.arg(actor)::text AND u.profile->>'Role' IN ('customer','platform-reader')
  AND u.profile->'Accounts'->0->>'ID'=sqlc.arg(party)
  AND u.profile->'Accounts'->0->>'Internal'='false' AND jsonb_array_length(u.profile->'Accounts')=1
  AND ((extract(epoch FROM r.recorded_at)*1000000)::bigint,u.principal)
       < (sqlc.arg(before_us)::bigint,sqlc.arg(after_principal)::text)
 ORDER BY r.recorded_at DESC,u.principal DESC LIMIT sqlc.arg(max_rows)::integer
) c;

-- name: LockOpsCustomer :one
SELECT u.profile,u.revision,u.enabled,u.locked FROM access_users u
WHERE u.entity_id=sqlc.arg(entity)::text AND u.principal=sqlc.arg(principal)::text
 AND u.profile->>'Account'=sqlc.arg(party)::text AND u.profile->>'Role' IN ('customer','platform-reader')
 AND u.profile->'Accounts'->0->>'Internal'='false'
FOR UPDATE OF u;

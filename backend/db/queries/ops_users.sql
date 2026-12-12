-- name: OpsCustomers :one
-- Credentials, TOTP counters and session material never leave this table.
SELECT coalesce(jsonb_agg(to_jsonb(c) ORDER BY c.principal),'[]'::jsonb)::jsonb AS items
FROM (
 SELECT u.principal, u.profile->>'Account' AS party, u.profile->>'Role' AS role,
        u.enabled,u.locked,u.revision::text AS version
 FROM access_users u
 WHERE u.entity_id=sqlc.arg(entity)::text AND u.profile->>'Account'=sqlc.arg(party)::text
  AND u.principal<>sqlc.arg(actor)::text AND u.profile->>'Role' IN ('customer','platform-reader')
  AND u.profile->'Accounts'->0->>'ID'=sqlc.arg(party)
  AND u.profile->'Accounts'->0->>'Internal'='false' AND jsonb_array_length(u.profile->'Accounts')=1
  AND u.principal>sqlc.arg(after_principal)::text
 ORDER BY u.principal LIMIT sqlc.arg(max_rows)::integer
) c;

-- name: LockOpsCustomer :one
SELECT u.profile,u.revision,u.enabled,u.locked FROM access_users u
WHERE u.entity_id=sqlc.arg(entity)::text AND u.principal=sqlc.arg(principal)::text
 AND u.profile->>'Account'=sqlc.arg(party)::text AND u.profile->>'Role' IN ('customer','platform-reader')
 AND u.profile->'Accounts'->0->>'Internal'='false'
FOR UPDATE OF u;

-- name: CreateIdentity :one
INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled)
VALUES($1,$2,1,$3,$4,$5,$6,$7)
RETURNING revision;

-- name: ChangeIdentity :one
UPDATE access_users
SET profile=$3,enabled=$4,revision=revision+1,
    locked=CASE WHEN sqlc.arg(unlock)::boolean THEN false ELSE locked END,
    failures=CASE WHEN sqlc.arg(unlock)::boolean THEN 0 ELSE failures END
WHERE entity_id=$1 AND principal=$2 AND revision=$5 RETURNING revision;

-- name: SaveIdentityHistory :exec
INSERT INTO access_revisions(entity_id,principal,revision,profile,enabled,actor)
VALUES ($1,$2,$3,$4,$5,$6);

-- name: LoginSecret :one
SELECT revision,salt,password_hash,encrypted_factor,
       floor(extract(epoch FROM clock_timestamp())/30)::bigint AS time_step
FROM access_users WHERE entity_id=$1 AND principal=$2;

-- name: LockIdentity :one
SELECT revision,profile,enabled,locked,last_step FROM access_users
WHERE entity_id=$1 AND principal=$2 FOR UPDATE;

-- name: LoginFailure :one
UPDATE access_users SET failures=failures+1,locked=(failures+1>=sqlc.arg(threshold)::integer)
WHERE entity_id=$1 AND principal=$2 RETURNING locked;

-- name: ConfirmFactor :exec
UPDATE access_users SET last_step=$3,failures=0
WHERE entity_id=$1 AND principal=$2;

-- name: IdentityTime :one
SELECT floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at_ms;

-- name: CreateSession :exec
INSERT INTO access_sessions(digest,entity_id,principal,revision,site,idle_until,deadline)
VALUES ($1,$2,$3,$4,$5,$6,$7);

-- name: ReadSession :one
SELECT a.principal,a.revision,a.profile,s.idle_until,s.deadline
FROM access_users a JOIN access_sessions s USING(entity_id,principal,revision)
WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked
FOR SHARE OF a,s;

-- name: LockSession :one
SELECT a.principal,a.revision,a.profile,s.idle_until,s.deadline
FROM access_users a JOIN access_sessions s USING(entity_id,principal,revision)
WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked
FOR SHARE OF a FOR UPDATE OF s;

-- name: DropSession :exec
DELETE FROM access_sessions WHERE digest=$1;

-- name: SlideSession :exec
UPDATE access_sessions SET idle_until=$2 WHERE digest=$1;

-- name: DropPrincipalSessions :exec
DELETE FROM access_sessions WHERE entity_id=$1 AND principal=$2;

-- name: TryBudget :one
INSERT INTO access_limits(entity_id,bucket,subject,window_no,used)
VALUES ($1,$2,$3,$4,1)
ON CONFLICT (entity_id,bucket,subject) DO UPDATE
SET window_no=excluded.window_no,
    used=CASE WHEN excluded.window_no>access_limits.window_no THEN 1 ELSE access_limits.used+1 END
WHERE excluded.window_no>access_limits.window_no OR
  (excluded.window_no=access_limits.window_no AND access_limits.used<sqlc.arg(capacity)::integer)
RETURNING used;

-- name: AuditAccess :exec
INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10);

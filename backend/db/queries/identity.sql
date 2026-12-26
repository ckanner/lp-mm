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

-- name: HoldReviewer :exec
-- The agreement of a first person takes effect by the decision of a second one.
-- Nobody takes the right away from the first one in between.
SELECT FROM access_users WHERE entity_id=$1 AND principal=$2 FOR SHARE;

-- name: ReviewerLapsed :one
-- Whether somebody has been without this right since the request, if only for a while.
-- Ask it once the row of HoldReviewer is locked. A request that is not on record
-- proves nothing.
SELECT (NOT EXISTS(SELECT FROM ops_commands c WHERE c.entity_id=sqlc.arg(entity) AND c.operation_id=sqlc.arg(request) AND c.actor=sqlc.arg(principal))
 OR EXISTS(SELECT FROM ops_commands c JOIN access_revisions v ON v.entity_id=c.entity_id AND v.principal=c.actor AND v.revision>c.auth_revision
  WHERE c.entity_id=sqlc.arg(entity) AND c.operation_id=sqlc.arg(request)
   AND NOT (v.enabled AND coalesce(v.profile->'Grants' @> to_jsonb(sqlc.arg(grant_name)::text),false))))::boolean AS lapsed;

-- name: LoginFailure :one
UPDATE access_users SET failures=failures+1,locked=(failures+1>=sqlc.arg(threshold)::integer)
WHERE entity_id=$1 AND principal=$2 RETURNING locked;

-- name: ConfirmFactor :exec
UPDATE access_users SET last_step=$3,failures=0
WHERE entity_id=$1 AND principal=$2;

-- name: IdentityTime :one
SELECT floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at_ms;

-- name: CreateSession :exec
INSERT INTO access_sessions(digest,entity_id,principal,revision,site,idle_until,deadline,previous,renewed_ms)
VALUES ($1,$2,$3,$4,$5,$6,$7,sqlc.narg(previous),sqlc.narg(renewed_ms));

-- Read the primary clock only after the inner row locks have been taken.
-- name: ReadSession :one
WITH locked_session AS MATERIALIZED (
    SELECT a.principal,a.revision,a.profile,s.idle_until,s.deadline
    FROM access_users a JOIN access_sessions s USING(entity_id,principal,revision)
    WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked
    FOR SHARE OF a,s
)
SELECT principal,revision,profile,idle_until,deadline,
       floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at_ms
FROM locked_session;

-- A halt may have waited for the database. The ticket it came with may have been
-- renewed since, which is no revocation. Every other end of a session removes it.
-- name: HaltSession :one
WITH locked_session AS MATERIALIZED (
    SELECT a.principal,a.revision,a.profile,s.idle_until,s.deadline,
           CASE WHEN s.digest=$1 THEN 0 ELSE s.renewed_ms END AS renewed
    FROM access_users a JOIN access_sessions s USING(entity_id,principal,revision)
    WHERE (s.digest=$1 OR s.previous=$1) AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked
    FOR SHARE OF a,s
)
SELECT principal,revision,profile,idle_until,deadline,coalesce(renewed,0)::bigint AS renewed_ms,
       floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at_ms
FROM locked_session;

-- name: LockSession :one
WITH locked_session AS MATERIALIZED (
    SELECT a.principal,a.revision,a.profile,s.idle_until,s.deadline
    FROM access_users a JOIN access_sessions s USING(entity_id,principal,revision)
    WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked
    FOR SHARE OF a FOR UPDATE OF s
)
SELECT principal,revision,profile,idle_until,deadline,
       floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at_ms
FROM locked_session;

-- name: DropSession :exec
DELETE FROM access_sessions WHERE digest=$1;

-- Charge USER before CLIENT. A denied CLIENT still consumes its USER slot.
-- Only an admitted session slides, and RENEW replaces the session instead.
-- name: MeterSession :one
WITH charged_user AS (
    INSERT INTO access_limits(entity_id,bucket,subject,window_no,used)
    VALUES (sqlc.arg(entity)::text,'USER',sqlc.arg(principal)::text,sqlc.arg(window_no)::bigint,1)
    ON CONFLICT (entity_id,bucket,subject) DO UPDATE
    SET window_no=excluded.window_no,
        used=CASE WHEN excluded.window_no>access_limits.window_no THEN 1 ELSE access_limits.used+1 END
    WHERE excluded.window_no>access_limits.window_no OR
      (excluded.window_no=access_limits.window_no AND access_limits.used<sqlc.arg(user_limit)::integer)
    RETURNING used
), charged_client AS (
    INSERT INTO access_limits(entity_id,bucket,subject,window_no,used)
    SELECT sqlc.arg(entity)::text,'CLIENT',sqlc.arg(target)::text,sqlc.arg(window_no)::bigint,1
    FROM charged_user WHERE sqlc.arg(target)::text<>''
    ON CONFLICT (entity_id,bucket,subject) DO UPDATE
    SET window_no=excluded.window_no,
        used=CASE WHEN excluded.window_no>access_limits.window_no THEN 1 ELSE access_limits.used+1 END
    WHERE excluded.window_no>access_limits.window_no OR
      (excluded.window_no=access_limits.window_no AND access_limits.used<sqlc.arg(client_limit)::integer)
    RETURNING used
), admitted AS (
    SELECT used FROM charged_user WHERE sqlc.arg(target)::text='' OR EXISTS(SELECT FROM charged_client)
), slid AS (
    UPDATE access_sessions SET idle_until=sqlc.arg(idle_until)::bigint
    WHERE digest=sqlc.arg(digest)::bytea AND sqlc.arg(slide)::boolean AND EXISTS(SELECT FROM admitted)
    RETURNING idle_until
)
SELECT EXISTS(SELECT FROM admitted) AS admitted, EXISTS(SELECT FROM slid) AS slid;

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

-- name: AuditHalt :exec
INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome,arrived_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()-sqlc.arg(waited_us)::bigint*interval '1 microsecond');

-- Nobody was admitted, so the ticket alone may name who asked.
-- name: AuditLostHalt :exec
INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome,arrived_at)
SELECT sqlc.arg(entity_id)::text,sqlc.arg(request_id)::text,sqlc.arg(site)::text,sqlc.arg(peer)::text,
       coalesce(s.principal,''),coalesce(s.revision,0),'HALT','',sqlc.arg(command)::text,'LOST',
       clock_timestamp()-sqlc.arg(waited_us)::bigint*interval '1 microsecond'
FROM (VALUES(1)) AS once LEFT JOIN access_sessions s
  ON (s.digest=sqlc.arg(digest)::bytea OR s.previous=sqlc.arg(digest)::bytea) AND s.entity_id=sqlc.arg(entity_id)::text;

-- A business success is provisional until this post-work expiry check and COMMIT.
-- name: AuditActiveAccess :execrows
INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome)
SELECT sqlc.arg(entity_id)::text,sqlc.arg(request_id)::text,sqlc.arg(site)::text,sqlc.arg(peer)::text,
       sqlc.arg(principal)::text,sqlc.arg(revision)::bigint,sqlc.arg(action)::text,
       sqlc.arg(target)::text,sqlc.arg(resource)::text,'OK'
WHERE floor(extract(epoch FROM clock_timestamp())*1000)::bigint < sqlc.arg(expires_at)::bigint;

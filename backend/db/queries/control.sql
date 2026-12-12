-- name: ExecutionState :one
SELECT command_id,revision,writer,halted,changed_us
FROM execution_controls WHERE entity_id=$1 ORDER BY revision DESC LIMIT 1;

-- name: EnsureExecutionLock :exec
INSERT INTO execution_locks (entity_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: LockExecution :one
SELECT entity_id FROM execution_locks WHERE entity_id=$1 FOR UPDATE;

-- name: ExecutionCommand :one
SELECT * FROM execution_controls WHERE entity_id=$1 AND command_id=$2;

-- name: AppendExecution :one
WITH prev AS (
 SELECT * FROM execution_controls x WHERE x.entity_id=sqlc.arg(entity)
 ORDER BY x.revision DESC LIMIT 1
)
INSERT INTO execution_controls(entity_id,revision,command_id,actor,reason,writer,halted,expected,required)
SELECT sqlc.arg(entity),COALESCE((SELECT x.revision FROM prev x),0)+1,
 sqlc.arg(command_id),sqlc.arg(actor),sqlc.arg(reason),sqlc.arg(writer),sqlc.arg(halted)::boolean,
 sqlc.arg(expected)::bigint,
 CASE WHEN sqlc.arg(halted)::boolean THEN COALESCE((SELECT x.required FROM prev x),ARRAY[]::text[])
 ELSE sqlc.arg(required)::text[] END
WHERE sqlc.arg(halted)::boolean OR (
 sqlc.arg(expected)::bigint=COALESCE((SELECT x.revision FROM prev x),0)
 AND NOT EXISTS (
  SELECT FROM prev x WHERE NOT x.halted OR cardinality(x.required)<>(
    SELECT count(*) FROM execution_acks a WHERE a.entity_id=x.entity_id
     AND a.revision=x.revision AND a.node_id=ANY(x.required))))
RETURNING revision,changed_us;

-- name: ExecutionAcks :many
SELECT node_id,ack_us FROM execution_acks WHERE entity_id=$1 AND revision=$2 ORDER BY node_id;

-- name: AckHalt :one
WITH wanted AS (
 SELECT c.entity_id,c.revision,sqlc.arg(node)::text AS node_id,c.changed_us
 FROM execution_controls c
 WHERE c.entity_id=sqlc.arg(entity) AND c.revision=sqlc.arg(revision) AND c.halted
  AND c.command_id=sqlc.arg(command) AND sqlc.arg(node)::text=ANY(c.required)
  AND sqlc.arg(writer)::text=(SELECT x.writer FROM execution_controls x
     WHERE x.entity_id=c.entity_id AND x.revision<c.revision AND NOT x.halted ORDER BY x.revision DESC LIMIT 1)
  AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
), saved AS (
 INSERT INTO execution_acks(entity_id,revision,node_id,ack_us)
 SELECT entity_id,revision,node_id,(extract(epoch FROM clock_timestamp())*1000000)::bigint FROM wanted
 WHERE (extract(epoch FROM clock_timestamp())*1000000)::bigint>=changed_us
 ON CONFLICT DO NOTHING RETURNING ack_us
)
SELECT ack_us FROM saved
UNION ALL SELECT a.ack_us FROM execution_acks a JOIN wanted w USING(entity_id,revision,node_id);

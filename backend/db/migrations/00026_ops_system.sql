-- +goose Up
-- Do not invent a network address for commands made before this migration.
ALTER TABLE ops_commands
 ADD COLUMN request_id text NOT NULL DEFAULT '',
 ADD COLUMN peer text NOT NULL DEFAULT '';
CREATE INDEX ops_log_time ON ops_commands(entity_id,started_at DESC,id DESC);
CREATE INDEX ops_request ON ops_commands(entity_id,request_id,actor) WHERE request_id<>'';

-- +goose Down
LOCK TABLE ops_commands IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM ops_commands WHERE peer<>'' OR request_id<>'') THEN
    RAISE EXCEPTION 'refusing to drop live operator audit' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd
DROP INDEX ops_log_time;
DROP INDEX ops_request;
ALTER TABLE ops_commands DROP COLUMN peer,DROP COLUMN request_id;

-- +goose Up
-- No account is installed by the migration. A protected operator bootstrap
-- channel must enroll the first user and supply a separate wrapping key.
CREATE TABLE access_users (
    entity_id text NOT NULL,
    principal text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    profile jsonb NOT NULL,
    salt bytea NOT NULL CHECK (octet_length(salt)=16),
    password_hash bytea NOT NULL CHECK (octet_length(password_hash)=32),
    encrypted_factor bytea NOT NULL CHECK (octet_length(encrypted_factor)=60),
    enabled boolean NOT NULL,
    failures integer NOT NULL DEFAULT 0 CHECK(failures>=0),
    locked boolean NOT NULL DEFAULT false,
    last_step bigint NOT NULL DEFAULT 0 CHECK (last_step>=0),
    PRIMARY KEY (entity_id,principal),
    CHECK (profile->>'Organization'=entity_id AND profile->>'Principal'=principal)
);

-- Historical grants are append-only and deliberately exclude all secrets.
CREATE TABLE access_revisions (
    entity_id text NOT NULL,
    principal text NOT NULL,
    revision bigint NOT NULL,
    profile jsonb NOT NULL,
    enabled boolean NOT NULL,
    actor text NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(entity_id,principal,revision),
    FOREIGN KEY(entity_id,principal) REFERENCES access_users
);
CREATE TRIGGER access_revisions_immutable BEFORE UPDATE OR DELETE ON access_revisions
FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE access_sessions (
    digest bytea PRIMARY KEY CHECK(octet_length(digest)=32),
    entity_id text NOT NULL,
    principal text NOT NULL,
    revision bigint NOT NULL,
    site text NOT NULL CHECK(site IN ('platform','ops')),
    idle_until bigint NOT NULL,
    deadline bigint NOT NULL CHECK(deadline>=idle_until),
    -- Renewal replaces the ticket. A halt that arrived under the old one still counts.
    previous bytea UNIQUE CHECK(octet_length(previous)=32),
    renewed_ms bigint,
    CHECK((previous IS NULL)=(renewed_ms IS NULL)),
    FOREIGN KEY(entity_id,principal,revision) REFERENCES access_revisions
);
CREATE INDEX access_sessions_principal ON access_sessions(entity_id,principal);
CREATE INDEX access_sessions_expiry ON access_sessions(idle_until);

-- Bounded by scope, not by the number of seconds elapsed.
CREATE TABLE access_limits (
    entity_id text NOT NULL,
    bucket text NOT NULL,
    subject text NOT NULL,
    window_no bigint NOT NULL,
    used integer NOT NULL CHECK(used>0),
    PRIMARY KEY(entity_id,bucket,subject)
);
CREATE TABLE access_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    entity_id text NOT NULL,
    request_id text NOT NULL,
    site text NOT NULL CHECK(site IN ('platform','ops')),
    peer text NOT NULL,
    principal text NOT NULL,
    revision bigint NOT NULL,
    action text NOT NULL,
    target text NOT NULL,
    resource text NOT NULL,
    outcome text NOT NULL CHECK(outcome IN ('OK','ADMITTED','DENIED','REJECTED','FAILED','LIMITED','LOCKED','EXPIRED','LOST')),
    -- When a halt reached the process. It is stored later while the database is silent,
    -- and one that was never carried out is LOST.
    arrived_at timestamptz CHECK(arrived_at IS NULL OR action='HALT'),
    alert boolean GENERATED ALWAYS AS (outcome='LOCKED') STORED,
    CHECK(outcome<>'LOST' OR arrived_at IS NOT NULL)
);
CREATE INDEX access_events_request ON access_events(entity_id,request_id);
CREATE INDEX access_events_alert ON access_events(id) WHERE alert;
CREATE INDEX access_events_halts ON access_events(entity_id,occurred_at) WHERE arrived_at IS NOT NULL;
CREATE TRIGGER access_events_immutable BEFORE UPDATE OR DELETE ON access_events
FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE access_users,access_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM access_users) OR EXISTS(SELECT FROM access_events) THEN
        RAISE EXCEPTION 'refusing to drop active identity or audit history' USING ERRCODE='LP007';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE access_events;
DROP TABLE access_limits;
DROP TABLE access_sessions;
DROP TABLE access_revisions;
DROP TABLE access_users;

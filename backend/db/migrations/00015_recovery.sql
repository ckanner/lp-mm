-- +goose Up
-- Operators take this lock alone. Quotes, claims, senders and probes never hold
-- it, so a backlog of ordinary traffic cannot queue an emergency stop. Only a
-- conversion of the wallet shares it, while it commits and as its last lock, and
-- it must hold the risk book by then, so there is never more than one.
CREATE TABLE execution_locks (
    entity_id text PRIMARY KEY CHECK(entity_id<>'')
);
CREATE TABLE execution_controls (
    entity_id text NOT NULL REFERENCES execution_locks,
    revision bigint NOT NULL CHECK(revision>0),
    command_id text NOT NULL CHECK(command_id<>''),
    actor text NOT NULL CHECK(actor<>''),
    reason text NOT NULL,
    writer text NOT NULL,
    halted boolean NOT NULL,
    expected bigint NOT NULL CHECK(expected>=0),
    required text[] NOT NULL,
    changed_us bigint NOT NULL DEFAULT (extract(epoch FROM clock_timestamp())*1000000)::bigint,
    CHECK ((halted AND writer='' AND expected=0)
        OR (NOT halted AND writer<>'' AND expected=revision-1 AND cardinality(required)>0)),
    PRIMARY KEY(entity_id,revision),
    UNIQUE(entity_id,command_id)
);
CREATE UNIQUE INDEX execution_writer_once ON execution_controls(entity_id,writer) WHERE NOT halted;
CREATE TRIGGER execution_command_immutable BEFORE UPDATE OR DELETE ON execution_controls
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE execution_acks (
    entity_id text NOT NULL,
    revision bigint NOT NULL,
    node_id text NOT NULL CHECK(node_id<>''),
    ack_us bigint NOT NULL CHECK(ack_us>0),
    PRIMARY KEY(entity_id,revision,node_id),
    FOREIGN KEY(entity_id,revision) REFERENCES execution_controls
);
CREATE TRIGGER execution_ack_immutable BEFORE UPDATE OR DELETE ON execution_acks
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The queue is a rebuildable projection. Its append-only attempt and
-- result tables carry audit history. A read lease never grants a submit.
CREATE TABLE hedge_recovery_queue (
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    due_us bigint NOT NULL CHECK(due_us>0),
    attempt bigint NOT NULL DEFAULT 0 CHECK(attempt>=0),
    closed boolean NOT NULL DEFAULT false,
    manual boolean NOT NULL DEFAULT false,
    PRIMARY KEY(entity_id,order_id),
    FOREIGN KEY(entity_id,order_id) REFERENCES hedge_dispatches(entity_id,order_id)
);
CREATE INDEX hedge_probe_due ON hedge_recovery_queue(entity_id,due_us,order_id) WHERE NOT closed;
CREATE TABLE hedge_probes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    worker text NOT NULL CHECK(worker<>''),
    attempt bigint NOT NULL CHECK(attempt>0),
    started_us bigint NOT NULL,
    lease_us bigint NOT NULL CHECK(lease_us>started_us),
    UNIQUE(entity_id,order_id,attempt),
    FOREIGN KEY(entity_id,order_id) REFERENCES hedge_dispatches(entity_id,order_id)
);
CREATE TRIGGER hedge_probe_immutable BEFORE UPDATE OR DELETE ON hedge_probes
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE hedge_probe_results (
    probe_id bigint PRIMARY KEY REFERENCES hedge_probes,
    report_id bigint NOT NULL UNIQUE REFERENCES hedge_reports,
    reason text NOT NULL CHECK(reason IN ('RECEIVED','NO_EVIDENCE','UNAVAILABLE','CONFLICT')),
    manual boolean NOT NULL,
    next_us bigint NOT NULL CHECK(next_us>0),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TRIGGER hedge_probe_result_immutable BEFORE UPDATE OR DELETE ON hedge_probe_results
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Never race legacy in-flight commitments during upgrade.
LOCK TABLE hedge_dispatches,venue_orders IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO hedge_recovery_queue(entity_id,order_id,due_us)
SELECT d.entity_id,d.order_id,d.claimed_us FROM hedge_dispatches d
 JOIN venue_orders o ON (o.entity_id,o.id)=(d.entity_id,d.order_id)
 WHERE o.state IN ('SENDING','PARTIAL');

-- +goose StatementBegin
CREATE FUNCTION queue_hedge_probe() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO hedge_recovery_queue(entity_id,order_id,due_us)
    VALUES(NEW.entity_id,NEW.order_id,LEAST(NEW.deadline_us,NEW.claimed_us+500000));
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_probe_enqueue AFTER INSERT ON hedge_dispatches
    FOR EACH ROW EXECUTE FUNCTION queue_hedge_probe();
-- +goose StatementBegin
CREATE FUNCTION close_hedge_probe() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE hedge_recovery_queue SET closed=true,manual=false
    WHERE entity_id=NEW.entity_id AND order_id=NEW.id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_probe_close AFTER UPDATE OF state ON venue_orders
    FOR EACH ROW WHEN (NEW.plan_id IS NOT NULL AND NEW.state IN ('FILLED','REJECTED','CANCELED'))
    EXECUTE FUNCTION close_hedge_probe();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE execution_controls,hedge_probes IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM execution_controls) OR EXISTS (SELECT FROM hedge_probes) THEN
        RAISE EXCEPTION 'refusing to lose execution controls' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER hedge_probe_close ON venue_orders;
DROP TRIGGER hedge_probe_enqueue ON hedge_dispatches;
DROP FUNCTION close_hedge_probe(),queue_hedge_probe();
DROP TABLE hedge_probe_results,hedge_probes,hedge_recovery_queue;
DROP TABLE execution_acks,execution_controls,execution_locks;

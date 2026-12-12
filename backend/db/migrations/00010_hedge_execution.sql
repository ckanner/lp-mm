-- +goose Up
-- A quota is shared by every symbol on this account. Read and control
-- traffic do not consume a submit slot.
CREATE TABLE hedge_send_slots (
    entity_id text NOT NULL,
    venue text NOT NULL,
    venue_account text NOT NULL,
    next_us bigint NOT NULL CHECK(next_us>0),
    PRIMARY KEY(entity_id,venue,venue_account)
);
CREATE TABLE hedge_dispatches (
    entity_id text NOT NULL,
    plan_id bigint NOT NULL,
    order_id bigint NOT NULL,
    action_id bigint NOT NULL REFERENCES risk_actions,
    generation bigint NOT NULL CHECK(generation>0),
    sequence_no bigint NOT NULL CHECK(sequence_no>0),
    claimed_us bigint NOT NULL,
    deadline_us bigint NOT NULL CHECK(deadline_us>claimed_us),
    next_us bigint NOT NULL CHECK(next_us>claimed_us),
    PRIMARY KEY(entity_id,plan_id),
    UNIQUE(entity_id,order_id),
    FOREIGN KEY(entity_id,plan_id) REFERENCES hedge_plans(entity_id,id),
    FOREIGN KEY(entity_id,order_id) REFERENCES venue_orders(entity_id,id)
);
CREATE TRIGGER hedge_dispatch_immutable BEFORE UPDATE OR DELETE ON hedge_dispatches
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A balance observed after the send claim might already include its fills.
-- Per-asset revisions avoid comparing clocks at different venues.
ALTER TABLE hedge_inventory ADD COLUMN refresh_required boolean NOT NULL DEFAULT false;
CREATE TABLE hedge_dispatch_cuts (
    entity_id text NOT NULL,
    plan_id bigint NOT NULL,
    asset text NOT NULL,
    stock_revision bigint NOT NULL CHECK(stock_revision>0),
    PRIMARY KEY(entity_id,plan_id,asset),
    FOREIGN KEY(entity_id,plan_id) REFERENCES hedge_dispatches,
    FOREIGN KEY(entity_id,plan_id,asset) REFERENCES hedge_holds
);
CREATE TRIGGER hedge_cut_immutable BEFORE UPDATE OR DELETE ON hedge_dispatch_cuts
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Retain the observed ceiling and the cumulative confirmed expense separately.
-- Unknown overlap blocks reuse of this balance, never booking of a valid fill.
CREATE TABLE hedge_stock_debits (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    plan_id bigint NOT NULL,
    asset text NOT NULL,
    observed_revision bigint NOT NULL CHECK(observed_revision>0),
    before_debit numeric NOT NULL CHECK(valid_magnitude(before_debit)),
    debit numeric NOT NULL CHECK(valid_magnitude(debit)),
    spent numeric NOT NULL CHECK(valid_magnitude(spent) AND spent>=debit),
    refresh_required boolean NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(entity_id,plan_id,asset) REFERENCES hedge_dispatch_cuts
);
CREATE TRIGGER hedge_debit_immutable BEFORE UPDATE OR DELETE ON hedge_stock_debits
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A G1 order and its immutable dispatch must be committed together or not at
-- all. Only G0 orders may exist in the legacy unsent state after commit.
-- +goose StatementBegin
CREATE FUNCTION require_hedge_dispatch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.plan_id IS NOT NULL AND NOT EXISTS(
        SELECT FROM hedge_dispatches d JOIN venue_orders o ON o.id=d.order_id AND o.entity_id=d.entity_id
        JOIN hedge_plans p ON (p.entity_id,p.id)=(o.entity_id,o.plan_id)
        WHERE (d.entity_id,d.plan_id,o.id)=(NEW.entity_id,NEW.plan_id,NEW.id)
          AND o.state<>'PENDING_SEND'
          AND (o.venue,o.venue_account,o.pair,o.client_order_id,o.side,o.quantity,o.limit_price,o.trading_account,o.inventory_account)
             =(p.venue,p.venue_account,p.instrument,p.client_order_id,p.side,p.quantity,p.limit_price,p.trading_account,p.inventory_account)
          AND NOT EXISTS(SELECT FROM hedge_withdrawals w WHERE w.entity_id=p.entity_id AND w.plan_id=p.id)
    ) THEN
        RAISE EXCEPTION 'missing or inconsistent send authorization' USING ERRCODE='LP021';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER hedge_dispatch_required AFTER INSERT ON venue_orders
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_hedge_dispatch();

-- Keep all normalized receipt decisions, including replays, conflicts and
-- partial evidence. Raw network payloads or credentials are never persisted.
CREATE TABLE hedge_reports (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    actor text NOT NULL CHECK(actor<>''),
    evidence_ref text NOT NULL CHECK(evidence_ref<>''),
    channel text NOT NULL CHECK(channel IN ('PUSH','QUERY','MANUAL')),
    input_seq bigint NOT NULL CHECK(input_seq>=0),
    proof_hash bytea NOT NULL CHECK(octet_length(proof_hash)=32),
    outcome text NOT NULL CHECK(outcome IN ('APPLIED','ACK','DUPLICATE','VERIFY','ALERT')),
    reason text NOT NULL CHECK(reason<>''),
    trusted_seq bigint NOT NULL CHECK(trusted_seq>=0),
    remote_id text NOT NULL,
    announced numeric NOT NULL CHECK(valid_magnitude(announced)),
    terminal text NOT NULL CHECK(terminal IN ('','FILLED','CANCELED','REJECTED')),
    review boolean NOT NULL,
    applied_state text NOT NULL CHECK(applied_state IN ('','ACCEPTED','PARTIAL','FILLED','CANCELED','REJECTED')),
    booked numeric NOT NULL CHECK(valid_magnitude(booked) AND booked<=announced),
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(entity_id,order_id) REFERENCES hedge_dispatches(entity_id,order_id)
);
CREATE INDEX hedge_reports_latest ON hedge_reports(entity_id,order_id,id DESC);
CREATE TRIGGER hedge_report_immutable BEFORE UPDATE OR DELETE ON hedge_reports
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE hedge_fill_costs (
    entity_id text NOT NULL,
    fill_id bigint NOT NULL,
    risk_event_id bigint NOT NULL,
    asset text NOT NULL,
    fee numeric NOT NULL CHECK(valid_magnitude(fee)),
    CHECK ((fee=0 AND asset='') OR (fee>0 AND asset<>'') ),
    PRIMARY KEY(entity_id,fill_id),
    UNIQUE(entity_id,risk_event_id),
    FOREIGN KEY(entity_id,fill_id) REFERENCES venue_fills(entity_id,id),
    FOREIGN KEY(entity_id,risk_event_id) REFERENCES risk_events(entity_id,id)
);
CREATE TRIGGER hedge_cost_immutable BEFORE UPDATE OR DELETE ON hedge_fill_costs
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A legacy confirmation must never bypass risk, fees and reconciliation on
-- a managed order. G0 orders continue to use the original single-leg checks.
-- +goose StatementBegin
CREATE FUNCTION require_hedge_booking() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.plan_id IS NOT NULL AND NEW.state<>'SENDING' AND (
       NOT EXISTS (SELECT FROM hedge_reports r WHERE r.order_id=NEW.id AND r.entity_id=NEW.entity_id
          AND r.outcome='APPLIED' AND r.applied_state=NEW.state AND r.booked=NEW.filled AND r.remote_id=NEW.external_id)
       OR EXISTS (SELECT FROM venue_fills f WHERE f.entity_id=NEW.entity_id AND f.order_id=NEW.id
          AND NOT EXISTS (SELECT FROM hedge_fill_costs c WHERE c.entity_id=f.entity_id AND c.fill_id=f.id))
       OR (NEW.in_flight=0 AND EXISTS (SELECT FROM hedge_holds h WHERE h.entity_id=NEW.entity_id
              AND h.plan_id=NEW.plan_id AND h.held<>0))
    ) THEN
        RAISE EXCEPTION 'unverified managed execution' USING ERRCODE='LP022';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER hedge_booking_required AFTER UPDATE ON venue_orders
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_hedge_booking();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE hedge_dispatches,hedge_send_slots IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM hedge_dispatches) OR EXISTS(SELECT FROM hedge_send_slots) THEN
        RAISE EXCEPTION 'refusing to lose external order audit' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER hedge_booking_required ON venue_orders;
DROP FUNCTION require_hedge_booking();
DROP TABLE hedge_fill_costs,hedge_reports;
DROP TRIGGER hedge_dispatch_required ON venue_orders;
DROP FUNCTION require_hedge_dispatch();
DROP TABLE hedge_stock_debits,hedge_dispatch_cuts;
ALTER TABLE hedge_inventory DROP COLUMN refresh_required;
DROP TABLE hedge_dispatches,hedge_send_slots;

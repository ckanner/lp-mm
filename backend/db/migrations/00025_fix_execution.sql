-- +goose Up
-- One isolated replay account per pair, with separate trading and feed
-- sessions. No implicit sequence resets or venue-to-bank balance mapping.
CREATE TABLE fx_trade_heads (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, venue text NOT NULL, venue_account text NOT NULL,
 pair text NOT NULL, sender text NOT NULL, target text NOT NULL,
 trading_key text NOT NULL, position_key text NOT NULL, collateral_key text NOT NULL, expense_key text NOT NULL,
 binding bytea UNIQUE NOT NULL CHECK(octet_length(binding)=32),
 revision bigint NOT NULL CHECK(revision>0), enabled boolean NOT NULL,
 generation bigint NOT NULL DEFAULT 0 CHECK(generation>=0),
 next_in bigint NOT NULL DEFAULT 1 CHECK(next_in BETWEEN 1 AND 2147483647),
 next_out bigint NOT NULL DEFAULT 1 CHECK(next_out BETWEEN 1 AND 2147483647),
 -- 0 before logon. A high logon reserves its sequence until the gap is filled.
 logon_seq bigint NOT NULL DEFAULT 0 CHECK(logon_seq BETWEEN 0 AND 2147483646),
 review boolean NOT NULL DEFAULT false, changed_us bigint NOT NULL DEFAULT 0,
 UNIQUE(venue,venue_account), UNIQUE(venue,sender,target),
 UNIQUE(entity_id,position_key), UNIQUE(entity_id,collateral_key),
 UNIQUE(entity_id,id)
);
CREATE TRIGGER fx_trade_binding BEFORE UPDATE OF id,entity_id,venue,venue_account,pair,sender,target,
 trading_key,position_key,collateral_key,expense_key,binding OR DELETE ON fx_trade_heads
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE fx_trade_policy (
 head_id bigint NOT NULL REFERENCES fx_trade_heads, revision bigint NOT NULL,
 enabled boolean NOT NULL, actor text NOT NULL CHECK(actor<>''),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(head_id,revision)
);
CREATE TRIGGER fx_trade_policy_immutable BEFORE UPDATE OR DELETE ON fx_trade_policy
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- BROKER/position and BROKER/margin are independent account keys in the
-- normalized reconciliation map. This statement never posts a cash movement.
CREATE TABLE fx_broker_checks (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 head_id bigint NOT NULL REFERENCES fx_trade_heads, proof text NOT NULL CHECK(proof<>''),
 cut_us bigint NOT NULL, until_us bigint NOT NULL CHECK(until_us>cut_us),
 base numeric NOT NULL CHECK(valid_magnitude(abs(base))),
 counter numeric NOT NULL CHECK(valid_magnitude(abs(counter))),
 deposit numeric NOT NULL CHECK(valid_magnitude(deposit)),
 used numeric NOT NULL CHECK(valid_magnitude(used) AND used<=deposit),
 credit numeric NOT NULL CHECK(valid_magnitude(credit)),
 local_base numeric NOT NULL,local_counter numeric NOT NULL,local_margin numeric NOT NULL,
 matched boolean GENERATED ALWAYS AS ((base,counter,deposit)=(local_base,local_counter,local_margin)) STORED,
 UNIQUE(head_id,proof),UNIQUE(head_id,cut_us),UNIQUE(head_id,id)
);
CREATE TRIGGER fx_check_immutable BEFORE UPDATE OR DELETE ON fx_broker_checks
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

ALTER TABLE venue_orders DROP CONSTRAINT venue_order_source,
 ADD COLUMN fx_reference text,
 ADD CONSTRAINT venue_order_source CHECK (num_nonnulls(task_id,plan_id,fx_reference)=1),
 ADD UNIQUE(entity_id,pair,fx_reference);
CREATE TRIGGER fx_order_identity BEFORE UPDATE OF fx_reference ON venue_orders FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE fx_dispatches (
 order_id bigint PRIMARY KEY, entity_id text NOT NULL, head_id bigint NOT NULL, generation bigint NOT NULL,
 revision bigint NOT NULL, check_id bigint NOT NULL,
 action_id bigint NOT NULL REFERENCES risk_actions, market_session bigint NOT NULL, market_version bigint NOT NULL,
 claimed_us bigint NOT NULL CHECK(claimed_us>0), deadline_us bigint NOT NULL CHECK(deadline_us>claimed_us),
 margin_rate numeric NOT NULL CHECK(valid_magnitude(margin_rate) AND margin_rate>0),
 fee_cap numeric NOT NULL CHECK(valid_magnitude(fee_cap)),
 FOREIGN KEY(entity_id,head_id) REFERENCES fx_trade_heads(entity_id,id),
 FOREIGN KEY(head_id,revision) REFERENCES fx_trade_policy,
 FOREIGN KEY(head_id,check_id) REFERENCES fx_broker_checks(head_id,id),
 FOREIGN KEY(entity_id,order_id) REFERENCES venue_orders(entity_id,id),
 UNIQUE(head_id,order_id)
);
CREATE TRIGGER fx_dispatch_immutable BEFORE UPDATE OR DELETE ON fx_dispatches
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Unknowns keep their full reserve. A partial consumes a fraction but the
-- remainder and its entire fee cap remain unavailable until final evidence.
CREATE VIEW fx_broker_holds AS
 SELECT d.head_id,d.order_id,o.client_order_id,o.in_flight AS credit,
   d.margin_rate*o.in_flight AS margin,d.fee_cap
 FROM fx_dispatches d JOIN venue_orders o ON o.id=d.order_id WHERE o.in_flight>0;

CREATE TABLE fx_trade_sent (
 head_id bigint NOT NULL REFERENCES fx_trade_heads, generation bigint NOT NULL, seq bigint NOT NULL CHECK(seq>0),
 kind text NOT NULL CHECK(kind IN ('A','2','D','H')),order_id bigint,
 first_no bigint NOT NULL, last_no bigint NOT NULL, sent_us bigint NOT NULL CHECK(sent_us>0),
 PRIMARY KEY(head_id,seq),FOREIGN KEY(head_id,order_id) REFERENCES fx_dispatches(head_id,order_id),
 CHECK((order_id IS NOT NULL)=(kind IN ('D','H'))),
 CHECK(CASE WHEN kind='2' THEN first_no>0 AND last_no>=first_no ELSE first_no=0 AND last_no=0 END)
);
CREATE UNIQUE INDEX fx_single_new_order ON fx_trade_sent(order_id) WHERE kind='D';
CREATE TRIGGER fx_sent_immutable BEFORE UPDATE OR DELETE ON fx_trade_sent
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE fx_trade_received (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 head_id bigint NOT NULL REFERENCES fx_trade_heads,generation bigint NOT NULL,seq bigint NOT NULL CHECK(seq>0),
 kind text NOT NULL CHECK(kind IN ('A','8')), sent_us bigint NOT NULL,original_us bigint NOT NULL,
 order_id bigint,execution_key text NOT NULL,proof bytea NOT NULL,remote_id text NOT NULL,
 event_type text NOT NULL,reason text NOT NULL,state text NOT NULL,filled numeric NOT NULL CHECK(valid_magnitude(filled)),
 outcome text NOT NULL CHECK(outcome IN ('LOGON','APPLIED','STATUS','DUPLICATE','CONFLICT')),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(CASE WHEN kind='A' THEN outcome='LOGON' AND order_id IS NULL
       ELSE outcome<>'LOGON' AND octet_length(proof)=32 AND (order_id IS NOT NULL OR outcome='CONFLICT') END),
 FOREIGN KEY(head_id,order_id) REFERENCES fx_dispatches(head_id,order_id)
);
CREATE UNIQUE INDEX fx_trade_sequence ON fx_trade_received(head_id,seq) WHERE outcome NOT IN ('CONFLICT','DUPLICATE');
CREATE UNIQUE INDEX fx_trade_execution ON fx_trade_received(head_id,execution_key) WHERE outcome='APPLIED';
CREATE INDEX fx_trade_order ON fx_trade_received(order_id,id);
CREATE TRIGGER fx_received_immutable BEFORE UPDATE OR DELETE ON fx_trade_received
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The G0 path and direct SQL cannot bypass controls, book an unverified
-- execution or confirm a status without corresponding independent fills.
-- +goose StatementBegin
CREATE FUNCTION require_fx_execution() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.fx_reference IS NOT NULL THEN
  IF NOT EXISTS(
    SELECT FROM fx_dispatches d JOIN fx_trade_heads h ON h.id=d.head_id
    JOIN venue_orders o ON o.id=d.order_id
    JOIN fx_trade_sent s ON s.order_id=d.order_id AND s.kind='D' AND s.generation=d.generation
    WHERE d.order_id=NEW.id AND o.state<>'PENDING_SEND' AND
       (h.entity_id,h.venue,h.venue_account,h.pair,h.position_key,h.trading_key)=
       (o.entity_id,o.venue,o.venue_account,o.pair,o.inventory_account,o.trading_account))
     OR NEW.state NOT IN ('PENDING_SEND','SENDING') AND (
        NOT EXISTS(SELECT FROM fx_trade_received r WHERE r.order_id=NEW.id AND r.outcome='APPLIED' AND
          r.state=NEW.state AND r.filled=NEW.filled AND r.remote_id=NEW.external_id)
        OR EXISTS(SELECT FROM venue_fills f WHERE f.order_id=NEW.id AND
          NOT EXISTS(SELECT FROM hedge_fill_costs c JOIN fx_trade_received r ON r.order_id=NEW.id
              AND r.execution_key=f.trade_id AND r.outcome='APPLIED' AND r.event_type='F'
              WHERE c.entity_id=NEW.entity_id AND c.fill_id=f.id))) THEN
    RAISE EXCEPTION 'missing broker evidence' USING ERRCODE='LP005';
  END IF;
 END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER fx_execution_required AFTER INSERT OR UPDATE ON venue_orders
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_fx_execution();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE fx_trade_heads,venue_orders IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM fx_trade_heads) OR EXISTS(SELECT FROM venue_orders WHERE fx_reference IS NOT NULL) THEN
  RAISE EXCEPTION 'refusing to drop FIX session history' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER fx_execution_required ON venue_orders;
DROP FUNCTION require_fx_execution();
DROP VIEW fx_broker_holds;
DROP TABLE fx_trade_received,fx_trade_sent,fx_dispatches,fx_broker_checks,fx_trade_policy,fx_trade_heads;
DROP TRIGGER fx_order_identity ON venue_orders;
ALTER TABLE venue_orders DROP CONSTRAINT venue_order_source,DROP COLUMN fx_reference,
 ADD CONSTRAINT venue_order_source CHECK(num_nonnulls(task_id,plan_id)=1);

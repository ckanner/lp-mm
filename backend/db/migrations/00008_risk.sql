-- +goose Up
-- Portfolio row precedes instrument locks. pgx READ COMMITTED readers aggregate
-- the latest committed balances in a subsequent statement after obtaining it.
CREATE TABLE risk_books (
    entity_id text PRIMARY KEY CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$')
);

CREATE TABLE risk_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL REFERENCES risk_books,
    kind text NOT NULL CHECK (kind IN ('CLIENT','VENUE')),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    confirmed_us bigint NOT NULL CHECK (confirmed_us > 0),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload)='object'),
    UNIQUE (entity_id,kind,reference),
    UNIQUE (entity_id,id)
);
CREATE TRIGGER risk_event_immutable BEFORE UPDATE OR DELETE ON risk_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE positions (
    entity_id text NOT NULL REFERENCES risk_books,
    instrument text NOT NULL CHECK (instrument ~ '^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$' AND
        split_part(instrument,'/',1) <> split_part(instrument,'/',2)),
    revision bigint NOT NULL DEFAULT 0 CHECK (revision>=0),
    net numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(abs(net))),
    average numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(average)),
    open_cost numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(open_cost)),
    realized numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(abs(realized))),
    lots jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(lots)='array'),
    stopped boolean NOT NULL DEFAULT false,
    route_blocked boolean NOT NULL DEFAULT false,
    config_revision bigint NOT NULL DEFAULT 0 CHECK(config_revision>=0),
    control_id bigint NOT NULL DEFAULT 0 CHECK(control_id>=0),
    excess_us bigint NOT NULL DEFAULT 0 CHECK(excess_us>=0),
    wake_us bigint NOT NULL DEFAULT 0 CHECK(wake_us>=0),
    reason text NOT NULL DEFAULT 'FLAT',
    PRIMARY KEY (entity_id,instrument),
    CHECK ((net=0 AND open_cost=0 AND average=0 AND lots='[]' AND excess_us=0)
         OR (net<>0 AND open_cost>0 AND average>0 AND jsonb_array_length(lots)>0 AND revision>0))
);
CREATE INDEX positions_due ON positions (wake_us,entity_id,instrument) WHERE wake_us>0;

CREATE TABLE risk_legs (
    entity_id text NOT NULL,
    instrument text NOT NULL,
    revision bigint NOT NULL CHECK (revision>0),
    event_id bigint NOT NULL,
    quantity numeric NOT NULL CHECK (valid_magnitude(abs(quantity)) AND quantity<>0),
    price numeric NOT NULL CHECK (valid_magnitude(price) AND price>0),
    counter_value numeric NOT NULL CHECK (valid_magnitude(abs(counter_value)) AND sign(quantity)*sign(counter_value)=-1),
    fee numeric NOT NULL CHECK(valid_magnitude(fee)),
    fee_currency text NOT NULL CHECK ((fee=0 AND fee_currency='') OR fee_currency ~ '^[A-Z][A-Z0-9]{1,11}$'),
    window_revision bigint NOT NULL CHECK(window_revision>=0),
    long_us bigint NOT NULL CHECK(long_us>=0),
    short_us bigint NOT NULL CHECK(short_us>=0),
    net numeric NOT NULL CHECK(valid_magnitude(abs(net))),
    average numeric NOT NULL CHECK(valid_magnitude(average)),
    open_cost numeric NOT NULL CHECK(valid_magnitude(open_cost)),
    realized numeric NOT NULL CHECK(valid_magnitude(abs(realized))),
    UNIQUE (entity_id,event_id,instrument),
    PRIMARY KEY (entity_id,instrument,revision),
    FOREIGN KEY(entity_id,instrument) REFERENCES positions,
    FOREIGN KEY(entity_id,event_id) REFERENCES risk_events(entity_id,id)
);
CREATE TRIGGER risk_leg_immutable BEFORE UPDATE OR DELETE ON risk_legs
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The next sweep and projected control state are mutable. Every decision and
-- approved stop recovery records its own input, reason and processing time.
CREATE TABLE risk_actions (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    instrument text NOT NULL,
    revision bigint NOT NULL CHECK (revision>=0),
    config_revision bigint NOT NULL CHECK (config_revision>0),
    reason text NOT NULL CHECK (reason<>''),
    actor text NOT NULL CHECK(actor<>''),
    at_us bigint NOT NULL CHECK(at_us>0),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    detail jsonb NOT NULL CHECK(jsonb_typeof(detail)='object'),
    FOREIGN KEY(entity_id,instrument) REFERENCES positions
);
CREATE TRIGGER risk_action_immutable BEFORE UPDATE OR DELETE ON risk_actions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE VIEW position_fees AS
 SELECT entity_id,instrument,fee_currency,sum(fee) AS total
 FROM risk_legs WHERE fee>0 GROUP BY entity_id,instrument,fee_currency;
-- Only posted claims and external assets count. Include net client obligations
-- and eligible margin liability, excluding the desk's offset and P&L accounts.
CREATE VIEW currency_exposures AS
 SELECT entity_id,currency,
   sum(CASE WHEN category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN') THEN balance ELSE 0 END) AS net,
   sum(CASE WHEN category='BANK' THEN balance ELSE 0 END) AS bank,
   sum(CASE WHEN category='BROKER' THEN balance ELSE 0 END) AS broker,
   sum(CASE WHEN category='VENUE' THEN balance ELSE 0 END) AS venue
 FROM ledger_accounts GROUP BY entity_id,currency;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE risk_books,risk_events,risk_legs,positions,risk_actions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM risk_events) OR EXISTS (SELECT FROM risk_actions)
        OR EXISTS (SELECT FROM positions WHERE revision>0) THEN
        RAISE EXCEPTION 'refusing to drop confirmed exposure history' USING ERRCODE='LP007';
    END IF;
END $$;
-- +goose StatementEnd
DROP VIEW position_fees,currency_exposures;
DROP TABLE risk_actions,risk_legs,positions,risk_events,risk_books;

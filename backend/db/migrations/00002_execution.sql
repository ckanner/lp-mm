-- +goose Up
-- Single-leg execution facts. A confirmed trade cannot commit without its
-- position event, posted journal and durable recalculation trigger.
CREATE TABLE customer_trades (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    client_order_id text NOT NULL,
    quote_id text NOT NULL,
    pair text NOT NULL,
    side text NOT NULL CHECK (side IN ('BUY', 'SELL')),
    quantity numeric NOT NULL CHECK (valid_magnitude(quantity) AND quantity > 0),
    price numeric NOT NULL CHECK (valid_magnitude(price) AND price > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (entity_id, institution_id, client_order_id),
    UNIQUE (entity_id, id)
);

CREATE TABLE hedge_tasks (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    asset text NOT NULL,
    position_id bigint,
    terminal_order_id bigint,
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (num_nonnulls(position_id, terminal_order_id) = 1),
    UNIQUE (entity_id, position_id),
    UNIQUE (entity_id, terminal_order_id),
    UNIQUE (entity_id, id)
);

CREATE TABLE venue_orders (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    task_id bigint NOT NULL,
    venue text NOT NULL,
    venue_account text NOT NULL,
    client_order_id text NOT NULL,
    pair text NOT NULL,
    side text NOT NULL CHECK (side IN ('BUY', 'SELL')),
    quantity numeric NOT NULL CHECK (valid_magnitude(quantity) AND quantity > 0),
    limit_price numeric NOT NULL CHECK (valid_magnitude(limit_price) AND limit_price > 0),
    trading_account text NOT NULL,
    inventory_account text NOT NULL,
    external_id text,
    state text NOT NULL DEFAULT 'PENDING_SEND',
    filled numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(filled) AND filled <= quantity),
    -- Worst-case in-flight quantity. A missing reply must not release it.
    in_flight numeric GENERATED ALWAYS AS (
        CASE WHEN state IN ('CANCELED','REJECTED') THEN 0 ELSE quantity - filled END
    ) STORED,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    sending_at timestamptz,
    CHECK (trading_account <> inventory_account),
    CHECK ((state = 'PENDING_SEND') = (sending_at IS NULL)),
    CHECK ((state IN ('PENDING_SEND','SENDING')) = (external_id IS NULL)),
    CHECK (CASE state
        WHEN 'PENDING_SEND' THEN filled = 0
        WHEN 'SENDING' THEN filled = 0
        WHEN 'PARTIAL' THEN filled > 0 AND filled < quantity
        WHEN 'FILLED' THEN filled = quantity
        WHEN 'CANCELED' THEN filled < quantity
        WHEN 'REJECTED' THEN filled = 0
        ELSE false END),
    UNIQUE (entity_id, task_id),
    UNIQUE (entity_id, venue, venue_account, client_order_id),
    UNIQUE (entity_id, venue, venue_account, pair, external_id),
    UNIQUE (entity_id, id),
    UNIQUE (entity_id, id, venue, venue_account, pair),
    FOREIGN KEY (entity_id, task_id) REFERENCES hedge_tasks (entity_id, id)
);
-- G0 admits at most one active hedge per legal entity and underlying.
-- T16 must replace this with shared-account reservations before fan-out.
CREATE UNIQUE INDEX venue_orders_single_leg ON venue_orders (entity_id, split_part(pair, '/', 1))
    WHERE state IN ('PENDING_SEND','SENDING','PARTIAL');
CREATE INDEX venue_orders_pending ON venue_orders (entity_id, id)
    WHERE state IN ('SENDING', 'PARTIAL');

-- A state-aware UPDATE alone is not a sufficient defense against accidental
-- direct SQL rewinding a send or replacing the payload under a stable ID.
-- +goose StatementBegin
CREATE FUNCTION guard_venue_order() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.state='PENDING_SEND' THEN RETURN NEW; END IF;
    ELSIF TG_OP = 'UPDATE' THEN
        IF (NEW.id, NEW.entity_id, NEW.task_id, NEW.venue, NEW.venue_account, NEW.client_order_id,
            NEW.pair, NEW.side, NEW.quantity, NEW.limit_price, NEW.trading_account,
            NEW.inventory_account, NEW.created_at)
            IS DISTINCT FROM
           (OLD.id, OLD.entity_id, OLD.task_id, OLD.venue, OLD.venue_account, OLD.client_order_id,
            OLD.pair, OLD.side, OLD.quantity, OLD.limit_price, OLD.trading_account,
            OLD.inventory_account, OLD.created_at) THEN
            RAISE EXCEPTION 'immutable venue order payload' USING ERRCODE = 'LP003';
        END IF;
        IF OLD.state='PENDING_SEND' AND NEW.state='SENDING' THEN RETURN NEW; END IF;
        IF OLD.state IN ('SENDING','PARTIAL') AND NEW.state IN ('PARTIAL','FILLED','CANCELED','REJECTED')
            AND OLD.sending_at=NEW.sending_at AND OLD.filled<=NEW.filled
            AND (OLD.external_id IS NULL OR OLD.external_id=NEW.external_id) THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'invalid venue order transition' USING ERRCODE = 'LP003';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER venue_order_transition BEFORE INSERT OR UPDATE OR DELETE ON venue_orders
    FOR EACH ROW EXECUTE FUNCTION guard_venue_order();

-- The scope here is appropriate for the local simulator. Additional venues
-- require their certified trade-ID scope, including a session or day if needed.
CREATE TABLE venue_fills (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    venue text NOT NULL,
    venue_account text NOT NULL,
    pair text NOT NULL,
    trade_id text NOT NULL,
    quantity numeric NOT NULL CHECK (valid_magnitude(quantity) AND quantity > 0),
    price numeric NOT NULL CHECK (valid_magnitude(price) AND price > 0),
    executed_at timestamptz NOT NULL,
    UNIQUE (entity_id, venue, venue_account, pair, trade_id),
    UNIQUE (entity_id, id),
    FOREIGN KEY (entity_id, order_id, venue, venue_account, pair)
        REFERENCES venue_orders (entity_id, id, venue, venue_account, pair)
);
CREATE INDEX venue_fills_by_order ON venue_fills (entity_id, order_id);

-- Both directions must agree at commit. Protect against a writer advancing
-- a report without booking its fills or posting a fill without a new report.
-- +goose StatementBegin
CREATE FUNCTION require_venue_total() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    target bigint;
    reported numeric;
BEGIN
    IF TG_TABLE_NAME = 'venue_orders' THEN
        target := NEW.id;
    ELSE
        target := NEW.order_id;
    END IF;
    SELECT filled INTO STRICT reported FROM venue_orders
        WHERE entity_id = NEW.entity_id AND id = target FOR UPDATE;
    IF reported IS DISTINCT FROM (SELECT COALESCE(sum(quantity),0) FROM venue_fills
            WHERE entity_id = NEW.entity_id AND order_id = target) THEN
        RAISE EXCEPTION 'cumulative quantity disagrees with booked fills' USING ERRCODE = 'LP005';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER venue_report_consistent AFTER INSERT OR UPDATE ON venue_orders
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_venue_total();
CREATE CONSTRAINT TRIGGER venue_fill_consistent AFTER INSERT ON venue_fills
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_venue_total();

CREATE TABLE position_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    asset text NOT NULL,
    delta numeric NOT NULL CHECK (valid_magnitude(abs(delta)) AND delta <> 0),
    customer_trade_id bigint,
    venue_fill_id bigint,
    hold_id bigint,
    journal_id bigint NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (num_nonnulls(customer_trade_id, venue_fill_id) = 1),
    CHECK ((customer_trade_id IS NULL) = (hold_id IS NULL)),
    UNIQUE (entity_id, id),
    UNIQUE (entity_id, customer_trade_id),
    UNIQUE (entity_id, venue_fill_id),
    UNIQUE (entity_id, journal_id),
    UNIQUE (entity_id, hold_id),
    FOREIGN KEY (entity_id, customer_trade_id) REFERENCES customer_trades (entity_id, id),
    FOREIGN KEY (entity_id, venue_fill_id) REFERENCES venue_fills (entity_id, id),
    FOREIGN KEY (entity_id, hold_id) REFERENCES capacity_holds (entity_id, id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id)
);
CREATE INDEX position_events_by_asset ON position_events (entity_id, asset, id);
ALTER TABLE hedge_tasks ADD FOREIGN KEY (entity_id, position_id) REFERENCES position_events (entity_id, id);
ALTER TABLE hedge_tasks ADD FOREIGN KEY (entity_id, terminal_order_id) REFERENCES venue_orders (entity_id, id);

-- Forward links are deferred so the uniqueness claim can precede the
-- other facts. All must have been attached by COMMIT, including the task.
ALTER TABLE customer_trades ADD FOREIGN KEY (entity_id, id)
    REFERENCES position_events (entity_id, customer_trade_id) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE venue_fills ADD FOREIGN KEY (entity_id, id)
    REFERENCES position_events (entity_id, venue_fill_id) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE position_events ADD FOREIGN KEY (entity_id, id)
    REFERENCES hedge_tasks (entity_id, position_id) DEFERRABLE INITIALLY DEFERRED;

CREATE TRIGGER customer_trade_immutable BEFORE UPDATE OR DELETE ON customer_trades
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER venue_fill_immutable BEFORE UPDATE OR DELETE ON venue_fills
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER position_immutable BEFORE UPDATE OR DELETE ON position_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
LOCK TABLE customer_trades, hedge_tasks, venue_orders, venue_fills, position_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM customer_trades) OR EXISTS (SELECT FROM hedge_tasks)
        OR EXISTS (SELECT FROM venue_orders) OR EXISTS (SELECT FROM venue_fills)
        OR EXISTS (SELECT FROM position_events) THEN
        RAISE EXCEPTION 'refusing to drop execution history' USING ERRCODE = 'LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE customer_trades, hedge_tasks, venue_orders, venue_fills, position_events;
DROP FUNCTION guard_venue_order(), require_venue_total();

-- +goose Up
-- Conversion between the two currencies of a wallet. A quote fixes the customer,
-- the direction, both amounts and where its price came from. An order uses one
-- quote, one journal and one risk event, all in the same transaction. The event
-- joins the position of the trading desk, but no institutional trade, credit
-- hold or obligation. Prices carry their source, version and time. No column
-- has a default price, spread or fee.

-- What the customer gives (paid) or gets. BUY means that the customer buys the
-- first currency of the pair.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_asset(pair text, side text, paid boolean) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT split_part(pair, '/', CASE WHEN (side = 'BUY') = paid THEN 2 ELSE 1 END);
$$;
-- +goose StatementEnd

-- The smallest amount of each currency.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_unit(asset text) RETURNS numeric LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE asset WHEN 'USD' THEN 0.01 WHEN 'USDT' THEN 0.000001 END;
$$;
-- +goose StatementEnd

CREATE TABLE wallet_convert_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    pair text NOT NULL CHECK (pair = 'USDT/USD'),
    side text NOT NULL CHECK (side IN ('BUY', 'SELL')),
    version bigint NOT NULL CHECK (version > 0),
    pricing_mode text NOT NULL CHECK (pricing_mode IN ('ANCHORED_FIXED', 'LIVE_HEDGE')),
    spread_rate numeric NOT NULL CHECK (valid_magnitude(spread_rate) AND scale(spread_rate) <= 8 AND spread_rate < 1),
    fee_rate numeric NOT NULL CHECK (valid_magnitude(fee_rate) AND scale(fee_rate) <= 8 AND fee_rate < 1),
    -- In the currency that the customer gives.
    min_from numeric NOT NULL CONSTRAINT wallet_convert_policies_min_from_amount
        CHECK (valid_wallet_amount(wallet_convert_asset(pair, side, true), min_from) AND min_from > 0),
    max_from numeric NOT NULL CONSTRAINT wallet_convert_policies_max_from_amount
        CHECK (valid_wallet_amount(wallet_convert_asset(pair, side, true), max_from)),
    quote_ttl_ms integer NOT NULL CHECK (quote_ttl_ms BETWEEN 1000 AND 60000),
    price_max_age_ms integer NOT NULL CHECK (price_max_age_ms BETWEEN 1000 AND 300000),
    -- What the desk may hold because of this direction, in the first currency. A
    -- customer who buys leaves it short, one who sells leaves it long. From this
    -- share of the limit on it raises an alarm.
    inventory_limit numeric NOT NULL CONSTRAINT wallet_convert_policies_inventory_limit_amount
        CHECK (valid_wallet_amount(split_part(pair, '/', 1), inventory_limit) AND inventory_limit > 0),
    warn_rate numeric NOT NULL CHECK (valid_magnitude(warn_rate) AND scale(warn_rate) <= 4 AND warn_rate > 0 AND warn_rate <= 1),
    enabled boolean NOT NULL,
    changed_by text NOT NULL CHECK (changed_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reason text NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 500),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, pair, side, version),
    CONSTRAINT wallet_convert_policy_range CHECK (min_from <= max_from)
);

-- Whoever accepts under a version holds this shared, and the next version takes
-- it alone. So it waits for what was accepted, and nothing is accepted after it.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_policy_lock() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended(concat_ws(' ', NEW.entity_id, NEW.pair, NEW.side), 42));
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_convert_policies_clock BEFORE INSERT ON wallet_convert_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_convert_policies_lock BEFORE INSERT ON wallet_convert_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_convert_policy_lock();
CREATE TRIGGER wallet_convert_policies_version BEFORE INSERT ON wallet_convert_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'pair', 'side');
CREATE TRIGGER wallet_convert_policies_facts BEFORE UPDATE OR DELETE ON wallet_convert_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The terms are still the current ones, and trading was not stopped since. The
-- stop is read and not locked, like everywhere else, so nobody delays it.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_open(org text, market text, way text, terms bigint, halt bigint) RETURNS wallet_convert_policies LANGUAGE plpgsql AS $$
DECLARE
    rule wallet_convert_policies%ROWTYPE;
BEGIN
    PERFORM pg_advisory_xact_lock_shared(hashtextextended(concat_ws(' ', org, market, way), 42));
    SELECT * INTO rule FROM wallet_convert_policies p WHERE p.entity_id = org AND p.pair = market AND p.side = way ORDER BY p.version DESC LIMIT 1;
    IF rule.version IS DISTINCT FROM terms OR NOT rule.enabled THEN
        RAISE EXCEPTION 'these terms were replaced or closed' USING ERRCODE = 'LP013';
    END IF;
    IF halt IS DISTINCT FROM (SELECT CASE WHEN NOT c.halted THEN c.revision END FROM execution_controls c
        WHERE c.entity_id = org ORDER BY c.revision DESC LIMIT 1) THEN
        RAISE EXCEPTION 'trading is stopped or was stopped since' USING ERRCODE = 'LP013';
    END IF;
    RETURN rule;
END;
$$;
-- +goose StatementEnd

CREATE TABLE wallet_convert_quotes (
    entity_id text NOT NULL,
    quote_id text NOT NULL CHECK (quote_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    pair text NOT NULL,
    side text NOT NULL,
    policy_version bigint NOT NULL,
    halt_version bigint NOT NULL,
    -- Where the price comes from, which one it was, and when it was true there.
    price_source text NOT NULL CHECK (price_source ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    price_version text NOT NULL CHECK (price_version ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    price_observed_at timestamptz NOT NULL,
    reference_price numeric NOT NULL CHECK (valid_magnitude(reference_price) AND scale(reference_price) <= 10),
    -- With the spread. Second currency for one of the first. The terms allow
    -- exactly one value for it.
    rate numeric NOT NULL CHECK (rate > 0),
    from_amount numeric NOT NULL CONSTRAINT wallet_convert_quotes_from_amount_amount
        CHECK (valid_wallet_amount(wallet_convert_asset(pair, side, true), from_amount)),
    fee_amount numeric NOT NULL CONSTRAINT wallet_convert_quotes_fee_amount_amount
        CHECK (valid_wallet_amount(wallet_convert_asset(pair, side, false), fee_amount)),
    to_amount numeric NOT NULL CONSTRAINT wallet_convert_quotes_to_amount_amount
        CHECK (valid_wallet_amount(wallet_convert_asset(pair, side, false), to_amount) AND to_amount > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    consumed_by text,
    PRIMARY KEY (entity_id, quote_id),
    -- What an order repeats from its quote.
    UNIQUE (entity_id, quote_id, wallet_account_id, pair, side, from_amount, fee_amount, to_amount),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    FOREIGN KEY (entity_id, pair, side, policy_version) REFERENCES wallet_convert_policies (entity_id, pair, side, version),
    FOREIGN KEY (entity_id, halt_version) REFERENCES execution_controls (entity_id, revision),
    CONSTRAINT wallet_quote_price_time CHECK (price_observed_at < created_at + interval '1 second'),
    -- Rounded down to the smallest unit, in favour of the platform.
    CONSTRAINT wallet_quote_rounding CHECK (CASE side
        WHEN 'BUY' THEN (to_amount + fee_amount) * rate <= from_amount
            AND (to_amount + fee_amount + wallet_convert_unit(wallet_convert_asset(pair, side, false))) * rate > from_amount
        ELSE to_amount + fee_amount <= from_amount * rate
            AND to_amount + fee_amount + wallet_convert_unit(wallet_convert_asset(pair, side, false)) > from_amount * rate END)
);

-- The caller computes the amounts and the policy decides whether they are right.
-- The fee is rounded up. A quote never outlives its price.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_quote_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    rule wallet_convert_policies%ROWTYPE := wallet_convert_open(NEW.entity_id, NEW.pair, NEW.side, NEW.policy_version, NEW.halt_version);
    share numeric := (NEW.to_amount + NEW.fee_amount) * rule.fee_rate;
BEGIN
    IF NEW.from_amount NOT BETWEEN rule.min_from AND rule.max_from THEN
        RAISE EXCEPTION 'the amount is outside the limits' USING ERRCODE = 'LP014';
    END IF;
    IF NEW.rate <> NEW.reference_price * (1 + CASE NEW.side WHEN 'BUY' THEN rule.spread_rate ELSE -rule.spread_rate END) THEN
        RAISE EXCEPTION 'the terms give another rate' USING ERRCODE = 'LP014';
    END IF;
    IF NEW.fee_amount < share OR NEW.fee_amount - wallet_convert_unit(wallet_convert_asset(NEW.pair, NEW.side, false)) >= share THEN
        RAISE EXCEPTION 'the terms give another fee' USING ERRCODE = 'LP014';
    END IF;
    NEW.expires_at := least(clock_timestamp() + rule.quote_ttl_ms * interval '1 millisecond',
        NEW.price_observed_at + rule.price_max_age_ms * interval '1 millisecond');
    IF NEW.expires_at <= clock_timestamp() THEN
        RAISE EXCEPTION 'the price is too old' USING ERRCODE = 'LP015';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_convert_quotes_clock BEFORE INSERT ON wallet_convert_quotes
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_convert_quotes_columns BEFORE UPDATE OR DELETE ON wallet_convert_quotes
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('consumed_by');
CREATE TRIGGER wallet_convert_quotes_guard BEFORE INSERT ON wallet_convert_quotes
    FOR EACH ROW EXECUTE FUNCTION wallet_convert_quote_guard();
CREATE TRIGGER wallet_convert_quotes_once_consumed_by BEFORE UPDATE OF consumed_by ON wallet_convert_quotes
    FOR EACH ROW WHEN (OLD.consumed_by IS NOT NULL) EXECUTE FUNCTION wallet_once();

CREATE TABLE wallet_convert_orders (
    entity_id text NOT NULL,
    order_id text NOT NULL CHECK (order_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    client_order_id text NOT NULL CHECK (client_order_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Keyed digest of the whole request. The same number with other content is a
    -- conflict and never a second order.
    intent_hmac bytea NOT NULL CHECK (octet_length(intent_hmac) = 32),
    intent_hmac_key_version integer NOT NULL CHECK (intent_hmac_key_version > 0),
    quote_id text NOT NULL,
    pair text NOT NULL,
    side text NOT NULL,
    from_amount numeric NOT NULL,
    fee_amount numeric NOT NULL,
    to_amount numeric NOT NULL,
    journal_id bigint NOT NULL,
    risk_event_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, order_id),
    CONSTRAINT wallet_convert_request UNIQUE (entity_id, wallet_account_id, client_order_id),
    UNIQUE (entity_id, quote_id, order_id),
    -- The same customer, direction and amounts as the quote.
    CONSTRAINT wallet_convert_quoted FOREIGN KEY (entity_id, quote_id, wallet_account_id, pair, side, from_amount, fee_amount, to_amount)
        REFERENCES wallet_convert_quotes (entity_id, quote_id, wallet_account_id, pair, side, from_amount, fee_amount, to_amount),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    FOREIGN KEY (entity_id, risk_event_id) REFERENCES risk_events (entity_id, id)
);
ALTER TABLE wallet_convert_quotes ADD CONSTRAINT wallet_quote_consumer FOREIGN KEY (entity_id, quote_id, consumed_by)
    REFERENCES wallet_convert_orders (entity_id, quote_id, order_id);

-- Whether a customer who still owes something may convert is not decided, so it
-- is refused.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_order_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    quote wallet_convert_quotes%ROWTYPE;
BEGIN
    SELECT * INTO quote FROM wallet_convert_quotes q WHERE q.entity_id = NEW.entity_id AND q.quote_id = NEW.quote_id;
    IF quote.consumed_by IS NOT NULL THEN
        RAISE EXCEPTION 'this quote was already used' USING ERRCODE = 'LP013';
    END IF;
    PERFORM wallet_no_recovery(NEW.entity_id, NEW.wallet_account_id);
    IF NOT EXISTS (SELECT FROM wallet_accounts a WHERE a.entity_id = NEW.entity_id AND a.wallet_account_id = NEW.wallet_account_id AND a.status = 'ACTIVE') THEN
        RAISE EXCEPTION 'the account is not open for conversions' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_convert_consume() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE wallet_convert_quotes q SET consumed_by = NEW.order_id WHERE q.entity_id = NEW.entity_id AND q.quote_id = NEW.quote_id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- At commit the terms, the stop and the clock are looked at last, after the
-- balances and every other lock that this transaction had to wait for. The
-- journal and the leg say exactly what the order says. The desk takes what the
-- customer gives and gives what the customer gets, with spread and fee inside.
-- The gross of the bought currency leaves the inventory, and the fee of it is
-- revenue. An event has at most one leg on an instrument.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_settled() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    paid text := wallet_convert_asset(NEW.pair, NEW.side, true);
    got text := wallet_convert_asset(NEW.pair, NEW.side, false);
    quote wallet_convert_quotes%ROWTYPE;
    lines integer;
    alike integer;
    rule wallet_convert_policies%ROWTYPE;
BEGIN
    PERFORM FROM journals j WHERE j.entity_id = NEW.entity_id AND j.id = NEW.journal_id AND j.event_kind = 'WALLET_CONVERT' AND j.reference = NEW.order_id
        AND j.line_count = (SELECT count(*) FROM entries e WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.journal_id);
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the journal belongs to another event or record or is still being written' USING ERRCODE = 'LP014';
    END IF;
    SELECT count(*), count(*) FILTER (WHERE (x.account, x.owner_key, x.currency, x.side, x.total) IN (
        ('CLIENT:wallet_available', NEW.wallet_account_id, paid, 'D', NEW.from_amount),
        ('CLIENT:wallet_available', NEW.wallet_account_id, got, 'C', NEW.to_amount),
        ('TRADING:wallet_inventory', NEW.entity_id, paid, 'C', NEW.from_amount),
        ('TRADING:wallet_inventory', NEW.entity_id, got, 'D', NEW.to_amount + NEW.fee_amount),
        ('FEE:convert_fee_revenue', NEW.entity_id, got, 'C', NEW.fee_amount))) INTO lines, alike
    FROM (SELECT a.category || ':' || a.subaccount AS account, a.owner_key, e.currency, e.side, sum(e.amount) AS total
        FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
        WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.journal_id GROUP BY 1, 2, 3, 4) x;
    IF lines <> alike OR lines <> (CASE WHEN NEW.fee_amount = 0 THEN 4 ELSE 5 END) THEN
        RAISE EXCEPTION 'the journal moved another amount, another customer or another account' USING ERRCODE = 'LP014';
    END IF;
    SELECT * INTO STRICT quote FROM wallet_convert_quotes q WHERE q.entity_id = NEW.entity_id AND q.quote_id = NEW.quote_id;
    PERFORM FROM risk_events e WHERE e.entity_id = NEW.entity_id AND e.id = NEW.risk_event_id AND e.kind = 'WALLET' AND e.reference = NEW.order_id;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the risk event belongs to another record' USING ERRCODE = 'LP014';
    END IF;
    IF (SELECT bool_and(l.instrument = NEW.pair AND l.fee = 0
            AND l.quantity = CASE NEW.side WHEN 'BUY' THEN -NEW.to_amount ELSE NEW.from_amount END
            AND l.counter_value = CASE NEW.side WHEN 'BUY' THEN NEW.from_amount ELSE -NEW.to_amount END
            AND l.price = quote.rate
            AND l.revision <= (SELECT p.revision FROM position_heads p WHERE p.entity_id = l.entity_id AND p.instrument = l.instrument))
        FROM risk_legs l WHERE l.entity_id = NEW.entity_id AND l.event_id = NEW.risk_event_id) IS NOT TRUE THEN
        RAISE EXCEPTION 'the position took another movement' USING ERRCODE = 'LP014';
    END IF;
    rule := wallet_convert_open(quote.entity_id, quote.pair, quote.side, quote.policy_version, quote.halt_version);
    -- The leg has locked the position, so no other conversion can slip in between.
    -- One that brings the position back is never refused.
    IF (SELECT CASE NEW.side WHEN 'BUY' THEN -p.net ELSE p.net END FROM position_heads p
        WHERE p.entity_id = NEW.entity_id AND p.instrument = NEW.pair) > rule.inventory_limit THEN
        RAISE EXCEPTION 'the desk would hold more than these terms allow' USING ERRCODE = 'LP013', CONSTRAINT = 'wallet_convert_limit';
    END IF;
    IF quote.expires_at <= clock_timestamp() THEN
        RAISE EXCEPTION 'this quote has expired' USING ERRCODE = 'LP015';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_convert_orders_clock BEFORE INSERT ON wallet_convert_orders
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
-- No column is called ''. Nothing but the key of its digest may change.
CREATE TRIGGER wallet_convert_orders_columns BEFORE UPDATE OR DELETE ON wallet_convert_orders
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('');
CREATE TRIGGER wallet_convert_orders_guard BEFORE INSERT ON wallet_convert_orders
    FOR EACH ROW EXECUTE FUNCTION wallet_convert_order_guard();
CREATE TRIGGER wallet_convert_orders_consume AFTER INSERT ON wallet_convert_orders
    FOR EACH ROW EXECUTE FUNCTION wallet_convert_consume();
CREATE CONSTRAINT TRIGGER wallet_convert_orders_settled AFTER INSERT ON wallet_convert_orders
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_convert_settled();

-- How much of its own limit the conversion desk uses: 0 below the alarm, 1 from
-- the alarm on, 2 at the limit, and -1 for a position that no terms cover. The
-- terms are those of the direction that led here, also when they are closed.
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_usage(org text, OUT net numeric, OUT inventory_limit numeric, OUT warn_rate numeric, OUT state integer) LANGUAGE sql STABLE AS $$
    SELECT p.net, t.inventory_limit, t.warn_rate, CASE WHEN p.net = 0 THEN 0 WHEN t.inventory_limit IS NULL THEN -1
        WHEN abs(p.net) >= t.inventory_limit THEN 2 WHEN abs(p.net) >= t.inventory_limit * t.warn_rate THEN 1 ELSE 0 END
    FROM (SELECT coalesce((SELECT h.net FROM position_heads h WHERE h.entity_id = org AND h.instrument = 'USDT/USD'), 0) AS net) p
    LEFT JOIN LATERAL (SELECT c.inventory_limit, c.warn_rate FROM wallet_convert_policies c WHERE c.entity_id = org AND c.pair = 'USDT/USD'
        AND c.side = CASE WHEN p.net < 0 THEN 'BUY' ELSE 'SELL' END ORDER BY c.version DESC LIMIT 1) t ON true;
$$;
-- +goose StatementEnd

-- What the institutions and the conversions hold together, in US dollars at the
-- worst live price. The limits of the two are separate, so this is the only sum
-- of both. NULL means that a position has no price right now. It is not zero.
-- +goose StatementBegin
CREATE FUNCTION wallet_total_exposure(org text) RETURNS numeric LANGUAGE sql STABLE AS $$
    WITH moment AS (SELECT (extract(epoch FROM statement_timestamp()) * 1000000)::bigint AS us),
    books AS (
        SELECT h.pair, (b.levels #>> '{Bids,0,Price}')::numeric AS bid, (b.levels #>> '{Asks,0,Price}')::numeric AS ask,
            CASE WHEN (b.levels #>> '{Peg,Until}')::bigint > m.us THEN (b.levels #>> '{Peg,Bid}')::numeric END AS low,
            CASE WHEN (b.levels #>> '{Peg,Until}')::bigint > m.us THEN (b.levels #>> '{Peg,Ask}')::numeric END AS high
        FROM moment m CROSS JOIN market_heads h JOIN market_books b USING (venue, pair, generation, sequence_no)
        WHERE h.active AND h.captured_us > m.us - 5000000 AND b.levels ->> 'Origin' IN ('binance', 'bitstamp', 'kraken', 'testnet')),
    held AS (
        SELECT p.instrument, abs(p.net) * CASE WHEN p.instrument LIKE 'USD/%' THEN 1 ELSE (
            SELECT max(CASE WHEN p.instrument = 'USDT/USD' THEN CASE WHEN p.net > 0 THEN k.low ELSE k.high END
                WHEN p.instrument LIKE '%/USDT' THEN CASE WHEN p.net > 0 THEN k.bid * k.low ELSE k.ask * k.high END
                WHEN p.instrument LIKE '%/USD' THEN CASE WHEN p.net > 0 THEN k.bid ELSE k.ask END END)
            FROM books k WHERE p.instrument IN ('USDT/USD', k.pair)) END AS value
        FROM position_heads p WHERE p.entity_id = org AND p.net <> 0)
    SELECT CASE WHEN count(*) = count(value) THEN coalesce(sum(value), 0) END FROM held;
$$;
-- +goose StatementEnd

-- Neither the money nor the position moves without an order.
ALTER TABLE risk_events DROP CONSTRAINT risk_events_kind_check,
    ADD CONSTRAINT risk_events_kind_check CHECK (kind IN ('CLIENT', 'VENUE', 'WALLET'));
CREATE INDEX wallet_convert_orders_journal ON wallet_convert_orders (entity_id, journal_id);
CREATE INDEX wallet_convert_orders_event ON wallet_convert_orders (entity_id, risk_event_id);
-- +goose StatementBegin
CREATE FUNCTION wallet_convert_ordered() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM wallet_convert_orders o WHERE o.entity_id = NEW.entity_id
        AND (CASE TG_TABLE_NAME WHEN 'journals' THEN o.journal_id ELSE o.risk_event_id END) = NEW.id) THEN
        RAISE EXCEPTION 'a conversion in % needs its order', TG_TABLE_NAME USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER wallet_convert_journal AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.event_kind = 'WALLET_CONVERT') EXECUTE FUNCTION wallet_convert_ordered();
CREATE CONSTRAINT TRIGGER wallet_convert_event AFTER INSERT ON risk_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind = 'WALLET') EXECUTE FUNCTION wallet_convert_ordered();

-- RECON-01 rebuilds the position from all three sources, the wallet's from its
-- orders and not from the event. RECON-05 compares the institutional desks, so
-- what the wallet contributed comes off first. An instrument that only the
-- wallet moved has no institutional desk to compare. recon_spot_net starts from
-- that reduced figure, so its own totals of CLIENT and VENUE legs still agree.
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ($q$    FROM fills f JOIN ex o ON f.order_id=o.id
 ),
 source_totals$q$, $q$    FROM fills f JOIN ex o ON f.order_id=o.id
  UNION ALL SELECT w.pair,CASE w.side WHEN 'BUY' THEN -w.to_amount ELSE w.from_amount END,'W'||w.order_id
    FROM wallet_convert_orders w WHERE w.entity_id=org
 ),
 source_totals$q$),
        ($q$FROM pos p LEFT JOIN trading t ON$q$,
         $q$FROM (SELECT h.instrument,h.net-coalesce(w.net,0) AS net FROM pos h LEFT JOIN (
         SELECT l.instrument,sum(l.quantity) FILTER (WHERE e.kind='WALLET') AS net,bool_and(e.kind='WALLET') AS alone
         FROM risk_legs l JOIN events e ON e.id=l.event_id WHERE l.entity_id=org GROUP BY l.instrument) w USING(instrument)
       WHERE w.alone IS NOT TRUE) p LEFT JOIN trading t ON$q$)
    ) AS v(old_text, new_text) LOOP
        body := pg_get_functiondef('recon_material(text,jsonb)'::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of recon_material' USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd

-- Names in these functions mean the tables here, never a temporary one of the
-- caller. Trigger functions are not for direct use.
-- +goose StatementBegin
DO $$
DECLARE
    f record;
BEGIN
    FOR f IN SELECT p.oid::regprocedure AS name, p.prorettype = 'trigger'::regtype AS fires FROM pg_proc p
        WHERE p.pronamespace = current_schema()::regnamespace AND p.proname ~ '^wallet_' AND p.proconfig IS NULL LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path = pg_catalog, %I, pg_temp', f.name, current_schema());
        IF f.fires THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', f.name);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The older schema has no place for these facts. Every journal and event of a
-- conversion has its order, so the tables tell.
LOCK TABLE wallet_convert_policies, wallet_convert_quotes, wallet_convert_orders, risk_events, journals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_convert_policies', 'wallet_convert_quotes', 'wallet_convert_orders'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live conversions in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ($q$
  UNION ALL SELECT w.pair,CASE w.side WHEN 'BUY' THEN -w.to_amount ELSE w.from_amount END,'W'||w.order_id
    FROM wallet_convert_orders w WHERE w.entity_id=org$q$, ''),
        ($q$FROM (SELECT h.instrument,h.net-coalesce(w.net,0) AS net FROM pos h LEFT JOIN (
         SELECT l.instrument,sum(l.quantity) FILTER (WHERE e.kind='WALLET') AS net,bool_and(e.kind='WALLET') AS alone
         FROM risk_legs l JOIN events e ON e.id=l.event_id WHERE l.entity_id=org GROUP BY l.instrument) w USING(instrument)
       WHERE w.alone IS NOT TRUE) p LEFT JOIN trading t ON$q$, $q$FROM pos p LEFT JOIN trading t ON$q$)
    ) AS v(old_text, new_text) LOOP
        body := pg_get_functiondef('recon_material(text,jsonb)'::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of recon_material' USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd
DROP TRIGGER wallet_convert_journal ON journals;
DROP TRIGGER wallet_convert_event ON risk_events;
ALTER TABLE risk_events DROP CONSTRAINT risk_events_kind_check,
    ADD CONSTRAINT risk_events_kind_check CHECK (kind IN ('CLIENT', 'VENUE'));
ALTER TABLE wallet_convert_quotes DROP CONSTRAINT wallet_quote_consumer;
DROP FUNCTION wallet_total_exposure(text), wallet_convert_usage(text);
DROP TABLE wallet_convert_orders, wallet_convert_quotes;
DROP FUNCTION wallet_convert_open(text, text, text, bigint, bigint);
DROP TABLE wallet_convert_policies;
DROP FUNCTION wallet_convert_policy_lock(), wallet_convert_quote_guard(), wallet_convert_order_guard(), wallet_convert_consume(),
    wallet_convert_settled(), wallet_convert_ordered(), wallet_convert_unit(text), wallet_convert_asset(text, text, boolean);

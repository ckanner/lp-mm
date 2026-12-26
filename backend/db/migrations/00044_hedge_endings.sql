-- +goose Up
-- One row for every hedge that ended short of its quantity. It stops new
-- business until an operator confirms that end. The receipt of the operator is
-- the proof, this row only says whether it still counts, so that admission
-- reads one small index however many orders there have been.
CREATE TABLE hedge_endings (
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    command_id bigint REFERENCES ops_commands(id),
    PRIMARY KEY(entity_id,order_id),
    FOREIGN KEY(entity_id,order_id) REFERENCES hedge_dispatches(entity_id,order_id)
);
CREATE INDEX hedge_endings_open ON hedge_endings(entity_id,order_id) WHERE command_id IS NULL;
CREATE TRIGGER hedge_ending_identity BEFORE UPDATE OF entity_id,order_id OR DELETE ON hedge_endings
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
LOCK TABLE risk_books,venue_orders,hedge_reports,hedge_withdrawals IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO hedge_endings(entity_id,order_id)
 SELECT entity_id,id FROM venue_orders WHERE plan_id IS NOT NULL AND state IN ('CANCELED','REJECTED');

-- +goose StatementBegin
CREATE FUNCTION open_hedge_ending() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO hedge_endings(entity_id,order_id) VALUES(NEW.entity_id,NEW.id) ON CONFLICT DO NOTHING;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_ending_open AFTER UPDATE OF state ON venue_orders
    FOR EACH ROW WHEN (NEW.plan_id IS NOT NULL AND NEW.state IN ('CANCELED','REJECTED'))
    EXECUTE FUNCTION open_hedge_ending();

-- A report that only repeats the known facts leaves a confirmation alone.
-- Anything else takes it back, whatever the report turns out to mean.
-- +goose StatementBegin
CREATE FUNCTION reopen_hedge_ending() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE hedge_endings SET command_id=NULL
     WHERE entity_id=NEW.entity_id AND order_id=NEW.order_id AND command_id IS NOT NULL;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_ending_reopen AFTER INSERT ON hedge_reports
    FOR EACH ROW WHEN (NEW.outcome<>'DUPLICATE') EXECUTE FUNCTION reopen_hedge_ending();

-- An answer that does not fit the known end, but that nobody disputes, asks for
-- another look. The original number is read again until the venue repeats that
-- end, or disputes it: then no lookup can settle the order and a person must.
-- The time and the attempt stay, or a lookup that is still on its way would
-- lose its lease.
-- +goose StatementBegin
CREATE FUNCTION look_again() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE hedge_recovery_queue q SET closed=NEW.outcome<>'VERIFY',manual=q.manual AND NEW.outcome='VERIFY'
     FROM hedge_endings e WHERE e.entity_id=NEW.entity_id AND e.order_id=NEW.order_id
       AND q.entity_id=e.entity_id AND q.order_id=e.order_id AND q.closed=(NEW.outcome='VERIFY');
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_ending_look AFTER INSERT ON hedge_reports
    FOR EACH ROW WHEN (NEW.outcome IN ('DUPLICATE','ALERT') OR NEW.outcome='VERIFY' AND NOT NEW.review) EXECUTE FUNCTION look_again();

-- Nobody can mark an end as confirmed without the immutable receipt that
-- names this order and the report that is still its latest news.
-- +goose StatementBegin
CREATE FUNCTION require_hedge_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS(
        SELECT FROM ops_commands c JOIN ops_receipts a ON (a.entity_id,a.command_id)=(c.entity_id,c.id)
        WHERE c.entity_id=NEW.entity_id AND c.id=NEW.command_id AND c.action='HEDGE_RESUME'
          AND a.receipt#>>'{audit,resourceId}'='H-'||NEW.order_id
          AND NOT EXISTS(SELECT FROM hedge_reports n WHERE n.entity_id=NEW.entity_id AND n.order_id=NEW.order_id
            AND n.outcome<>'DUPLICATE' AND n.id>=(a.receipt#>>'{audit,version}')::bigint)
    ) THEN
        RAISE EXCEPTION 'hedge end without a current confirmation' USING ERRCODE='LP022';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER hedge_ending_proof AFTER INSERT OR UPDATE ON hedge_endings
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.command_id IS NOT NULL)
    EXECUTE FUNCTION require_hedge_confirmation();

-- A venue can report more fills after it has reported the end of an order. They
-- are booked only as more of the same order. The report that proves them is
-- required when the transaction commits, as for every other fill.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_venue_order() RETURNS trigger LANGUAGE plpgsql AS $$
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
        IF NEW.plan_id IS NOT NULL AND OLD.state IN ('CANCELED','REJECTED') AND NEW.state IN ('CANCELED','FILLED')
            AND OLD.sending_at=NEW.sending_at AND OLD.filled<NEW.filled
            AND (OLD.external_id IS NULL OR OLD.external_id=NEW.external_id) THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'invalid venue order transition' USING ERRCODE = 'LP003';
END;
$$;
-- +goose StatementEnd
-- How often a hedge may be withdrawn unsent in a row, and for how long, before
-- new business stops. Every entity with a book has a row from here on, those of
-- today and those to come. Without a row the first withdrawal stops business.
CREATE TABLE hedge_stall_limits (
    entity_id text PRIMARY KEY CHECK(entity_id<>''),
    withdrawals bigint NOT NULL DEFAULT 5 CHECK(withdrawals>0),
    wait_us bigint NOT NULL DEFAULT 120000000 CHECK(wait_us>0)
);
-- +goose StatementBegin
CREATE FUNCTION limit_hedge_stalls() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO hedge_stall_limits(entity_id) VALUES(NEW.entity_id) ON CONFLICT DO NOTHING;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_stall_limit AFTER INSERT ON risk_books
    FOR EACH ROW EXECUTE FUNCTION limit_hedge_stalls();
INSERT INTO hedge_stall_limits(entity_id) SELECT entity_id FROM risk_books;
CREATE TABLE hedge_stalls (
    entity_id text NOT NULL,
    instrument text NOT NULL,
    withdrawn bigint NOT NULL CHECK(withdrawn>=0),
    since_us bigint NOT NULL,
    PRIMARY KEY(entity_id,instrument),
    CHECK((withdrawn=0)=(since_us=0))
);
CREATE VIEW hedge_stalled AS
 SELECT s.entity_id,s.instrument,s.withdrawn,s.since_us FROM hedge_stalls s LEFT JOIN hedge_stall_limits l USING(entity_id)
 WHERE s.withdrawn>=coalesce(l.withdrawals,1)
  OR s.withdrawn>0 AND s.since_us+l.wait_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint;

-- +goose StatementBegin
CREATE FUNCTION count_hedge_stall() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO hedge_stalls AS s (entity_id,instrument,withdrawn,since_us)
     SELECT p.entity_id,p.instrument,1,(extract(epoch FROM NEW.withdrawn_at)*1000000)::bigint
     FROM hedge_plans p WHERE p.entity_id=NEW.entity_id AND p.id=NEW.plan_id
    ON CONFLICT(entity_id,instrument) DO UPDATE SET withdrawn=s.withdrawn+1,
     since_us=CASE WHEN s.withdrawn=0 THEN excluded.since_us ELSE s.since_us END;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_stall_count AFTER INSERT ON hedge_withdrawals
    FOR EACH ROW EXECUTE FUNCTION count_hedge_stall();

-- One hedge on its way out ends the series.
-- +goose StatementBegin
CREATE FUNCTION clear_sent_stall() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE hedge_stalls s SET withdrawn=0,since_us=0 FROM hedge_plans p
     WHERE p.entity_id=NEW.entity_id AND p.id=NEW.plan_id
       AND s.entity_id=p.entity_id AND s.instrument=p.instrument AND s.withdrawn>0;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_stall_sent AFTER INSERT ON hedge_dispatches
    FOR EACH ROW EXECUTE FUNCTION clear_sent_stall();

-- So does a position that no longer needs a hedge. Nothing would be sent for
-- it, and business would otherwise stay closed for good.
-- +goose StatementBegin
CREATE FUNCTION clear_idle_stall() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE hedge_stalls SET withdrawn=0,since_us=0
     WHERE entity_id=NEW.entity_id AND instrument=NEW.instrument AND withdrawn>0;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hedge_stall_idle AFTER INSERT ON risk_actions
    FOR EACH ROW WHEN (NEW.reason IN ('FLAT','IN_BAND','BELOW_MINIMUM')) EXECUTE FUNCTION clear_idle_stall();

-- What is held, in US dollars at the worst live price. "own" is what the limit
-- of the institutions covers, "total" adds the conversions of the wallet. The
-- risk page and the monitoring read both here, so they cannot disagree. NULL
-- means that a position has no price right now, and nothing held is zero. A pair
-- like USD/JPY holds dollars and needs no market. A book counts only as long as
-- its reader would accept it: five seconds for a public one, the time of its
-- policy for that of a broker, and never across the end of a session or a pause.
-- synthetic names the book of a test installation. A release has none.
-- +goose StatementBegin
CREATE FUNCTION total_exposure(org text, synthetic text DEFAULT '', OUT own numeric, OUT total numeric) LANGUAGE sql STABLE AS $$
    WITH moment AS (SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS us),
    books AS (
        SELECT h.pair,(b.levels#>>'{Bids,0,Price}')::numeric AS bid,(b.levels#>>'{Asks,0,Price}')::numeric AS ask,
            CASE WHEN (b.levels#>>'{Peg,Until}')::bigint>m.us THEN (b.levels#>>'{Peg,Bid}')::numeric END AS low,
            CASE WHEN (b.levels#>>'{Peg,Until}')::bigint>m.us THEN (b.levels#>>'{Peg,Ask}')::numeric END AS high
        FROM moment m CROSS JOIN market_heads h JOIN market_books b USING(venue,pair,generation,sequence_no)
        JOIN market_source_versions v USING(venue,pair,revision)
        CROSS JOIN LATERAL (SELECT b.levels->>'Origin' AS name,b.levels->>'Origin' IN ('binance','bitstamp','kraken','testnet') AS public) o
        WHERE h.active AND (o.public OR o.name IN ('fix',nullif(synthetic,'')))
          AND h.captured_us>m.us-least((v.definition->>'TTL')::bigint/1000,CASE WHEN o.public THEN 5000000 END)
          AND ((v.definition#>>'{Hours,Always}')::boolean OR EXISTS(
            SELECT FROM jsonb_array_elements(nullif(v.definition#>'{Hours,Sessions}','null')) w
            WHERE (w->>'Start')::bigint<=h.opened_us AND m.us<(w->>'End')::bigint))
          AND NOT EXISTS(SELECT FROM jsonb_array_elements(nullif(v.definition->'Pauses','null')) w
            WHERE (w->>'Start')::bigint<=m.us AND h.opened_us<(w->>'End')::bigint)),
    held AS (
        -- Rounded up to the 18 places of every amount.
        SELECT p.instrument<>'USDT/USD' AS mine,ceil(abs(p.net)*CASE WHEN p.instrument LIKE 'USD/%' THEN 1 ELSE (
            SELECT max(CASE WHEN p.instrument='USDT/USD' THEN CASE WHEN p.net>0 THEN k.low ELSE k.high END
                WHEN p.instrument LIKE '%/USDT' THEN CASE WHEN p.net>0 THEN k.bid*k.low ELSE k.ask*k.high END
                WHEN p.instrument LIKE '%/USD' THEN CASE WHEN p.net>0 THEN k.bid ELSE k.ask END END)
            FROM books k WHERE p.instrument IN ('USDT/USD',k.pair)) END*1000000000000000000)*0.000000000000000001 AS value
        FROM positions p WHERE p.entity_id=org AND p.net<>0)
    SELECT CASE WHEN count(*) FILTER (WHERE mine)=count(value) FILTER (WHERE mine) THEN trim_scale(coalesce(sum(value) FILTER (WHERE mine),0)) END,
        CASE WHEN count(*)=count(value) THEN trim_scale(coalesce(sum(value),0)) END FROM held;
$$;
-- +goose StatementEnd
-- Names in it mean the tables here, never a temporary one of the caller.
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION total_exposure(text,text) SET search_path = pg_catalog, %I, pg_temp',current_schema());
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE hedge_endings,hedge_stalls IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM hedge_endings) OR EXISTS(SELECT FROM hedge_stalls) THEN
        RAISE EXCEPTION 'refusing to forget unconfirmed hedges' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER hedge_stall_idle ON risk_actions;
DROP TRIGGER hedge_stall_sent ON hedge_dispatches;
DROP TRIGGER hedge_stall_count ON hedge_withdrawals;
DROP TRIGGER hedge_stall_limit ON risk_books;
DROP TRIGGER hedge_ending_look ON hedge_reports;
DROP TRIGGER hedge_ending_reopen ON hedge_reports;
DROP TRIGGER hedge_ending_open ON venue_orders;
DROP VIEW hedge_stalled;
DROP TABLE hedge_stalls,hedge_stall_limits,hedge_endings;
DROP FUNCTION total_exposure(text,text),clear_idle_stall(),clear_sent_stall(),count_hedge_stall(),limit_hedge_stalls(),
 require_hedge_confirmation(),look_again(),reopen_hedge_ending(),open_hedge_ending();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_venue_order() RETURNS trigger LANGUAGE plpgsql AS $$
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

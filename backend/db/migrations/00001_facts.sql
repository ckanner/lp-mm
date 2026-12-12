-- +goose Up
-- The deployment role owns these objects. The runtime role must not own tables
-- or hold DDL/TRUNCATE rights. Account and capacity setup are separate operations.
-- Keep numeric unconstrained: numeric(38,18) would round an over-scale input.
-- +goose StatementBegin
CREATE FUNCTION valid_magnitude(n numeric) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT n >= 0 AND n < 'Infinity'::numeric AND scale(n) <= 18
       AND length(replace(n::text, '.', '')) <= 38;
$$;
-- +goose StatementEnd

CREATE TABLE capacity_usage (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    institution_id text NOT NULL CHECK (institution_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    currency text NOT NULL CHECK (currency ~ '^[A-Z][A-Z0-9]{1,11}$'),
    ceiling numeric NOT NULL CHECK (valid_magnitude(ceiling)),
    used numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(used)),
    UNIQUE (entity_id, institution_id),
    UNIQUE (entity_id, institution_id, currency)
    -- A downgrade can leave used > ceiling. It must never erase existing usage.
);

CREATE TABLE capacity_holds (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    currency text NOT NULL,
    amount numeric NOT NULL CHECK (valid_magnitude(amount) AND amount > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (entity_id, id),
    UNIQUE (entity_id, institution_id, reference),
    FOREIGN KEY (entity_id, institution_id, currency)
        REFERENCES capacity_usage (entity_id, institution_id, currency)
);

CREATE TABLE ledger_accounts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    account_key text NOT NULL CHECK (account_key ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    category text NOT NULL CHECK (category IN (
        'VENUE', 'CLIENT', 'TRADING', 'FEE', 'EQUITY', 'BANK', 'BROKER', 'MARGIN')),
    owner_key text NOT NULL CHECK (btrim(owner_key) <> ''),
    subaccount text NOT NULL CHECK (btrim(subaccount) <> ''),
    currency text NOT NULL CHECK (currency ~ '^[A-Z][A-Z0-9]{1,11}$'),
    balance numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(abs(balance))),
    UNIQUE (entity_id, account_key, currency),
    UNIQUE (entity_id, category, owner_key, subaccount, currency)
);

CREATE TABLE journals (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    event_kind text NOT NULL CHECK (event_kind ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    purpose text NOT NULL CHECK (purpose ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    content_hash bytea NOT NULL CHECK (octet_length(content_hash) = 32),
    line_count integer NOT NULL CHECK (line_count >= 2),
    reverses_journal_id bigint,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (entity_id, id),
    UNIQUE (entity_id, id, line_count),
    UNIQUE (entity_id, event_kind, reference, purpose),
    CHECK ((event_kind = 'REVERSAL') = (reverses_journal_id IS NOT NULL)),
    CHECK (reverses_journal_id IS NULL OR (reverses_journal_id <> id AND purpose = 'reverse')),
    FOREIGN KEY (entity_id, reverses_journal_id) REFERENCES journals (entity_id, id)
);

CREATE UNIQUE INDEX journal_one_reversal ON journals (entity_id, reverses_journal_id)
    WHERE reverses_journal_id IS NOT NULL;

CREATE TABLE entries (
    entity_id text NOT NULL,
    journal_id bigint NOT NULL,
    line_count integer NOT NULL,
    line_no integer NOT NULL CHECK (line_no BETWEEN 1 AND line_count),
    account_key text NOT NULL,
    currency text NOT NULL,
    side text NOT NULL CHECK (side IN ('D', 'C')),
    amount numeric NOT NULL CHECK (valid_magnitude(amount) AND amount > 0),
    PRIMARY KEY (entity_id, journal_id, line_no),
    -- All line numbers must be filled before commit. The fixed bound prevents
    -- extending a posted journal with an extra balanced pair of lines.
    FOREIGN KEY (entity_id, journal_id, line_count) REFERENCES journals (entity_id, id, line_count),
    FOREIGN KEY (entity_id, account_key, currency) REFERENCES ledger_accounts (entity_id, account_key, currency)
);
CREATE INDEX entries_by_account ON entries (entity_id, account_key, currency, journal_id);

CREATE TABLE audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    actor text NOT NULL CHECK (actor ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    hold_id bigint,
    journal_id bigint,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (num_nonnulls(hold_id, journal_id) = 1),
    UNIQUE (entity_id, hold_id),
    UNIQUE (entity_id, journal_id),
    FOREIGN KEY (entity_id, hold_id) REFERENCES capacity_holds (entity_id, id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id)
);

-- +goose StatementBegin
CREATE FUNCTION reject_fact_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'posted facts are append-only' USING ERRCODE = 'LP003';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hold_immutable BEFORE UPDATE OR DELETE ON capacity_holds
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER journal_immutable BEFORE UPDATE OR DELETE ON journals
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER entry_immutable BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER audit_immutable BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- AFTER INSERT runs only for the winner of the unique claim. PostgreSQL
-- rechecks this predicate on the lock holder's committed row.
-- +goose StatementBegin
CREATE FUNCTION charge_hold() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE capacity_usage SET used = trim_scale(used + NEW.amount)
    WHERE entity_id = NEW.entity_id AND institution_id = NEW.institution_id
      AND currency = NEW.currency AND used + NEW.amount <= ceiling;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'capacity unavailable' USING ERRCODE = 'LP001';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER on_hold AFTER INSERT ON capacity_holds
    FOR EACH ROW EXECUTE FUNCTION charge_hold();

-- +goose StatementBegin
CREATE FUNCTION require_hold_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM audit_events WHERE entity_id = NEW.entity_id AND hold_id = NEW.id) THEN
        RAISE EXCEPTION 'missing hold audit' USING ERRCODE = 'LP004';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER hold_audited AFTER INSERT ON capacity_holds
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_hold_audit();

-- +goose StatementBegin
CREATE FUNCTION check_and_post_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    delta record;
BEGIN
    IF NOT EXISTS (SELECT FROM audit_events WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) THEN
        RAISE EXCEPTION 'missing journal audit' USING ERRCODE = 'LP004';
    END IF;
    IF (SELECT count(*) FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) <> NEW.line_count
       OR EXISTS (
           SELECT FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
           GROUP BY currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END) <> 0
       ) THEN
        RAISE EXCEPTION 'missing or unbalanced entries' USING ERRCODE = 'LP002';
    END IF;
    IF NEW.reverses_journal_id IS NOT NULL THEN
        IF NOT EXISTS (
            SELECT FROM journals WHERE entity_id = NEW.entity_id AND id = NEW.reverses_journal_id
              AND reverses_journal_id IS NULL AND line_count = NEW.line_count
        ) OR EXISTS (
            SELECT FROM entries e WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.id
              AND NOT EXISTS (
                SELECT FROM entries src WHERE src.entity_id = e.entity_id AND src.journal_id = NEW.reverses_journal_id
                  AND src.line_no = e.line_no AND src.account_key = e.account_key
                  AND src.currency = e.currency AND src.side <> e.side AND src.amount = e.amount
              )
        ) THEN
            RAISE EXCEPTION 'invalid reversal' USING ERRCODE = 'LP005';
        END IF;
    END IF;
    -- Lock by the complete key in a stable order; debits are positive.
    FOR delta IN
        SELECT account_key, currency, sum(CASE side WHEN 'D' THEN amount ELSE -amount END) AS change
        FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
        GROUP BY account_key, currency ORDER BY account_key, currency
    LOOP
        UPDATE ledger_accounts SET balance = trim_scale(balance + delta.change)
        WHERE entity_id = NEW.entity_id AND account_key = delta.account_key AND currency = delta.currency;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'account disappeared' USING ERRCODE = 'LP006';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER journal_balanced AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_and_post_journal();

-- +goose Down
-- Never erase committed facts on a schema rollback; restore/forward-fix instead.
LOCK TABLE capacity_usage, capacity_holds, ledger_accounts, journals, entries, audit_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM capacity_usage) OR EXISTS (SELECT FROM ledger_accounts)
        OR EXISTS (SELECT FROM capacity_holds) OR EXISTS (SELECT FROM journals)
        OR EXISTS (SELECT FROM entries) OR EXISTS (SELECT FROM audit_events) THEN
        RAISE EXCEPTION 'refusing to drop nonempty financial schema' USING ERRCODE = 'LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE audit_events, entries, journals, capacity_holds, ledger_accounts, capacity_usage;
DROP FUNCTION check_and_post_journal(), require_hold_audit(), charge_hold(), reject_fact_mutation(), valid_magnitude(numeric);

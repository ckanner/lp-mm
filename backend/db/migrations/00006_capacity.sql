-- +goose Up
-- One authoritative wall clock for the final adjudication and day bucket.
-- Only the schema owner may define functions.
-- +goose StatementBegin
CREATE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$
    SELECT pg_catalog.clock_timestamp();
$$;
-- +goose StatementEnd

-- Bind the denomination once, regardless of whether the global rule or
-- the first institution arrives first (including concurrent setup).
CREATE TABLE budget_currencies (
    entity_id text PRIMARY KEY,
    currency text NOT NULL CHECK(currency IN ('USD','EUR','JPY','GBP','SGD','HKD','CAD','AUD','CHF'))
);
CREATE TRIGGER budget_currency_immutable BEFORE UPDATE OR DELETE ON budget_currencies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Empty institution denotes the entity-wide rule. An empty asset on an
-- institution denotes the single shared policy across all its instruments.
CREATE TABLE budget_heads (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    institution_id text NOT NULL CHECK (institution_id='' OR institution_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    asset text NOT NULL CHECK (asset='' OR (institution_id<>'' AND asset ~ '^[A-Z][A-Z0-9]{1,11}$')),
    revision bigint NOT NULL CHECK (revision>0),
    actor text NOT NULL,
    policy jsonb NOT NULL CHECK (jsonb_typeof(policy)='object'),
    net_qty numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(abs(net_qty)) AND (asset<>'' OR net_qty=0)),
    PRIMARY KEY (entity_id,institution_id,asset)
);

CREATE TABLE budget_versions (
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    asset text NOT NULL,
    revision bigint NOT NULL,
    actor text NOT NULL,
    policy jsonb NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(entity_id,institution_id,asset,revision),
    FOREIGN KEY(entity_id,institution_id,asset) REFERENCES budget_heads(entity_id,institution_id,asset)
);
CREATE TRIGGER budget_version_immutable BEFORE UPDATE OR DELETE ON budget_versions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION save_budget_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.asset='' THEN
        INSERT INTO budget_currencies(entity_id,currency)
            VALUES(NEW.entity_id,NEW.policy->>'Currency')
            ON CONFLICT DO NOTHING;
        IF NOT EXISTS (SELECT FROM budget_currencies WHERE entity_id=NEW.entity_id
                         AND currency=NEW.policy->>'Currency') THEN
            RAISE EXCEPTION 'inconsistent risk currency' USING ERRCODE='LP005';
        END IF;
    END IF;
    INSERT INTO budget_versions(entity_id,institution_id,asset,revision,actor,policy)
        VALUES(NEW.entity_id,NEW.institution_id,NEW.asset,NEW.revision,NEW.actor,NEW.policy);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER version_budget AFTER INSERT OR UPDATE OF revision,actor,policy ON budget_heads
    FOR EACH ROW EXECUTE FUNCTION save_budget_version();

-- Only T18/T60, under the same institution lock, may add a verified lot or
-- change the frozen and applied amounts. Principal comes from a posted journal,
-- never from the policy editor. Reversed receipts are excluded on read.
CREATE TABLE deposit_lots (
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    journal_id bigint NOT NULL,
    line_no integer NOT NULL,
    frozen numeric NOT NULL DEFAULT 0 CHECK(valid_magnitude(frozen)),
    paid numeric NOT NULL DEFAULT 0 CHECK(valid_magnitude(paid)),
    PRIMARY KEY(entity_id,journal_id),
    FOREIGN KEY(entity_id,institution_id) REFERENCES capacity_usage(entity_id,institution_id),
    FOREIGN KEY(entity_id,journal_id,line_no) REFERENCES entries(entity_id,journal_id,line_no)
);
CREATE INDEX deposits_by_owner ON deposit_lots(entity_id,institution_id,journal_id);

-- Every writer of eligible collateral, including a generic journal reversal,
-- must acquire the same locks as admission. A new lot and a reversal of its
-- original receipt serialize even when neither can yet see the other's row.
-- +goose StatementBegin
CREATE FUNCTION lock_collateral(e text, owner_id text, invalidate boolean) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    prepaid boolean;
BEGIN
    SELECT policy->>'Mode'='DEPOSIT' INTO prepaid FROM budget_heads
        WHERE entity_id=e AND institution_id=owner_id AND asset='' FOR UPDATE;
    -- A previously derived ceiling is no longer evidence. The next revaluation
    -- or admission computes it from the locked facts. No prior hold is removed.
    IF invalidate AND prepaid THEN
        UPDATE capacity_usage SET ceiling=0 WHERE entity_id=e AND institution_id=owner_id;
    ELSE
        PERFORM 1 FROM capacity_usage WHERE entity_id=e AND institution_id=owner_id FOR UPDATE;
    END IF;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION guard_deposit_lot() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    principal numeric;
BEGIN
    IF TG_OP='DELETE' OR (TG_OP='UPDATE' AND
       (NEW.entity_id,NEW.institution_id,NEW.journal_id,NEW.line_no)
       IS DISTINCT FROM (OLD.entity_id,OLD.institution_id,OLD.journal_id,OLD.line_no)) THEN
        RAISE EXCEPTION 'immutable deposit identity' USING ERRCODE='LP003';
    END IF;
    SELECT e.amount INTO principal FROM journals j
        JOIN entries e ON (j.entity_id,j.id)=(e.entity_id,e.journal_id)
        JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(e.entity_id,e.account_key,e.currency)
        WHERE j.entity_id=NEW.entity_id AND j.id=NEW.journal_id AND e.line_no=NEW.line_no
          AND j.event_kind='DEPOSIT' AND j.purpose='verified' AND e.side='C'
          AND a.category='MARGIN' AND a.owner_key=NEW.institution_id
        FOR NO KEY UPDATE OF j;
    IF NOT FOUND OR NEW.paid+NEW.frozen>principal OR
       (TG_OP='INSERT' AND EXISTS (SELECT FROM journals WHERE entity_id=NEW.entity_id
                              AND reverses_journal_id=NEW.journal_id)) THEN
        RAISE EXCEPTION 'invalid deposit allocation' USING ERRCODE='LP005';
    END IF;
    PERFORM lock_collateral(NEW.entity_id,NEW.institution_id,true);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER deposit_lot_changes BEFORE INSERT OR UPDATE OR DELETE ON deposit_lots
    FOR EACH ROW EXECUTE FUNCTION guard_deposit_lot();

-- +goose StatementBegin
CREATE FUNCTION serialize_deposit_reversal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner_id text;
BEGIN
    PERFORM 1 FROM journals WHERE entity_id=NEW.entity_id AND id=NEW.reverses_journal_id
        AND event_kind='DEPOSIT' AND purpose='verified' FOR NO KEY UPDATE;
    IF FOUND THEN
        SELECT institution_id INTO owner_id FROM deposit_lots
            WHERE entity_id=NEW.entity_id AND journal_id=NEW.reverses_journal_id;
        IF FOUND THEN
            -- Lock before claiming a unique reversal. Only a successful
            -- INSERT may invalidate a ceiling; ON CONFLICT is a read-only replay.
            PERFORM lock_collateral(NEW.entity_id,owner_id,TG_WHEN='AFTER');
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER lock_before_reversal BEFORE INSERT ON journals
    FOR EACH ROW WHEN (NEW.reverses_journal_id IS NOT NULL) EXECUTE FUNCTION serialize_deposit_reversal();
CREATE TRIGGER reverse_collateral AFTER INSERT ON journals
    FOR EACH ROW WHEN (NEW.reverses_journal_id IS NOT NULL) EXECUTE FUNCTION serialize_deposit_reversal();

CREATE TABLE daily_limits (
    entity_id text NOT NULL,
    business_day date NOT NULL,
    consumed numeric NOT NULL CHECK(valid_magnitude(consumed) AND consumed>0),
    PRIMARY KEY(entity_id,business_day)
);
-- This reservation is an internal part of the caller's order transaction.
-- A rejection rolls back even the claim. A commit cannot omit its decision.
CREATE TABLE budget_claims (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    client_order_id text NOT NULL,
    UNIQUE(entity_id,institution_id,client_order_id),
    UNIQUE(entity_id,institution_id,id)
);
CREATE TABLE budget_decisions (
    id bigint PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    asset text NOT NULL,
    business_day date NOT NULL,
    hold_id bigint NOT NULL,
    valued_at timestamptz NOT NULL,
    signed_quantity numeric NOT NULL CHECK(valid_magnitude(abs(signed_quantity)) AND signed_quantity<>0),
    notional numeric NOT NULL CHECK(valid_magnitude(notional) AND notional>0),
    evidence jsonb NOT NULL CHECK(jsonb_typeof(evidence)='object'),
    UNIQUE(entity_id,hold_id),
    FOREIGN KEY(entity_id,institution_id,id) REFERENCES budget_claims(entity_id,institution_id,id),
    FOREIGN KEY(entity_id,business_day) REFERENCES daily_limits(entity_id,business_day),
    FOREIGN KEY(entity_id,institution_id,asset) REFERENCES budget_heads(entity_id,institution_id,asset),
    FOREIGN KEY(entity_id,hold_id) REFERENCES capacity_holds(entity_id,id)
);
ALTER TABLE budget_claims ADD CONSTRAINT budget_must_complete
    FOREIGN KEY(id) REFERENCES budget_decisions(id) DEFERRABLE INITIALLY DEFERRED;
CREATE TRIGGER budget_claim_immutable BEFORE UPDATE OR DELETE ON budget_claims
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER budget_decision_immutable BEFORE UPDATE OR DELETE ON budget_decisions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Once a policy is active, the earlier single-leg demonstration must not
-- create an unpriced reservation without a full budget decision.
-- +goose StatementBegin
CREATE FUNCTION check_admission_hold() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM budget_heads WHERE entity_id=NEW.entity_id
               AND institution_id=NEW.institution_id AND asset='')
       AND NOT EXISTS (SELECT FROM budget_decisions WHERE entity_id=NEW.entity_id
               AND institution_id=NEW.institution_id AND hold_id=NEW.id AND notional=NEW.amount) THEN
        RAISE EXCEPTION 'missing locked budget decision' USING ERRCODE='LP001';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER managed_hold AFTER INSERT ON capacity_holds DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_admission_hold();

-- +goose Down
LOCK TABLE budget_currencies,budget_heads,deposit_lots,daily_limits,budget_claims,budget_decisions IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS(SELECT FROM budget_heads) OR EXISTS(SELECT FROM deposit_lots)
       OR EXISTS(SELECT FROM daily_limits) OR EXISTS(SELECT FROM budget_claims) THEN
        RAISE EXCEPTION 'refusing to remove live budget history' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER managed_hold ON capacity_holds;
DROP FUNCTION check_admission_hold();
DROP TRIGGER lock_before_reversal ON journals;
DROP TRIGGER reverse_collateral ON journals;
DROP FUNCTION serialize_deposit_reversal();
DROP TRIGGER deposit_lot_changes ON deposit_lots;
DROP FUNCTION guard_deposit_lot();
DROP FUNCTION lock_collateral(text,text,boolean);
ALTER TABLE budget_claims DROP CONSTRAINT budget_must_complete;
DROP TABLE budget_decisions,budget_claims,daily_limits,deposit_lots,budget_versions,budget_heads,budget_currencies;
DROP FUNCTION save_budget_version();
DROP FUNCTION budget_now();

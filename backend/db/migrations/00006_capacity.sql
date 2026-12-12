-- +goose Up
-- One authoritative wall clock for the final adjudication and day bucket.
-- Only the schema owner may define functions.
-- +goose StatementBegin
CREATE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$
    SELECT pg_catalog.clock_timestamp();
$$;
-- +goose StatementEnd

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
LOCK TABLE budget_heads,deposit_lots,daily_limits,budget_claims,budget_decisions IN ACCESS EXCLUSIVE MODE;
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
ALTER TABLE budget_claims DROP CONSTRAINT budget_must_complete;
DROP TABLE budget_decisions,budget_claims,daily_limits,deposit_lots,budget_versions,budget_heads;
DROP FUNCTION save_budget_version();
DROP FUNCTION budget_now();

-- +goose Up
-- Only verified evidence is posted. Operations are aliases for the external
-- account/statement/detail identity and cannot claim it for a second purpose.
CREATE TABLE cash_evidence (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    operation_id text NOT NULL,
    actor text NOT NULL,
    kind text NOT NULL CHECK(kind IN ('DEPOSIT','RECEIPT','DELIVERY','CAPITAL_IN','CAPITAL_OUT','TOP_UP','EXCHANGE','BROKER_IN','BROKER_OUT')),
    statement_id text NOT NULL,
    detail_id text NOT NULL,
    observed_us bigint NOT NULL CHECK(observed_us>0 AND observed_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint),
    account_key text NOT NULL,
    counter_key text NOT NULL CHECK(counter_key<>account_key),
    currency text NOT NULL,
    amount numeric NOT NULL CHECK(amount>0 AND valid_magnitude(amount)),
    journal_id bigint NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((institution_id<>'')=(kind IN ('DEPOSIT','RECEIPT','DELIVERY'))),
    UNIQUE(entity_id,id),
    UNIQUE(entity_id,institution_id,id),
    UNIQUE(entity_id,operation_id),
    UNIQUE(entity_id,account_key,statement_id,detail_id),
    UNIQUE(entity_id,journal_id),
    FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id),
    FOREIGN KEY(entity_id,account_key,currency) REFERENCES ledger_accounts(entity_id,account_key,currency),
    FOREIGN KEY(entity_id,counter_key,currency) REFERENCES ledger_accounts(entity_id,account_key,currency)
);
CREATE TRIGGER cash_evidence_immutable BEFORE UPDATE OR DELETE ON cash_evidence
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE cash_corrections (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    evidence_id bigint NOT NULL,
    journal_id bigint NOT NULL,
    operation_id text NOT NULL,
    actor text NOT NULL,
    reason text NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE(entity_id,evidence_id),
    UNIQUE(entity_id,operation_id),
    UNIQUE(entity_id,journal_id),
    FOREIGN KEY(entity_id,institution_id,evidence_id) REFERENCES cash_evidence(entity_id,institution_id,id),
    FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id)
);
CREATE TRIGGER cash_correction_immutable BEFORE UPDATE OR DELETE ON cash_corrections
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE deposit_freezes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    institution_id text NOT NULL,
    evidence_id bigint NOT NULL,
    operation_id text NOT NULL,
    actor text NOT NULL,
    delta numeric NOT NULL CHECK(delta<>0 AND valid_magnitude(abs(delta))),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE(entity_id,operation_id),
    FOREIGN KEY(entity_id,institution_id,evidence_id) REFERENCES cash_evidence(entity_id,institution_id,id)
);
CREATE TRIGGER deposit_freeze_immutable BEFORE UPDATE OR DELETE ON deposit_freezes
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Generic journal reversal must not detach an asset movement from its
-- proof, collateral valuation and subsequent allocation corrections.
-- +goose StatementBegin
CREATE FUNCTION require_cash_correction() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
       SELECT FROM cash_evidence e WHERE e.entity_id=NEW.entity_id AND e.journal_id=NEW.reverses_journal_id
         AND NOT EXISTS (SELECT FROM cash_corrections c WHERE c.entity_id=e.entity_id
                        AND c.evidence_id=e.id AND c.journal_id=NEW.id)
    ) THEN RAISE EXCEPTION 'cash correction missing' USING ERRCODE='LP005'; END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER require_cash_correction AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.reverses_journal_id IS NOT NULL)
    EXECUTE FUNCTION require_cash_correction();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE cash_evidence,cash_corrections,deposit_freezes IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM cash_evidence) THEN
       RAISE EXCEPTION 'refusing to erase cash evidence' USING ERRCODE='LP007';
    END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER require_cash_correction ON journals;
DROP FUNCTION require_cash_correction();
DROP TABLE deposit_freezes,cash_corrections,cash_evidence;

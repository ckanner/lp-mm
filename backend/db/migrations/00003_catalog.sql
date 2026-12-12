-- +goose Up
-- A customer switch is a new version, not a mutable entitlement on past orders.
-- Fiat approval is entity-wide. Its absence disables that currency.
CREATE TABLE instrument_versions (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    institution_id text NOT NULL CHECK (institution_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    pair text NOT NULL CHECK (pair ~ '^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    definition jsonb NOT NULL CHECK (jsonb_typeof(definition) = 'object'),
    actor text NOT NULL CHECK (actor <> ''),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, institution_id, pair, revision)
);
CREATE TABLE fiat_versions (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    currency text NOT NULL CHECK (currency IN ('USD','EUR','GBP','JPY','CAD','CHF','AUD','HKD','SGD')),
    revision bigint NOT NULL CHECK (revision > 0),
    enabled boolean NOT NULL,
    actor text NOT NULL CHECK (actor <> ''),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, currency, revision)
);
CREATE TRIGGER instrument_immutable BEFORE UPDATE OR DELETE ON instrument_versions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER fiat_immutable BEFORE UPDATE OR DELETE ON fiat_versions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE instrument_versions, fiat_versions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM instrument_versions) OR EXISTS (SELECT FROM fiat_versions) THEN
        RAISE EXCEPTION 'refusing to drop nonempty catalog history' USING ERRCODE = 'LP007';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE instrument_versions, fiat_versions;

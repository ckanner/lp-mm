-- +goose Up
-- Settings are append-only. The market head is the sole current-session fence.
-- Retain only the latest complete book here. T10 records consumed inputs with
-- each immutable customer quote, independently of future feed replacement.
CREATE TABLE market_source_versions (
    venue text NOT NULL CHECK (venue <> ''),
    pair text NOT NULL CHECK (pair ~ '^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    definition jsonb NOT NULL CHECK (jsonb_typeof(definition)='object'),
    actor text NOT NULL CHECK (actor <> ''),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (venue, pair, revision)
);
CREATE TRIGGER source_immutable BEFORE UPDATE OR DELETE ON market_source_versions
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE market_heads (
    venue text NOT NULL,
    pair text NOT NULL,
    revision bigint NOT NULL,
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    active boolean NOT NULL DEFAULT false,
    opened_us bigint NOT NULL DEFAULT 0,
    sequence_no bigint NOT NULL DEFAULT 0 CHECK (sequence_no >= 0),
    captured_us bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (venue, pair),
    FOREIGN KEY (venue, pair, revision) REFERENCES market_source_versions (venue, pair, revision),
    CHECK (NOT active OR (generation > 0 AND opened_us > 0)),
    CHECK ((sequence_no=0 AND captured_us=0) OR
           (sequence_no>0 AND captured_us>=opened_us AND opened_us>0))
);
CREATE TABLE market_books (
    venue text NOT NULL,
    pair text NOT NULL,
    generation bigint NOT NULL CHECK (generation>0),
    sequence_no bigint NOT NULL CHECK (sequence_no>0),
    levels jsonb NOT NULL CHECK (jsonb_typeof(levels)='object'),
    PRIMARY KEY (venue, pair),
    FOREIGN KEY (venue, pair) REFERENCES market_heads (venue, pair)
);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE market_source_versions, market_heads, market_books IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT FROM market_source_versions) THEN
        RAISE EXCEPTION 'refusing to drop nonempty market history' USING ERRCODE = 'LP007';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE market_books, market_heads, market_source_versions;

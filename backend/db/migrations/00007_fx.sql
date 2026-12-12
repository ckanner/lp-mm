-- +goose Up
-- T35 local, receive-only market-data sessions. One FIX session per pair in
-- this profile. C2 must confirm actual session scope before using a broker.
CREATE TABLE fx_receive_heads (
    venue text NOT NULL,
    pair text NOT NULL,
    sender text NOT NULL CHECK (sender <> ''),
    target text NOT NULL CHECK (target <> '' AND sender <> target),
    generation bigint NOT NULL CHECK (generation > 0),
    next_in bigint NOT NULL DEFAULT 1 CHECK (next_in > 0),
    logged_on boolean NOT NULL DEFAULT false,
    PRIMARY KEY (venue, pair),
    UNIQUE (venue,sender,target),
    FOREIGN KEY (venue,pair) REFERENCES market_heads (venue,pair)
);

-- Preserve the verified sequence transition, never raw frames or credentials.
CREATE TABLE fx_receive_events (
    venue text NOT NULL,
    pair text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    sequence_no bigint NOT NULL CHECK (sequence_no>0),
    kind text NOT NULL CHECK (kind IN ('A','0','4','W','5')),
    next_in bigint NOT NULL,
    sent_us bigint NOT NULL CHECK (sent_us>0),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (CASE WHEN kind='4' THEN next_in>sequence_no+1 ELSE next_in=sequence_no+1 END),
    PRIMARY KEY (venue,pair,sequence_no),
    FOREIGN KEY (venue,pair) REFERENCES fx_receive_heads (venue,pair)
);
CREATE TRIGGER fx_event_immutable BEFORE UPDATE OR DELETE ON fx_receive_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Once a stream is bound to FIX, a generic spot publisher cannot bypass
-- sequence continuity or a failed rebind by calling PublishBook directly.
-- +goose StatementBegin
CREATE FUNCTION require_fx_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM fx_receive_heads f
               WHERE (f.venue,f.pair)=(NEW.venue,NEW.pair))
       AND NOT EXISTS (SELECT FROM fx_receive_events e
                       WHERE (e.venue,e.pair,e.generation,e.sequence_no,e.kind)=
                             (NEW.venue,NEW.pair,NEW.generation,NEW.sequence_no,'W')) THEN
        RAISE EXCEPTION 'missing FX market receipt' USING ERRCODE='LP035';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER fx_receipt_required BEFORE INSERT OR UPDATE ON market_books
    FOR EACH ROW EXECUTE FUNCTION require_fx_receipt();

-- +goose Down
LOCK TABLE fx_receive_heads, fx_receive_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS(SELECT FROM fx_receive_heads) OR EXISTS(SELECT FROM fx_receive_events) THEN
        RAISE EXCEPTION 'refusing to drop FX reception history' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER fx_receipt_required ON market_books;
DROP FUNCTION require_fx_receipt();
DROP TABLE fx_receive_events, fx_receive_heads;

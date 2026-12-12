-- +goose Up
-- Only normalized local sample data. No raw responses, credentials or
-- production transaction instructions. Each source owns its own chain.
CREATE TABLE statement_pages (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, venue text NOT NULL, venue_account text NOT NULL,
 profile text NOT NULL CHECK(profile IN ('BINANCE_SAMPLE','BITSTAMP_SAMPLE','KRAKEN_SAMPLE','BROKER_SAMPLE')),
 proof text NOT NULL, actor text NOT NULL, seq bigint NOT NULL CHECK(seq>0),
 previous text NOT NULL, page_cursor text NOT NULL, amends text NOT NULL,
 cut_id bigint NOT NULL, cut_us bigint NOT NULL, observed_us bigint NOT NULL,
 complete boolean NOT NULL, items jsonb NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(cut_us>0 AND observed_us>=cut_us AND page_cursor<>'' AND page_cursor<>previous),
 CHECK((seq=1)=(previous='') AND (amends='' OR complete)),
 CHECK(jsonb_typeof(items)='array' AND jsonb_array_length(items) BETWEEN 1 AND 1000),
 FOREIGN KEY(entity_id,cut_id) REFERENCES recon_cuts(entity_id,id),
 UNIQUE(entity_id,venue,venue_account,seq),
 UNIQUE(entity_id,venue,venue_account,page_cursor)
);
CREATE INDEX statement_cut ON statement_pages(entity_id,venue,venue_account,cut_id,seq DESC);
CREATE TRIGGER statement_page_immutable BEFORE UPDATE OR DELETE ON statement_pages FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Reject cursor gaps, overwrites and cross-account chains even on concurrent
-- first import. A completed cut is reopened only by an explicit amendment.
-- +goose StatementBegin
CREATE FUNCTION validate_statement_page() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 head statement_pages%ROWTYPE;
 base statement_pages%ROWTYPE;
BEGIN
 IF NEW.observed_us>(extract(epoch FROM clock_timestamp())*1000000)::bigint OR
    NOT EXISTS(SELECT FROM recon_cuts c WHERE c.entity_id=NEW.entity_id AND c.id=NEW.cut_id AND c.captured_us=NEW.cut_us) THEN
    RAISE EXCEPTION 'statement cutoff mismatch' USING ERRCODE='LP005';
 END IF;
 SELECT * INTO head FROM statement_pages
   WHERE entity_id=NEW.entity_id AND venue=NEW.venue AND venue_account=NEW.venue_account AND seq<NEW.seq
   ORDER BY seq DESC LIMIT 1;
 IF coalesce(head.seq,0)+1<>NEW.seq OR coalesce(head.page_cursor,'')<>NEW.previous OR
    head.profile<>NEW.profile OR head.observed_us>NEW.observed_us OR
    NOT head.complete AND head.cut_id<>NEW.cut_id THEN
    RAISE EXCEPTION 'statement predecessor mismatch' USING ERRCODE='LP005';
 END IF;
 SELECT * INTO base FROM statement_pages
   WHERE entity_id=NEW.entity_id AND venue=NEW.venue AND venue_account=NEW.venue_account AND seq<NEW.seq AND cut_id=NEW.cut_id
   ORDER BY seq DESC LIMIT 1;
 IF coalesce(CASE WHEN base.complete THEN base.page_cursor END,'')<>NEW.amends THEN
    RAISE EXCEPTION 'missing amendment reference' USING ERRCODE='LP005';
 END IF;
 IF NEW.amends='' AND EXISTS(
   SELECT FROM statement_pages p CROSS JOIN LATERAL jsonb_array_elements(p.items) a
      JOIN jsonb_array_elements(NEW.items) b ON a-'Value'-'EffectiveUS'=b-'Value'-'EffectiveUS'
   WHERE p.entity_id=NEW.entity_id AND p.venue=NEW.venue AND p.venue_account=NEW.venue_account
     AND p.cut_id=NEW.cut_id AND p.seq<NEW.seq AND a<>b) THEN
    RAISE EXCEPTION 'conflicting overlapping page' USING ERRCODE='LP005';
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER statement_chain BEFORE INSERT ON statement_pages FOR EACH ROW EXECUTE FUNCTION validate_statement_page();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE statement_pages IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM statement_pages) THEN RAISE EXCEPTION 'statement evidence exists' USING ERRCODE='LP007'; END IF;
END $$;
-- +goose StatementEnd
DROP TABLE statement_pages;
DROP FUNCTION validate_statement_page();

-- +goose Up
-- Store only normalized authoritative observations supplied by a trusted
-- verifier. The operator-facing command contains a reference, never amounts.
CREATE TABLE external_proofs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    order_id bigint NOT NULL,
    proof_ref text NOT NULL CHECK(proof_ref<>''),
    verifier text NOT NULL CHECK(verifier<>''),
    observed_version bigint NOT NULL CHECK(observed_version>=0),
    verified_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    evidence jsonb NOT NULL CHECK(jsonb_typeof(evidence)='object'),
    UNIQUE(entity_id,proof_ref),
    FOREIGN KEY(entity_id,order_id) REFERENCES hedge_dispatches(entity_id,order_id)
);
CREATE INDEX external_proofs_by_order ON external_proofs(entity_id,order_id,id DESC);
CREATE TRIGGER external_proof_immutable BEFORE UPDATE OR DELETE ON external_proofs
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Trade IDs belong to one venue/account/instrument scope. Each confirmed
-- trade is explained by the first receipt that actually booked its volume.
CREATE VIEW external_fill_proofs AS
 SELECT f.entity_id,f.order_id,f.trade_id,r.evidence_ref
 FROM (SELECT entity_id,order_id,trade_id,
      sum(quantity) OVER(PARTITION BY entity_id,order_id ORDER BY id) AS cumulative
      FROM venue_fills) f
 JOIN LATERAL(SELECT a.evidence_ref FROM hedge_reports a
     WHERE a.entity_id=f.entity_id AND a.order_id=f.order_id AND a.outcome='APPLIED' AND a.booked>=f.cumulative
     ORDER BY a.id LIMIT 1) r ON TRUE;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE external_proofs IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM external_proofs) THEN
        RAISE EXCEPTION 'refusing to erase verified evidence' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP VIEW external_fill_proofs;
DROP TABLE external_proofs;

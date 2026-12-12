-- +goose Up
-- The verifier is a separate trusted importer, never an operator field.
-- Persist the exact approved event and independently index its physical key.
CREATE TABLE ops_cash_proofs(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, verifier text NOT NULL, event_id text NOT NULL,
 institution_id text NOT NULL, account_key text NOT NULL, counter_key text NOT NULL,
 asset_class text NOT NULL CHECK(asset_class IN ('BANK','VENUE')),
 statement_id text NOT NULL, detail_id text NOT NULL, proof text NOT NULL,
 observed_us bigint NOT NULL CHECK(observed_us>0 AND observed_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint),
 source jsonb NOT NULL CHECK(jsonb_typeof(source)='object' AND source->>'eventId'=event_id
    AND source->>'party'=institution_id AND source->>'account'=account_key
    AND source->>'statement'=statement_id AND source->>'line'=detail_id AND source->>'proof'=proof),
 UNIQUE(entity_id,event_id), UNIQUE(entity_id,proof), UNIQUE(entity_id,account_key,statement_id,detail_id)
);
CREATE INDEX ops_cash_parties ON ops_cash_proofs(entity_id,institution_id,event_id);
CREATE TABLE ops_correction_proofs(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, verifier text NOT NULL, proof text NOT NULL, original_id bigint NOT NULL,
 UNIQUE(entity_id,original_id), UNIQUE(entity_id,proof),
 FOREIGN KEY(entity_id,original_id) REFERENCES cash_evidence(entity_id,journal_id)
);
CREATE TRIGGER cash_proof_immutable BEFORE UPDATE OR DELETE ON ops_cash_proofs FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER correction_proof_immutable BEFORE UPDATE OR DELETE ON ops_correction_proofs FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE UNIQUE INDEX op_journal_ids ON ops_receipts(entity_id,((receipt->'journal'->>'id'))) WHERE receipt ? 'journal';

CREATE VIEW ops_cash_state AS
 SELECT p.*,coalesce(e.id,0)::bigint AS evidence,coalesce(e.journal_id,0)::bigint AS original,
 coalesce(c.journal_id,0)::bigint AS correction,coalesce(v.verifier,'') AS reviewer,coalesce(v.proof,'') AS reversal,
 CASE WHEN c.id IS NOT NULL THEN '0' ELSE trim_scale(e.amount-coalesce(l.frozen,0)-
     coalesce((SELECT sum(a.delta) FROM settlement_actions a WHERE a.entity_id=e.entity_id AND a.evidence_id=e.id),0))::text END AS remaining
 FROM ops_cash_proofs p
 LEFT JOIN cash_evidence e ON e.entity_id=p.entity_id AND e.account_key=p.account_key AND e.statement_id=p.statement_id AND e.detail_id=p.detail_id
  AND e.institution_id=p.institution_id AND e.observed_us=p.observed_us AND e.counter_key=p.counter_key
  AND e.kind=p.source->>'purpose' AND e.currency=p.source->>'asset' AND e.amount=(p.source->>'amount')::numeric
 LEFT JOIN ops_correction_proofs v ON v.entity_id=e.entity_id AND v.original_id=e.journal_id
 LEFT JOIN cash_corrections c ON c.entity_id=e.entity_id AND c.evidence_id=e.id
 LEFT JOIN deposit_lots l ON l.entity_id=e.entity_id AND l.journal_id=e.journal_id;
-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_cash_proofs,ops_correction_proofs IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_cash_proofs) OR EXISTS(SELECT FROM ops_correction_proofs) THEN
   RAISE EXCEPTION 'verified cash sources exist' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP VIEW ops_cash_state;
DROP INDEX op_journal_ids;
DROP TABLE ops_correction_proofs,ops_cash_proofs;

-- +goose Up
-- A proof imported before physical scope was explicit needs manual mapping.
-- Never derive a destination or a correction from time/amount alone.
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_movement_proofs,ops_cash_proofs,cash_evidence IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_movement_proofs) THEN
  RAISE EXCEPTION 'review historical payment proof scope' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd

CREATE TABLE ops_movement_correction_proofs(
 entity_id text NOT NULL,original_id bigint NOT NULL,proof text NOT NULL,verifier text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(entity_id,original_id), UNIQUE(entity_id,proof),
 FOREIGN KEY(entity_id,original_id) REFERENCES ops_movements(entity_id,journal_id)
);
CREATE TABLE ops_movement_reversals(
 entity_id text NOT NULL,original_id bigint NOT NULL,operation_id text NOT NULL,journal_id bigint NOT NULL,
 PRIMARY KEY(entity_id,original_id), UNIQUE(entity_id,operation_id), UNIQUE(entity_id,journal_id),
 FOREIGN KEY(entity_id,original_id) REFERENCES ops_movement_correction_proofs,
 FOREIGN KEY(entity_id,operation_id) REFERENCES ops_commands(entity_id,operation_id),
 FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id)
);
CREATE TRIGGER immutable_movement_authority BEFORE UPDATE OR DELETE ON ops_movement_correction_proofs
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER immutable_movement_reversal BEFORE UPDATE OR DELETE ON ops_movement_reversals
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- One external verification alias cannot authorize both an initial posting
-- and a correction. AFTER INSERT preserves exact replays of existing proofs.
CREATE TABLE ops_movement_proof_roles(
 entity_id text NOT NULL,proof text NOT NULL,role text NOT NULL CHECK(role IN ('PAYMENT','CORRECTION')),
 PRIMARY KEY(entity_id,proof)
);
CREATE TRIGGER immutable_movement_role BEFORE UPDATE OR DELETE ON ops_movement_proof_roles
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
-- +goose StatementBegin
CREATE FUNCTION claim_movement_role() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO ops_movement_proof_roles(entity_id,proof,role) VALUES(NEW.entity_id,NEW.proof,TG_ARGV[0]);
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER reserve_proof_for_payment AFTER INSERT ON ops_movement_proofs
 FOR EACH ROW EXECUTE FUNCTION claim_movement_role('PAYMENT');
CREATE TRIGGER reserve_proof_for_correction AFTER INSERT ON ops_movement_correction_proofs
 FOR EACH ROW EXECUTE FUNCTION claim_movement_role('CORRECTION');

ALTER TABLE ops_movement_proofs ADD COLUMN source_hash text NOT NULL CHECK(source_hash ~ '^[0-9a-f]{64}$'),
 ADD COLUMN original_key text NOT NULL CHECK(original_key ~ '^[0-9a-f]{64}$'),
 ADD COLUMN prior_journal bigint,
 ADD FOREIGN KEY(entity_id,prior_journal) REFERENCES ops_movement_reversals(entity_id,original_id);
-- Initial claims and authorized corrections are immutable. A replacement may
-- only supersede a reversed movement, and can never branch into two versions.
CREATE UNIQUE INDEX movement_identity ON ops_movement_proofs(entity_id,original_key,coalesce(prior_journal,0));

-- The legacy importer has no chain discriminator. Reserve its normalized
-- statement alias conservatively against all movement channels. A unique row
-- serializes old and new importers under concurrent submissions.
CREATE TABLE ops_payment_aliases(
 entity_id text NOT NULL,source_hash text NOT NULL,source_kind text NOT NULL CHECK(source_kind IN ('MOVEMENT','LEGACY')),
 PRIMARY KEY(entity_id,source_hash)
);
CREATE TRIGGER immutable_payment_alias BEFORE UPDATE OR DELETE ON ops_payment_aliases
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
-- +goose StatementBegin
CREATE FUNCTION payment_alias(ref text) RETURNS text LANGUAGE sql IMMUTABLE STRICT AS $$
 SELECT encode(sha256(convert_to(regexp_replace(lower(ref),'^0x',''),'UTF8')),'hex')
$$;
-- +goose StatementEnd
INSERT INTO ops_payment_aliases
 SELECT entity_id,payment_alias(statement_id),'LEGACY' FROM ops_cash_proofs
 UNION SELECT entity_id,payment_alias(statement_id),'LEGACY' FROM cash_evidence;
-- +goose StatementBegin
CREATE FUNCTION claim_payment_alias() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE fingerprint text; family text;
BEGIN
 IF TG_TABLE_NAME='ops_movement_proofs' THEN
  fingerprint:=NEW.source_hash;
  family:='MOVEMENT';
  IF NEW.prior_journal IS NOT NULL AND NOT EXISTS(
   SELECT FROM ops_movements m JOIN ops_movement_legs l USING(entity_id,operation_id)
   JOIN ops_movement_proofs p USING(entity_id,proof)
   WHERE m.entity_id=NEW.entity_id AND m.journal_id=NEW.prior_journal
    AND p.original_key=NEW.original_key AND p.occurred_us=NEW.occurred_us
    AND jsonb_array_length(p.body->'Legs')=jsonb_array_length(NEW.body->'Legs')
    AND p.source_hash=NEW.source_hash) THEN
    RAISE EXCEPTION 'wrong payment predecessor' USING ERRCODE='LP005';
  END IF;
 ELSE
  fingerprint:=payment_alias(NEW.statement_id);
  family:='LEGACY';
 END IF;
 INSERT INTO ops_payment_aliases VALUES(NEW.entity_id,fingerprint,family) ON CONFLICT DO NOTHING;
 IF NOT EXISTS(SELECT FROM ops_payment_aliases x WHERE x.entity_id=NEW.entity_id AND x.source_hash=fingerprint AND x.source_kind=family) THEN
  RAISE EXCEPTION 'payment already identified by another path' USING ERRCODE='LP005';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER bind_movement_alias BEFORE INSERT ON ops_movement_proofs FOR EACH ROW EXECUTE FUNCTION claim_payment_alias();
CREATE TRIGGER bind_proof_alias BEFORE INSERT ON ops_cash_proofs FOR EACH ROW EXECUTE FUNCTION claim_payment_alias();
CREATE TRIGGER bind_evidence_alias BEFORE INSERT ON cash_evidence FOR EACH ROW EXECUTE FUNCTION claim_payment_alias();

-- A trusted import is itself the durable queue item. Failure of an operator
-- attempt leaves the evidence pending without trusting the rejected request.
CREATE VIEW ops_pending_payments AS
 SELECT p.entity_id,p.proof,p.occurred_us,p.recorded_at FROM ops_movement_proofs p
 WHERE NOT EXISTS(SELECT FROM ops_movement_legs l WHERE l.entity_id=p.entity_id AND l.proof=p.proof);

-- Check proof, beneficiary and posting lineage in addition to the 00029
-- cardinality and balanced-entry constraints. No leg may be attached to a
-- customer trade or venue-fill journal.
-- +goose StatementBegin
CREATE FUNCTION check_registered_payment() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE all_valid boolean; source_groups integer; verified jsonb;
BEGIN
 SELECT bool_and(
   j.event_kind=NEW.kind AND c.action='CASH_REGISTER'
   AND p.body->>'Kind'=NEW.kind AND p.body->>'Party'=NEW.party
   AND p.body->>'Entity'=NEW.entity_id AND p.body->>'Verifier'=p.verifier
   AND (r.reveal_id IS NULL OR EXISTS(SELECT FROM registry_reveals d
      WHERE d.entity_id=r.entity_id AND d.reveal_id=r.reveal_id AND d.expires_at>clock_timestamp()))
   AND j.line_count=(CASE WHEN NEW.kind='EXCHANGE' THEN 4 ELSE 2 END)
       +(CASE WHEN jsonb_typeof(p.body->'Fee')='object' THEN 2 ELSE 0 END)
   AND EXISTS(SELECT FROM jsonb_array_elements(p.body->'Legs') e
     WHERE e->'Leg'->>'proof'=p.proof AND e->'Leg'->>'reference'=p.source_hash
      AND e->'Leg'->>'legId'=l.leg_id AND e->'Leg'->>'ledgerKey'=r.ledger_key
      AND e->'Leg'->>'externalId'=r.external_id AND e->'Leg'->>'externalVersion'=r.external_revision::text
      AND e->'Leg'->>'currency'=r.currency AND e->>'TargetRef'=r.target_ref
      AND e->'Leg'->>'channel'=r.channel AND e->'Leg'->>'network'=r.network
      AND e->'Leg'->>'recipientId'=coalesce(r.recipient_id,'')
      AND e->'Leg'->>'recipientVersion'=coalesce(nullif(r.recipient_revision,0)::text,'')
      AND e->'Leg'->>'amount'=(CASE WHEN r.direction='OUTBOUND' THEN '-' ELSE '' END)||r.amount_text)
   AND EXISTS(SELECT FROM entries a WHERE a.entity_id=j.entity_id AND a.journal_id=j.id
      AND a.account_key=r.ledger_key AND a.currency=r.currency AND a.amount=r.amount_text::numeric
      AND a.side=CASE WHEN r.direction='INBOUND' THEN 'D' ELSE 'C' END)
  ),count(DISTINCT p.body),(array_agg(p.body))[1]
 INTO all_valid,source_groups,verified
 FROM ops_movement_legs l JOIN registry_movements r USING(entity_id,operation_id,leg_id)
 JOIN ops_movement_proofs p USING(entity_id,proof)
 JOIN ops_commands c USING(entity_id,operation_id) JOIN journals j ON j.entity_id=l.entity_id AND j.id=NEW.journal_id
 WHERE l.entity_id=NEW.entity_id AND l.operation_id=NEW.operation_id;
 IF all_valid IS DISTINCT FROM TRUE OR source_groups<>1 THEN
  RAISE EXCEPTION 'invalid journal or source linkage' USING ERRCODE='LP005';
 END IF;
 -- Match the full multiset. A balanced but different fee, converted amount,
 -- counterparty dimension, or repeated principal is still the wrong journal.
 IF EXISTS(
   WITH legs AS (
    SELECT e->'Leg' AS leg,e->>'Counter' AS counter FROM jsonb_array_elements(verified->'Legs') e
   ), expected(account_key,currency,delta) AS (
    SELECT leg->>'ledgerKey',leg->>'currency',(leg->>'amount')::numeric FROM legs
    UNION ALL SELECT counter,leg->>'currency',-(leg->>'amount')::numeric FROM legs WHERE counter<>''
    UNION ALL SELECT verified->'Fee'->>'ledgerKey',verified->'Fee'->>'currency',-(verified->'Fee'->>'amount')::numeric
     WHERE jsonb_typeof(verified->'Fee')='object'
    UNION ALL SELECT verified->>'Expense',verified->'Fee'->>'currency',(verified->'Fee'->>'amount')::numeric
     WHERE jsonb_typeof(verified->'Fee')='object'
   ), actual AS (
    SELECT account_key,currency,CASE WHEN side='D' THEN amount ELSE -amount END
    FROM entries WHERE entity_id=NEW.entity_id AND journal_id=NEW.journal_id
   )
   (TABLE expected EXCEPT ALL TABLE actual) UNION ALL (TABLE actual EXCEPT ALL TABLE expected)
 ) THEN RAISE EXCEPTION 'payment lines differ from verified facts' USING ERRCODE='LP005'; END IF;
 IF NEW.party<>'' AND NOT EXISTS(
   SELECT FROM cash_evidence e JOIN ops_movement_legs l ON e.entity_id=l.entity_id AND l.operation_id=NEW.operation_id
   JOIN ops_movement_proofs p ON p.entity_id=l.entity_id AND p.proof=l.proof
   WHERE e.entity_id=NEW.entity_id AND e.journal_id=NEW.journal_id AND e.institution_id=NEW.party
    AND e.kind=NEW.kind AND e.statement_id='mv-'||p.physical_key AND e.detail_id=l.leg_id AND e.observed_us=p.occurred_us
 ) THEN RAISE EXCEPTION 'customer payment missing cash evidence' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER verify_registered_payment AFTER INSERT ON ops_movements DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW EXECUTE FUNCTION check_registered_payment();
-- +goose StatementBegin
CREATE FUNCTION check_registered_reversal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NOT EXISTS(SELECT FROM ops_movement_correction_proofs p
   JOIN ops_commands c ON c.entity_id=p.entity_id AND c.operation_id=NEW.operation_id
   JOIN journals j ON j.entity_id=p.entity_id AND j.id=NEW.journal_id
   WHERE p.entity_id=NEW.entity_id AND p.original_id=NEW.original_id
    AND c.action='CASH_REVERSE' AND c.actor<>p.verifier AND j.reverses_journal_id=p.original_id) THEN
  RAISE EXCEPTION 'invalid reversal authority' USING ERRCODE='LP005';
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER verify_registered_reversal BEFORE INSERT ON ops_movement_reversals
 FOR EACH ROW EXECUTE FUNCTION check_registered_reversal();

-- Do not permit legacy lower-level cash registration or generic journal
-- reversal to bypass the evidence, beneficiary and correction trail.
-- +goose StatementBegin
CREATE FUNCTION require_registered_payment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT FROM ops_movement_proofs p
   WHERE p.entity_id=NEW.entity_id AND p.physical_key=substring(NEW.statement_id FROM 4)
    AND NOT EXISTS(SELECT FROM ops_movement_legs l JOIN ops_movements m USING(entity_id,operation_id)
     WHERE l.entity_id=p.entity_id AND l.proof=p.proof AND m.journal_id=NEW.journal_id)
 ) THEN RAISE EXCEPTION 'verified movement requires registration' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER require_registered_payment AFTER INSERT ON cash_evidence
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.statement_id LIKE 'mv-%')
 EXECUTE FUNCTION require_registered_payment();
-- +goose StatementBegin
CREATE FUNCTION require_registered_correction() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT FROM ops_movements m
   WHERE m.entity_id=NEW.entity_id AND m.journal_id=NEW.reverses_journal_id
    AND NOT EXISTS(SELECT FROM ops_movement_reversals r WHERE r.entity_id=m.entity_id
     AND r.original_id=m.journal_id AND r.journal_id=NEW.id)
 ) THEN RAISE EXCEPTION 'registered payment correction missing' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER require_registered_correction AFTER INSERT ON journals
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.reverses_journal_id IS NOT NULL)
 EXECUTE FUNCTION require_registered_correction();

-- Bind the receipt to the exact posting account and currency. A fee may be
-- charged in another currency on the same external account as its main leg.
-- Reversals have their own independent evidence, never the original proof.
CREATE OR REPLACE VIEW ops_recon_movement_proofs AS
 WITH legs AS (
 SELECT m.entity_id,m.journal_id,r.ledger_key AS account_key,r.currency,l.proof,p.occurred_us
 FROM ops_movements m JOIN ops_movement_legs l USING(entity_id,operation_id)
 JOIN registry_movements r USING(entity_id,operation_id,leg_id)
 JOIN ops_movement_proofs p USING(entity_id,proof)
 UNION ALL
 SELECT m.entity_id,m.journal_id,b.account_key,b.currency,l.proof,p.occurred_us
 FROM ops_movements m JOIN ops_movement_legs l USING(entity_id,operation_id)
 JOIN registry_movements r USING(entity_id,operation_id,leg_id)
 JOIN ops_movement_proofs p USING(entity_id,proof)
 JOIN registry_bindings b ON b.entity_id=m.entity_id AND b.external_id=r.external_id
  AND b.account_key=p.body#>>'{Fee,ledgerKey}' AND b.currency=p.body#>>'{Fee,currency}'
 WHERE p.body#>>'{Fee,externalId}'=r.external_id
 ), stamped AS (
 -- The entire net entry for this account/currency must predate the cut.
 SELECT entity_id,journal_id,account_key,currency,proof,
    max(occurred_us) OVER(PARTITION BY entity_id,journal_id,account_key,currency) AS occurred_us
 FROM legs
 )
 SELECT * FROM stamped
 UNION ALL
 SELECT DISTINCT r.entity_id,r.journal_id,o.account_key,o.currency,p.proof,o.occurred_us
 FROM ops_movement_reversals r JOIN ops_movement_correction_proofs p USING(entity_id,original_id)
 JOIN stamped o ON o.entity_id=r.entity_id AND o.journal_id=r.original_id;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_movement_proofs,ops_cash_proofs,cash_evidence IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_movement_proofs) THEN
  RAISE EXCEPTION 'payment evidence in use' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
CREATE OR REPLACE VIEW ops_recon_movement_proofs AS
 SELECT NULL::text AS entity_id,NULL::bigint AS journal_id,NULL::text AS account_key,
   NULL::text AS currency,NULL::text AS proof,NULL::bigint AS occurred_us WHERE false;
DROP TRIGGER require_registered_correction ON journals;
DROP FUNCTION require_registered_correction();
DROP TRIGGER require_registered_payment ON cash_evidence;
DROP FUNCTION require_registered_payment();
DROP TRIGGER verify_registered_reversal ON ops_movement_reversals;
DROP FUNCTION check_registered_reversal();
DROP TRIGGER verify_registered_payment ON ops_movements;
DROP FUNCTION check_registered_payment();
DROP VIEW ops_pending_payments;
DROP TRIGGER bind_evidence_alias ON cash_evidence;
DROP TRIGGER bind_proof_alias ON ops_cash_proofs;
DROP TRIGGER bind_movement_alias ON ops_movement_proofs;
DROP FUNCTION claim_payment_alias();
DROP FUNCTION payment_alias(text);
DROP TABLE ops_payment_aliases;
DROP INDEX movement_identity;
ALTER TABLE ops_movement_proofs DROP COLUMN source_hash,DROP COLUMN original_key,DROP COLUMN prior_journal;
DROP TRIGGER reserve_proof_for_payment ON ops_movement_proofs;
DROP TRIGGER reserve_proof_for_correction ON ops_movement_correction_proofs;
DROP FUNCTION claim_movement_role();
DROP TABLE ops_movement_proof_roles;
DROP TABLE ops_movement_reversals,ops_movement_correction_proofs;

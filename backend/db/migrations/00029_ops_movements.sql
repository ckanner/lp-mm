-- +goose Up
-- Older experimental rows cannot be assigned a journal or a verified proof
-- by amount and time alone. Stop before adding the two reverse references.
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE registry_movements IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM registry_movements) THEN
  RAISE EXCEPTION 'map historical beneficiary checks under independent review first' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd

-- Imported from a trusted source. The UI never supplies a confirmation
-- flag, an arbitrary ledger line, a beneficiary fingerprint or a bank number.
CREATE TABLE ops_movement_proofs(
 entity_id text NOT NULL, proof text NOT NULL, verifier text NOT NULL,
 physical_key text NOT NULL CHECK(physical_key ~ '^[a-f0-9]{64}$'),
 occurred_us bigint NOT NULL CHECK(occurred_us>0 AND occurred_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'), recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(entity_id,proof), UNIQUE(entity_id,physical_key)
);
CREATE TRIGGER movement_proof_immutable BEFORE UPDATE OR DELETE ON ops_movement_proofs FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE ops_movements(
 entity_id text NOT NULL,operation_id text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('RECEIPT','DELIVERY','DEPOSIT','CAPITAL_IN','CAPITAL_OUT','TRANSFER','EXCHANGE','TOP_UP','BROKER_CLOSE')),
 party text NOT NULL, journal_id bigint NOT NULL, memo text NOT NULL CHECK(length(memo)<=500),
 CHECK((party<>'')=(kind IN ('RECEIPT','DELIVERY','DEPOSIT'))),
 PRIMARY KEY(entity_id,operation_id), UNIQUE(entity_id,journal_id),
 FOREIGN KEY(entity_id,operation_id) REFERENCES ops_commands(entity_id,operation_id),
 FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id)
);
CREATE TRIGGER movement_immutable BEFORE UPDATE OR DELETE ON ops_movements FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE ops_movement_legs(
 entity_id text NOT NULL, operation_id text NOT NULL, leg_id text NOT NULL, proof text NOT NULL,
 PRIMARY KEY(entity_id,operation_id,leg_id), UNIQUE(entity_id,proof),
 FOREIGN KEY(entity_id,proof) REFERENCES ops_movement_proofs,
 FOREIGN KEY(entity_id,operation_id,leg_id) REFERENCES registry_movements,
 FOREIGN KEY(entity_id,operation_id) REFERENCES ops_movements DEFERRABLE INITIALLY DEFERRED
);
ALTER TABLE registry_movements ADD CONSTRAINT registry_must_post
 FOREIGN KEY(entity_id,operation_id,leg_id) REFERENCES ops_movement_legs DEFERRABLE INITIALLY DEFERRED;
CREATE TRIGGER movement_leg_immutable BEFORE UPDATE OR DELETE ON ops_movement_legs FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION check_movement_legs() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE n integer; debits integer; credits integer; valid boolean; movement ops_movements;
BEGIN
 SELECT * INTO STRICT movement FROM ops_movements WHERE entity_id=NEW.entity_id AND operation_id=NEW.operation_id;
 SELECT count(*),count(*) FILTER(WHERE r.direction='INBOUND'),count(*) FILTER(WHERE r.direction='OUTBOUND'),
  bool_and(r.party=movement.party AND c.actor=r.actor AND p.verifier<>r.actor AND
     (extract(epoch FROM r.occurred_at)*1000000)::bigint=p.occurred_us)
 INTO n,debits,credits,valid FROM ops_movement_legs l JOIN registry_movements r USING(entity_id,operation_id,leg_id)
 JOIN ops_commands c USING(entity_id,operation_id) JOIN ops_movement_proofs p USING(entity_id,proof)
 WHERE l.entity_id=NEW.entity_id AND l.operation_id=NEW.operation_id;
 IF valid IS DISTINCT FROM TRUE OR
   (CASE WHEN movement.kind IN ('RECEIPT','DEPOSIT','CAPITAL_IN') THEN n<>1 OR debits<>1
        WHEN movement.kind IN ('DELIVERY','CAPITAL_OUT') THEN n<>1 OR credits<>1
        ELSE n<>2 OR debits<>1 OR credits<>1 END) THEN
    RAISE EXCEPTION 'incomplete movement legs' USING ERRCODE='LP005';
 END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER movement_has_proof AFTER INSERT ON ops_movements DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW EXECUTE FUNCTION check_movement_legs();
CREATE CONSTRAINT TRIGGER leg_has_movement AFTER INSERT ON ops_movement_legs DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW EXECUTE FUNCTION check_movement_legs();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE registry_movements,ops_movements,ops_movement_legs,ops_movement_proofs IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_movements) OR EXISTS(SELECT FROM ops_movement_proofs) THEN
   RAISE EXCEPTION 'refusing to discard payment evidence' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER leg_has_movement ON ops_movement_legs;
DROP TRIGGER movement_has_proof ON ops_movements;
DROP FUNCTION check_movement_legs();
ALTER TABLE registry_movements DROP CONSTRAINT registry_must_post;
DROP TABLE ops_movement_legs,ops_movements,ops_movement_proofs;

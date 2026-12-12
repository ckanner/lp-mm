-- +goose Up
-- The execution, admission and ledger keys are immutable. Receipt and delivery
-- allocations are independent facts. Never mutate the original hold or day.
CREATE TABLE obligations (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 client_order_id text NOT NULL,
 actor text NOT NULL,
 trade_id bigint NOT NULL,
 decision_id bigint NOT NULL,
 journal_id bigint NOT NULL,
 hold_id bigint NOT NULL,
 receive_account text NOT NULL,
 receive_currency text NOT NULL,
 receivable numeric NOT NULL CHECK (receivable>0 AND valid_magnitude(receivable)),
 pay_account text NOT NULL,
 pay_currency text NOT NULL CHECK(pay_currency<>receive_currency),
 payable numeric NOT NULL CHECK(payable>0 AND valid_magnitude(payable)),
 due_us bigint NOT NULL CHECK(due_us>0),
 UNIQUE(entity_id,institution_id,id),
 UNIQUE(entity_id,institution_id,client_order_id),
 UNIQUE(entity_id,trade_id),
 UNIQUE(entity_id,journal_id),
 UNIQUE(entity_id,hold_id),
 FOREIGN KEY(entity_id,trade_id) REFERENCES customer_trades(entity_id,id),
 FOREIGN KEY(entity_id,institution_id,decision_id) REFERENCES budget_claims(entity_id,institution_id,id),
 FOREIGN KEY(entity_id,hold_id) REFERENCES budget_decisions(entity_id,hold_id),
 FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id)
);
CREATE TRIGGER obligation_immutable BEFORE UPDATE OR DELETE ON obligations
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE settlement_actions (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 obligation_id bigint NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 operation_id text NOT NULL,
 actor text NOT NULL,
 fingerprint text NOT NULL,
 action text NOT NULL CHECK(action IN ('RECEIVE','DELIVER','DISPUTE','RESOLVE')),
 evidence_id bigint,
 delta numeric NOT NULL CHECK(valid_magnitude(abs(delta))),
 journal_id bigint,
 corrects_id bigint,
 reason text NOT NULL,
 review text NOT NULL,
 effect text NOT NULL CHECK(effect IN ('HOLD','RELEASE','RESTORE')),
 released boolean NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK ((action IN ('RECEIVE','DELIVER')) = (delta<>0)),
 CHECK ((delta<>0)=(evidence_id IS NOT NULL) AND (delta<>0)=(journal_id IS NOT NULL)),
 CHECK ((delta<0)=(corrects_id IS NOT NULL)),
 CHECK (NOT released OR review=''),
 CHECK ((effect<>'RELEASE' OR released) AND (effect<>'RESTORE' OR NOT released)),
 UNIQUE(entity_id,id),
 UNIQUE(entity_id,operation_id),
 UNIQUE(entity_id,obligation_id,revision),
 UNIQUE(entity_id,journal_id),
 UNIQUE(entity_id,corrects_id),
 FOREIGN KEY(entity_id,institution_id,obligation_id) REFERENCES obligations(entity_id,institution_id,id),
 FOREIGN KEY(entity_id,institution_id,evidence_id) REFERENCES cash_evidence(entity_id,institution_id,id),
 FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id),
 FOREIGN KEY(entity_id,corrects_id) REFERENCES settlement_actions(entity_id,id)
);
CREATE INDEX allocations_by_evidence ON settlement_actions(entity_id,evidence_id);
CREATE TRIGGER settlement_action_immutable BEFORE UPDATE OR DELETE ON settlement_actions
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE VIEW settlement_status AS
 SELECT o.*,coalesce(last_action.revision,0)::bigint AS revision,coalesce(last_action.released,false)::boolean AS released,
      coalesce(last_action.review,'')::text AS review,
      trim_scale(coalesce(t.received,0)) AS received,trim_scale(coalesce(t.delivered,0)) AS delivered
 FROM obligations o
 LEFT JOIN LATERAL (
   SELECT a.revision,a.released,a.review FROM settlement_actions a
   WHERE a.entity_id=o.entity_id AND a.obligation_id=o.id ORDER BY a.revision DESC LIMIT 1
 ) last_action ON true
 LEFT JOIN LATERAL (
   SELECT sum(a.delta) FILTER(WHERE a.action='RECEIVE') AS received,
          sum(a.delta) FILTER(WHERE a.action='DELIVER') AS delivered FROM settlement_actions a
   WHERE a.entity_id=o.entity_id AND a.obligation_id=o.id
 ) t ON true;

-- Atomic business effect of a release, or of evidence being corrected later.
-- Taking the institution locks is mandatory before writing an allocation.
-- +goose StatementBegin
CREATE FUNCTION apply_settlement_effect() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  s settlement_status%ROWTYPE;
  original budget_decisions%ROWTYPE;
  direction integer;
  prior boolean;
BEGIN
 SELECT * INTO STRICT s FROM settlement_status WHERE entity_id=NEW.entity_id AND id=NEW.obligation_id;
 SELECT released INTO prior FROM settlement_actions WHERE entity_id=NEW.entity_id AND obligation_id=NEW.obligation_id AND revision=NEW.revision-1;
 IF (NEW.revision>1 AND NOT FOUND)
    OR s.received NOT BETWEEN 0 AND s.receivable OR s.delivered NOT BETWEEN 0 AND s.payable
    OR NEW.released IS DISTINCT FROM (s.received=s.receivable AND s.delivered=s.payable AND NEW.review='')
    OR NEW.effect<>(CASE WHEN coalesce(prior,false)=NEW.released THEN 'HOLD'
         WHEN NEW.released THEN 'RELEASE' ELSE 'RESTORE' END)
 THEN RAISE EXCEPTION 'inconsistent settlement' USING ERRCODE='LP005'; END IF;
 IF NEW.delta<0 AND NOT EXISTS (
   SELECT FROM settlement_actions src JOIN journals j ON j.entity_id=src.entity_id AND j.reverses_journal_id=src.journal_id
   WHERE src.entity_id=NEW.entity_id AND src.id=NEW.corrects_id AND src.obligation_id=NEW.obligation_id
    AND src.evidence_id=NEW.evidence_id AND src.action=NEW.action AND src.delta=-NEW.delta AND j.id=NEW.journal_id
 ) THEN RAISE EXCEPTION 'wrong allocation reversal' USING ERRCODE='LP005'; END IF;
 IF NEW.effect='HOLD' THEN RETURN NULL; END IF;
 SELECT * INTO STRICT original FROM budget_decisions WHERE entity_id=s.entity_id AND id=s.decision_id;
 direction:=CASE WHEN NEW.effect='RELEASE' THEN -1 ELSE 1 END;
 UPDATE capacity_usage SET used=trim_scale(used+direction*original.notional)
   WHERE entity_id=s.entity_id AND institution_id=s.institution_id AND used+direction*original.notional>=0;
 IF NOT FOUND THEN RAISE EXCEPTION 'hold mismatch' USING ERRCODE='LP005'; END IF;
 UPDATE budget_heads SET net_qty=trim_scale(net_qty+direction*original.signed_quantity)
   WHERE entity_id=s.entity_id AND institution_id=s.institution_id AND asset=original.asset;
 IF NOT FOUND THEN RAISE EXCEPTION 'missing direction' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER apply_settlement_effect AFTER INSERT ON settlement_actions
 FOR EACH ROW EXECUTE FUNCTION apply_settlement_effect();

-- +goose StatementBegin
CREATE FUNCTION check_settlement_correction() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT FROM settlement_actions a WHERE a.entity_id=NEW.entity_id AND a.journal_id=NEW.reverses_journal_id
    AND NOT EXISTS(SELECT FROM settlement_actions b WHERE b.entity_id=a.entity_id AND b.corrects_id=a.id AND b.journal_id=NEW.id))
 OR EXISTS(SELECT FROM cash_evidence e JOIN settlement_actions a ON a.entity_id=e.entity_id AND a.evidence_id=e.id
    WHERE e.entity_id=NEW.entity_id AND e.journal_id=NEW.reverses_journal_id GROUP BY e.id HAVING sum(a.delta)<>0)
 OR EXISTS(SELECT FROM obligations o WHERE o.entity_id=NEW.entity_id AND o.journal_id=NEW.reverses_journal_id)
 THEN RAISE EXCEPTION 'settlement correction missing' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER require_settlement_correction AFTER INSERT ON journals
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.reverses_journal_id IS NOT NULL)
 EXECUTE FUNCTION check_settlement_correction();

-- +goose StatementBegin
CREATE FUNCTION block_settlement_review() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT FROM settlement_status s WHERE s.entity_id=NEW.entity_id AND s.institution_id=NEW.institution_id
     AND NOT s.released AND (s.review<>'' OR s.due_us<=(extract(epoch FROM budget_now())*1000000)::bigint))
 THEN RAISE EXCEPTION 'settlement review pending' USING ERRCODE='LP001'; END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER require_clear_settlement AFTER INSERT ON budget_decisions
 FOR EACH ROW EXECUTE FUNCTION block_settlement_review();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE obligations,settlement_actions IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM obligations) THEN
    RAISE EXCEPTION 'refusing to drop settlement history' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER require_clear_settlement ON budget_decisions;
DROP TRIGGER require_settlement_correction ON journals;
DROP TRIGGER apply_settlement_effect ON settlement_actions;
DROP FUNCTION block_settlement_review(),check_settlement_correction(),apply_settlement_effect();
DROP VIEW settlement_status;
DROP TABLE settlement_actions,obligations;

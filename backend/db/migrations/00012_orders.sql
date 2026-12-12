-- +goose Up
-- Serializes catalog publication with quote issue/acceptance. Locking an old
-- immutable version alone cannot prevent a concurrent newer version.
CREATE TABLE quote_guards(entity_id text PRIMARY KEY);
-- +goose StatementBegin
CREATE FUNCTION serialize_quote_rules() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO quote_guards(entity_id) VALUES(NEW.entity_id) ON CONFLICT DO NOTHING;
 PERFORM 1 FROM quote_guards WHERE entity_id=NEW.entity_id FOR UPDATE;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER publish_product BEFORE INSERT ON instrument_versions FOR EACH ROW EXECUTE FUNCTION serialize_quote_rules();
CREATE TRIGGER publish_fiat BEFORE INSERT ON fiat_versions FOR EACH ROW EXECUTE FUNCTION serialize_quote_rules();
CREATE TABLE trading_policies(
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 subject_id text NOT NULL,
 pair text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 definition jsonb NOT NULL CHECK(jsonb_typeof(definition)='object'),
 actor text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(entity_id,institution_id,subject_id,pair,revision)
);
CREATE TRIGGER publish_trading BEFORE INSERT ON trading_policies FOR EACH ROW EXECUTE FUNCTION serialize_quote_rules();
CREATE TRIGGER trading_policy_immutable BEFORE UPDATE OR DELETE ON trading_policies FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE SEQUENCE order_quote_id;
CREATE TABLE order_quotes(
 quote_id text PRIMARY KEY DEFAULT ('Q'||nextval('order_quote_id')::text),
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 subject_id text NOT NULL,
 actor text NOT NULL,
 channel text NOT NULL CHECK(channel IN ('CUSTOMER','TRADER')),
 auth_revision bigint NOT NULL CHECK(auth_revision>0),
 pair text NOT NULL,
 side text NOT NULL CHECK(side IN ('BUY','SELL')),
 policy_revision bigint NOT NULL,
 product_revision bigint NOT NULL,
 fiat_revision bigint NOT NULL CHECK(fiat_revision>=0),
 created_us bigint NOT NULL CHECK(created_us>0),
 expires_us bigint NOT NULL CHECK(expires_us>created_us),
 maximum numeric NOT NULL CHECK(valid_magnitude(maximum) AND maximum>0),
 single_use boolean NOT NULL,
 parent_id text,
 reason text NOT NULL,
 snapshot jsonb NOT NULL CHECK(jsonb_typeof(snapshot)='object'),
 CHECK ((parent_id IS NULL)=(reason='') AND (parent_id IS NULL OR channel='TRADER')),
 UNIQUE(entity_id,institution_id,subject_id,quote_id),
 FOREIGN KEY(entity_id,institution_id,subject_id,pair,policy_revision)
  REFERENCES trading_policies(entity_id,institution_id,subject_id,pair,revision),
 FOREIGN KEY(entity_id,institution_id,pair,product_revision) REFERENCES instrument_versions(entity_id,institution_id,pair,revision),
 FOREIGN KEY(entity_id,institution_id,subject_id,parent_id) REFERENCES order_quotes(entity_id,institution_id,subject_id,quote_id)
);
CREATE TRIGGER order_quote_immutable BEFORE UPDATE OR DELETE ON order_quotes FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE quote_usage(
 quote_id text PRIMARY KEY REFERENCES order_quotes,
 used numeric NOT NULL DEFAULT 0 CHECK(valid_magnitude(used)),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 closed boolean NOT NULL DEFAULT false
);

-- Claims exist only inside a successful transaction. A rejected claim rolls
-- back and must not reserve a customer ID, a price level or a credit amount.
CREATE TABLE order_intents(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 subject_id text NOT NULL,
 client_order_id text NOT NULL,
 actor text NOT NULL,
 channel text NOT NULL CHECK(channel IN ('CUSTOMER','TRADER')),
 auth_revision bigint NOT NULL CHECK(auth_revision>0),
 UNIQUE(entity_id,institution_id,client_order_id),
 UNIQUE(entity_id,institution_id,subject_id,id)
);
CREATE TABLE order_receipts(
 intent_id bigint PRIMARY KEY,
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 subject_id text NOT NULL,
 quote_id text NOT NULL,
 trade_id bigint NOT NULL,
 fill_id bigint NOT NULL,
 filled_us bigint NOT NULL CHECK(filled_us>0),
 revision bigint NOT NULL CHECK(revision>1),
 pair text NOT NULL,
 receipt jsonb NOT NULL CHECK(jsonb_typeof(receipt)='object'),
 UNIQUE(entity_id,trade_id),
 UNIQUE(entity_id,fill_id),
 UNIQUE(quote_id,revision),
 FOREIGN KEY(entity_id,institution_id,subject_id,intent_id) REFERENCES order_intents(entity_id,institution_id,subject_id,id),
 FOREIGN KEY(entity_id,institution_id,subject_id,quote_id) REFERENCES order_quotes(entity_id,institution_id,subject_id,quote_id),
 FOREIGN KEY(entity_id,trade_id) REFERENCES customer_trades(entity_id,id),
 FOREIGN KEY(entity_id,fill_id) REFERENCES risk_events(entity_id,id)
);
ALTER TABLE order_intents ADD CONSTRAINT require_receipt FOREIGN KEY(id) REFERENCES order_receipts(intent_id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX receipts_by_subject ON order_receipts(entity_id,institution_id,subject_id,filled_us DESC,intent_id DESC);
CREATE TRIGGER intent_immutable BEFORE UPDATE OR DELETE ON order_intents FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER receipt_immutable BEFORE UPDATE OR DELETE ON order_receipts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE trading_audit(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL,
 institution_id text NOT NULL,
 subject_id text NOT NULL,
 actor text NOT NULL,
 channel text NOT NULL,
 auth_revision bigint NOT NULL CHECK(auth_revision>0),
 reference text NOT NULL,
 event text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TRIGGER trading_audit_immutable BEFORE UPDATE OR DELETE ON trading_audit FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE trading_policies,order_quotes,order_intents,order_receipts,trading_audit IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM trading_policies) OR EXISTS(SELECT FROM order_intents) OR EXISTS(SELECT FROM trading_audit) THEN
    RAISE EXCEPTION 'refusing to erase quote or execution evidence' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER publish_product ON instrument_versions;
DROP TRIGGER publish_fiat ON fiat_versions;
ALTER TABLE order_intents DROP CONSTRAINT require_receipt;
DROP TABLE order_receipts,order_intents,quote_usage,order_quotes,trading_policies,quote_guards,trading_audit;
DROP FUNCTION serialize_quote_rules();
DROP SEQUENCE order_quote_id;

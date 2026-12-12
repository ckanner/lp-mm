-- +goose Up
-- Console edits take one exclusive registry guard. Concurrent payment
-- verifications and new routing references share it, through commit.
CREATE TABLE registry_guards(entity_id text PRIMARY KEY);
CREATE TABLE registry_codes (
 row_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 entity_id text NOT NULL, kind text NOT NULL CHECK(kind IN ('ENTITY','VENUE','CHANNEL','CURRENCY')),
 code text NOT NULL CHECK(code<>''), display_name text NOT NULL CHECK(display_name<>''),
 channel_type text NOT NULL DEFAULT '',
 active boolean NOT NULL DEFAULT true, revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(entity_id,kind,code),
 CHECK(kind<>'ENTITY' OR code=entity_id),
 CHECK((kind='CHANNEL' AND channel_type IN ('BANK','CHAIN')) OR (kind<>'CHANNEL' AND channel_type=''))
);
CREATE TRIGGER registry_code_identity BEFORE DELETE OR UPDATE OF row_id,entity_id,kind,code,channel_type ON registry_codes
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TRIGGER registry_code_forward BEFORE UPDATE ON registry_codes
 FOR EACH ROW WHEN (NOT OLD.active OR NEW.revision<>OLD.revision+1) EXECUTE FUNCTION reject_fact_mutation();
CREATE TABLE registry_externals (
 row_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 entity_id text NOT NULL,id text NOT NULL,kind text NOT NULL CHECK(kind IN ('CEX','BROKER','BANK')),
 provider text NOT NULL,account_alias text NOT NULL,display_name text NOT NULL,
 bank_holder text NOT NULL,bank_name text NOT NULL,region text NOT NULL,
 bank_last4 text NOT NULL,bank_index text NOT NULL,key_id text NOT NULL,protected_number bytea NOT NULL,
 active boolean NOT NULL DEFAULT true,revision bigint NOT NULL DEFAULT 1,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),disabled_at timestamptz,
 PRIMARY KEY(entity_id,id), UNIQUE(entity_id,provider,account_alias),
 CHECK((active AND revision=1 AND disabled_at IS NULL) OR
       (NOT active AND revision=2 AND disabled_at IS NOT NULL AND disabled_at>=created_at)),
 CHECK((kind='BANK' AND bank_holder<>'' AND bank_name<>'' AND region ~ '^[A-Z]{2}$'
        AND bank_last4 ~ '^[0-9]{4}$' AND bank_index ~ '^[a-f0-9]{64}$'
        AND key_id<>'' AND octet_length(protected_number)>=36)
    OR (kind<>'BANK' AND bank_holder='' AND bank_name='' AND region='' AND bank_last4=''
        AND bank_index='' AND key_id='' AND octet_length(protected_number)=0))
);
-- A venue cannot obtain a second active account by switching between CEX and BROKER.
CREATE UNIQUE INDEX registry_receiving ON registry_externals(entity_id,provider) WHERE active AND kind IN ('CEX','BROKER');
CREATE UNIQUE INDEX registry_bank_owner ON registry_externals(entity_id,bank_index) WHERE active AND kind='BANK';
CREATE TRIGGER registry_external_identity BEFORE DELETE OR UPDATE OF row_id,entity_id,id,kind,provider,account_alias,
 display_name,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,created_at ON registry_externals
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TRIGGER registry_external_forward BEFORE UPDATE ON registry_externals
 FOR EACH ROW WHEN (NOT OLD.active OR NEW.active) EXECUTE FUNCTION reject_fact_mutation();

ALTER TABLE ledger_accounts ADD COLUMN registry_active boolean NOT NULL DEFAULT true,
 ADD COLUMN registry_revision bigint NOT NULL DEFAULT 1,
 ADD COLUMN registry_updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 ADD CONSTRAINT ledger_registry_state CHECK((registry_active AND registry_revision=1) OR
   (NOT registry_active AND registry_revision=2 AND balance=0));

CREATE TABLE registry_bindings (
 entity_id text NOT NULL,external_id text NOT NULL,account_key text NOT NULL,currency text NOT NULL,
 role text NOT NULL CHECK(role IN ('VENUE','BANK','BROKER_POSITION','BROKER_MARGIN')),
 PRIMARY KEY(entity_id,account_key,currency), UNIQUE(entity_id,external_id,role,currency),
 FOREIGN KEY(entity_id,external_id) REFERENCES registry_externals,
 FOREIGN KEY(entity_id,account_key,currency) REFERENCES ledger_accounts(entity_id,account_key,currency)
);
CREATE TRIGGER registry_binding_identity BEFORE UPDATE OR DELETE ON registry_bindings
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A pre-registry trading account must either be bound explicitly under
-- identical dimensions or investigated. Never hide it by opening a second
-- alias, changing account kind, or omitting one of its active currencies.
-- +goose StatementBegin
CREATE FUNCTION registry_venue_complete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(
  SELECT FROM registry_externals e WHERE e.entity_id=NEW.entity_id AND e.active AND e.kind IN ('CEX','BROKER')
  AND (NOT EXISTS(SELECT FROM registry_bindings b WHERE b.entity_id=e.entity_id AND b.external_id=e.id)
   OR EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=e.entity_id AND a.owner_key=e.provider AND a.registry_active
    AND a.category IN ('VENUE','BROKER') AND NOT EXISTS(
      SELECT FROM registry_bindings b WHERE b.entity_id=a.entity_id AND b.account_key=a.account_key AND b.currency=a.currency
      AND b.external_id=e.id AND (
       (e.kind='CEX' AND b.role='VENUE' AND a.category='VENUE' AND a.subaccount=e.account_alias)
       OR (e.kind='BROKER' AND a.category='BROKER' AND
        ((b.role='BROKER_POSITION' AND a.subaccount=e.account_alias||'.position')
         OR (b.role='BROKER_MARGIN' AND a.subaccount=e.account_alias||'.margin'))))
    )))
 ) THEN RAISE EXCEPTION 'unresolved legacy venue account' USING ERRCODE='LP005'; END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER registry_all_venue_accounts AFTER INSERT ON registry_externals
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind IN ('CEX','BROKER')) EXECUTE FUNCTION registry_venue_complete();
CREATE CONSTRAINT TRIGGER registry_no_bypass AFTER INSERT ON ledger_accounts
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.category IN ('VENUE','BROKER')) EXECUTE FUNCTION registry_venue_complete();

CREATE TABLE registry_events (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL,operation_id text NOT NULL,actor text NOT NULL,
 section text NOT NULL,resource_id text NOT NULL,action text NOT NULL,
 old_value text NOT NULL,new_value text NOT NULL,revision bigint NOT NULL CHECK(revision>0),
 proof text NOT NULL CHECK(proof<>''),reason text NOT NULL CHECK(reason<>''),
 occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(entity_id,operation_id)
);
CREATE TRIGGER registry_event_immutable BEFORE UPDATE OR DELETE ON registry_events
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A pending approval is an additional use of an account. The approval module
-- adds/releases references in its own transaction. No approval is fabricated.
CREATE TABLE registry_pending (
 entity_id text NOT NULL,approval_id text NOT NULL,account_key text NOT NULL,currency text NOT NULL,
 PRIMARY KEY(entity_id,approval_id,account_key,currency),
 FOREIGN KEY(entity_id,account_key,currency) REFERENCES ledger_accounts(entity_id,account_key,currency)
);

-- +goose StatementBegin
CREATE FUNCTION registry_ledger_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NOT OLD.registry_active THEN
  RAISE EXCEPTION 'inactive ledger account' USING ERRCODE='LP005';
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER registry_no_inactive_posting BEFORE UPDATE OF balance,registry_active,registry_revision,registry_updated_at
 ON ledger_accounts FOR EACH ROW EXECUTE FUNCTION registry_ledger_guard();

-- Backward-compatible guard for existing posting/routing paths. No new route
-- may acquire an inactive ledger key even if its caller cached an old policy.
-- +goose StatementBegin
CREATE FUNCTION registry_live_inputs() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 e text:=NEW.entity_id;
 keys text[]:='{}';
 quote_keys text[]:='{}';
 quote_currency text;
 codes text[]:='{}';
 venues text[]:='{}';
BEGIN
 PERFORM 1 FROM registry_guards WHERE entity_id=e FOR SHARE;
 IF NOT FOUND THEN RETURN NEW; END IF;
 CASE TG_TABLE_NAME
  WHEN 'ledger_accounts' THEN
   codes:=ARRAY[NEW.currency];
   IF NEW.category IN ('VENUE','BROKER') THEN venues:=ARRAY[NEW.owner_key]; END IF;
   IF NEW.category='BANK' AND EXISTS(SELECT FROM registry_codes k WHERE k.entity_id=e
       AND k.kind='CHANNEL' AND k.code=NEW.owner_key AND NOT k.active) THEN
    RAISE EXCEPTION 'inactive bank channel' USING ERRCODE='LP005';
   END IF;
  WHEN 'capacity_usage' THEN codes:=ARRAY[NEW.currency];
  WHEN 'budget_currencies' THEN codes:=ARRAY[NEW.currency];
  WHEN 'budget_heads' THEN codes:=ARRAY[NEW.asset,NEW.policy->>'Currency'];
  WHEN 'registry_pending' THEN keys:=ARRAY[NEW.account_key]; codes:=ARRAY[NEW.currency];
  WHEN 'hedge_inventory' THEN keys:=ARRAY[NEW.ledger_key]; codes:=ARRAY[NEW.asset]; venues:=ARRAY[NEW.venue];
  WHEN 'hedge_plans' THEN codes:=string_to_array(NEW.instrument,'/'); keys:=ARRAY[NEW.inventory_account,NEW.trading_account,NEW.expense_account]; venues:=ARRAY[NEW.venue];
  WHEN 'venue_orders' THEN codes:=string_to_array(NEW.pair,'/'); keys:=ARRAY[NEW.inventory_account,NEW.trading_account]; venues:=ARRAY[NEW.venue];
  WHEN 'fx_trade_heads' THEN
   IF NOT NEW.enabled THEN RETURN NEW; END IF;
   codes:=string_to_array(NEW.pair,'/');
   quote_currency:=split_part(NEW.pair,'/',2);
   quote_keys:=ARRAY[NEW.collateral_key,NEW.expense_key];
   keys:=ARRAY[NEW.position_key,NEW.trading_key]; venues:=ARRAY[NEW.venue];
  WHEN 'fiat_versions' THEN
   IF NOT NEW.enabled THEN RETURN NEW; END IF;
   codes:=ARRAY[NEW.currency];
  WHEN 'instrument_versions' THEN
   IF NEW.definition->>'Enabled'='false' THEN RETURN NEW; END IF;
   codes:=string_to_array(NEW.pair,'/')||string_to_array(NEW.definition->>'Spot','/')||string_to_array(NEW.definition->>'FX','/');
  WHEN 'trading_policies' THEN
   codes:=string_to_array(NEW.pair,'/');
   keys:=ARRAY[NEW.definition->>'ClientAccount',NEW.definition->>'TradingAccount'];
   -- A route's own leg can differ from the customer pair. Legacy routes
   -- without a symbol have no safe currency projection, so check all of them.
   IF EXISTS(SELECT FROM jsonb_array_elements(NULLIF(NEW.definition->'Routes','null'::jsonb)) x
         JOIN ledger_accounts a ON a.entity_id=e AND a.account_key=x->>'Inventory'
         WHERE NOT a.registry_active AND (NULLIF(x->>'Pair','') IS NULL OR a.currency=ANY(string_to_array(x->>'Pair','/')))) THEN
    RAISE EXCEPTION 'inactive inventory currency' USING ERRCODE='LP005';
   END IF;
   venues:=ARRAY(SELECT x->>'Venue' FROM jsonb_array_elements(NULLIF(NEW.definition->'Routes','null'::jsonb)) x);
 END CASE;
 IF EXISTS(SELECT FROM registry_codes c WHERE c.entity_id=e AND NOT c.active AND
  (c.kind='ENTITY' OR c.kind='CURRENCY' AND c.code=ANY(codes) OR c.kind='VENUE' AND c.code=ANY(venues)))
 OR EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=e AND NOT a.registry_active AND
     ((a.account_key=ANY(keys) AND a.currency=ANY(codes))
      OR (a.account_key=ANY(quote_keys) AND a.currency=quote_currency))) THEN
  RAISE EXCEPTION 'inactive registry reference' USING ERRCODE='LP005';
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER registry_validate_new BEFORE INSERT ON ledger_accounts FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_pending BEFORE INSERT OR UPDATE ON registry_pending FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_usage BEFORE INSERT ON capacity_usage FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_budget BEFORE INSERT ON budget_currencies FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_head BEFORE INSERT OR UPDATE OF policy ON budget_heads FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_stock BEFORE INSERT ON hedge_inventory FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_plan BEFORE INSERT ON hedge_plans FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_order BEFORE INSERT ON venue_orders FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_fix BEFORE INSERT OR UPDATE OF enabled ON fx_trade_heads FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_fiat BEFORE INSERT ON fiat_versions FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_product BEFORE INSERT ON instrument_versions FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();
CREATE TRIGGER registry_validate_policy BEFORE INSERT ON trading_policies FOR EACH ROW EXECUTE FUNCTION registry_live_inputs();

CREATE VIEW registry_current_routes AS
 SELECT DISTINCT ON(entity_id,institution_id,subject_id,pair) entity_id,institution_id,subject_id,pair,definition
 FROM trading_policies ORDER BY entity_id,institution_id,subject_id,pair,revision DESC;
CREATE VIEW registry_current_products AS
 SELECT DISTINCT ON(entity_id,institution_id,pair) entity_id,institution_id,pair,definition
 FROM instrument_versions ORDER BY entity_id,institution_id,pair,revision DESC;
CREATE VIEW registry_busy_accounts AS
 SELECT entity_id,account_key,currency FROM registry_pending
 UNION ALL SELECT h.entity_id,h.ledger_key,h.asset FROM hedge_inventory h WHERE h.available<>0 OR h.refresh_required
 UNION ALL SELECT i.entity_id,i.ledger_key,i.asset FROM hedge_inventory i JOIN hedge_holds h
  ON (i.entity_id,i.venue,i.venue_account,i.asset)=(h.entity_id,h.venue,h.venue_account,h.asset) WHERE h.held>0
 UNION ALL SELECT o.entity_id,k.account_key,c.currency FROM venue_orders o
  CROSS JOIN LATERAL unnest(ARRAY[o.inventory_account,o.trading_account]) k(account_key)
  CROSS JOIN LATERAL unnest(string_to_array(o.pair,'/')) c(currency) WHERE o.in_flight>0
 UNION ALL SELECT p.entity_id,k.account_key,c.currency FROM hedge_plans p
  CROSS JOIN LATERAL unnest(ARRAY[p.inventory_account,p.trading_account,p.expense_account]) k(account_key)
  CROSS JOIN LATERAL unnest(string_to_array(p.instrument,'/')) c(currency)
  WHERE EXISTS(SELECT FROM pending_hedges h WHERE (p.entity_id,p.id)=(h.entity_id,h.plan_id))
   OR EXISTS(SELECT FROM hedge_review_accounts r WHERE (r.entity_id,r.venue,r.venue_account)=(p.entity_id,p.venue,p.venue_account))
 UNION ALL SELECT h.entity_id,k.account_key,c.currency FROM fx_trade_heads h
  CROSS JOIN LATERAL unnest(ARRAY[h.position_key,h.trading_key]) k(account_key)
  CROSS JOIN LATERAL unnest(string_to_array(h.pair,'/')) c(currency) WHERE h.enabled OR h.review
 UNION ALL SELECT entity_id,unnest(ARRAY[collateral_key,expense_key]),split_part(pair,'/',2)
  FROM fx_trade_heads WHERE enabled OR review
 UNION ALL SELECT r.entity_id,k.account_key,c.currency FROM registry_current_routes r
  CROSS JOIN LATERAL unnest(ARRAY[definition->>'ClientAccount',definition->>'TradingAccount']) k(account_key)
  CROSS JOIN LATERAL unnest(string_to_array(r.pair,'/')) c(currency)
 UNION ALL SELECT r.entity_id,a.account_key,a.currency FROM registry_current_routes r
  CROSS JOIN LATERAL jsonb_array_elements(NULLIF(r.definition->'Routes','null'::jsonb)) x
  JOIN ledger_accounts a ON a.entity_id=r.entity_id AND a.account_key=x->>'Inventory'
    AND (NULLIF(x->>'Pair','') IS NULL OR a.currency=ANY(string_to_array(x->>'Pair','/')));

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE registry_guards,registry_codes,registry_externals,registry_events,registry_pending,ledger_accounts IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM registry_guards) OR EXISTS(SELECT FROM registry_codes) OR EXISTS(SELECT FROM registry_externals)
   OR EXISTS(SELECT FROM registry_events) OR EXISTS(SELECT FROM registry_pending) OR EXISTS(SELECT FROM ledger_accounts WHERE NOT registry_active) THEN
  RAISE EXCEPTION 'refusing to drop a live registry' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd
DROP VIEW registry_busy_accounts,registry_current_routes,registry_current_products;
DROP TRIGGER registry_validate_policy ON trading_policies;
DROP TRIGGER registry_validate_product ON instrument_versions;
DROP TRIGGER registry_validate_fiat ON fiat_versions;
DROP TRIGGER registry_validate_fix ON fx_trade_heads;
DROP TRIGGER registry_validate_order ON venue_orders;
DROP TRIGGER registry_validate_plan ON hedge_plans;
DROP TRIGGER registry_validate_usage ON capacity_usage;
DROP TRIGGER registry_validate_budget ON budget_currencies;
DROP TRIGGER registry_validate_head ON budget_heads;
DROP TRIGGER registry_validate_stock ON hedge_inventory;
DROP TRIGGER registry_validate_new ON ledger_accounts;
DROP TRIGGER registry_no_bypass ON ledger_accounts;
DROP TRIGGER registry_no_inactive_posting ON ledger_accounts;
DROP TABLE registry_pending,registry_events,registry_bindings,registry_externals,registry_codes,registry_guards;
DROP FUNCTION registry_live_inputs(),registry_ledger_guard(),registry_venue_complete();
ALTER TABLE ledger_accounts DROP CONSTRAINT ledger_registry_state,DROP COLUMN registry_active,
 DROP COLUMN registry_revision,DROP COLUMN registry_updated_at;

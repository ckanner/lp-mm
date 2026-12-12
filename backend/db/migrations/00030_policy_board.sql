-- +goose Up
-- Every migrated entity starts closed. The old schema is replayable offline,
-- but an empty or expired approval on this schema is never an authorization.
ALTER TABLE risk_books ADD COLUMN ops_policy jsonb NOT NULL DEFAULT '{}'::jsonb
 CHECK (jsonb_typeof(ops_policy)='object');

INSERT INTO risk_books(entity_id) SELECT entity_id FROM quote_guards ON CONFLICT DO NOTHING;
-- +goose StatementBegin
CREATE FUNCTION ensure_policy_book() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO risk_books(entity_id) VALUES(NEW.entity_id) ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER seed_policy_book AFTER INSERT ON quote_guards FOR EACH ROW EXECUTE FUNCTION ensure_policy_book();

CREATE TABLE ops_policy_versions (
 entity_id text NOT NULL REFERENCES risk_books, revision bigint NOT NULL CHECK(revision>0),
 actor text NOT NULL, proof text NOT NULL, imported boolean NOT NULL,
 profile jsonb NOT NULL, payload jsonb NOT NULL,
 changed_us bigint NOT NULL, PRIMARY KEY(entity_id,revision),
 CHECK (profile->>'Entity'=entity_id AND (profile->>'Revision')::bigint=revision AND
        (profile->>'ChangedUS')::bigint=changed_us AND profile->>'Proof'=proof AND profile->>'Actor'=actor)
);
CREATE UNIQUE INDEX ops_policy_proof ON ops_policy_versions(entity_id,proof) WHERE imported;
CREATE TRIGGER ops_policy_immutable BEFORE UPDATE OR DELETE ON ops_policy_versions
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE ops_resume_proofs (
 entity_id text NOT NULL, revision bigint NOT NULL, proof text NOT NULL,
 verifier text NOT NULL, writer text NOT NULL, required text[] NOT NULL CHECK(cardinality(required)>0), until_us bigint NOT NULL,
 captured_us bigint NOT NULL CHECK(captured_us>0),
 verified_us bigint NOT NULL CHECK(verified_us>=captured_us AND verified_us<until_us),
 fingerprint text NOT NULL CHECK(fingerprint ~ '^[0-9a-f]{64}$'),
 PRIMARY KEY (entity_id,proof), FOREIGN KEY(entity_id,revision) REFERENCES execution_controls
);
CREATE TRIGGER ops_resume_immutable BEFORE UPDATE OR DELETE ON ops_resume_proofs
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- An external verifier compares this cut with its independent records. Do not
-- infer verification by snapshotting whatever happens to exist at import.
-- Hash stable identities, versions and exact decimals, never protected details.
-- +goose StatementBegin
CREATE FUNCTION ops_resume_hash(facts jsonb, captured_us bigint) RETURNS text
 LANGUAGE sql IMMUTABLE STRICT AS $$
 SELECT encode(sha256(convert_to((facts||jsonb_build_object('captured_us',captured_us))::text,'UTF8')),'hex')
$$;
-- +goose StatementEnd
CREATE VIEW ops_resume_state AS
 SELECT c.entity_id,c.revision,greatest(acks.last_ack,(b.ops_policy->>'ChangedUS')::bigint) AS verified_after,
   (b.ops_policy->>'UntilUS')::bigint AS policy_until,
   jsonb_build_object(
    'entity',c.entity_id,'halt',c.revision,'nodes',c.required,'acks',acks.receipts,'policy',b.ops_policy->'Revision',
    'positions',
    (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.instrument) FROM positions p WHERE p.entity_id=c.entity_id),
    'orders',(SELECT jsonb_agg(jsonb_build_array(o.id,o.venue,o.venue_account,o.client_order_id,o.pair,o.side,
       o.quantity,o.filled,o.in_flight,o.state,o.external_id,o.plan_id,o.fx_reference,o.limit_price,o.inventory_account,
       r.remote_id,r.applied_state,r.announced,r.terminal,r.review,r.trusted_seq,
       f.margin,f.fee_cap,fx.remote_id,fx.state,fx.filled) ORDER BY o.id)
     FROM venue_orders o
      LEFT JOIN LATERAL (SELECT * FROM hedge_reports z WHERE z.entity_id=o.entity_id AND z.order_id=o.id
                         ORDER BY z.id DESC LIMIT 1) r ON true
      LEFT JOIN fx_broker_holds f ON f.order_id=o.id
      LEFT JOIN LATERAL (SELECT * FROM fx_trade_received z WHERE z.order_id=o.id AND z.outcome IN ('APPLIED','STATUS')
                         ORDER BY z.id DESC LIMIT 1) fx ON true
     WHERE o.entity_id=c.entity_id AND o.state IN ('PENDING_SEND','SENDING','PARTIAL')),
    'holds',(SELECT jsonb_agg(jsonb_build_array(h.plan_id,h.asset,h.held,h.spent,h.stock_revision,
       p.instrument,p.side,p.quantity,p.venue,p.venue_account,p.client_order_id)
       ORDER BY h.plan_id,h.asset) FROM hedge_holds h JOIN hedge_plans p ON p.entity_id=h.entity_id AND p.id=h.plan_id WHERE h.entity_id=c.entity_id AND h.held>0),
    'inventory',(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.venue,i.venue_account,i.asset)
        FROM hedge_inventory i WHERE i.entity_id=c.entity_id),
    'accounts',(SELECT jsonb_agg(jsonb_build_array(e.id,e.revision,e.kind,e.provider,e.account_alias,e.active,
       a.account_key,a.currency,a.category,a.owner_key,a.subaccount,a.registry_revision,a.registry_active,a.balance,m.role)
       ORDER BY e.id,a.account_key,a.currency)
     FROM ledger_accounts a LEFT JOIN registry_bindings m USING(entity_id,account_key,currency)
       LEFT JOIN registry_externals e ON m.entity_id=e.entity_id AND m.external_id=e.id
     WHERE a.entity_id=c.entity_id AND a.category IN ('VENUE','BROKER','BANK') AND a.registry_active),
    'brokers',(SELECT jsonb_agg(jsonb_build_array(x.id,x.venue,x.venue_account,x.pair,x.revision,x.generation,x.enabled,
       x.review,x.changed_us,z.id,z.cut_us,z.matched,z.base,z.counter,z.deposit,z.used,z.credit)
       ORDER BY x.id) FROM fx_trade_heads x
       LEFT JOIN LATERAL (SELECT * FROM fx_broker_checks q WHERE q.head_id=x.id ORDER BY q.cut_us DESC LIMIT 1) z ON true
       WHERE x.entity_id=c.entity_id),
    'reviews',(SELECT jsonb_agg(jsonb_build_array(v.venue,v.venue_account) ORDER BY v.venue,v.venue_account)
       FROM hedge_review_accounts v WHERE v.entity_id=c.entity_id)
   ) AS facts
 FROM execution_controls c JOIN risk_books b USING(entity_id)
 CROSS JOIN LATERAL (
    SELECT max(a.ack_us) AS last_ack,count(*) AS accepted,
       jsonb_agg(jsonb_build_array(a.node_id,a.ack_us) ORDER BY a.node_id) AS receipts
    FROM execution_acks a WHERE a.entity_id=c.entity_id AND a.revision=c.revision
     AND a.node_id=ANY(c.required) AND a.ack_us>=c.changed_us
 ) acks
 WHERE c.halted AND cardinality(c.required)>0 AND acks.accepted=cardinality(c.required)
   AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
   AND b.ops_policy->>'Blocked'='false' AND (b.ops_policy->>'Revision')::bigint>0
   AND (b.ops_policy->>'FromUS')::bigint<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
   AND (b.ops_policy->>'UntilUS')::bigint>(extract(epoch FROM statement_timestamp())*1000000)::bigint;

-- A resume must not miss a concurrent insert, including a legacy order or
-- new account that has no row to lock yet. Ordinary fact writers share one
-- transaction lock per entity, so they never queue behind each other here.
-- The resume takes the exclusive side BEFORE re-reading in READ COMMITTED,
-- and only then requests the independent T24 command lock. A halt never
-- acquires this lock. No writer locks or network waits inside the fence.
-- +goose StatementBegin
CREATE FUNCTION fence_resume_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME IN ('fx_trade_received','fx_broker_checks') THEN
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('lpmm/resume/'||h.entity_id,0))
      FROM fx_trade_heads h WHERE h.id=NEW.head_id;
 ELSE
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('lpmm/resume/'||NEW.entity_id,0));
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER resume_position AFTER INSERT OR UPDATE ON positions
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_inventory AFTER INSERT OR UPDATE ON hedge_inventory
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_fx_check AFTER INSERT ON fx_broker_checks
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_fx_report AFTER INSERT ON fx_trade_received
 FOR EACH ROW WHEN (NEW.order_id IS NOT NULL AND NEW.outcome IN ('APPLIED','STATUS')) EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_order AFTER INSERT OR UPDATE ON venue_orders
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_hold AFTER INSERT OR UPDATE ON hedge_holds
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_report AFTER INSERT ON hedge_reports
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_policy AFTER UPDATE OF ops_policy ON risk_books
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_venue AFTER INSERT OR UPDATE ON registry_externals
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_binding AFTER INSERT ON registry_bindings
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_ledger AFTER INSERT OR UPDATE ON ledger_accounts
 FOR EACH ROW WHEN (NEW.category IN ('VENUE','BROKER','BANK')) EXECUTE FUNCTION fence_resume_change();
CREATE TRIGGER resume_broker AFTER INSERT OR UPDATE OF revision,generation,enabled,review,changed_us ON fx_trade_heads
 FOR EACH ROW EXECUTE FUNCTION fence_resume_change();

-- A disabled dictionary code, exchange or ledger binding invalidates every
-- earlier authorization under that entity. Re-enabling requires new evidence.
-- +goose StatementBegin
CREATE FUNCTION invalidate_ops_policy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE risk_books SET ops_policy=ops_policy||'{"Blocked":true}'::jsonb
 WHERE entity_id=NEW.entity_id AND ops_policy->>'Blocked'='false';
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER deny_invalid_venue AFTER UPDATE OF active ON registry_externals
 FOR EACH ROW WHEN (NOT NEW.active) EXECUTE FUNCTION invalidate_ops_policy();
CREATE TRIGGER deny_invalid_code AFTER UPDATE OF active ON registry_codes
 FOR EACH ROW WHEN (NOT NEW.active) EXECUTE FUNCTION invalidate_ops_policy();
CREATE TRIGGER deny_invalid_account AFTER UPDATE OF registry_active ON ledger_accounts
 FOR EACH ROW WHEN (NOT NEW.registry_active) EXECUTE FUNCTION invalidate_ops_policy();

-- Availability is computed at the inspection cut. It cannot turn a stale
-- market green using an old boolean in the approved policy.
CREATE VIEW ops_check_settings AS
 WITH live AS (
  SELECT x.*, (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us
  FROM risk_books b JOIN ops_policy_versions x ON b.entity_id=x.entity_id AND (b.ops_policy->>'Revision')::bigint=x.revision
  WHERE b.ops_policy->>'Blocked'='false'
 )
 SELECT l.entity_id,l.revision::text AS revision,jsonb_set(l.payload,'{routes}',(
  SELECT jsonb_agg(r.value||jsonb_build_object('available',coalesce(
    m.active AND m.captured_us>0 AND l.at_us>=m.captured_us AND (h.definition->>'Enabled')::boolean AND
    NOT EXISTS(SELECT FROM jsonb_array_elements(coalesce(nullif(h.definition->'Pauses','null'::jsonb),'[]'::jsonb)) a
      WHERE (a->>'Start')::bigint<=l.at_us AND (a->>'End')::bigint>m.opened_us) AND
    ((h.definition#>>'{Hours,Always}')::boolean OR EXISTS(
       SELECT FROM jsonb_array_elements(coalesce(nullif(h.definition#>'{Hours,Sessions}','null'::jsonb),'[]'::jsonb)) a
       WHERE (a->>'Start')::bigint<=m.opened_us AND (a->>'End')::bigint>l.at_us)) AND
    l.at_us<m.captured_us+least((s.value->>'TTLMS')::numeric*1000,(h.definition->>'TTL')::numeric/1000) AND
    NOT EXISTS(SELECT FROM jsonb_array_elements(coalesce(nullif(spec.w->'Pauses','null'::jsonb),'[]'::jsonb)) a
      WHERE (a->>'Start')::bigint<=l.at_us AND (a->>'End')::bigint>m.captured_us) AND
    ((spec.w#>>'{Hours,Always}')::boolean OR EXISTS(
       SELECT FROM jsonb_array_elements(coalesce(nullif(spec.w#>'{Hours,Sessions}','null'::jsonb),'[]'::jsonb)) a
       WHERE (a->>'Start')::bigint<=m.captured_us AND (a->>'End')::bigint>l.at_us)),false)) ORDER BY r.ord)
  FROM jsonb_array_elements(l.payload->'routes') WITH ORDINALITY r(value,ord)
  JOIN jsonb_array_elements(l.profile->'Sources') WITH ORDINALITY s(value,ord) USING(ord)
  CROSS JOIN LATERAL (SELECT s.value->'Schedules'->(s.value->>'Schedule') AS w) spec
  LEFT JOIN market_heads m ON m.venue=r.value->>'venue' AND m.pair=r.value->>'instrument'
  LEFT JOIN market_source_versions h USING(venue,pair,revision)
 )) AS payload FROM live l
 WHERE (l.profile->>'FromUS')::bigint<=l.at_us AND (l.profile->>'UntilUS')::bigint>l.at_us;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
 LOCK TABLE ops_policy_versions,ops_resume_proofs IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_policy_versions) OR EXISTS(SELECT FROM ops_resume_proofs) THEN
  RAISE EXCEPTION 'operational approvals exist' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP VIEW ops_check_settings,ops_resume_state;
DROP TRIGGER resume_position ON positions;
DROP TRIGGER resume_inventory ON hedge_inventory;
DROP TRIGGER resume_fx_check ON fx_broker_checks;
DROP TRIGGER resume_fx_report ON fx_trade_received;
DROP TRIGGER resume_order ON venue_orders;
DROP TRIGGER resume_hold ON hedge_holds;
DROP TRIGGER resume_report ON hedge_reports;
DROP TRIGGER resume_policy ON risk_books;
DROP TRIGGER resume_venue ON registry_externals;
DROP TRIGGER resume_binding ON registry_bindings;
DROP TRIGGER resume_ledger ON ledger_accounts;
DROP TRIGGER resume_broker ON fx_trade_heads;
DROP FUNCTION fence_resume_change(),ops_resume_hash(jsonb,bigint);
DROP TRIGGER seed_policy_book ON quote_guards;
DROP FUNCTION ensure_policy_book();
DROP TRIGGER deny_invalid_venue ON registry_externals;
DROP TRIGGER deny_invalid_code ON registry_codes;
DROP TRIGGER deny_invalid_account ON ledger_accounts;
DROP FUNCTION invalidate_ops_policy();
DROP TABLE ops_resume_proofs,ops_policy_versions;
ALTER TABLE risk_books DROP COLUMN ops_policy;

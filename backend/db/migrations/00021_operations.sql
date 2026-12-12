-- +goose Up
-- A request is visible only when both its business facts and the exact
-- authenticated response commit. One entity-wide key, actor-private receipt.
CREATE TABLE ops_commands (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, actor text NOT NULL, operation_id text NOT NULL,
 auth_revision bigint NOT NULL CHECK(auth_revision>0), action text NOT NULL,
 fingerprint text NOT NULL CHECK(length(fingerprint)=64),
 started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(entity_id,operation_id),UNIQUE(entity_id,id)
);
CREATE INDEX ops_action_log ON ops_commands(entity_id,action,id DESC);
CREATE TABLE ops_receipts (
 command_id bigint PRIMARY KEY,
 entity_id text NOT NULL,
 party text NOT NULL, subject_id text NOT NULL, account_key text NOT NULL, global_access boolean NOT NULL,
 receipt jsonb NOT NULL CHECK(jsonb_typeof(receipt)='object' AND receipt ? 'audit' AND receipt ? 'operationId'),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(entity_id,command_id) REFERENCES ops_commands(entity_id,id)
);
ALTER TABLE ops_commands ADD CONSTRAINT operations_must_complete
 FOREIGN KEY(id) REFERENCES ops_receipts(command_id) DEFERRABLE INITIALLY DEFERRED;
CREATE TRIGGER ops_intent_immutable BEFORE UPDATE OR DELETE ON ops_commands FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER ops_receipt_immutable BEFORE UPDATE OR DELETE ON ops_receipts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Whitelisted projections bind each editable resource to one concrete
-- versioned policy field. No JSON path or SQL fragment comes from a user.
CREATE VIEW ops_catalogue AS
WITH instruments AS (
 SELECT DISTINCT ON(entity_id,institution_id,pair) entity_id,institution_id,pair,revision,definition
 FROM instrument_versions ORDER BY entity_id,institution_id,pair,revision DESC
), prices AS (
 SELECT DISTINCT ON(entity_id,institution_id,subject_id,pair) entity_id,institution_id,subject_id,pair,revision,definition
 FROM trading_policies ORDER BY entity_id,institution_id,subject_id,pair,revision DESC
), available(entity_id,party,subject,section,kind,symbol,version,raw,unit,mode,used,policy,enabled) AS (
 SELECT b.entity_id,b.institution_id,'','parties',CASE WHEN b.policy->>'Mode'='CREDIT' THEN 'CREDIT_LIMIT' ELSE 'DEPOSIT_LIMIT' END,
    '',b.revision,coalesce(nullif(b.policy->>'CreditLine',''),b.policy->>'Absolute'),b.policy->>'Currency',
    b.policy->>'Mode',trim_scale(u.used)::text,b.policy,NOT coalesce((b.policy->>'Frozen')::boolean,false)
 FROM budget_heads b JOIN capacity_usage u USING(entity_id,institution_id) WHERE b.asset='' AND b.institution_id<>''
 UNION ALL SELECT b.entity_id,'','','settings',x.kind,'',b.revision,x.raw,b.policy->>'Currency','','',b.policy,true
 FROM budget_heads b CROSS JOIN LATERAL (VALUES ('SINGLE_LIMIT',b.policy->>'Single'),('DAILY_LIMIT',b.policy->>'Day')) x(kind,raw)
 WHERE b.institution_id=''
 UNION ALL SELECT b.entity_id,b.institution_id,'','risk',x.kind,b.asset,b.revision,x.raw,b.asset,'',trim_scale(b.net_qty)::text,b.policy,true
 FROM budget_heads b CROSS JOIN LATERAL (VALUES ('LONG_LIMIT',b.policy->>'Long'),('SHORT_LIMIT',b.policy->>'Short'),('QUANTITY_THRESHOLD',b.policy->>'Threshold')) x(kind,raw)
 WHERE b.asset<>''
 UNION ALL SELECT p.entity_id,p.institution_id,p.subject_id,'prices','PAIR_BPS',p.pair,p.revision,
    coalesce(nullif(p.definition->>'PairBPS',''),p.definition->>'GlobalBPS'),'bps','','',p.definition,true FROM prices p
 UNION ALL SELECT i.entity_id,i.institution_id,'','pairs','PAIR_ENABLED',i.pair,i.revision,
    i.definition->>'Enabled','','','',coalesce(v.definition,i.definition),(i.definition->>'Enabled')::boolean
 FROM instruments i LEFT JOIN LATERAL (
   SELECT z.definition FROM instrument_versions z WHERE z.entity_id=i.entity_id AND z.institution_id=i.institution_id
      AND z.pair=i.pair AND (z.definition->>'Enabled')::boolean ORDER BY z.revision DESC LIMIT 1
 ) v ON true
 UNION ALL SELECT p.entity_id,'','','positions','POSITION',p.instrument,p.revision,trim_scale(p.net)::text,
    split_part(p.instrument,'/',1),'','','{}'::jsonb,NOT p.stopped FROM positions p WHERE p.revision>0
)
SELECT *,kind||'-'||left(encode(sha256(convert_to(concat_ws('|',entity_id,kind,party,subject,symbol),'UTF8')),'hex'),24) AS resource_id FROM available;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_commands,ops_receipts IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_commands) THEN RAISE EXCEPTION 'operation receipts exist' USING ERRCODE='LP007'; END IF;
END $$;
-- +goose StatementEnd
DROP VIEW ops_catalogue;
DROP TABLE ops_receipts,ops_commands;

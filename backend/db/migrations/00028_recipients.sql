-- +goose Up
CREATE TABLE registry_recipients(
 row_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 entity_id text NOT NULL,id text NOT NULL,owner_kind text NOT NULL,party text NOT NULL,
 currency text NOT NULL,channel text NOT NULL,network text NOT NULL,address text NOT NULL,tag text NOT NULL,
 bank_holder text NOT NULL,bank_name text NOT NULL,region text NOT NULL,
 bank_last4 text NOT NULL,bank_index text NOT NULL,key_id text NOT NULL,protected_number bytea NOT NULL,
 target_ref text NOT NULL CHECK(target_ref ~ '^[a-f0-9]{64}$'),
 active boolean NOT NULL DEFAULT true,revision bigint NOT NULL DEFAULT 1,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),disabled_at timestamptz,
 PRIMARY KEY(entity_id,id),
 CHECK((owner_kind='CUSTOMER' AND party<>'') OR (owner_kind='OWN' AND party='')),
 CHECK((active AND revision=1 AND disabled_at IS NULL) OR
       (NOT active AND revision=2 AND disabled_at IS NOT NULL AND disabled_at>=created_at)),
 CHECK((network='' AND address='' AND tag='' AND bank_holder<>'' AND bank_name<>'' AND region ~ '^[A-Z]{2}$'
        AND bank_last4 ~ '^[0-9]{4}$' AND bank_index ~ '^[a-f0-9]{64}$'
        AND key_id<>'' AND octet_length(protected_number)>=36)
    OR (network<>'' AND network=channel AND address<>'' AND bank_holder='' AND bank_name='' AND region='' AND bank_last4=''
        AND bank_index='' AND key_id='' AND octet_length(protected_number)=0))
);
CREATE UNIQUE INDEX registry_recipient_once ON registry_recipients(entity_id,target_ref) WHERE active;
CREATE TRIGGER registry_recipient_identity BEFORE DELETE OR UPDATE OF row_id,entity_id,id,owner_kind,party,currency,channel,
 network,address,tag,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,target_ref,created_at ON registry_recipients
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TRIGGER registry_recipient_forward BEFORE UPDATE ON registry_recipients
 FOR EACH ROW WHEN (NOT OLD.active OR NEW.active) EXECUTE FUNCTION reject_fact_mutation();

-- Disclosure is issued only after the audit and proof have committed. Its
-- number is never persisted here, and a receipt replay cannot issue it again.
CREATE TABLE registry_reveals(
 entity_id text NOT NULL,reveal_id text NOT NULL,actor text NOT NULL,auth_revision bigint NOT NULL,
 session_ref text NOT NULL CHECK(session_ref ~ '^[0-9a-f]{64}$'),
 target text NOT NULL CHECK(target IN ('EXTERNAL','RECIPIENT')),target_id text NOT NULL,target_revision bigint NOT NULL,
 operation_id text NOT NULL,leg_id text NOT NULL,currency text NOT NULL,amount_text text NOT NULL,ledger_key text NOT NULL,
 external_id text NOT NULL,external_revision text NOT NULL,issued_at timestamptz NOT NULL,
 expires_at timestamptz NOT NULL CHECK(expires_at>issued_at),
 PRIMARY KEY(entity_id,reveal_id),
 CHECK((target='EXTERNAL' AND operation_id='' AND leg_id='' AND amount_text='' AND currency='' AND ledger_key=''
         AND external_id='' AND external_revision='')
    OR (target='RECIPIENT' AND operation_id<>'' AND leg_id<>'' AND amount_text<>'' AND currency<>'' AND ledger_key<>''
        AND external_id<>'' AND external_revision<>''))
);
CREATE TRIGGER registry_reveal_immutable BEFORE UPDATE OR DELETE ON registry_reveals
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE registry_movements(
 entity_id text NOT NULL,operation_id text NOT NULL,leg_id text NOT NULL,actor text NOT NULL,
 direction text NOT NULL CHECK(direction IN ('INBOUND','OUTBOUND')),
 owner_kind text NOT NULL,party text NOT NULL,channel text NOT NULL,network text NOT NULL,
 ledger_key text NOT NULL,currency text NOT NULL,amount_text text NOT NULL,
 external_id text NOT NULL,external_revision bigint NOT NULL,recipient_id text,recipient_revision bigint NOT NULL,
 target_ref text NOT NULL,reveal_id text,occurred_at timestamptz NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(entity_id,operation_id,leg_id),UNIQUE(entity_id,reveal_id),
 FOREIGN KEY(entity_id,external_id) REFERENCES registry_externals,
 FOREIGN KEY(entity_id,ledger_key,currency) REFERENCES registry_bindings,
 FOREIGN KEY(entity_id,recipient_id) REFERENCES registry_recipients,
 FOREIGN KEY(entity_id,reveal_id) REFERENCES registry_reveals,
 CHECK((owner_kind='CUSTOMER' AND party<>'') OR (owner_kind='OWN' AND party='')),
 CHECK((direction='INBOUND' AND recipient_id IS NULL AND recipient_revision=0 AND target_ref='' AND reveal_id IS NULL)
  OR (direction='OUTBOUND' AND recipient_id IS NOT NULL AND recipient_revision>0 AND target_ref ~ '^[a-f0-9]{64}$'
      AND (network='')=(reveal_id IS NOT NULL)))
);
CREATE TRIGGER registry_payment_immutable BEFORE UPDATE OR DELETE ON registry_movements
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A single statement reads the authorizations, ledger balances and page
-- cursor at one MVCC cut. Only this explicit allow-list reaches the UI.
CREATE VIEW registry_account_view AS
 SELECT a.entity_id,a.id AS row_id,a.account_key,a.currency,a.category,a.owner_key,a.subaccount,
  COALESCE(b.role,CASE WHEN a.category='BROKER' AND a.subaccount LIKE '%.margin' THEN 'BROKER_MARGIN'
      WHEN a.category='BROKER' AND a.subaccount LIKE '%.position' THEN 'BROKER_POSITION' ELSE a.category END) AS role,
  b.external_id,trim_scale(a.balance)::text AS balance,a.registry_active AS active,
  a.registry_revision AS revision,a.registry_updated_at AS updated_at
 FROM ledger_accounts a LEFT JOIN registry_bindings b ON
  (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency);
CREATE VIEW registry_account_json AS
 SELECT a.*,jsonb_strip_nulls(jsonb_build_object(
  'role',role,'currency',currency,'ledgerKey',account_key,'category',category,
  'owner',owner_key,'subaccount',subaccount,'externalId',external_id,'balance',balance,
  'name',concat_ws(' / ',role,owner_key,subaccount,currency),
  'status',CASE WHEN active THEN 'ACTIVE' ELSE 'DISABLED' END,'version',revision::text,
  'updatedAt',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))) AS body
 FROM registry_account_view a;

CREATE VIEW registry_page_rows AS
 SELECT 'accounts'::text AS resource,entity_id,row_id,account_key AS id,role AS kind,active,revision,updated_at,
  ''::text AS display_name,''::text AS owner_kind,CASE WHEN category IN ('CLIENT','MARGIN') THEN owner_key ELSE '' END AS party,
  currency,''::text AS channel,ARRAY[account_key] AS accounts,body
 FROM registry_account_json
 UNION ALL
 SELECT 'dictionaries',entity_id,row_id,code,kind,active,revision,updated_at,display_name,'','','','','{}'::text[],
  jsonb_build_object('kind',kind,'code',code,'name',display_name,'channelType',channel_type)
 FROM registry_codes
 UNION ALL
 SELECT 'externals',e.entity_id,e.row_id,e.id,e.kind,e.active,e.revision,COALESCE(e.disabled_at,e.created_at),e.display_name,'','','','',
  b.keys,jsonb_strip_nulls(jsonb_build_object('id',e.id,'kind',e.kind,'name',e.display_name,'provider',e.provider,'accountAlias',e.account_alias,
    'bank',CASE WHEN e.kind='BANK' THEN jsonb_build_object('holder',e.bank_holder,'bankName',e.bank_name,'region',e.region,'last4',e.bank_last4) END,
    'accounts',b.items))
 FROM registry_externals e JOIN LATERAL (
  SELECT array_agg(a.account_key) AS keys,jsonb_agg(a.body ORDER BY a.role,a.currency) AS items
  FROM registry_account_json a WHERE a.entity_id=e.entity_id AND a.external_id=e.id
 ) b ON b.items IS NOT NULL
 UNION ALL
 SELECT 'recipients',entity_id,row_id,id,''::text,active,revision,COALESCE(disabled_at,created_at),'',owner_kind,party,currency,channel,'{}'::text[],
  jsonb_strip_nulls(jsonb_build_object('id',id,'ownerKind',owner_kind,'party',party,'currency',currency,'channel',channel,
   'network',network,'address',address,'tag',tag,
   'bank',CASE WHEN network='' THEN jsonb_build_object('holder',bank_holder,'bankName',bank_name,'region',region,'last4',bank_last4) END))
 FROM registry_recipients;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE registry_recipients,registry_reveals,registry_movements IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM registry_recipients) OR EXISTS(SELECT FROM registry_reveals) OR EXISTS(SELECT FROM registry_movements) THEN
  RAISE EXCEPTION 'refusing to discard beneficiary history' USING ERRCODE='LP007';
 END IF;
END;
$$;
-- +goose StatementEnd
DROP VIEW registry_page_rows,registry_account_json,registry_account_view;
DROP TABLE registry_movements,registry_reveals,registry_recipients;

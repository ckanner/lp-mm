-- name: EditRegistry :exec
INSERT INTO registry_guards(entity_id) VALUES($1)
ON CONFLICT(entity_id) DO UPDATE SET entity_id=excluded.entity_id;

-- name: ShareRegistry :one
SELECT entity_id FROM registry_guards WHERE entity_id=$1 FOR SHARE;

-- name: RegistryDependencies :one
SELECT (
 EXISTS(SELECT FROM registry_codes c WHERE c.entity_id=sqlc.arg(entity) AND c.kind='ENTITY' AND c.active)
 AND (sqlc.arg(provider)::text='' OR EXISTS(SELECT FROM registry_codes c WHERE c.entity_id=sqlc.arg(entity)
   AND c.kind=sqlc.arg(kind) AND c.code=sqlc.arg(provider) AND c.channel_type=sqlc.arg(channel_type) AND c.active))
 AND NOT EXISTS(SELECT FROM unnest(sqlc.arg(assets)::text[]) a WHERE NOT EXISTS(
   SELECT FROM registry_codes c WHERE c.entity_id=sqlc.arg(entity) AND c.kind='CURRENCY' AND c.code=a AND c.active))
 AND (sqlc.arg(party)::text='' OR EXISTS(SELECT FROM capacity_usage u
   WHERE u.entity_id=sqlc.arg(entity) AND u.institution_id=sqlc.arg(party)))
 )::boolean AS valid;

-- name: CreateRegistryCode :exec
INSERT INTO registry_codes(entity_id,kind,code,display_name,channel_type) VALUES ($1,$2,$3,$4,$5);

-- name: ChangeRegistryCode :one
WITH old_code AS MATERIALIZED (
 SELECT cc.* FROM registry_codes cc WHERE cc.entity_id=sqlc.arg(entity) AND cc.kind=sqlc.arg(kind) AND cc.code=sqlc.arg(code)
 AND cc.revision=sqlc.arg(expected) AND cc.active
)
UPDATE registry_codes c SET active=sqlc.arg(keep_active)::boolean,
 display_name=CASE WHEN sqlc.arg(keep_active) THEN sqlc.arg(new_name)::text ELSE c.display_name END,
 revision=c.revision+1,updated_at=clock_timestamp()
FROM old_code o WHERE o.row_id=c.row_id RETURNING o.display_name AS previous,c.revision;

-- name: RegistryCodeBusy :one
SELECT (
 CASE sqlc.arg(kind)::text
  WHEN 'ENTITY' THEN
   EXISTS(SELECT FROM registry_codes c WHERE c.entity_id=sqlc.arg(entity) AND c.active AND c.kind<>'ENTITY')
   OR EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.registry_active)
   OR EXISTS(SELECT FROM capacity_usage u WHERE u.entity_id=sqlc.arg(entity))
  WHEN 'CURRENCY' THEN
   EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.currency=sqlc.arg(code) AND a.registry_active)
   OR EXISTS(SELECT FROM registry_recipients r WHERE r.entity_id=sqlc.arg(entity) AND r.currency=sqlc.arg(code) AND r.active)
   OR EXISTS(SELECT FROM capacity_usage u WHERE u.entity_id=sqlc.arg(entity) AND u.currency=sqlc.arg(code))
   OR EXISTS(SELECT FROM budget_currencies c WHERE c.entity_id=sqlc.arg(entity) AND c.currency=sqlc.arg(code))
   OR EXISTS(SELECT FROM budget_heads h WHERE h.entity_id=sqlc.arg(entity)
      AND (h.asset=sqlc.arg(code) OR h.policy->>'Currency'=sqlc.arg(code)))
   OR COALESCE((SELECT f.enabled FROM fiat_versions f WHERE f.entity_id=sqlc.arg(entity) AND f.currency=sqlc.arg(code)
                ORDER BY f.revision DESC LIMIT 1),false)
   OR EXISTS(SELECT FROM registry_current_products p WHERE p.entity_id=sqlc.arg(entity) AND p.definition->>'Enabled'='true'
       AND (sqlc.arg(code)=ANY(string_to_array(p.pair,'/')) OR sqlc.arg(code)=ANY(string_to_array(p.definition->>'Spot','/'))
        OR sqlc.arg(code)=ANY(string_to_array(p.definition->>'FX','/'))))
   OR EXISTS(SELECT FROM registry_current_routes p WHERE p.entity_id=sqlc.arg(entity)
       AND sqlc.arg(code)=ANY(string_to_array(p.pair,'/')))
  WHEN 'VENUE' THEN
   EXISTS(SELECT FROM registry_externals e WHERE e.entity_id=sqlc.arg(entity) AND e.active
      AND e.kind<>'BANK' AND e.provider=sqlc.arg(code))
   OR EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.registry_active
     AND a.category IN ('VENUE','BROKER') AND a.owner_key=sqlc.arg(code))
   OR EXISTS(SELECT FROM registry_current_routes r CROSS JOIN LATERAL
       jsonb_array_elements(NULLIF(r.definition->'Routes','null'::jsonb)) v
       WHERE r.entity_id=sqlc.arg(entity) AND v->>'Venue'=sqlc.arg(code))
  ELSE
   EXISTS(SELECT FROM registry_externals e WHERE e.entity_id=sqlc.arg(entity) AND e.active
      AND e.kind='BANK' AND e.provider=sqlc.arg(code))
   OR EXISTS(SELECT FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.registry_active
     AND a.category='BANK' AND a.owner_key=sqlc.arg(code))
   OR EXISTS(SELECT FROM registry_recipients r WHERE r.entity_id=sqlc.arg(entity) AND r.channel=sqlc.arg(code) AND r.active)
 END)::boolean AS busy;

-- name: CreateRegistryExternal :exec
INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13);

-- name: CreateRegistryBinding :exec
INSERT INTO registry_bindings(entity_id,external_id,account_key,currency,role) VALUES($1,$2,$3,$4,$5);

-- name: RegistryLedger :one
SELECT account_key,registry_active,trim_scale(balance)::text AS balance,registry_revision,
 (extract(epoch FROM registry_updated_at)*1000000)::bigint AS changed_us FROM ledger_accounts a
 WHERE entity_id=$1 AND category=$2 AND owner_key=$3 AND subaccount=$4 AND currency=$5
 AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC' FOR UPDATE;

-- name: ReservedLedger :one
-- Tell a wallet account apart from a missing or already changed one.
SELECT EXISTS(SELECT FROM ledger_accounts a
 WHERE entity_id=$1 AND category=$2 AND owner_key=$3 AND subaccount=$4 AND currency=$5
 AND NOT coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC')::boolean AS reserved;

-- name: CloseRegistryLedger :one
-- The five-part dimension is unique. Historical keys may predate Preview.
UPDATE ledger_accounts a SET registry_active=false,registry_revision=registry_revision+1,registry_updated_at=clock_timestamp()
 WHERE a.entity_id=sqlc.arg(entity) AND a.currency=sqlc.arg(currency)
 AND a.category=sqlc.arg(category) AND a.owner_key=sqlc.arg(owner_key) AND a.subaccount=sqlc.arg(sub)
 AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
 AND a.registry_active AND a.registry_revision=sqlc.arg(expected) AND a.balance=0
 -- The opening digest covers the whole customer. Even on replay it must
 -- still have one active settlement key and one active clearing key.
 -- A legacy route names only its settlement key. Until both sides have
 -- cleared, the separate UNALLOCATED key is required for either currency.
 AND NOT (a.category='CLIENT' AND (
    EXISTS(SELECT FROM registry_events e WHERE e.entity_id=a.entity_id AND e.resource_id=a.owner_key
      AND e.section='accounts' AND e.action='OPEN_CLIENT')
    OR (a.subaccount='UNALLOCATED' AND EXISTS(SELECT FROM registry_current_routes r
      WHERE r.entity_id=a.entity_id AND r.institution_id=a.owner_key AND a.currency=ANY(string_to_array(r.pair,'/'))))
    -- Two payments can net to zero before assignment. A released
    -- obligation may also be reopened by a later bank return. Retain
    -- actual posting keys until the corresponding facts are reversed.
    OR EXISTS(SELECT FROM cash_evidence ce
      WHERE ce.entity_id=a.entity_id AND ce.institution_id=a.owner_key
      AND ce.counter_key=a.account_key AND ce.currency=a.currency
      AND NOT EXISTS(SELECT FROM cash_corrections cc WHERE cc.entity_id=ce.entity_id AND cc.evidence_id=ce.id))
    OR EXISTS(SELECT FROM entries line JOIN settlement_actions sa
        ON sa.entity_id=line.entity_id AND sa.journal_id=line.journal_id
      WHERE line.entity_id=a.entity_id AND line.account_key=a.account_key AND line.currency=a.currency
      AND sa.institution_id=a.owner_key AND sa.delta>0
      AND NOT EXISTS(SELECT FROM settlement_actions undone WHERE undone.entity_id=sa.entity_id AND undone.corrects_id=sa.id))
    OR EXISTS(SELECT FROM settlement_status o WHERE o.entity_id=a.entity_id AND o.institution_id=a.owner_key
      AND NOT o.released AND (
        (o.receive_currency=a.currency AND (a.subaccount='UNALLOCATED' OR a.account_key=o.receive_account))
        OR (o.pay_currency=a.currency AND (a.subaccount='UNALLOCATED' OR a.account_key=o.pay_account))))
 ))
 AND NOT EXISTS(SELECT FROM registry_bindings b WHERE b.entity_id=a.entity_id AND b.account_key=a.account_key AND b.currency=a.currency)
 AND NOT EXISTS(SELECT FROM registry_busy_accounts p WHERE p.entity_id=a.entity_id AND p.account_key=a.account_key AND p.currency=a.currency)
 RETURNING a.account_key;

-- name: CloseRegistryExternal :one
-- Lock every bound currency in posting order. Refuse any nonzero currency,
-- pending resource, inventory under review or live trading policy.
WITH bound AS MATERIALIZED (
 SELECT a.id,a.balance,a.account_key,a.currency,a.registry_active,
  coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC' AS institutional
 FROM ledger_accounts a JOIN registry_bindings b
  ON (b.entity_id,b.account_key,b.currency)=(a.entity_id,a.account_key,a.currency)
 WHERE b.entity_id=sqlc.arg(entity) AND b.external_id=sqlc.arg(external_id)
 ORDER BY a.account_key,a.currency FOR UPDATE OF a
), disabled AS (
 UPDATE registry_externals e SET active=false,revision=revision+1,disabled_at=clock_timestamp()
 WHERE e.entity_id=sqlc.arg(entity) AND e.id=sqlc.arg(external_id) AND e.active AND e.revision=sqlc.arg(expected)
 AND EXISTS(SELECT FROM bound)
 AND NOT EXISTS(SELECT FROM bound WHERE balance<>0 OR NOT registry_active OR NOT institutional)
 AND NOT EXISTS(SELECT FROM registry_busy_accounts p JOIN bound b ON b.account_key=p.account_key AND b.currency=p.currency WHERE p.entity_id=e.entity_id)
 RETURNING e.revision
), closed AS (
 UPDATE ledger_accounts a SET registry_active=false,registry_revision=registry_revision+1,registry_updated_at=clock_timestamp()
 WHERE EXISTS(SELECT FROM disabled) AND a.id IN (SELECT id FROM bound) RETURNING a.id
)
SELECT count(*)::bigint AS affected FROM closed;

-- name: SaveRegistryEvent :exec
INSERT INTO registry_events(entity_id,operation_id,actor,section,resource_id,action,old_value,new_value,revision,proof,reason)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11);

-- name: RegistryBankBindings :many
SELECT body::jsonb AS item FROM registry_account_json
 WHERE entity_id=sqlc.arg(entity) AND role='BANK' AND active AND external_id IS NOT NULL
 AND (sqlc.arg(currency)::text='' OR currency=sqlc.arg(currency))
 AND (sqlc.arg(all_accounts)::boolean OR account_key=ANY(sqlc.arg(accounts)::text[]))
 ORDER BY account_key,currency;

-- name: FetchRegistryPage :one
WITH matched AS (
 SELECT r.*, (extract(epoch FROM r.updated_at)*1000000)::bigint AS at_us
 FROM registry_page_rows r WHERE r.entity_id=sqlc.arg(entity) AND r.resource=sqlc.arg(resource)
 AND (sqlc.arg(id)::text='' OR r.id=sqlc.arg(id))
 AND (sqlc.arg(kind)::text='' OR r.kind=sqlc.arg(kind))
 AND (sqlc.arg(status)::text='' OR r.active=(sqlc.arg(status)='ACTIVE'))
 AND (sqlc.arg(search)::text='' OR strpos(lower(r.id),lower(sqlc.arg(search)))>0 OR strpos(lower(r.display_name),lower(sqlc.arg(search)))>0)
 AND (sqlc.arg(owner_kind)::text='' OR r.owner_kind=sqlc.arg(owner_kind))
 AND (sqlc.arg(party)::text='' OR r.party=sqlc.arg(party))
 AND (sqlc.arg(currency)::text='' OR r.currency=sqlc.arg(currency))
 AND (sqlc.arg(channel)::text='' OR r.channel=sqlc.arg(channel))
 AND (r.owner_kind<>'OWN' OR sqlc.arg(global_access)::boolean)
 AND (r.party='' OR sqlc.arg(all_parties)::boolean OR r.party=ANY(sqlc.arg(parties)::text[]))
 AND (sqlc.arg(all_accounts)::boolean OR r.accounts <@ COALESCE(sqlc.arg(accounts)::text[],'{}'::text[]))
), page AS (
 SELECT * FROM matched WHERE (at_us,row_id)<(sqlc.arg(at_us)::bigint,sqlc.arg(last_id)::bigint)
 ORDER BY at_us DESC,row_id DESC LIMIT sqlc.arg(page_size)::int
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS captured,
 COALESCE(jsonb_agg(jsonb_build_object('id',row_id,'at',at_us,'item',body||jsonb_build_object(
   'status',CASE WHEN active THEN 'ACTIVE' ELSE 'DISABLED' END,'version',revision::text,
   'updatedAt',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')))
   ORDER BY at_us DESC,row_id DESC),'[]'::jsonb)::jsonb AS items FROM page;

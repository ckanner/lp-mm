-- name: CreateRegistryRecipient :exec
INSERT INTO registry_recipients(entity_id,id,owner_kind,party,currency,channel,network,address,tag,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,target_ref)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17);

-- name: DisableRegistryRecipient :one
UPDATE registry_recipients SET active=false,revision=revision+1,disabled_at=clock_timestamp()
WHERE entity_id=sqlc.arg(entity) AND id=sqlc.arg(id) AND active AND revision=sqlc.arg(expected)
 AND ((owner_kind='OWN' AND sqlc.arg(global_access)::boolean) OR (owner_kind='CUSTOMER'
   AND (sqlc.arg(all_parties)::boolean OR party=ANY(sqlc.arg(parties)::text[]))))
RETURNING party,revision;

-- name: RevealRegistryTarget :one
SELECT e.key_id,e.bank_last4,e.bank_index,e.protected_number,''::text AS party
FROM registry_externals e WHERE sqlc.arg(target)::text='EXTERNAL' AND e.entity_id=sqlc.arg(entity)
 AND e.id=sqlc.arg(id) AND e.kind='BANK' AND e.active AND e.revision=sqlc.arg(expected)
 AND sqlc.arg(global_access)::boolean
UNION ALL
SELECT r.key_id,r.bank_last4,r.bank_index,r.protected_number,r.party
FROM registry_recipients r JOIN registry_externals e ON r.entity_id=e.entity_id AND e.id=sqlc.arg(external_id)
 JOIN registry_bindings b ON (b.entity_id,b.external_id,b.currency)=(r.entity_id,e.id,r.currency)
WHERE sqlc.arg(target)='RECIPIENT' AND r.entity_id=sqlc.arg(entity) AND r.id=sqlc.arg(id)
 AND r.active AND r.network='' AND r.revision=sqlc.arg(expected) AND r.currency=sqlc.arg(currency)
 AND e.active AND e.kind='BANK' AND e.provider=r.channel AND e.revision::text=sqlc.arg(external_revision)::text
 AND b.account_key=sqlc.arg(ledger_key)
 AND ((r.owner_kind='OWN' AND sqlc.arg(global_access)) OR (r.owner_kind='CUSTOMER'
   AND (sqlc.arg(all_parties)::boolean OR r.party=ANY(sqlc.arg(parties)::text[]))));

-- name: RecordRegistryReveal :one
INSERT INTO registry_reveals(entity_id,reveal_id,actor,auth_revision,session_ref,target,target_id,target_revision,
 operation_id,leg_id,currency,amount_text,ledger_key,external_id,external_revision,issued_at,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,statement_timestamp(),statement_timestamp()+interval '2 minutes')
RETURNING (extract(epoch FROM expires_at)*1000000)::bigint AS expires_us;

-- name: RegisterMovement :one
-- The verified cut must follow activation of both sides. Never permit a
-- beneficiary created today to authorize yesterday's outbound payment.
WITH allowed AS (
 SELECT b.entity_id,b.account_key,a.category,e.provider,e.account_alias,e.id AS external_id,e.revision,
   r.id AS recipient_id,r.target_ref,d.reveal_id
 FROM registry_bindings b JOIN registry_externals e ON (e.entity_id,e.id)=(b.entity_id,b.external_id)
 JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency)
 JOIN registry_codes c ON c.entity_id=e.entity_id AND c.kind='CHANNEL' AND c.code=sqlc.arg(channel) AND c.active
 JOIN registry_codes u ON u.entity_id=e.entity_id AND u.kind='CURRENCY' AND u.code=b.currency AND u.active
 JOIN registry_codes l ON l.entity_id=e.entity_id AND l.kind='ENTITY' AND l.active
 LEFT JOIN registry_recipients r ON r.entity_id=e.entity_id AND r.id=sqlc.arg(recipient_id) AND r.active
   AND r.created_at<=sqlc.arg(occurred)::text::timestamptz AND r.revision=sqlc.arg(recipient_revision)
   AND r.party=sqlc.arg(party) AND r.owner_kind=sqlc.arg(owner_kind) AND r.currency=b.currency
   AND r.channel=c.code AND r.network=sqlc.arg(network) AND r.target_ref=sqlc.arg(proof)
 LEFT JOIN registry_reveals d ON d.entity_id=e.entity_id AND d.reveal_id=sqlc.arg(reveal_id)
   AND d.actor=sqlc.arg(actor) AND d.auth_revision=sqlc.arg(auth_revision) AND d.session_ref=sqlc.arg(session_ref)
   AND d.target='RECIPIENT' AND d.target_id=r.id AND d.target_revision=r.revision
   AND d.operation_id=sqlc.arg(operation_id) AND d.leg_id=sqlc.arg(leg_id)
   AND d.ledger_key=a.account_key AND d.external_id=e.id AND d.external_revision=e.revision::text
   AND d.currency=a.currency AND d.amount_text=sqlc.arg(amount_text) AND d.expires_at>clock_timestamp()
 WHERE b.entity_id=sqlc.arg(entity) AND b.account_key=sqlc.arg(ledger_key) AND b.currency=sqlc.arg(currency)
   AND e.id=sqlc.arg(external_id) AND e.revision=sqlc.arg(external_revision)
   AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
   AND e.active AND a.registry_active AND e.created_at<=sqlc.arg(occurred)::text::timestamptz
   AND sqlc.arg(occurred)::text::timestamptz<=clock_timestamp()
   AND ((c.channel_type='BANK' AND e.kind='BANK' AND e.provider=c.code AND sqlc.arg(network)='')
     OR (c.channel_type='CHAIN' AND e.kind='CEX' AND sqlc.arg(network)=c.code))
   AND (sqlc.arg(direction)::text='INBOUND' OR
     (sqlc.arg(direction)='OUTBOUND' AND r.id IS NOT NULL AND (c.channel_type='CHAIN' OR d.reveal_id IS NOT NULL)))
), registered AS (
 INSERT INTO registry_movements(entity_id,operation_id,leg_id,actor,direction,owner_kind,party,channel,network,
 ledger_key,currency,amount_text,external_id,external_revision,recipient_id,recipient_revision,target_ref,reveal_id,occurred_at)
 SELECT entity_id,sqlc.arg(operation_id),sqlc.arg(leg_id),sqlc.arg(actor),sqlc.arg(direction),sqlc.arg(owner_kind),
 sqlc.arg(party),sqlc.arg(channel),sqlc.arg(network),account_key,sqlc.arg(currency),sqlc.arg(amount_text),external_id,revision,
 recipient_id,sqlc.arg(recipient_revision),coalesce(target_ref,''),reveal_id,sqlc.arg(occurred)::text::timestamptz FROM allowed
 RETURNING ledger_key
)
SELECT a.category,a.provider,a.account_alias FROM allowed a JOIN registered g ON g.ledger_key=a.account_key;

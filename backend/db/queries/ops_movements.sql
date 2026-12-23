-- name: ImportMovement :one
INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body,source_hash,original_key,prior_journal)
VALUES(sqlc.arg(entity),sqlc.arg(proof),sqlc.arg(verifier),sqlc.arg(physical),sqlc.arg(occurred),sqlc.arg(body),
 sqlc.arg(source_hash),sqlc.arg(original),nullif(sqlc.arg(previous)::bigint,0))
ON CONFLICT DO NOTHING RETURNING occurred_us;

-- name: SameMovementImport :one
SELECT occurred_us FROM ops_movement_proofs WHERE entity_id=$1 AND proof=$2 AND body=$3 AND physical_key=$4;

-- name: LockMovementProofs :one
SELECT count(*) FROM (
 SELECT proof FROM ops_movement_proofs WHERE entity_id=sqlc.arg(entity) AND proof=ANY(sqlc.arg(proofs)::text[])
 ORDER BY proof FOR UPDATE
) held;

-- name: MovementProofs :one
SELECT p.body, bool_or(l.proof IS NOT NULL)::boolean AS used
FROM ops_movement_proofs p LEFT JOIN ops_movement_legs l USING(entity_id,proof)
WHERE p.entity_id=sqlc.arg(entity) AND p.proof=ANY(sqlc.arg(proofs)::text[])
GROUP BY p.body HAVING count(*)=cardinality(sqlc.arg(proofs)::text[]);

-- name: LockMovementAccounts :one
SELECT count(*) FROM (
 -- A wallet key names no account here: neither locked, listed nor netted.
 SELECT account_key FROM ledger_accounts a
 WHERE entity_id=sqlc.arg(entity) AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
 AND (account_key=ANY(sqlc.arg(accounts)::text[])
 OR (category='CLIENT' AND owner_key=sqlc.arg(party)::text AND currency=sqlc.arg(currency)::text))
 -- The immutable posting FK takes KEY SHARE, possibly in line order.
 -- Lock only mutable balances in the journal's ordered key sequence.
 ORDER BY account_key,currency FOR NO KEY UPDATE
) held;

-- name: MovementAccounts :one
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 coalesce((SELECT trim_scale(sum(t.balance))::text FROM ledger_accounts t WHERE t.entity_id=sqlc.arg(entity)
   AND t.category='CLIENT' AND t.owner_key=sqlc.arg(party)::text AND t.currency=sqlc.arg(currency)::text
   AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC'),'0')::text AS net,
 coalesce(jsonb_agg(jsonb_build_object(
    'LedgerKey',a.account_key,'Category',a.category,'Owner',a.owner_key,'Subaccount',a.subaccount,'Currency',a.currency,
    'Balance',trim_scale(a.balance)::text,'ExternalID',coalesce(e.id,''),'ExternalVersion',coalesce(e.revision::text,''),'Kind',coalesce(e.kind,''))
    ORDER BY a.account_key,a.currency),'[]'::jsonb)::jsonb AS accounts
FROM ledger_accounts a
LEFT JOIN registry_bindings b ON (b.entity_id,b.account_key,b.currency)=(a.entity_id,a.account_key,a.currency)
LEFT JOIN registry_externals e ON e.entity_id=b.entity_id AND e.id=b.external_id AND e.active
JOIN registry_codes u ON u.entity_id=a.entity_id AND u.kind='CURRENCY' AND u.code=a.currency AND u.active
WHERE a.entity_id=sqlc.arg(entity) AND a.registry_active AND a.account_key=ANY(sqlc.arg(accounts)::text[])
 AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC';

-- name: MovementBroker :one
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us
FROM registry_externals e JOIN registry_codes v ON v.entity_id=e.entity_id AND v.kind='VENUE' AND v.code=e.provider AND v.active
WHERE e.entity_id=sqlc.arg(entity) AND e.id=sqlc.arg(external_id) AND e.active AND e.kind='BROKER' AND e.revision::text=sqlc.arg(revision)::text
AND EXISTS(SELECT FROM registry_codes x WHERE x.entity_id=e.entity_id AND x.kind='ENTITY' AND x.active)
AND NOT EXISTS(SELECT FROM unnest(string_to_array(sqlc.arg(pair)::text,'/')) u(asset)
 WHERE NOT EXISTS(SELECT FROM registry_bindings b JOIN ledger_accounts a
    ON (b.entity_id,b.account_key,b.currency)=(a.entity_id,a.account_key,a.currency)
    WHERE b.entity_id=e.entity_id AND b.external_id=e.id AND b.currency=u.asset AND b.role='BROKER_POSITION' AND a.registry_active));

-- name: SaveMovement :exec
INSERT INTO ops_movements(entity_id,operation_id,kind,party,journal_id,memo) VALUES($1,$2,$3,$4,$5,$6);

-- name: SaveMovementLeg :exec
INSERT INTO ops_movement_legs(entity_id,operation_id,leg_id,proof) VALUES($1,$2,$3,$4);

-- name: IsMovementJournal :one
SELECT EXISTS(SELECT FROM ops_movements WHERE entity_id=$1 AND journal_id=$2)::boolean;

-- name: LockOriginalMovement :one
SELECT party FROM ops_movements WHERE entity_id=$1 AND journal_id=$2 FOR UPDATE;

-- name: AuthorizeMovementCorrection :one
INSERT INTO ops_movement_correction_proofs(entity_id,original_id,proof,verifier)
SELECT m.entity_id,m.journal_id,sqlc.arg(proof)::text,sqlc.arg(verifier)::text FROM ops_movements m
WHERE m.entity_id=sqlc.arg(entity) AND m.journal_id=sqlc.arg(original)
AND NOT EXISTS(SELECT FROM ops_movement_proofs p WHERE p.entity_id=m.entity_id AND p.proof=sqlc.arg(proof))
AND NOT EXISTS(SELECT FROM journals j WHERE j.entity_id=m.entity_id AND j.reverses_journal_id=m.journal_id)
ON CONFLICT DO NOTHING RETURNING original_id;

-- name: SameMovementCorrection :one
SELECT original_id FROM ops_movement_correction_proofs WHERE entity_id=$1 AND original_id=$2 AND proof=$3 AND verifier=$4;

-- name: OriginalMovement :one
SELECT m.kind,m.party, h.allocated, h.reserved, (h.reversed_by IS NOT NULL)::boolean AS reversed,
 coalesce(c.proof,'')::text AS proof,coalesce(c.verifier,'')::text AS verifier,
 (SELECT CASE WHEN count(DISTINCT e.currency)=1 THEN min(e.currency) ELSE '' END
  FROM entries e WHERE e.entity_id=m.entity_id AND e.journal_id=m.journal_id)::text AS currency
FROM ops_movements m JOIN ops_book_heads h ON h.entity_id=m.entity_id AND h.id=m.journal_id
LEFT JOIN ops_movement_correction_proofs c ON c.entity_id=m.entity_id AND c.original_id=m.journal_id
WHERE m.entity_id=$1 AND m.journal_id=$2 AND h.cash AND h.reverses IS NULL
 AND h.kind NOT IN ('CLIENT_TRADE','VENUE_FILL','ALLOCATION','REVERSAL');

-- name: SaveMovementReversal :exec
INSERT INTO ops_movement_reversals(entity_id,original_id,operation_id,journal_id) VALUES($1,$2,$3,$4);

-- name: MovementPage :one
WITH cfg AS (
 SELECT sqlc.arg(entity)::text AS entity,sqlc.arg(kind)::text AS kind,sqlc.arg(party)::text AS party,
  sqlc.arg(currency)::text AS asset,sqlc.arg(from_us)::bigint AS from_us,sqlc.arg(until_us)::bigint AS until_us,
  sqlc.arg(before_us)::bigint AS before_us,sqlc.arg(before_id)::bigint AS before_id
), selected AS (
 SELECT m.operation_id,m.journal_id,(extract(epoch FROM h.created_at)*1000000)::bigint AS micros,
   (h.reversed_by IS NOT NULL) AS reversed,
   (SELECT p.body FROM ops_movement_legs l JOIN ops_movement_proofs p USING(entity_id,proof)
    WHERE l.entity_id=m.entity_id AND l.operation_id=m.operation_id ORDER BY l.leg_id LIMIT 1) AS body
 FROM ops_movements m JOIN ops_book_heads h ON h.entity_id=m.entity_id AND h.id=m.journal_id
 JOIN cfg z ON z.entity=m.entity_id
 WHERE (z.kind='' OR m.kind=z.kind) AND (z.party='' OR m.party=z.party)
   AND (z.from_us=0 OR h.created_at>=timestamptz 'epoch'+z.from_us*interval '1 microsecond')
   AND (z.until_us=0 OR h.created_at<timestamptz 'epoch'+z.until_us*interval '1 microsecond')
   AND (z.before_us=0 OR (h.created_at,h.id)<(timestamptz 'epoch'+z.before_us*interval '1 microsecond',z.before_id))
   AND (sqlc.arg(entity_wide)::boolean OR (m.party<>'' AND (sqlc.arg(all_parties)::boolean OR m.party=ANY(sqlc.arg(parties)::text[]))
    AND NOT EXISTS(SELECT FROM registry_movements r WHERE r.entity_id=m.entity_id AND r.operation_id=m.operation_id
     AND NOT (sqlc.arg(all_accounts)::boolean OR r.ledger_key=ANY(coalesce(sqlc.arg(accounts)::text[],ARRAY[]::text[]))))))
   AND (z.asset='' OR EXISTS(SELECT FROM entries e WHERE e.entity_id=m.entity_id AND e.journal_id=m.journal_id AND e.currency=z.asset))
 ORDER BY h.created_at DESC,h.id DESC LIMIT sqlc.arg(max_rows)::integer
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 ((SELECT count(*) FROM ops_movements m WHERE m.entity_id=sqlc.arg(entity))
 +(SELECT count(*) FROM ops_movement_reversals r WHERE r.entity_id=sqlc.arg(entity)))::bigint AS cut,
 coalesce((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.micros DESC,t.journal_id DESC) FROM selected t),'[]'::jsonb)::jsonb AS items;

-- name: PreviewRegistryLeg :one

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
)
SELECT EXISTS(SELECT FROM allowed a WHERE a.reveal_id IS NULL OR
 NOT EXISTS(SELECT FROM registry_movements r WHERE r.entity_id=a.entity_id AND r.reveal_id=a.reveal_id))::boolean;

-- name: MovementBankTarget :one
-- A principal transfer between owned banks must name the actual credited
-- account, even when several of the company's beneficiaries are permitted.
SELECT EXISTS(SELECT FROM registry_recipients r JOIN registry_externals e
 ON e.entity_id=r.entity_id AND e.kind='BANK' AND e.bank_index=r.bank_index
 AND e.key_id=r.key_id AND e.bank_holder=r.bank_holder
 WHERE r.entity_id=$1 AND r.id=$2 AND e.id=$3 AND r.owner_kind='OWN'
 AND r.active AND e.active)::boolean;

-- name: MayReadMovementReceipt :one
-- Operate on the original ledger legs, including the currency-specific
-- outbound recipient. A receipt never confers access to a historic account.
SELECT coalesce(bool_and(
 r.actor=sqlc.arg(actor)::text AND r.party=sqlc.arg(party)::text
 AND (sqlc.arg(all_accounts)::boolean OR r.ledger_key=ANY(sqlc.arg(accounts)::text[]))
 AND (r.direction='INBOUND' OR (sqlc.arg(beneficiaries)::boolean AND
      (r.network<>'' OR sqlc.arg(bank_reveal)::boolean)))
 ),false)::boolean AS authorized
FROM registry_movements r
JOIN ops_movements m USING(entity_id,operation_id)
WHERE r.entity_id=sqlc.arg(entity)::text AND r.operation_id=sqlc.arg(intent)::text
 AND m.journal_id=sqlc.arg(journal)::bigint;

-- name: PendingMovementPage :one
-- A verification is repeated on each of its immutable proof rows. Count
-- only matching, unposted legs. Losing one leg (including to an account
-- restriction) must remove the whole verification, even from pagination.
WITH pending AS (
 SELECT p.body, (floor(extract(epoch FROM max(u.recorded_at))*1000)::bigint*1000)::bigint AS micros,
  ('P-'||left(encode(sha256(convert_to('pending-movements-v1:'||p.entity_id||':'||
    string_agg(p.physical_key,'' ORDER BY p.physical_key COLLATE "C"),'UTF8')),'hex'),32))::text AS token
 FROM ops_pending_payments u JOIN ops_movement_proofs p USING(entity_id,proof)
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(p.body->'Legs')='array'
   THEN p.body->'Legs' ELSE '[]'::jsonb END) AS e(item)
 WHERE p.entity_id=sqlc.arg(entity)::text AND p.body->>'Entity'=p.entity_id AND p.body->>'Verifier'=p.verifier
  AND e.item->'Leg'->>'proof'=p.proof AND e.item->'Leg'->>'reference'=p.source_hash
  AND e.item->>'OccurredAt'=to_char((timestamptz 'epoch'+p.occurred_us*interval '1 microsecond') AT TIME ZONE 'UTC',
        'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
  AND p.body->>'Kind' IN ('RECEIPT','DELIVERY','DEPOSIT','CAPITAL_IN','CAPITAL_OUT','TRANSFER','TOP_UP','EXCHANGE')
  AND (sqlc.arg(entity_wide)::boolean OR
   (p.body->>'Party'<>'' AND (sqlc.arg(all_parties)::boolean OR p.body->>'Party'=ANY(sqlc.arg(parties)::text[]))
    AND (sqlc.arg(all_accounts)::boolean OR
     array_remove(ARRAY[e.item->'Leg'->>'ledgerKey',e.item->>'Counter',
                        coalesce(p.body->'Fee'->>'ledgerKey',''),p.body->>'Expense'],'')
       <@ coalesce(sqlc.arg(accounts)::text[],ARRAY[]::text[]))))
 GROUP BY p.entity_id,p.body
 HAVING count(DISTINCT p.proof)=jsonb_array_length(p.body->'Legs')
  AND count(*)=jsonb_array_length(p.body->'Legs')
), selected AS (
 SELECT g.token,g.micros,g.body FROM pending g
 WHERE (sqlc.arg(party)::text='' OR g.body->>'Party'=sqlc.arg(party))
   AND (sqlc.arg(kind)::text='' OR g.body->>'Kind'=sqlc.arg(kind))
   AND (sqlc.arg(currency)::text='' OR EXISTS (SELECT FROM jsonb_array_elements(g.body->'Legs') AS a(item)
        WHERE a.item->'Leg'->>'currency'=sqlc.arg(currency)))
   AND (sqlc.arg(from_us)::bigint=0 OR g.micros>=sqlc.arg(from_us))
   AND (sqlc.arg(until_us)::bigint=0 OR g.micros<sqlc.arg(until_us))
   AND (sqlc.arg(before_us)::bigint=0 OR (g.micros,g.token COLLATE "C")<(sqlc.arg(before_us),sqlc.arg(before_id)::text))
 ORDER BY g.micros DESC,g.token COLLATE "C" DESC LIMIT sqlc.arg(max_rows)::integer
)
-- Hash the authorized set, not a global count. Replacing one entry with
-- another between pages is a new cut even when the queue size is unchanged.
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 (SELECT encode(sha256(convert_to(coalesce(string_agg(g.token,'' ORDER BY g.token COLLATE "C"),''),'UTF8')),'hex') FROM pending g)::text AS mark,
 coalesce((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.micros DESC,t.token COLLATE "C" DESC) FROM selected t),'[]'::jsonb)::jsonb AS items;

-- name: AddTradingPolicy :execrows
INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
SELECT sqlc.arg(entity)::text,sqlc.arg(owner)::text,sqlc.arg(subject)::text,sqlc.arg(symbol)::text,
 sqlc.arg(expected)::bigint+1,sqlc.arg(payload)::jsonb,sqlc.arg(actor)::text
WHERE sqlc.arg(expected)=coalesce((SELECT max(p.revision) FROM trading_policies p
 WHERE p.entity_id=sqlc.arg(entity) AND p.institution_id=sqlc.arg(owner) AND p.subject_id=sqlc.arg(subject) AND p.pair=sqlc.arg(symbol)),0)
ON CONFLICT DO NOTHING;

-- name: LockQuoteGuard :one
SELECT coalesce((SELECT to_jsonb(b)->>'ops_policy' FROM risk_books b WHERE b.entity_id=g.entity_id),'')::text AS profile
FROM quote_guards g WHERE g.entity_id=$1 FOR SHARE OF g;

-- name: TradingPolicy :one
-- Select the latest revision before checking the posting path. A blocked
-- revision must never make an earlier, less restrictive one visible.
WITH latest AS (
 SELECT p.entity_id,p.institution_id,p.pair,p.revision,p.definition FROM trading_policies p
 WHERE p.entity_id=sqlc.arg(entity_id) AND p.institution_id=sqlc.arg(institution_id)
 AND p.subject_id=sqlc.arg(subject_id) AND p.pair=sqlc.arg(pair)
 ORDER BY p.revision DESC LIMIT 1
), slots AS (
 SELECT a.subaccount,to_jsonb(a)->>'registry_active' AS active
 FROM ledger_accounts a CROSS JOIN latest p
 WHERE a.entity_id=p.entity_id AND a.category='CLIENT' AND a.owner_key=p.institution_id AND a.currency=ANY(string_to_array(p.pair,'/'))
 AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
 AND (a.subaccount='UNALLOCATED' OR a.account_key=p.definition->>'ClientAccount')
)
SELECT p.revision,p.definition FROM latest p
WHERE NOT EXISTS(SELECT FROM slots WHERE active='false')
-- Each currency needs two distinct rows. Both (key,currency) and
-- (category,owner,subaccount,currency) are unique within an entity.
-- Old settlement keys may be named trade/main. Allow staging those
-- before the registry cut, never trading on an incomplete managed path.
AND ((SELECT count(*) FROM slots)=4 OR (
 NOT sqlc.arg(require_clearing)::boolean AND NOT EXISTS(
 SELECT FROM slots WHERE subaccount='SETTLEMENT' AND active IS NOT NULL)))
-- Managed imports may stage legacy settlement keys before clearing accounts
-- are opened. The two keys named in the policy must already be usable on
-- both currencies, even during staging. A clearing key cannot settle a trade.
AND (NOT sqlc.arg(require_clearing)::boolean AND NOT EXISTS(
 SELECT FROM risk_books rb WHERE rb.entity_id=p.entity_id AND to_jsonb(rb)->'ops_policy' IS NOT NULL)
 OR (SELECT count(*) FROM slots WHERE subaccount<>'UNALLOCATED' AND active='true')=2
 AND 2=(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=p.entity_id AND a.category='TRADING'
   AND a.owner_key=p.entity_id AND a.account_key=p.definition->>'TradingAccount'
   AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
   AND to_jsonb(a)->>'registry_active'='true' AND a.currency=ANY(string_to_array(p.pair,'/'))));

-- name: LockTradingStock :one
SELECT revision FROM hedge_inventory WHERE entity_id=$1 AND venue=$2 AND venue_account=$3 AND asset=$4 AND ledger_key=$5 FOR SHARE;

-- name: CurrentUSD :one
-- The dollars of the institutions, in the same categories as currency_exposures.
-- Every account of the wallet has this prefix and no journal mixes the books, so
-- both sides of a conversion stay out, whichever way it moves the dollars.
SELECT trim_scale(coalesce(sum(balance),0))::text AS net_usd FROM ledger_accounts
WHERE entity_id=$1 AND currency='USD' AND left(account_key,7)<>'wallet:'
 AND category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN','CUSTODY');

-- name: CreateQuote :one
WITH created AS (
 INSERT INTO order_quotes(entity_id,institution_id,subject_id,actor,channel,auth_revision,pair,side,policy_revision,
 product_revision,fiat_revision,created_us,expires_us,maximum,single_use,parent_id,reason,snapshot)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,sqlc.arg(max_qty)::text::numeric,$14,
 nullif(sqlc.arg(parent)::text,''),$15,$16)
 RETURNING quote_id
)
INSERT INTO quote_usage(quote_id) SELECT quote_id FROM created RETURNING quote_id;

-- name: LockQuoteUsage :one
SELECT u.revision FROM quote_usage u JOIN order_quotes q USING(quote_id)
WHERE q.entity_id=$1 AND q.institution_id=$2 AND q.subject_id=$3 AND q.quote_id=$4
 AND (q.parent_id IS NULL OR sqlc.arg(trader)::boolean) FOR UPDATE OF u;

-- name: ReadQuote :one
SELECT q.pair,q.side,q.snapshot,q.policy_revision,q.product_revision,q.fiat_revision,q.expires_us,q.single_use,
 (q.parent_id IS NOT NULL)::boolean AS manual,trim_scale(u.used)::text AS used_qty,u.revision,u.closed,
 (extract(epoch FROM budget_now())*1000000)::bigint AS now_us
FROM order_quotes q JOIN quote_usage u USING(quote_id)
WHERE q.entity_id=$1 AND q.institution_id=$2 AND q.subject_id=$3 AND q.quote_id=$4
 AND (q.parent_id IS NULL OR sqlc.arg(trader)::boolean);

-- name: ClaimOrderIntent :one
INSERT INTO order_intents(entity_id,institution_id,subject_id,client_order_id,actor,channel,auth_revision)
VALUES($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT DO NOTHING RETURNING id;

-- name: ConsumeQuote :one
UPDATE quote_usage u SET used=sqlc.arg(next_used)::text::numeric,revision=u.revision+1,closed=sqlc.arg(close_it)::boolean
FROM order_quotes q WHERE u.quote_id=q.quote_id AND u.quote_id=sqlc.arg(quote_id)
 AND u.revision=sqlc.arg(expected) AND NOT u.closed
 AND u.used<sqlc.arg(next_used)::text::numeric AND sqlc.arg(next_used)::text::numeric<=q.maximum
 AND sqlc.arg(close_it)=(q.single_use OR sqlc.arg(next_used)::text::numeric=q.maximum)
 AND q.expires_us>(extract(epoch FROM budget_now())*1000000)::bigint
RETURNING u.revision;

-- name: WriteReceipt :execrows
WITH saved AS (
 INSERT INTO order_receipts(intent_id,entity_id,institution_id,subject_id,quote_id,trade_id,fill_id,filled_us,revision,pair,receipt)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 RETURNING entity_id,institution_id,subject_id
)
INSERT INTO trading_audit(entity_id,institution_id,subject_id,actor,channel,auth_revision,reference,event)
SELECT entity_id,institution_id,subject_id,sqlc.arg(actor)::text,sqlc.arg(channel)::text,
 sqlc.arg(auth_revision)::bigint,sqlc.arg(reference)::text,'FILLED' FROM saved;

-- name: OrderAudit :exec
INSERT INTO trading_audit(entity_id,institution_id,subject_id,actor,channel,auth_revision,reference,event)
VALUES($1,$2,$3,$4,$5,$6,$7,$8);

-- name: FindReceipt :one
SELECT r.receipt FROM order_intents i JOIN order_receipts r ON r.intent_id=i.id
WHERE r.entity_id=$1 AND r.institution_id=$2 AND r.subject_id=$3
 AND ((sqlc.arg(by_client)::boolean AND i.client_order_id=sqlc.arg(reference)::text)
 OR (NOT sqlc.arg(by_client) AND r.receipt->>'OrderID'=sqlc.arg(reference)));

-- name: ListReceipts :many
SELECT receipt,filled_us,intent_id FROM order_receipts
WHERE entity_id=$1 AND institution_id=$2 AND subject_id=$3
 AND (sqlc.arg(symbol)::text='' OR pair=sqlc.arg(symbol))
 AND filled_us>=sqlc.arg(since_us)::bigint AND filled_us<sqlc.arg(until_us)::bigint
 AND (filled_us,intent_id)<(sqlc.arg(before_us)::bigint,sqlc.arg(before_id)::bigint)
ORDER BY filled_us DESC,intent_id DESC LIMIT sqlc.arg(max_rows);

-- name: NotifyTestnetRisk :exec
NOTIFY lpmm_testnet_risk;

-- name: OpenLedgerAccount :one
INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT DO NOTHING RETURNING id;

-- name: OpenWalletAccount :one
-- Only this statement names the scope, so an institutional account can still
-- be opened on every historical schema and always takes the column default.
INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
VALUES ($1,$2,$3,$4,$5,$6,'WALLET')
ON CONFLICT DO NOTHING RETURNING id;

-- name: FindLedgerAccount :one
SELECT id FROM ledger_accounts a WHERE entity_id=$1 AND account_key=$2 AND category=$3
 AND owner_key=$4 AND subaccount=$5 AND currency=$6
 AND coalesce(to_jsonb(a)->>'business_scope','OTC')=sqlc.arg(scope)::text;

-- name: LockLedgerAccounts :execrows
-- The sort runs below the locking step, so the rows are locked in the order in
-- which the posting trigger later updates them, and with the same strength.
SELECT id FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity_id)::text AND (a.account_key,a.currency) IN (
 SELECT line->>'Account',line->>'Currency' FROM jsonb_array_elements(sqlc.arg(lines)::jsonb) AS line)
ORDER BY a.account_key,a.currency FOR NO KEY UPDATE OF a;

-- name: RebuildLedger :many
-- One statement snapshot for every account in a legal entity. The source
-- entries and the materialized balance must agree account by account even if
-- two equal and opposite errors cancel in a currency trial balance.
WITH movements AS (
  SELECT e.entity_id, e.account_key, e.currency,
         sum(e.amount) FILTER (WHERE e.side='D') AS debits,
         sum(e.amount) FILTER (WHERE e.side='C') AS credits
  FROM entries e
  WHERE e.entity_id=sqlc.arg(entity_id)::text
  GROUP BY e.entity_id, e.account_key, e.currency
), balances AS (
  SELECT a.entity_id,a.account_key,a.category,a.owner_key,a.subaccount,a.currency,
         coalesce(to_jsonb(a)->>'business_scope','OTC')::text AS scope,
         a.balance,coalesce(m.debits,0) AS debits,coalesce(m.credits,0) AS credits
  FROM ledger_accounts a
  LEFT JOIN movements m USING (entity_id,account_key,currency)
  WHERE a.entity_id=sqlc.arg(entity_id)::text
)
SELECT b.entity_id,b.account_key,b.category,b.owner_key,b.subaccount,b.currency,b.scope,
       trim_scale(b.debits)::text AS debits_text,
       trim_scale(b.credits)::text AS credits_text,
       trim_scale(b.debits-b.credits)::text AS rebuilt_text,
       trim_scale(b.balance)::text AS stored_text,
       trim_scale(b.balance-(b.debits-b.credits))::text AS difference_text,
       trim_scale(sum(b.balance) OVER (PARTITION BY b.currency))::text AS currency_total
FROM balances b ORDER BY b.currency, b.account_key;

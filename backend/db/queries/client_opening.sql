-- The caller holds the exclusive registry guard before reading this receipt.
-- A slash is outside the UI operation ID alphabet, so an operator cannot
-- reserve the importer's namespace through a normal registry command.
-- name: ClientOpeningDigest :one
SELECT coalesce((SELECT new_value FROM registry_events
 WHERE entity_id=sqlc.arg(entity) AND operation_id=sqlc.arg(operation_id)),'')::text AS digest;

-- Recheck all currencies, including legacy rows outside the requested set.
-- An old "trade" account cannot silently acquire a second settlement alias.
-- name: ClientOpeningState :one
SELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint AS now_us,
 (NOT EXISTS(SELECT FROM ledger_accounts c
 WHERE c.entity_id=sqlc.arg(entity) AND c.category='CLIENT' AND c.owner_key=sqlc.arg(party)
 AND coalesce(to_jsonb(c)->>'business_scope','OTC')='OTC'
 AND (NOT c.registry_active OR NOT (
      (c.subaccount='SETTLEMENT' AND c.account_key=sqlc.arg(settlement)) OR
      (c.subaccount='UNALLOCATED' AND c.account_key=sqlc.arg(unallocated))
 )))
 -- A new deposit customer needs exactly one unambiguous posting path
 -- per approved funding currency. Never rename or co-opt a historical
 -- margin bucket that was provisioned for a different purpose.
 AND NOT EXISTS (
   SELECT d.asset FROM unnest(sqlc.arg(deposits)::text[]) AS d(asset)
   LEFT JOIN ledger_accounts a ON a.entity_id=sqlc.arg(entity)
     AND a.category='MARGIN' AND a.owner_key=sqlc.arg(party) AND a.currency=d.asset
     AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
   GROUP BY d.asset
   HAVING count(a.id)<>1 OR NOT bool_and(a.registry_active AND a.subaccount='DEPOSIT')
 ))::boolean AS compatible;

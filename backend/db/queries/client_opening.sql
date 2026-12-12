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
 (NOT EXISTS(SELECT FROM ledger_accounts
 WHERE entity_id=sqlc.arg(entity) AND category='CLIENT' AND owner_key=sqlc.arg(party)
 AND (NOT registry_active OR NOT (
      (subaccount='SETTLEMENT' AND account_key=sqlc.arg(settlement)) OR
      (subaccount='UNALLOCATED' AND account_key=sqlc.arg(unallocated))
 ))))::boolean AS compatible;

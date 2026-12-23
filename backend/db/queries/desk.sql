-- name: DeskPairs :many
-- A withdrawal in the newest revision shadows every older enabled product.
WITH current_product AS (
 SELECT DISTINCT ON (i.pair) i.pair,i.definition,i.entity_id
 FROM instrument_versions i
 WHERE i.entity_id=sqlc.arg(entity) AND i.institution_id=sqlc.arg(institution)
 AND EXISTS (SELECT FROM (
     SELECT p.definition FROM trading_policies p
     WHERE p.entity_id=i.entity_id AND p.institution_id=i.institution_id
     AND p.subject_id=sqlc.arg(subject) AND p.pair=i.pair ORDER BY p.revision DESC LIMIT 1
   ) latest
   WHERE NOT EXISTS(SELECT FROM risk_books rb WHERE rb.entity_id=i.entity_id AND to_jsonb(rb)->'ops_policy' IS NOT NULL)
   OR 4=(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=i.entity_id AND a.category='CLIENT'
      AND a.owner_key=i.institution_id AND a.currency=ANY(string_to_array(i.pair,'/')) AND to_jsonb(a)->>'registry_active'='true'
      AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
      AND (a.subaccount='UNALLOCATED' OR a.account_key=latest.definition->>'ClientAccount'))
   AND 2=(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=i.entity_id AND a.category='TRADING'
      AND a.owner_key=i.entity_id AND a.account_key=latest.definition->>'TradingAccount'
      AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
      AND to_jsonb(a)->>'registry_active'='true' AND a.currency=ANY(string_to_array(i.pair,'/'))))
 ORDER BY i.pair, i.revision DESC
)
SELECT c.pair,c.definition,COALESCE((
    SELECT f.enabled FROM fiat_versions f
    WHERE f.entity_id=c.entity_id AND f.currency=split_part(c.pair, '/', 2)
    ORDER BY f.revision DESC LIMIT 1
),false)::boolean AS fiat_enabled
FROM current_product c ORDER BY c.pair;

-- name: DeskControl :one
-- Use one statement snapshot for the command, its required scope and all
-- acknowledgements. An explicit ID can only select a historical halt.
SELECT c.command_id, c.revision, c.writer, c.halted, c.changed_us, c.required,
 ARRAY(SELECT a.node_id FROM execution_acks a WHERE a.entity_id=c.entity_id AND a.revision=c.revision ORDER BY a.node_id)::text[] AS nodes,
 ARRAY(SELECT a.ack_us FROM execution_acks a WHERE a.entity_id=c.entity_id AND a.revision=c.revision ORDER BY a.node_id)::bigint[] AS times
FROM execution_controls c
WHERE c.entity_id=sqlc.arg(entity) AND
 (sqlc.arg(reference)::text='' OR (c.command_id=sqlc.arg(reference)::text AND c.halted))
ORDER BY c.revision DESC LIMIT 1;

-- name: StockObservation :one
INSERT INTO hedge_inventory(entity_id,venue,venue_account,asset,ledger_key,revision,available,observed_us,expires_us,changed_us)
SELECT a.entity_id,sqlc.arg(venue)::text,sqlc.arg(account)::text,a.currency,a.account_key,
       sqlc.arg(expected)::bigint+1,sqlc.arg(free)::text::numeric,sqlc.arg(observed)::bigint,sqlc.arg(expires)::bigint,sqlc.arg(observed)::bigint
FROM ledger_accounts a
WHERE a.entity_id=sqlc.arg(entity) AND a.account_key=sqlc.arg(ledger_key)
 AND a.currency=sqlc.arg(asset) AND a.category='VENUE'
 AND a.owner_key=sqlc.arg(venue) AND a.subaccount=sqlc.arg(account)
 AND sqlc.arg(observed)::bigint <= extract(epoch FROM clock_timestamp())*1000000
 AND sqlc.arg(expires)::bigint > extract(epoch FROM clock_timestamp())*1000000
 AND (sqlc.arg(expected)::bigint=0 OR EXISTS(SELECT FROM hedge_inventory i
     WHERE (i.entity_id,i.venue,i.venue_account,i.asset)=(a.entity_id,sqlc.arg(venue),sqlc.arg(account),a.currency)))
ON CONFLICT(entity_id,venue,venue_account,asset) DO UPDATE SET revision=excluded.revision,available=excluded.available,
 observed_us=excluded.observed_us,expires_us=excluded.expires_us,changed_us=excluded.changed_us,refresh_required=false
WHERE hedge_inventory.revision=sqlc.arg(expected)::bigint AND hedge_inventory.ledger_key=excluded.ledger_key
 AND hedge_inventory.changed_us<excluded.observed_us
RETURNING revision;

-- name: PendingHedges :one
SELECT trim_scale(COALESCE(sum(pending) FILTER(WHERE side='BUY'),0))::text AS buys,
       trim_scale(COALESCE(sum(pending) FILTER(WHERE side='SELL'),0))::text AS sells
FROM pending_hedges
WHERE entity_id=sqlc.arg(entity) AND instrument=sqlc.arg(instrument)
 AND (sqlc.arg(excluding)::bigint=0 OR plan_id<>sqlc.arg(excluding)::bigint);

-- name: ExistingHedge :one
SELECT id FROM hedge_plans WHERE entity_id=$1 AND instrument=$2 AND trigger_ref=$3;

-- name: LockHedgeSource :one
SELECT generation FROM market_heads WHERE venue=$1 AND pair=$2 AND active AND generation=$3 FOR SHARE;

-- name: LockHedgeStock :one
SELECT i.revision FROM hedge_inventory i
WHERE i.entity_id=sqlc.arg(entity_id) AND i.venue=sqlc.arg(venue)
 AND i.venue_account=sqlc.arg(venue_account) AND i.asset=sqlc.arg(asset)
 AND EXISTS (SELECT FROM ledger_accounts t WHERE t.entity_id=i.entity_id AND t.currency=i.asset
             AND t.category='TRADING' AND t.account_key=sqlc.arg(trading)
             AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC')
 AND EXISTS (SELECT FROM ledger_accounts t WHERE t.entity_id=i.entity_id AND t.currency=i.asset
             AND t.category='FEE' AND t.account_key=sqlc.arg(expense)
             AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC')
FOR UPDATE OF i;

-- name: HedgeClock :one
SELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint AS now_us;

-- name: HedgeFreeStock :one
SELECT trim_scale(LEAST(i.available,a.balance)-COALESCE((SELECT sum(h.held) FROM hedge_holds h
    WHERE (h.entity_id,h.venue,h.venue_account,h.asset)=(i.entity_id,i.venue,i.venue_account,i.asset)
    AND h.held>0 AND h.plan_id<>sqlc.arg(excluding)::bigint),0))::text AS free,i.expires_us
FROM hedge_inventory i
JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
WHERE i.entity_id=sqlc.arg(entity) AND i.venue=sqlc.arg(venue) AND i.venue_account=sqlc.arg(account)
 AND i.asset=sqlc.arg(asset) AND i.ledger_key=sqlc.arg(ledger_key)
 AND NOT EXISTS(SELECT FROM hedge_review_accounts a WHERE (a.entity_id,a.venue,a.venue_account)=(i.entity_id,i.venue,i.venue_account))
 AND NOT i.refresh_required AND i.observed_us<=sqlc.arg(at_us) AND i.expires_us>sqlc.arg(at_us);

-- name: SaveHedgePlan :one
INSERT INTO hedge_plans(entity_id,instrument,trigger_ref,position_revision,risk_action_id,config_revision,route_revision,
 venue,venue_account,client_order_id,side,quantity,limit_price,fee_rate,fee_cap,trading_account,inventory_account,
 expense_account,mode,generation,sequence_no,policy_revision,planned_us,fee_basis)
SELECT r.entity_id,r.instrument,sqlc.arg(trigger_ref),r.revision,r.id,r.config_revision,sqlc.arg(route_revision),
 sqlc.arg(venue),sqlc.arg(account),sqlc.arg(client_id),sqlc.arg(side),sqlc.arg(qty)::text::numeric,
 sqlc.arg(price)::text::numeric,sqlc.arg(rate)::text::numeric,sqlc.arg(fee)::text::numeric,
 sqlc.arg(trading),sqlc.arg(inventory),sqlc.arg(expense),sqlc.arg(mode),sqlc.arg(generation),sqlc.arg(seq),
 sqlc.arg(policy_revision),r.at_us,sqlc.arg(fee_basis) FROM risk_actions r
WHERE r.id=sqlc.arg(action_id) AND r.entity_id=sqlc.arg(entity) AND r.instrument=sqlc.arg(instrument)
 AND r.reason='ELIGIBLE' RETURNING id;

-- name: ReserveHedgeStock :one
INSERT INTO hedge_holds(entity_id,plan_id,venue,venue_account,asset,stock_revision,original,held)
SELECT i.entity_id,sqlc.arg(plan_id),i.venue,i.venue_account,i.asset,i.revision,sqlc.arg(required)::text::numeric,sqlc.arg(required)::text::numeric
FROM hedge_inventory i
JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
WHERE i.entity_id=sqlc.arg(entity) AND i.venue=sqlc.arg(venue) AND i.venue_account=sqlc.arg(account)
 AND i.asset=sqlc.arg(asset) AND i.ledger_key=sqlc.arg(ledger_key)
 AND NOT i.refresh_required AND i.expires_us>extract(epoch FROM clock_timestamp())*1000000
 AND LEAST(i.available,a.balance)>=sqlc.arg(required)::text::numeric+COALESCE((SELECT sum(h.held) FROM hedge_holds h
      WHERE (h.entity_id,h.venue,h.venue_account,h.asset)=(i.entity_id,i.venue,i.venue_account,i.asset)
       AND h.held>0),0)
RETURNING plan_id;

-- name: SaveHedgeBlock :exec
INSERT INTO hedge_blocks(action_id,entity_id,instrument,trigger_ref,reason) VALUES($1,$2,$3,$4,$5);

-- name: ReadStockPair :many
-- One primary statement for both legs of an uncertain observation.
-- Return stored amounts and change watermarks without subtracting holds.
SELECT entity_id,venue,venue_account,ledger_key,asset,revision,
       trim_scale(available)::text AS observed_amount,observed_us,expires_us,changed_us,refresh_required
FROM hedge_inventory
WHERE entity_id=sqlc.arg(entity) AND venue=sqlc.arg(venue) AND venue_account=sqlc.arg(account)
  AND asset IN (sqlc.arg(first_asset),sqlc.arg(second_asset))
ORDER BY (asset=sqlc.arg(first_asset)) DESC;

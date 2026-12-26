package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// LeasedMarketHeads is shared by the persistent simulator's initial snapshot
// and its final transaction check. The same backend must still own both the
// singleton lock and the pin for this exact generation, in this database.
// Inspect pg_locks once per statement. Never reuse a previous lease read.
// Only a public venue or the spot testnet counts, and only for five seconds.
// The harness book of a test installation keeps its own policy lifetime. A
// release has no such origin, and nothing equals a null.
func LeasedMarketHeads() string {
	return leasedHeads + " OR b.levels->>'Origin'=nullif('" + market.SyntheticOrigin + "',''))"
}

const leasedHeads = `WITH pins AS MATERIALIZED (
 SELECT pid,classid,objid FROM pg_catalog.pg_locks
 WHERE locktype='advisory' AND mode='ExclusiveLock' AND granted AND objsubid=1
 AND database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
)
 SELECT h.venue, h.pair, h.generation, b.levels->>'Origin' AS origin,
 h.sequence_no AS version, h.captured_us, b.levels #>> '{Bids,0,Price}' AS bid, b.levels #>> '{Asks,0,Price}' AS ask,
 coalesce((b.levels->>'SandboxUntil')::bigint,0) AS sandbox_until,
 (b.levels->'Peg'->>'Bid')::numeric AS peg_bid, (b.levels->'Peg'->>'Ask')::numeric AS peg_ask,
 (b.levels->'Peg'->>'At')::bigint AS peg_at, (b.levels->'Peg'->>'Until')::bigint AS peg_until,
 (b.levels->'Peg'->>'Version')::bigint AS peg_version, b.levels->'Peg'->>'Sources' AS peg_sources
 FROM market_heads h JOIN market_books b USING(venue,pair,generation,sequence_no)
 WHERE h.active AND h.sequence_no>0
 AND EXISTS (
  SELECT 1 FROM pins p JOIN pins leader ON leader.pid=p.pid
  WHERE ((p.classid::bigint<<32)|p.objid::bigint) = -h.generation
   AND leader.classid=0 AND leader.objid=7101072)
 AND (b.levels->>'Origin' IN ('binance','bitstamp','kraken','testnet')
  AND h.captured_us > (extract(epoch FROM clock_timestamp())*1000000)::bigint-5000000`

// Trade admission and the final lease check both re-read unresolved orders
// and the virtual account authorization. Raw depth never grants permission.
// The rules for unresolved orders are the same for every real venue. Only the
// authorization period belongs to the testnet, and a harness book has neither.
// account is SQL for the account from which the institutions are hedged there.
func TradeAllowed(account string) string {
	return `(h.origin='` + market.SyntheticOrigin + `' OR (
 (h.origin<>'testnet' OR h.sandbox_until > (extract(epoch FROM clock_timestamp())*1000000)::bigint)
 AND NOT EXISTS(SELECT FROM hedge_recovery_queue q ` + sentPlan("q") + `
  WHERE q.entity_id=$4 AND NOT q.closed AND ` + TradingPlan("h.venue", account) + `)
 AND NOT ` + OpenEnding("$4", "h.venue", account) + `
 AND NOT EXISTS(SELECT FROM hedge_stalled s WHERE s.entity_id=$4 AND s.instrument<>'` + market.StableDollar + `')))`
}

// sentPlan finds the plan of a sent order by two keys. The order itself changes
// with every report, and admission has to stay off that table.
func sentPlan(of string) string {
	return "JOIN hedge_dispatches d ON (d.entity_id,d.order_id)=(" + of + ".entity_id," + of + ".order_id) JOIN hedge_plans p ON (p.entity_id,p.id)=(d.entity_id,d.plan_id)"
}

// TradingPlan says whether the hedge p concerns the institutions. All of theirs
// do, and a conversion only if it shares their account, where it moves the same
// balances. Without the name of that account every hedge counts.
func TradingPlan(venue, account string) string {
	return "(p.instrument<>'" + market.StableDollar + "' OR " + account + "='' OR (p.venue,p.venue_account)=(" + venue + "," + account + "))"
}

// OpenEnding says whether the end of a hedge from this account, or of any other
// that concerns the institutions, still waits for its confirmation.
func OpenEnding(entity, venue, account string) string {
	return "EXISTS(SELECT FROM hedge_endings e " + sentPlan("e") + " WHERE e.entity_id=" + entity + " AND e.command_id IS NULL AND " + TradingPlan(venue, account) + ")"
}

type marketLease struct {
	entity     string
	account    string
	source     market.Source
	generation int64
	band       pegBand
}

// The band of the product that was just quoted or traded.
type pegBand struct{ lower, upper string }

// The head row is already locked by the decision. Its publisher's advisory
// locks can disappear independently while we wait on inventory or an audit.
// A trade also needs a USDT/USD range that is still fresh and within the band.
// Read the lock manager again after all of these statements have completed.
func (f *Facts) checkMarketLease(ctx context.Context) error {
	check := `-- name: CheckMarketLease :one
 SELECT EXISTS (SELECT 1 FROM (` + LeasedMarketHeads() + `) h
 WHERE h.venue=$1 AND h.pair=$2 AND h.generation=$3 AND ($4::text='' OR
 h.peg_until > (extract(epoch FROM clock_timestamp())*1000000)::bigint
 AND h.peg_bid>=nullif($5,'')::numeric AND h.peg_ask<=nullif($6,'')::numeric AND ` + TradeAllowed("$7::text") + `))`
	lease := f.lease
	var alive bool
	if err := f.tx.QueryRow(ctx, check, lease.source.Venue, lease.source.Pair, lease.generation, lease.entity, lease.band.lower, lease.band.upper, lease.account).Scan(&alive); err != nil {
		return err
	}
	if !alive {
		return orders.ErrUnavailable
	}
	return nil
}

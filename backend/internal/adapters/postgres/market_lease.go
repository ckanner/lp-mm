package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// LeasedMarketHeads is shared by the persistent simulator's initial snapshot
// and its final transaction check. The same backend must still own both the
// singleton lock and the pin for this exact generation, in this database.
const LeasedMarketHeads = `SELECT h.venue, h.pair, h.generation, coalesce(b.levels->>'Origin','local') AS origin,
 coalesce((b.levels->>'SandboxUntil')::bigint,0) AS sandbox_until
 FROM market_heads h JOIN market_books b USING(venue,pair,generation,sequence_no)
 WHERE h.active AND h.sequence_no>0
 AND (NOT (b.levels ? 'Origin') OR h.captured_us > (extract(epoch FROM clock_timestamp())*1000000)::bigint-5000000)
 AND EXISTS (
  SELECT 1 FROM pg_catalog.pg_locks p JOIN pg_catalog.pg_locks leader
    ON leader.pid=p.pid AND leader.database=p.database
  WHERE p.locktype='advisory' AND p.mode='ExclusiveLock' AND p.granted AND p.objsubid=1
   AND p.database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
   AND ((p.classid::bigint<<32)|p.objid::bigint) = -h.generation
   AND leader.locktype='advisory' AND leader.mode='ExclusiveLock' AND leader.granted
   AND leader.objsubid=1 AND leader.classid=0 AND leader.objid=7101072)`

// Trade admission and the final lease check both re-read unresolved orders
// and the virtual account authorization. Raw depth never grants permission.
const TestnetTradeAllowed = `(h.origin<>'testnet' OR (
 h.sandbox_until > (extract(epoch FROM clock_timestamp())*1000000)::bigint
 AND NOT EXISTS(SELECT FROM hedge_recovery_queue q WHERE q.entity_id=$4 AND NOT q.closed)
 AND NOT EXISTS(SELECT FROM hedge_withdrawals w WHERE w.entity_id=$4)
 AND NOT EXISTS(SELECT FROM venue_orders o WHERE o.entity_id=$4 AND o.state IN ('CANCELED','REJECTED'))))`

type marketLease struct {
	entity     string
	source     market.Source
	generation int64
}

// The head row is already locked by the decision. Its publisher's advisory
// locks can disappear independently while we wait on inventory or an audit.
// Read the lock manager again after all of these statements have completed.
func (f *Facts) checkMarketLease(ctx context.Context) error {
	const check = `-- name: CheckMarketLease :one
 SELECT EXISTS (SELECT 1 FROM (` + LeasedMarketHeads + `) h
 WHERE h.venue=$1 AND h.pair=$2 AND h.generation=$3 AND ($4::text='' OR ` + TestnetTradeAllowed + `))`
	lease := f.lease
	var alive bool
	if err := f.tx.QueryRow(ctx, check, lease.source.Venue, lease.source.Pair, lease.generation, lease.entity).Scan(&alive); err != nil {
		return err
	}
	if !alive {
		return orders.ErrUnavailable
	}
	return nil
}

package bootstrap

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// The owner of the DB lease is the only publisher. A new generation fences
// old books even after a crash. Execution state and stop acknowledgements
// are read from the primary, never reset on process startup.
func (r persistentService) worker(ctx context.Context, ready func(context.Context) error) error {
	if r.sandbox != nil && r.sandbox.OrdersEnabled() {
		var stop func()
		r.wake, stop = r.notices.start(ctx)
		defer stop()
	}
	return r.runFeed(ctx, ready, liveDepth)
}

func (r persistentService) runFeed(ctx context.Context, ready func(context.Context) error, read depthReader) error {
	if r.sandbox != nil {
		if err := r.recoverPending(ctx); err != nil {
			return err
		}
	}
	generation, err := r.source.OpenFeed(ctx, feed())
	if err != nil {
		return err
	}
	// Invalidate the published head before waiting for any unfinished
	// HTTP/WebSocket handshake from a secondary reader.
	var readers sync.WaitGroup
	defer readers.Wait()
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = r.trading.CloseFeed(clean, feed(), generation)
	}()
	r.inputs = r.localScenario.snapshot(generation)
	gate := hedge.NewGate(issuer, worker, r.writer)
	defer gate.Revoke()
	jobs := []localJob{
		{period: 250 * time.Millisecond, work: func(c context.Context, _ time.Time) error { return gate.Sync(c, r.syncSource) }},
		r.inventoryTask(gate),
		{period: 5 * time.Second, work: func(c context.Context, at time.Time) error {
			s, err := r.readSweep(c, at)
			return errors.Join(err, r.storeSignal(c, "sweep", s))
		}, monitor: true},
		{period: time.Minute, work: func(c context.Context, at time.Time) error {
			s, err := r.readReconciliation(c, at)
			return errors.Join(err, r.storeSignal(c, "reconciliation", s))
		}, monitor: true},
	}
	start := func(ctx context.Context) error {
		return r.schedule(ctx, jobs, func(ctx context.Context) error {
			if err := r.pin(ctx, generation); err != nil {
				return err
			}
			return ready(ctx)
		})
	}
	if r.mode == "" {
		return start(ctx)
	}
	return r.streamBooks(ctx, generation, start, read, &readers)
}

func (r persistentService) inventoryTask(gate *hedge.Gate) localJob {
	if r.sandbox == nil {
		return localJob{period: 5 * time.Second, work: r.publishPersistent}
	}
	w := r.testnetWorker(gate)
	period := 5 * time.Second
	if r.wake != nil {
		period = 250 * time.Millisecond
	}
	return localJob{period: period, work: w.cycle, wake: r.wake}
}

// A persistent simulator renews the last observed amounts, never the original
// funding. A mismatched pair, stale CAS or required external refresh fails
// closed. Spending remains subject to locked balances and outstanding holds.
const persistentInventory = `SELECT b.revision,trim_scale(b.available)::text,trim_scale(q.available)::text,clock_timestamp()
 FROM hedge_inventory b JOIN hedge_inventory q USING(entity_id,venue,venue_account,ledger_key,revision)
 WHERE b.entity_id=$1 AND b.venue=$2 AND b.venue_account=$3 AND b.ledger_key=$4
 AND b.asset=$5 AND q.asset=$6 AND NOT b.refresh_required AND NOT q.refresh_required`

func (r persistentService) publishPersistent(ctx context.Context, _ time.Time) error {
	var now time.Time
	pair := balances()
	var revision int64
	var amounts [2]string
	err := pgx.BeginTxFunc(ctx, r.db.trading, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		b := pair[0]
		return tx.QueryRow(ctx, persistentInventory, b.Entity, b.Venue, b.Account, b.LedgerKey, b.Asset, pair[1].Asset).Scan(&revision, &amounts[0], &amounts[1], &now)
	})
	if err != nil {
		return err
	}
	for i, v := range amounts {
		pair[i].Available, err = amount.Parse(v, amount.MaxScale)
		if err != nil || pair[i].Available.Sign() < 0 || revision < 1 {
			return errIsolation
		}
	}
	at := now.UTC().Truncate(time.Microsecond)
	if err = r.source.change(ctx, func(c context.Context, f localFacts) error { return observeLocal(c, f, pair, at, revision) }); err != nil {
		return err
	}
	if r.mode != "" {
		return nil
	}
	return r.source.PublishBook(ctx, localBook(r.inputs.Live[feed()], revision+1, at))
}

func (r persistentService) storeSignal(ctx context.Context, name string, s ops.Signal) error {
	return pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO lpmm_runtime_signals(name,observed,state,pending) VALUES ($1,$2,$3,$4)
            ON CONFLICT (name) DO UPDATE SET observed=excluded.observed,state=excluded.state,pending=excluded.pending
            WHERE lpmm_runtime_signals.observed<excluded.observed`, name, s.At, s.State, s.Pending)
		return err
	})
}

// The two monitors use the same expiration rules as the in-process ones.
// An operations API never makes an old observation fresh by re-reading it.
func (r persistentService) loadSignals(ctx context.Context) error {
	return pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		for _, sensor := range []struct {
			name string
			ttl  time.Duration
		}{{"sweep", 15 * time.Second}, {"reconciliation", 90 * time.Second}} {
			var s ops.Signal
			err := tx.QueryRow(ctx, `SELECT observed,state,pending FROM lpmm_runtime_signals WHERE name=$1`, sensor.name).Scan(&s.At, &s.State, &s.Pending)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			s.Until = s.At.Add(sensor.ttl)
			r.ops.ObserveSystem(issuer, sensor.name, s)
		}
		return nil
	})
}

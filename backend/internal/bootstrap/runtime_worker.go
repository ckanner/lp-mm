package bootstrap

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

type pinGeneration func(context.Context, int64) error

type workerLease struct {
	tx pgx.Tx
	mu sync.Mutex
}

// Negative keys identify exactly one feed generation. Bind it on the
// singleton connection only after the initial jobs succeed.
func (l *workerLease) pin(ctx context.Context, generation int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var acquired bool
	if l.tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1::bigint)", -generation).Scan(&acquired) != nil || !acquired {
		return errLeader
	}
	return nil
}

// The lock is transaction-scoped on a dedicated connection; worker writes
// still use separate short business transactions and the execution gate.
// No session advisory lock can leak back into a pooled connection.
func singleton(ctx context.Context, store postgres.Beginner, start func(context.Context, pinGeneration) error) error {
	tx, err := store.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return errLeader
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var acquired bool
	if tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(7101072)").Scan(&acquired) != nil || !acquired {
		return errLeader
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	group, ctx := errgroup.WithContext(ctx)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lease := &workerLease{tx: tx}
	group.Go(func() error { defer cancel(); return start(ctx, lease.pin) })
	group.Go(func() error { return watchWorker(ctx, lease, tick.C) })
	return group.Wait()
}

func watchWorker(ctx context.Context, lease *workerLease, pulses <-chan time.Time) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-pulses:
			ping, cancel := context.WithTimeout(ctx, time.Second)
			lease.mu.Lock()
			_, err := lease.tx.Exec(ping, "SELECT 1")
			lease.mu.Unlock()
			cancel()
			if err != nil && ctx.Err() == nil {
				return errLeader
			}
		}
	}
}

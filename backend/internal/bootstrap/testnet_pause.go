package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

// The exchange refuses an address, not a process. The end of a pause is kept
// beside the health signals, so a restart does not ask again too early. It
// only ever moves forward.
const (
	writePause = `INSERT INTO lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-pause',$1,'PAUSED',false)
 ON CONFLICT (name) DO UPDATE SET observed=excluded.observed WHERE lpmm_runtime_signals.observed<excluded.observed`
	readPause = `SELECT observed FROM lpmm_runtime_signals WHERE name='testnet-pause'`

	// The exchange documents bans of up to three days. Anything beyond is no
	// statement about time. It holds this process, and an operator who has
	// looked into it ends it with a restart, so it is not kept.
	longestPause = 72 * time.Hour
	// How often a waiting worker looks for a stop order.
	pauseCheck = time.Second
)

func (r persistentService) keepPause(ctx context.Context, until time.Time) error {
	if time.Until(until) > longestPause {
		slog.Error("测试网拒绝请求且没有给出可用的停顿时长，停报停成并一直等待，须人工核对后重启 worker")
		return nil
	}
	slog.Warn("测试网要求停顿，停报停成，到时自动继续", "until", until.UTC())
	return pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, writePause, until)
		return err
	})
}

// awaitVenue returns once the exchange may be asked again, also when an earlier
// process was told to wait. There is no feed, no book and no readiness
// meanwhile, but a stop order is still confirmed.
func (r persistentService) awaitVenue(ctx context.Context) error {
	var until, kept time.Time
	err := pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readPause).Scan(&until)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	r.sandbox.PauseUntil(until)
	gate := hedge.NewGate(issuer, worker, r.writer)
	defer gate.Revoke()
	for {
		until = r.sandbox.PausedUntil()
		left := time.Until(until)
		if left <= 0 {
			return nil
		}
		if until.After(kept) {
			if err := r.keepPause(ctx, until); err != nil {
				return err
			}
			kept = until
		}
		if err := gate.Sync(ctx, r.syncSource); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(left, pauseCheck)):
		}
	}
}

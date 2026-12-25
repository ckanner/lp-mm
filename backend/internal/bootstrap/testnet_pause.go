package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

// The exchange refuses an address, not a process. The end of a pause is kept
// beside the health signals, so a restart does not ask again too early, and
// the exporter shows it. It only ever moves forward.
const (
	writePause = `INSERT INTO lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-pause',$1,'PAUSED',false)
 ON CONFLICT (name) DO UPDATE SET observed=excluded.observed WHERE lpmm_runtime_signals.observed<excluded.observed`
	readPause = `SELECT observed FROM lpmm_runtime_signals WHERE name='testnet-pause'`

	// How often a waiting worker looks for a stop order.
	pauseCheck = time.Second
)

func (r persistentService) keepPause(ctx context.Context, until time.Time) error {
	slog.Warn("测试网要求停顿，停报停成，到时自动继续", "until", until.UTC())
	return pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, writePause, until)
		return err
	})
}

func (r persistentService) storedPause(ctx context.Context) (until time.Time, err error) {
	err = pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readPause).Scan(&until)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return until, err
}

// awaitVenue returns once the exchange may be asked again, also when an earlier
// process was told to wait. There is no feed, no book and no readiness
// meanwhile, but a stop order is still confirmed.
func (r persistentService) awaitVenue(ctx context.Context) error {
	gate := hedge.NewGate(issuer, worker, r.writer)
	defer gate.Revoke()
	hold := func(d time.Duration) error {
		if err := gate.Sync(ctx, r.syncSource); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
	for told := false; ; told = true {
		stored, err := r.storedPause(ctx)
		if err != nil {
			return err
		}
		if time.Until(stored) <= cex.TestnetBan {
			r.sandbox.PauseUntil(stored)
			break
		}
		// No worker writes this. The clock was wrong then or is now, or the
		// row was edited. A person has to decide, so read it again until then.
		if !told {
			slog.Error("主库中的测试网停顿截止时刻超过 72 小时，不是交易所给出的，停报停成并等待。重启 worker 不能解除。先核对节点时钟，再在主库删除 lpmm_runtime_signals 中 name 为 testnet-pause 的行，删除后自动继续", "until", stored.UTC())
		}
		if err := hold(pauseCheck); err != nil {
			return err
		}
	}
	var kept time.Time
	for {
		until := r.sandbox.PausedUntil()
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
		if err := hold(min(left, pauseCheck)); err != nil {
			return err
		}
	}
}

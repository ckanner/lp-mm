package bootstrap

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// pauseDB holds the one row of the pause.
type pauseDB struct {
	pgx.Tx
	until, gone   time.Time // of the row, and when somebody deletes it
	err, writeErr error
	writes        int
}

func (*pauseDB) Close()                                                   {}
func (d *pauseDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (*pauseDB) Commit(context.Context) error                             { return nil }
func (*pauseDB) Rollback(context.Context) error                           { return nil }
func (d *pauseDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	return runtimeScan(func(dest ...any) error {
		switch {
		case sql != readPause:
			return errStep
		case d.err != nil:
			return d.err
		case d.until.IsZero() || !d.gone.IsZero() && !time.Now().Before(d.gone):
			return pgx.ErrNoRows
		}
		*dest[0].(*time.Time) = d.until
		return nil
	})
}
func (d *pauseDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql != writePause {
		return pgconn.CommandTag{}, errStep
	}
	d.writes++
	d.until = args[0].(time.Time)
	return pgconn.CommandTag{}, d.writeErr
}

func pausedService(t *testing.T, v *testnetFixture, db *pauseDB) persistentService {
	t.Helper()
	return persistentService{localSites: testSites(t, &seedTrace{t: t}), db: localCluster{control: db}, mode: "testnet", sandbox: v}
}

// A 429 to the account is not the end of the worker, but of the feed. It asks
// nothing until the time has come and renews no balance.
func TestTestnetPauseRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		w, d, v := trialTest(t)
		d.dueList = nil
		var kept []time.Time
		w.keep = func(_ context.Context, until time.Time) error { kept = append(kept, until); return nil }
		checkLocal(t, w.cycle(ctx, time.Now()))
		if len(d.stocks) != 2 || v.snapshots != 1 {
			t.Fatal("first round")
		}
		v.refuseAt, v.pause = 2, time.Minute
		time.Sleep(5 * time.Second)
		end := time.Now().Add(time.Minute)
		for time.Now().Before(end) {
			if err := w.cycle(ctx, time.Now()); err != errDepthDisconnected || len(kept) == 0 || !kept[len(kept)-1].Equal(end) {
				t.Fatal("kept the feed or forgot the time", err, kept)
			}
			time.Sleep(20 * time.Second)
		}
		if v.snapshots != 2 || len(d.stocks) != 2 {
			t.Fatal("asked or renewed during the pause", v.snapshots, len(d.stocks))
		}
		d.cut.at = time.Now()
		checkLocal(t, w.cycle(ctx, time.Now()))
		if v.snapshots != 3 || len(d.stocks) != 4 {
			t.Fatal("did not go on", v.snapshots, len(d.stocks))
		}
	})
}

// The order was reserved and never sent. The next pass withdraws it.
func TestTestnetPauseBeforeOrder(t *testing.T) {
	w, d, v := trialTest(t)
	w.keep = func(context.Context, time.Time) error { return nil }
	checkLocal(t, w.cycle(t.Context(), time.Now()))
	v.failure, v.pause = "throttled validate", time.Minute
	d.cut.revision++
	if err := w.cycle(t.Context(), time.Now()); err != errDepthDisconnected {
		t.Fatal(err)
	}
	if len(v.validated) != 1 || len(v.sent) != 0 || len(d.queue) != 1 {
		t.Fatal("sent or forgot the order", len(v.validated), len(v.sent), d.queue)
	}
}

// Every other failure still ends the worker, whether or not there is a pause,
// and the first round never counts as done during one.
func TestTestnetPauseLimits(t *testing.T) {
	for name, c := range map[string]struct {
		failure  string
		pause    time.Duration
		open     bool
		keep     error
		want     error
		recorded int
	}{
		"first round":     {"throttled snapshot", time.Minute, false, nil, errDepthDisconnected, 1},
		"pending order":   {"throttled lookup", time.Minute, true, nil, errDepthDisconnected, 1},
		"not kept":        {"throttled snapshot", time.Minute, false, errStep, errStep, 1},
		"no pause":        {"throttled snapshot", -time.Minute, false, nil, venue.ErrUnavailable, 0},
		"other failure":   {"snapshot", 0, false, nil, errStep, 0},
		"other and pause": {"paused snapshot", time.Minute, false, nil, errStep, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w, d, v := trialTest(t)
			if c.open {
				checkLocal(t, w.step(t.Context(), time.Now(), false))
				if !d.open {
					t.Fatal("no order")
				}
			}
			v.failure, v.pause = c.failure, c.pause
			recorded := 0
			w.keep = func(context.Context, time.Time) error { recorded++; return c.keep }
			if err := w.cycle(t.Context(), time.Now()); err != c.want || recorded != c.recorded {
				t.Fatal(err, recorded)
			}
		})
	}
}

// A lost read of a running worker closes the book and opens a new generation.
// The first read of a generation has nothing to fall back on and ends it all.
// A throttled read is still kept, and any other failure still ends the process.
func TestTestnetSnapshotMiss(t *testing.T) {
	out := logged(t)
	stopping, stop := context.WithCancel(t.Context())
	stop()
	for name, c := range map[string]struct {
		failure  string
		pause    time.Duration
		initial  bool
		reopen   bool
		want     error
		recorded int
	}{
		"first round": {"throttled snapshot", -time.Minute, true, false, venue.ErrUnavailable, 0},
		"running":     {"throttled snapshot", -time.Minute, false, true, venue.ErrUnavailable, 0},
		"throttled":   {"throttled snapshot", time.Minute, false, true, errDepthDisconnected, 1},
		"other":       {"snapshot", 0, false, false, errStep, 0},
		"stopping":    {"throttled snapshot", -time.Minute, false, true, venue.ErrUnavailable, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w, d, v := trialTest(t)
			ctx := t.Context()
			if name == "stopping" {
				ctx = stopping
			}
			out.Reset()
			if !c.initial {
				w.next = time.Now().Add(-time.Second)
			}
			recorded := 0
			w.keep = func(context.Context, time.Time) error { recorded++; return nil }
			v.failure, v.pause = c.failure, c.pause
			err := w.cycle(ctx, time.Now())
			if told := strings.Contains(out.String(), "测试网账户读取失败"); told != (c.reopen && name != "stopping") {
				t.Fatal("log", told)
			}
			if !errors.Is(err, c.want) || errors.Is(err, errDepthDisconnected) != c.reopen || recorded != c.recorded {
				t.Fatal(err, recorded)
			}
			if len(d.stocks) != 0 || len(v.sent) != 0 || w.warmRevision != 0 {
				t.Fatal("went on without an account", d.stocks, v.sent)
			}
		})
	}
}

// stopOrder is given while the worker waits.
type stopOrder struct {
	handoffSource
	at time.Time
}

func (s *stopOrder) ExecutionState(ctx context.Context, entity string) (hedge.Control, error) {
	if time.Now().After(s.at) {
		s.c = hedge.Control{Entity: issuer, Revision: 2, ID: "stop", Halted: true}
	}
	return s.handoffSource.ExecutionState(ctx, entity)
}

func TestTestnetPauseWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := logged(t)
		wait := func(r persistentService) (time.Duration, string, error) {
			at := time.Now()
			out.Reset()
			err := r.awaitVenue(t.Context())
			return time.Since(at), out.String(), err
		}
		// Nothing was asked for, nothing is written.
		db := &pauseDB{}
		if d, out, err := wait(pausedService(t, newFixture(), db)); err != nil || d != 0 || out != "" || db.writes != 0 {
			t.Fatal(d, out, err)
		}
		// The present process was refused.
		v := newFixture()
		v.PauseUntil(time.Now().Add(90*time.Second + time.Millisecond))
		if d, out, err := wait(pausedService(t, v, db)); err != nil || d != 90*time.Second+time.Millisecond || strings.Count(out, "until=") != 1 || db.writes != 1 || !db.until.Equal(v.paused) {
			t.Fatal(d, out, err, db.writes)
		}
		// Once it is over the row means nothing.
		if d, _, err := wait(pausedService(t, newFixture(), db)); err != nil || d != 0 || db.writes != 1 {
			t.Fatal(d, err)
		}
		// An earlier process was refused, up to the longest documented ban.
		db.until = time.Now().Add(cex.TestnetBan)
		if d, out, err := wait(pausedService(t, newFixture(), db)); err != nil || d != cex.TestnetBan || db.writes != 2 || strings.Contains(out, "level=ERROR") {
			t.Fatal(d, out, err)
		}
		// A stop order is confirmed meanwhile, and once.
		v = newFixture()
		v.PauseUntil(time.Now().Add(10 * time.Second))
		r := pausedService(t, v, db)
		control := &stopOrder{handoffSource: handoffSource{c: hedge.Control{Entity: issuer, Revision: 1, ID: "initialize", Writer: r.writer}}, at: time.Now().Add(3500 * time.Millisecond)}
		r.syncSource = control
		if d, _, err := wait(r); err != nil || d != 10*time.Second || len(control.acks) != 1 || control.reads != 10 {
			t.Fatal(d, err, control)
		}
		// No exchange named the time in the row. It says once why and what to
		// do, confirms a stop order, asks nothing and goes on by itself once
		// the row is gone.
		db = &pauseDB{until: time.Now().Add(1000 * time.Hour), gone: time.Now().Add(100 * time.Hour)}
		v = newFixture()
		r = pausedService(t, v, db)
		control.acks, control.c, control.at = nil, hedge.Control{Entity: issuer, Revision: 1, ID: "initialize", Writer: r.writer}, time.Now()
		r.syncSource = control
		if d, out, err := wait(r); err != nil || d != 100*time.Hour || db.writes != 0 || !v.paused.IsZero() || len(control.acks) != 1 || strings.Count(out, "level=ERROR") != 1 ||
			!strings.Contains(out, "超过 72 小时") || !strings.Contains(out, "重启 worker 不能解除") || !strings.Contains(out, "删除 lpmm_runtime_signals 中 name 为 testnet-pause 的行") {
			t.Fatal(d, out, err, db.writes, v.paused, control.acks)
		}
		// Just beyond the limit counts as well, and the wait can be ended.
		db = &pauseDB{until: time.Now().Add(cex.TestnetBan + time.Second)}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		out.Reset()
		if err := pausedService(t, newFixture(), db).awaitVenue(ctx); err != context.DeadlineExceeded || strings.Count(out.String(), "level=ERROR") != 1 {
			t.Fatal(err, out)
		}
		v = newFixture()
		v.PauseUntil(time.Now().Add(time.Minute))
		if d, _, err := wait(pausedService(t, v, &pauseDB{writeErr: errStep})); err != errStep || d != 0 {
			t.Fatal("went on without keeping it", d, err)
		}
		// Control is lost in either wait: for the row, and for the time.
		r = pausedService(t, v, db)
		r.syncSource = localControl{err: errStep}
		if d, _, err := wait(r); err != errStep || d != 0 {
			t.Fatal("lost control unnoticed before the row", d, err)
		}
		r = pausedService(t, v, &pauseDB{})
		r.syncSource = localControl{err: errStep}
		if d, _, err := wait(r); err != errStep || d != 0 {
			t.Fatal("lost control unnoticed", d, err)
		}
	})
}

type pausedWorkerDB struct {
	*testnetDB
	pause *pauseDB
}

func (d *pausedWorkerDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (d *pausedWorkerDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == readPause {
		return d.pause.QueryRow(ctx, sql, args...)
	}
	return d.testnetDB.QueryRow(ctx, sql, args...)
}
func (d *pausedWorkerDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == writePause {
		return d.pause.Exec(ctx, sql, args...)
	}
	return d.testnetDB.Exec(ctx, sql, args...)
}

// The whole worker. The account is refused in the first round or in a later
// one. The feed closes at the same moment and stays closed for two minutes.
// The process does not end, and says it is ready only after an account answer.
func TestTestnetPauseReady(t *testing.T) {
	for refused, ready := range map[int][]time.Duration{
		1: {2 * time.Minute},
		2: {0, 2*time.Minute + 5*time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			db := &pausedWorkerDB{&testnetDB{persistentDB: &persistentDB{revision: 19, btc: "1", usdt: "5000"}, saved: map[string]int{}}, &pauseDB{}}
			v := newFixture()
			v.fee = fixed("0.9") // ends the round after the account was read
			v.refuseAt, v.pause = refused, 2*time.Minute
			opened := time.Now()
			end := ready[len(ready)-1]
			read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
				if mode != "testnet" {
					return venue.ErrUnavailable
				}
				if err := send(quietBook(id, 9)); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}
			// A feed that never closes has to fail here and not to hang.
			bound, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			runs := 0
			var told []time.Duration
			err := reconnectTestnet(bound, func() error {
				if runs++; runs == 2 && !db.closedAt.Equal(opened.Add(end-2*time.Minute)) {
					t.Error("kept quoting without the account", db.closedAt.Sub(opened))
				}
				r := persistentService{localSites: testSites(t, &seedTrace{t: t}), db: localCluster{trading: db, control: db, ops: db}, mode: "testnet", sandbox: v}
				r.trading = postgres.New(db)
				r.pin = func(context.Context, int64) error { return nil }
				if err := r.awaitVenue(bound); err != nil {
					return err
				}
				return r.runFeed(bound, func(ctx context.Context) error {
					if told = append(told, time.Since(opened)); len(told) == len(ready) {
						return errConfig
					}
					<-ctx.Done()
					return nil
				}, read)
			})
			if !errors.Is(err, errConfig) || runs != 2 || v.snapshots != refused+1 || !slices.Equal(told, ready) || !db.pause.until.Equal(opened.Add(end)) {
				t.Fatal(err, runs, v.snapshots, told, db.pause.until.Sub(opened))
			}
		})
	}
}

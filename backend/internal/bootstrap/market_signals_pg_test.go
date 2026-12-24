//go:build integration

package bootstrap

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only a temporary table, on one dedicated connection, visible to this test.
func TestSignalStorage(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("LPMM_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated PostgreSQL 19 required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	checkLocal(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	checkLocal(t, err)
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	checkLocal(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, `CREATE TEMP TABLE lpmm_runtime_signals(name text PRIMARY KEY,observed timestamptz NOT NULL,state text NOT NULL,pending boolean NOT NULL)`)
	checkLocal(t, err)
	_, err = conn.Exec(ctx, `CREATE TEMP TABLE market_heads(venue text, pair text, generation bigint);
    INSERT INTO market_heads VALUES ('alpha','BTC/USDT',10)`)
	checkLocal(t, err)
	db := &signalDB{Conn: conn}
	r := persistentService{localSites: &localSites{ops: postgres.New(db)}, db: localCluster{ops: db}}
	at := time.Unix(1800000000, 0).UTC()
	save := func(key, state string, delta int, last time.Time) {
		t.Helper()
		checkLocal(t, r.storeSignal(ctx, 10, key, ops.Signal{State: state, At: at.Add(time.Duration(delta) * time.Second), Pending: state == "UNKNOWN", LastOnline: last}))
	}
	check := func(key, state string, delta int, last time.Time) {
		t.Helper()
		var s ops.Signal
		var healthy *time.Time
		checkLocal(t, conn.QueryRow(ctx, readObservation, key).Scan(&s.At, &s.State, &s.Pending, &healthy))
		if s.State != state || s.Pending != (state == "UNKNOWN") || !s.At.Equal(at.Add(time.Duration(delta)*time.Second)) || (healthy == nil) != last.IsZero() || healthy != nil && !healthy.Equal(last) {
			t.Fatal(key, s, healthy)
		}
	}
	empty := time.Time{}
	save("sweep", "ONLINE", 0, empty)
	save("sweep", "UNKNOWN", 5, empty)
	save("sweep", "ONLINE", 4, empty)
	check("sweep", "UNKNOWN", 5, at)
	save("kraken-market", "DISCONNECTED", 0, empty)
	check("kraken-market", "DISCONNECTED", 0, empty)
	save("kraken-market", "ONLINE", 1, empty)
	save("kraken-market", "DISCONNECTED", 1, empty)
	save("kraken-market", "ONLINE", 1, empty)
	check("kraken-market", "DISCONNECTED", 1, at.Add(time.Second))
	save("bitstamp-market", "DISCONNECTED", 3, at)
	check("bitstamp-market", "DISCONNECTED", 3, at)
	checkLocal(t, r.loadSignals(ctx))
	if r.ops.ObserveSystem(issuer, "kraken-market", ops.Signal{State: "ONLINE", At: at, Until: at.Add(time.Second)}) {
		t.Fatal("restart lost disconnect")
	}
	save("kraken-market", "ONLINE", 6, empty)
	check("kraken-market", "ONLINE", 6, at.Add(6*time.Second))
	_, err = conn.Exec(ctx, `UPDATE market_heads SET generation=11`)
	checkLocal(t, err)
	checkLocal(t, r.storeSignal(ctx, 11, "kraken-market", ops.Signal{State: "ONLINE", At: at.Add(7 * time.Second)}))
	save("kraken-market", "DISCONNECTED", 9, empty)
	check("kraken-market", "ONLINE", 7, at.Add(7*time.Second))
	// A sequential stale-generation check alone would also pass if the
	// SELECT raced an uncommitted generation change. Keep the locking read.
	var plan string
	checkLocal(t, conn.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+writeObservation, "sweep", at, "ONLINE", false, nil, feed().Venue, symbol, int64(11)).Scan(&plan))
	if !strings.Contains(plan, `"Node Type": "LockRows"`) {
		t.Fatal("generation row guard missing")
	}
	var rows int
	checkLocal(t, conn.QueryRow(ctx, "SELECT count(*) FROM lpmm_runtime_signals").Scan(&rows))
	if rows != 6 {
		t.Fatal(rows)
	}
	// The end of a pause only moves forward, and the next process reads it.
	r.db.control = db
	start := time.Now().UTC().Truncate(time.Second)
	for _, step := range []struct{ asked, want time.Duration }{{time.Hour, time.Hour}, {time.Minute, time.Hour}, {2 * time.Hour, 2 * time.Hour}} {
		checkLocal(t, r.keepPause(ctx, start.Add(step.asked)))
		var until time.Time
		checkLocal(t, conn.QueryRow(ctx, readPause).Scan(&until))
		if !until.Equal(start.Add(step.want)) {
			t.Fatal(step, until)
		}
	}
	next := newFixture()
	r.sandbox, r.syncSource = next, localControl{}
	r.localScenario = localExample(t)
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := r.awaitVenue(short); err != context.DeadlineExceeded || !next.paused.Equal(start.Add(2*time.Hour)) {
		t.Fatal(err, next.paused)
	}
}

type signalDB struct{ *pgxpool.Conn }

func (*signalDB) Close() {}

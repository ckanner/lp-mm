package bootstrap

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func quietBook(session, version uint64) venue.Book {
	return venue.Book{Pair: symbol, Session: session, Version: version, At: time.Now().UTC(),
		Bids: []venue.Level{{Price: fixed("88"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("99"), Quantity: fixed("2")}}}
}

func TestTestnetReconnect(t *testing.T) {
	// The gaps between attempts that each last for the given time.
	gaps := func(t *testing.T, r Runtime, runs ...time.Duration) []time.Duration {
		var ended time.Time
		var out []time.Duration
		err := r.reconnect(t.Context(), func() error {
			if !ended.IsZero() {
				out = append(out, time.Since(ended))
			}
			if len(runs) == 0 {
				return errLeader
			}
			time.Sleep(runs[0])
			runs, ended = runs[1:], time.Now()
			return errDepthDisconnected
		})
		if err != errLeader {
			t.Fatal(err)
		}
		return out
	}
	synctest.Test(t, func(t *testing.T) {
		seen := map[time.Duration]bool{}
		for range 20 {
			got := gaps(t, Runtime{Market: "testnet"}, 0, 0, 0, 0, 0, 0, 9*time.Second, 10*time.Second, 0)
			limits := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second, 500 * time.Millisecond, time.Second}
			for i, limit := range limits {
				if got[i] > limit || got[i] <= limit/2 {
					t.Fatal(i, got)
				}
			}
			seen[got[5]] = true
		}
		if len(seen) < 10 {
			t.Fatal("no jitter", seen)
		}
		// The other modes keep their pauses.
		if got := gaps(t, Runtime{Market: "multi"}, 0, 20*time.Second, 0, 0, 0, 0); !slices.Equal(got, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}) {
			t.Fatal(got)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if err := reconnectTestnet(ctx, func() error { cancel(); return errDepthDisconnected }); err != context.Canceled {
			t.Fatal(err)
		}
	})
}

// A confirmation repeats the number of the exchange with a new time. The
// stored rows still need rising numbers, and each keeps its own time.
func TestTestnetBookVersions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &seedTrace{t: t}
		r := persistentService{localSites: testSites(t, trace), mode: "testnet", sandbox: newFixture()}
		opened := time.Now()
		read := func(_ context.Context, _ string, id uint64, send func(venue.Book) error) error {
			for range 3 {
				if err := send(quietBook(id, 9650223)); err != nil {
					return err
				}
				time.Sleep(time.Second)
			}
			return venue.ErrUnavailable
		}
		err := r.streamBooks(t.Context(), 1, func(ctx context.Context) error { <-ctx.Done(); return nil }, read, nil)
		if err != errDepthDisconnected || len(trace.books) != 3 {
			t.Fatal(err, trace.books)
		}
		for i, b := range trace.books {
			if b.Version != int64(i+1) || !b.At.Equal(opened.Add(time.Duration(i)*time.Second)) || b.Origin != "testnet" {
				t.Fatal(i, b)
			}
		}
	})
}

func TestTestnetDepthReader(t *testing.T) {
	seen := false
	send := func(b venue.Book) error { seen = b.Session == 5; return errStep }
	var asked []string
	public := func(_ context.Context, mode string, id uint64, _ func(venue.Book) error) error {
		asked = append(asked, mode)
		if id != 6 {
			t.Error(id)
		}
		return errLeader
	}
	if err := (persistentService{sandbox: newFixture(), public: public}).depth(t.Context(), "testnet", 5, send); err != errStep || !seen {
		t.Fatal(err)
	}
	// Without its client nothing else may stand in for the testnet, and the
	// client serves no other mode.
	if (persistentService{public: public}).depth(t.Context(), "testnet", 6, send) != errLeader || (persistentService{sandbox: newFixture(), public: public}).depth(t.Context(), "binance", 6, send) != errLeader || !slices.Equal(asked, []string{"testnet", "binance"}) {
		t.Fatal("wrong reader", asked)
	}
	// The program reads the real books. They refuse the testnet and session zero.
	s, err := newPersistentService(persistentExample(t), localCluster{})
	checkLocal(t, err)
	if s.public == nil || s.depth(t.Context(), "testnet", 5, send) != venue.ErrInvalid || s.depth(t.Context(), "kraken", 0, send) != venue.ErrInvalid {
		t.Fatal("no public reader")
	}
}

func TestTestnetMarketSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		saved := map[string]ops.Signal{}
		read := func(ctx context.Context, _ string, id uint64, send func(venue.Book) error) error {
			if err := send(quietBook(id, 9)); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		watch, stop := watchPublic(t.Context(), "testnet", read, func(_ context.Context, name string, s ops.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			saved[name] = s
			return nil
		})
		for _, other := range []string{"binance", "bitstamp", "kraken", synthetic} {
			if watch(t.Context(), other, 1, func(venue.Book) error { return errStep }) != venue.ErrInvalid {
				t.Fatal("testnet worker reported for", other)
			}
		}
		opened := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		err := watch(ctx, "testnet", 1, func(venue.Book) error { return nil })
		mu.Lock()
		s, ok := saved["binance-market"]
		if err != context.DeadlineExceeded || len(saved) != 1 || !ok || s.State != "ONLINE" || !s.At.Equal(opened) || s.Until.Sub(s.At) != marketSignalTTL {
			t.Fatal(err, saved)
		}
		mu.Unlock()
		stop()
		if s = saved["binance-market"]; s.State != "DISCONNECTED" || !s.LastOnline.Equal(opened) || len(saved) != 1 {
			t.Fatal(saved)
		}
	})
}

// Every process of a testnet database learns the mode from its own keys. The
// health page has to say so without asking the worker.
func TestTestnetHealthLabels(t *testing.T) {
	for _, mode := range []string{"testnet", "multi"} {
		cfg := persistentExample(t)
		cfg.Market = mode
		cfg.Testnet = &testnetTerms{FeeRate: "0.0007", UntilUS: time.Now().Add(time.Hour).UnixMicro()}
		s, err := newPersistentService(cfg, localCluster{})
		checkLocal(t, err)
		if !s.seeded.Equal(cfg.SeedTime) || reflect.ValueOf(s.ops).Elem().FieldByName("signals").FieldByName("Testnet").Bool() != (mode == "testnet") {
			t.Fatal(mode)
		}
	}
}

type tradeCalls struct {
	*testnetFixture
	err error
}

func (c *tradeCalls) Validate(context.Context, venue.Order) error { return c.err }
func (c *tradeCalls) Lookup(context.Context, venue.Key) (venue.Evidence, error) {
	return venue.Evidence{OrderID: "5"}, c.err
}
func (c *tradeCalls) Fills(context.Context, venue.Key) ([]venue.Fill, error) {
	return []venue.Fill{{TradeID: "6"}}, c.err
}

// Only an answer the account got is evidence. Neither a failed call nor the
// public book makes the trading interface look healthy.
func TestTestnetTradeSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		calls := &tradeCalls{testnetFixture: newFixture()}
		w := &tradeWatch{testnetVenue: calls}
		var got []ops.Signal
		save := func() int {
			before := len(got)
			err := w.save(ctx, func(_ context.Context, name string, s ops.Signal) error {
				if name != "binance-trade" {
					t.Error(name)
				}
				got = append(got, s)
				return errStep
			})
			if (err == errStep) != (len(got) > before) {
				t.Error(err)
			}
			return len(got) - before
		}
		for name, call := range map[string]func() error{
			"snapshot": func() error {
				rules, wallet, rate, err := w.Snapshot(ctx)
				if err == nil && (rules.Pair != symbol || len(wallet) != 2 || rate != calls.fee) {
					t.Error("changed snapshot")
				}
				return err
			},
			"validate": func() error { return w.Validate(ctx, venue.Order{}) },
			"lookup": func() error {
				e, err := w.Lookup(ctx, venue.Key{})
				if e.OrderID != "5" {
					t.Error("changed evidence")
				}
				return err
			},
			"fills": func() error {
				f, err := w.Fills(ctx, venue.Key{})
				if len(f) != 1 {
					t.Error("changed fills")
				}
				return err
			},
		} {
			w.answered.Store(0)
			calls.err, calls.failure = errStep, "snapshot"
			if call() != errStep || save() != 0 {
				t.Fatal(name, "failure counted as an answer")
			}
			calls.err, calls.failure = nil, ""
			time.Sleep(time.Second)
			at := time.Now()
			if call() != nil {
				t.Fatal(name)
			}
			time.Sleep(time.Second)
			if save() != 1 {
				t.Fatal(name, "no signal")
			}
			if s := got[len(got)-1]; s.State != "ONLINE" || !s.At.Equal(at) || s.Until.Sub(at) != tradeSignalTTL {
				t.Fatal(name, s)
			}
		}
		if w.Depth(ctx, 1, func(venue.Book) error { return nil }) != nil || w.answered.Load() > time.Now().Add(-time.Second).UnixMicro() {
			t.Fatal("public depth counted as an account answer")
		}
	})
}

type testnetDB struct {
	*persistentDB
	saved map[string]int
}

func (d *testnetDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (d *testnetDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: ClaimProbe"), sql == readPause:
		return runtimeScan(func(...any) error { return pgx.ErrNoRows })
	case strings.Contains(sql, "name: HasOpenProbes"), sql == testnetInventory(), sql == readVenueBooks:
		return runtimeScan(func(...any) error { return nil })
	}
	return d.persistentDB.QueryRow(context.Background(), sql)
}
func (d *testnetDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return noRows{}, nil }
func (d *testnetDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO lpmm_runtime_signals") {
		d.signal.Lock()
		d.saved[args[0].(string)]++
		d.signal.Unlock()
	}
	return d.persistentDB.Exec(ctx, sql, args...)
}

type noRows struct{ pgx.Rows }

func (noRows) Next() bool { return false }
func (noRows) Err() error { return nil }
func (noRows) Close()     {}

// The whole worker, for a few seconds of a quiet market. The account is read,
// a rate above the approved one stops it before any balance is renewed. The
// exchange never answers for the reconciliation, which holds up nothing: the
// worker is ready at once and a stop order is confirmed at the next look.
func TestTestnetWorkerSignals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &testnetDB{persistentDB: &persistentDB{revision: 19, btc: "1", usdt: "5000"}, saved: map[string]int{}}
		v := newFixture()
		v.fee = fixed("0.9")
		asked := 0
		v.statement = func(ctx context.Context, _ time.Time) (recon.Sheet, error) {
			asked++
			<-ctx.Done()
			return recon.Sheet{}, venue.ErrUnavailable
		}
		start := time.Now()
		stop := &stopControl{at: start.Add(time.Second)}
		var ready time.Time
		r := persistentService{localSites: testSites(t, &seedTrace{t: t}), db: localCluster{trading: db, control: db, ops: db}, mode: "testnet", sandbox: v}
		r.syncSource = stop
		r.trading = postgres.New(db)
		r.pin = func(context.Context, int64) error { return nil }
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			if mode != "testnet" {
				return venue.ErrUnavailable
			}
			for {
				if err := send(quietBook(id, 9)); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
				}
			}
		}
		err := r.runFeed(t.Context(), func(context.Context) error { ready = time.Now(); time.Sleep(6 * time.Second); return errConfig }, read)
		if !errors.Is(err, errConfig) || db.saved["binance-market"] < 5 || db.saved["binance-trade"] < 2 || db.saved["bitstamp-market"]+db.saved["kraken-market"] != 0 || asked != 1 {
			t.Fatal(err, db.saved, asked)
		}
		if !ready.Equal(start) || stop.acked.Sub(stop.at) != 0 {
			t.Fatal("waited for the exchange", ready.Sub(start), stop.acked.Sub(stop.at))
		}
	})
}

// The supervisor hears from a worker once, and only when it owns the feed, has
// finished its first round and is pinned to that generation.
func TestTestnetWorkerReady(t *testing.T) {
	for _, stage := range []string{"feed", "job", "pin", "late", "ready"} {
		synctest.Test(t, func(t *testing.T) {
			db := &testnetDB{persistentDB: &persistentDB{revision: 19, btc: "1", usdt: "5000"}, saved: map[string]int{}}
			v, trace := newFixture(), &seedTrace{t: t}
			v.readonly, v.fee = true, fixed("0.9") // Too dear, so nothing is renewed.
			v.statement = func(context.Context, time.Time) (recon.Sheet, error) { return recon.Sheet{}, venue.ErrUnavailable }
			if at := map[string]int{"feed": 1, "job": 2}[stage]; at > 0 {
				trace.failAt = at
			}
			r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, control: db, ops: db}, sandbox: steadyVenue{v}}
			r.trading = postgres.New(db)
			r.public = func(_ context.Context, mode string, _ uint64, _ func(venue.Book) error) error {
				if !slices.Contains(pegSources, mode) {
					t.Error("a testnet worker reads", mode)
				}
				return venue.ErrUnavailable
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := &workerReady{cancel: cancel}
			cfg := persistentExample(t)
			cfg.Action, cfg.Market, cfg.ready = "worker", "testnet", workerSignal(out)
			var pinned int64
			cfg.Pin = func(_ context.Context, generation int64) error {
				pinned = generation
				switch stage {
				case "pin":
					return errLeader
				case "late": // Told to end just before it would have been ready.
					cancel()
				}
				return nil
			}
			err := r.start(ctx, cfg, func(string, string) (net.Listener, error) { t.Error("a worker listens"); return nil, errStep })
			want := map[string]error{"feed": errStep, "job": errStep, "pin": errLeader, "late": context.Canceled, "ready": context.Canceled}[stage]
			if !errors.Is(err, want) || db.closed != (stage != "feed") {
				t.Fatal(stage, err, trace.order, db.closed)
			}
			if stage == "ready" && (cfg.ready() != nil || out.String() != "LPMM_WORKER_READY\n") || stage != "ready" && out.Len() != 0 {
				t.Fatal(stage, "readiness", out.String())
			}
			if (pinned == 42) != (stage != "feed" && stage != "job") {
				t.Fatal(stage, "pinned", pinned)
			}
		})
	}
}

// steadyVenue sends one book and keeps the connection.
type steadyVenue struct{ *testnetFixture }

func (steadyVenue) Depth(ctx context.Context, session uint64, send func(venue.Book) error) error {
	if err := send(quietBook(session, 9)); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

type workerReady struct {
	cancel context.CancelFunc
	strings.Builder
}

func (w *workerReady) WriteString(line string) (int, error) {
	defer w.cancel()
	return w.Builder.WriteString(line)
}

// stopControl is told to stop after a while and keeps when it was obeyed.
type stopControl struct{ at, acked time.Time }

func (c *stopControl) ExecutionState(context.Context, string) (hedge.Control, error) {
	if time.Now().Before(c.at) {
		return hedge.Control{Entity: issuer, Revision: 1}, nil
	}
	return hedge.Control{Entity: issuer, Revision: 2, Halted: true, ChangedAt: c.at}, nil
}
func (c *stopControl) AckHalt(context.Context, hedge.Control, string, string) error {
	c.acked = time.Now()
	return nil
}

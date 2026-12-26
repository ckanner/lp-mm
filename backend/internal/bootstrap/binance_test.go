package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestLiveMarketConfig(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	d := &runtimeTrial{}
	run := func() error { return r.start(ctx, d.dependencies(), nil) }
	checkLocal(t, run())
	r.Market = "binance"
	if r.valid(nil) {
		t.Fatal("binance migration")
	}
	r.Action = "worker"
	for _, mode := range []string{"binance", "bitstamp", "kraken", "multi"} {
		r.Market = mode
		if !r.valid(nil) {
			t.Fatal(mode)
		}
		r.TestnetFile = "/testnet.json"
		if r.valid(nil) {
			t.Fatal("public worker accepted private grant", mode)
		}
		r.TestnetFile = ""
	}
	r.Market = "production"
	if r.valid(nil) {
		t.Fatal("invalid origin")
	}
	path := filepath.Join(r.Root, "testnet.json")
	r.TestnetFile = path
	r.Market = ""
	if r.valid(nil) {
		t.Fatal("credential fallback")
	}
	r.Market = "testnet"
	r.Action = "platform"
	if r.valid(nil) {
		t.Fatal("platform must not read testnet grant")
	}
	r.Action = "seed"
	if run() == nil {
		t.Fatal("missing authorization")
	}
	write := func(batch string) {
		data := `{"environment":"BINANCE_SPOT_TESTNET","apiKey":"` + strings.Repeat("X", 40) + `","apiSecret":"` + strings.Repeat("Y", 40) + `","batch":"` + batch + `","uid":1,"maxUSDT":"20","expiresAt":"2030-01-01T00:00:00Z"}`
		checkLocal(t, os.WriteFile(path, []byte(data), 0600))
	}
	write("a")
	checkLocal(t, run())
	r.Action = "worker"
	checkLocal(t, run())
	write("b")
	if run() == nil {
		t.Fatal("accepted a testnet reset on stale database")
	}
	r.Market, r.TestnetFile = synthetic, ""
	if run() == nil {
		t.Fatal("simulated feed on testnet")
	}
	ephemeralCert(t, r.Root)
	r.Action, r.Market = "platform", ""
	checkLocal(t, run())
	r.Action, r.Market = "serve", "multi"
	if run() == nil {
		t.Fatal("combined worker on testnet")
	}
}

func TestDepthReconnect(t *testing.T) {
	calls := 0
	token := func() error {
		calls++
		if calls < 3 {
			return errDepthDisconnected
		}
		return errLeader
	}
	if err := reconnectMarket(t.Context(), time.Nanosecond, token); err != errLeader || calls != 3 {
		t.Fatal(calls, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := reconnectMarket(ctx, time.Hour, func() error { return errDepthDisconnected }); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestLiveWorker(t *testing.T) {
	for _, stage := range []string{"no frame", "wrong pair", "wrong session", "write failed", "published", "sandbox"} {
		trace := &seedTrace{t: t}
		db := &persistentDB{revision: 19, btc: "1", usdt: "5000"}
		r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}, mode: "binance"}
		r.trading = postgres.New(db)
		if stage == "write failed" {
			trace.failAt = 2
		}
		if stage == "sandbox" {
			r.trading = postgres.New(&fakeDatabase{start: errStep})
			r.mode = "testnet"
			r.sandbox = newFixture()
			if !errors.Is(r.inventoryTask(hedge.NewGate(issuer, worker, r.writer)).work(t.Context(), time.Now()), errStep) {
				t.Fatal("testnet used synthetic inventory")
			}
		}
		r.pin = func(_ context.Context, id int64) error {
			if id != 42 {
				t.Fatal(id)
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		ready := false
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			if mode != "binance" || id != 42 {
				return errConfig
			}
			if stage == "no frame" {
				return venue.ErrUnavailable
			}
			if stage == "wrong pair" {
				return send(venue.Book{Session: id, Pair: "BTC/USD"})
			}
			if stage == "wrong session" {
				return send(venue.Book{Session: id + 1, Pair: symbol})
			}
			for seq := uint64(90); seq < 92; seq++ {
				if err := send(venue.Book{Pair: symbol, Session: id, Version: seq, At: time.Now().UTC(), Bids: []venue.Level{{Price: fixed("88"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("99"), Quantity: fixed("2")}}}); err != nil {
					return err
				}
			}
			<-ctx.Done()
			return ctx.Err()
		}
		err := r.runFeed(ctx, func(context.Context) error { ready = true; return errConfig }, read)
		cancel()
		switch stage {
		case "no frame", "wrong pair", "wrong session":
			if !errors.Is(err, errDepthDisconnected) || ready {
				t.Fatal(err)
			}
		case "write failed", "sandbox":
			if !errors.Is(err, errStep) || ready {
				t.Fatal(err)
			}
		default:
			if !errors.Is(err, errConfig) || !ready || len(trace.books) != 2 || trace.books[1].Origin != "binance" || trace.books[1].Version != 91 || trace.books[1].Asks[0].Price.String() != "99" {
				t.Fatal(err, trace.books)
			}
			if len(trace.stocks) != 0 {
				t.Fatal("public depth renewed a balance nobody reported", trace.stocks)
			}
		}
	}
}

// lockedMarket refuses the books of some versions.
type lockedMarket struct {
	*seedTrace
	refuse map[int64]error
}

func (s lockedMarket) PublishBook(ctx context.Context, b market.Snapshot) error {
	if err := s.refuse[b.Version]; err != nil {
		return err
	}
	return s.seedTrace.PublishBook(ctx, b)
}

// A book that found its row locked is left out and ends nothing. Only one that was
// stored starts the hedges. Every other failure still ends the worker.
func TestBusyMarket(t *testing.T) { synctest.Test(t, busyMarket) }

func busyMarket(t *testing.T) {
	for name, last := range map[string]error{"busy again": postgres.ErrBusy, "another failure": errStep} {
		trace := &seedTrace{t: t}
		r := persistentService{localSites: testSites(t, trace), mode: "testnet", sandbox: newFixture()}
		r.source = lockedMarket{trace, map[int64]error{1: errors.Join(postgres.ErrBusy, errStep), 3: last}}
		var started atomic.Int32
		err := r.streamBooks(t.Context(), 1, func(ctx context.Context) error { started.Add(1); <-ctx.Done(); return nil }, func(_ context.Context, _ string, id uint64, send func(venue.Book) error) error {
			for i := range uint64(4) {
				if err := send(quietBook(id, i)); err != nil {
					return err
				}
				// Whatever the first book set going has run by now.
				if synctest.Wait(); i == 0 && started.Load() != 0 {
					t.Error("hedging without a book")
				}
			}
			return errLeader
		}, nil)
		want, stored := errLeader, []int64{2, 4}
		if last == errStep {
			want, stored = errStep, []int64{2}
		}
		var got []int64
		for _, b := range trace.books {
			got = append(got, b.Version)
		}
		if err != want || !slices.Equal(got, stored) {
			t.Error(name, err, got)
		}
	}
}

// heldMarket has a row that somebody else keeps locked.
type heldMarket struct{ *seedTrace }

func (heldMarket) OpenFeed(context.Context, market.Source) (int64, error) {
	return 0, errors.Join(postgres.ErrBusy, errStep)
}

// A session that finds the row locked is tried again after a pause, like one that
// lost its connection. The end of one is tried again for as long as it has time.
func TestHeldFeed(t *testing.T) {
	r := persistentService{localSites: testSites(t, &seedTrace{t: t}), mode: "binance"}
	r.source = heldMarket{}
	if err := r.runFeed(t.Context(), nil, nil); err != errDepthDisconnected {
		t.Fatal("the worker ended", err)
	}
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			errs  []error
			calls int
		}{
			"free":            {[]error{nil}, 1},
			"another failure": {[]error{errStep}, 1},
			"free later":      {[]error{postgres.ErrBusy, errors.Join(postgres.ErrBusy, errStep), nil}, 3},
			"never free":      {[]error{postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy, postgres.ErrBusy}, 0},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			began, calls := time.Now(), 0
			closeFeed(ctx, func() error { calls++; return c.errs[min(calls, len(c.errs))-1] })
			if c.calls > 0 && calls != c.calls || c.calls == 0 && (time.Since(began) != 5*time.Second || calls < 3 || calls > 6) {
				t.Error(name, calls, time.Since(began))
			}
			cancel()
		}
	})
}

func TestTestnetBookAuthorization(t *testing.T) {
	trace := &seedTrace{t: t}
	r := persistentService{localSites: testSites(t, trace), mode: "testnet", sandbox: newFixture()}
	read := func(c context.Context, _ string, _ uint64, send func(venue.Book) error) error {
		if err := send(venue.Book{Pair: symbol, Session: 1, Version: 8}); err != nil {
			return err
		}
		<-c.Done()
		return c.Err()
	}
	err := r.streamBooks(t.Context(), 1, func(context.Context) error { return errConfig }, read, nil)
	if !errors.Is(err, errConfig) || len(trace.books) != 1 || trace.books[0].SandboxUntil <= time.Now().UnixMicro() {
		t.Fatal(err, trace.books)
	}
}

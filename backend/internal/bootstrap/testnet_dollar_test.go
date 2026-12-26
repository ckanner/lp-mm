package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func dollarBook(session, version uint64) venue.Book {
	return venue.Book{Pair: market.StableDollar, Session: session, Version: version, At: time.Now().UTC(),
		Bids: []venue.Level{{Price: fixed("0.99922"), Quantity: fixed("1000")}}, Asks: []venue.Level{{Price: fixed("0.99924"), Quantity: fixed("2000")}}}
}

// lockedDollars fails to store the books with these numbers.
type lockedDollars struct {
	*seedTrace
	fails map[int64]error
}

func (l lockedDollars) PublishBook(ctx context.Context, b market.Snapshot) error {
	if err := l.fails[b.Version]; err != nil {
		return err
	}
	return l.seedTrace.PublishBook(ctx, b)
}

// The row has a generation and numbers of its own, and the real range beside the
// price of the testnet. It never carries the permission to trade.
func TestDollarSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct {
			third error
			want  error
			kept  []int64
		}{{nil, venue.ErrUnavailable, []int64{1, 3, 4}}, {errStep, errStep, []int64{1}}} {
			trace, db, v := &seedTrace{t: t}, &persistentDB{}, newFixture()
			v.dollars = func(_ context.Context, session uint64, send func(venue.Book) error) error {
				for range 4 {
					if err := send(dollarBook(session, 9650223)); err != nil {
						return err
					}
					time.Sleep(time.Second)
				}
				return venue.ErrUnavailable
			}
			r := persistentService{localSites: testSites(t, trace), mode: "testnet", sandbox: v, pegs: &pegBoard{latest: map[string]venue.Book{}}}
			r.trading = postgres.New(db)
			r.source = lockedDollars{trace, map[int64]error{2: errors.Join(postgres.ErrBusy, errStep), 3: c.third}}
			r.pegs.put("kraken-usdt", pegBook(time.Now().Add(time.Second), "0.9988", "0.9989"))
			r.pegs.put("kraken-usdt", pegBook(time.Now(), "0.9988", "0.9989"))
			err := r.dollarSession(t.Context())
			var kept []int64
			for _, b := range trace.coins {
				kept = append(kept, b.Version)
				if b.Source != dollarFeed() || b.Origin != "testnet" || b.Session != 77 || b.SandboxUntil != 0 || b.Bids[0].Price.String() != "0.99922" {
					t.Error(b)
				}
			}
			if err != c.want || !slices.Equal(kept, c.kept) || !slices.Equal(db.coins, []int64{77}) || len(trace.books) != 0 || db.closed {
				t.Fatal(err, kept, db.coins, trace.books)
			}
			if c.third == nil && (!trace.coins[1].Peg.Valid() || trace.coins[1].Peg.Bid.String() != "0.9988" || trace.coins[1].Peg.Sources != "kraken") {
				t.Fatal("no range beside the price", trace.coins[1].Peg)
			}
		}
		// A row that nobody set up opens no connection and has nothing to close.
		db, v := &persistentDB{}, newFixture()
		v.dollars = func(context.Context, uint64, func(venue.Book) error) error { t.Error("connected"); return nil }
		r := persistentService{localSites: testSites(t, &seedTrace{t: t, opened: func() (int64, error) { return 0, market.ErrStale }}), sandbox: v}
		r.trading = postgres.New(db)
		if err := r.dollarSession(t.Context()); err != market.ErrStale || len(db.coins) != 0 {
			t.Fatal(err, db.coins)
		}
	})
}

// The pair disappears for twelve minutes and comes back. The worker, its books
// and the institutions do not notice, and the log does not fill up.
func TestDollarOutage(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		db := &testnetDB{persistentDB: &persistentDB{revision: 19, btc: "1", usdt: "5000"}, saved: map[string]int{}}
		opened := time.Now()
		var generation int64
		trace := &seedTrace{t: t, opened: func() (int64, error) { generation++; return generation, nil }}
		v := newFixture()
		v.readonly = true
		v.statement = func(ctx context.Context, _ time.Time) (recon.Sheet, error) {
			return recon.Sheet{}, venue.ErrUnavailable
		}
		tries := 0
		v.dollars = func(ctx context.Context, session uint64, send func(venue.Book) error) error {
			if tries++; session != uint64(generation) {
				t.Error("generation", session, generation)
			}
			if time.Since(opened) < 12*time.Minute {
				return venue.ErrUnavailable
			}
			if err := send(dollarBook(session, 5)); err != nil {
				return err
			}
			<-ctx.Done()
			return venue.ErrUnavailable
		}
		r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, control: db, ops: db}, mode: "testnet", sandbox: v}
		r.trading = postgres.New(db)
		r.pin = func(_ context.Context, id int64) error {
			if id != 42 {
				t.Error("pinned", id)
			}
			return nil
		}
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			for mode == "testnet" {
				if err := send(quietBook(id, 9)); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
				}
			}
			return venue.ErrUnavailable
		}
		err := r.runFeed(t.Context(), func(context.Context) error { time.Sleep(13*time.Minute + 500*time.Millisecond); return errConfig }, read)
		if !errors.Is(err, errConfig) || len(trace.books) != 13*60+1 {
			t.Fatal("the institutions noticed", err, len(trace.books))
		}
		if len(trace.coins) != 1 || trace.coins[0].Session != generation || int64(len(db.coins)) != generation || int64(tries) != generation || tries < 48 || tries > 110 {
			t.Fatal(trace.coins, generation, len(db.coins), tries)
		}
		if n := strings.Count(out.String(), "level=WARN msg=\"测试网 USDT/USD 行情不可用"); n != 3 {
			t.Fatal(n, out.String())
		}
	})
}

// Only the testnet has this market.
func TestDollarSource(t *testing.T) {
	cfg := persistentExample(t)
	for _, mode := range []string{"testnet", "multi"} {
		cfg.Market = mode
		cfg.Testnet = &testnetTerms{FeeRate: "0.0007", UntilUS: time.Now().Add(time.Hour).UnixMicro()}
		x, err := persistentScenario(cfg)
		checkLocal(t, err)
		seed := func(failAt int) ([]string, error) {
			trace := &seedTrace{t: t, failAt: failAt, ttl: x.approval.Sources[0].Market().TTL}
			err := x.terms(t.Context(), trace)
			return trace.order, err
		}
		order, err := seed(0)
		checkLocal(t, err)
		at := slices.Index(order, "dollars") + 1
		if (at > 0) != (mode == "testnet") {
			t.Fatal(mode, order)
		}
		if at == 0 {
			continue
		}
		if order, err = seed(at); !errors.Is(err, errStep) || len(order) != at {
			t.Fatal("continued without the source", err, order)
		}
	}
	if fmt.Sprint(dollarFeed()) != "{alpha USDT/USD}" {
		t.Fatal(dollarFeed())
	}
}

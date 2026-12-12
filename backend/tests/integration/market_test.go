//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

func marketSchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d, _, _ := catalogSchema(t)
	extendSchema(t, d, "00004_ledger")
	up, down := extendSchema(t, d, "00005_market")
	return d, up, down
}
func feedPolicy() market.Policy {
	return market.Policy{Enabled: true, Hours: catalog.Calendar{Always: true}, TTL: 10 * time.Second, MaxLevels: 2}
}
func configureMarket(k market.Source, p market.Policy, expected int64) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutSource(ctx, k, p, expected, "operator")
	}
}
func openSession(t *testing.T, c *pgx.Conn, k market.Source) *marketdata.Session {
	t.Helper()
	s, err := marketdata.Open(t.Context(), postgres.New(c), k)
	requireOK(t, err)
	if _, e := s.Current(t.Context()); !errors.Is(e, market.ErrUnavailable) {
		t.Fatalf("session %d reused a previous price: %v", s.ID(), e)
	}
	return s
}
func fullBook(t *testing.T, c *pgx.Conn, s *marketdata.Session, version uint64) venue.Book {
	t.Helper()
	var at time.Time
	requireOK(t, c.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&at))
	return venue.Book{Pair: "BTC/USDT", Session: s.ID(), Version: version, At: at,
		Bids: []venue.Level{{Price: units(t, "69999"), Quantity: units(t, "0.5")}},
		Asks: []venue.Level{{Price: units(t, "70000"), Quantity: units(t, "0.25")}, {Price: units(t, "70001"), Quantity: units(t, "0.4")}}}
}
func assertFeed(t *testing.T, s *marketdata.Session, version int64) {
	t.Helper()
	b, err := s.Current(t.Context())
	if version == 0 {
		if err == nil || b.Version != 0 || b.Bids != nil || b.Asks != nil {
			t.Fatalf("unavailable session leaked book: %v %+v", err, b)
		}
		return
	}
	if err != nil || b.Version != version || b.Session != int64(s.ID()) || len(b.Asks) != 2 || b.Asks[1].Price.String() != "70001" || b.PolicyRevision < 1 {
		t.Fatal(err, b)
	}
}

func TestMarketSessionAndFences(t *testing.T) {
	d, up, down := marketSchema(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('market_heads') IS NULL AND to_regclass('market_books') IS NULL AND to_regclass('fiat_versions') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	k := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
	if _, e := marketdata.Open(ctx, postgres.New(d.b), k); !errors.Is(e, market.ErrStale) {
		t.Fatal(e)
	}
	apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	first := openSession(t, d.a, k)
	requireOK(t, first.Receive(ctx, fullBook(t, d.b, first, 5)))
	requireOK(t, first.Receive(ctx, fullBook(t, d.b, first, 900)))
	assertFeed(t, first, 900)
	late := fullBook(t, d.b, first, 901)
	second := openSession(t, d.b, k)
	if second.ID() <= first.ID() {
		t.Fatal("generation did not advance")
	}
	requireOK(t, second.Receive(ctx, fullBook(t, d.a, second, 3)))
	if e := first.Receive(ctx, late); !errors.Is(e, market.ErrStale) {
		t.Fatal(e)
	}
	assertFeed(t, first, 0)
	assertFeed(t, second, 3)
	expect(t, d.a, "(SELECT count(*) FROM market_books)=1 AND (SELECT active AND generation=2 AND sequence_no=3 FROM market_heads)")
	if e := second.Receive(ctx, fullBook(t, d.a, second, 2)); !errors.Is(e, market.ErrStale) {
		t.Fatal(e)
	}
	assertFeed(t, second, 0)
	expect(t, d.a, "(SELECT NOT active AND sequence_no=3 FROM market_heads)")
	third := openSession(t, d.a, k)
	requireOK(t, third.Receive(ctx, fullBook(t, d.b, third, 1)))
	apply(ctx, d.b, configureMarket(k, market.Policy{}, 1)).check(t, nil, false)
	assertFeed(t, third, 0)
	if _, e := marketdata.Open(ctx, postgres.New(d.a), k); !errors.Is(e, market.ErrUnavailable) {
		t.Fatal(e)
	}
	apply(ctx, d.b, configureMarket(k, feedPolicy(), 2)).check(t, nil, false)
	assertFeed(t, third, 0)
	fourth := openSession(t, d.b, k)
	requireOK(t, fourth.Receive(ctx, fullBook(t, d.a, fourth, 1)))
	b, e := fourth.Current(ctx)
	if e != nil || b.PolicyRevision != 3 {
		t.Fatal(b, e)
	}
	code(t, d.migrate(ctx, down), "LP007")
	t.Logf("open=%d seq=5→900, reconnect=%d seq=3, stale drop, disable=%d, resync=%d revision=%d", first.ID(), second.ID(), third.ID(), fourth.ID(), b.PolicyRevision)
}

func TestMarketDepthExpiryAndWriteFailure(t *testing.T) {
	d, _, _ := marketSchema(t)
	ctx := t.Context()
	alpha := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
	beta := market.Source{Venue: "beta", Pair: alpha.Pair}
	for _, k := range []market.Source{alpha, beta} {
		apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	}
	a := openSession(t, d.a, alpha)
	b := openSession(t, d.b, beta)
	sessions := []*marketdata.Session{a, b}
	thin := fullBook(t, d.b, a, 1)
	thin.Asks[1].Quantity = units(t, "0.1")
	requireOK(t, a.Receive(ctx, thin))
	requireOK(t, b.Receive(ctx, fullBook(t, d.a, b, 1)))
	candidates := func(q string) []market.Snapshot {
		t.Helper()
		rows, err := marketdata.Candidates(ctx, sessions, alpha.Pair, "BUY", units(t, q))
		if !errors.Is(err, market.ErrUnavailable) && err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := candidates("0.5"); len(rows) != 1 || rows[0].Source != beta {
		t.Fatal(rows)
	}
	if rows := candidates("0.7"); len(rows) != 0 {
		t.Fatal("depth from separate sources was added")
	}
	// Advance the database fixture age without relying on test scheduling.
	execute(t, d.b, "UPDATE market_heads SET captured_us=captured_us-15000000, opened_us=opened_us-15000000 WHERE venue='alpha'")
	if rows := candidates("0.1"); len(rows) != 1 || rows[0].Source != beta {
		t.Fatal(rows)
	}
	requireOK(t, a.Receive(ctx, fullBook(t, d.b, a, 2)))
	assertFeed(t, a, 2)
	execute(t, d.b, `CREATE FUNCTION simulate_storage_failure() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN RAISE EXCEPTION 'injected book failure' USING ERRCODE='LP008'; END $$;
	CREATE TRIGGER book_failure BEFORE INSERT OR UPDATE ON market_books FOR EACH ROW EXECUTE FUNCTION simulate_storage_failure()`)
	code(t, a.Receive(ctx, fullBook(t, d.b, a, 3)), "LP008")
	assertFeed(t, a, 0)
	assertFeed(t, b, 1)
	expect(t, d.b, "(SELECT NOT active AND sequence_no=2 FROM market_heads WHERE venue='alpha') AND (SELECT sequence_no=2 FROM market_books WHERE venue='alpha')")
	execute(t, d.b, "DROP TRIGGER book_failure ON market_books")
	freshFeed := openSession(t, d.b, alpha)
	requireOK(t, freshFeed.Receive(ctx, fullBook(t, d.a, freshFeed, 7)))
	assertFeed(t, freshFeed, 7)
	invalid := fullBook(t, d.a, freshFeed, 10)
	invalid.Asks = nil
	if e := freshFeed.Receive(ctx, invalid); !errors.Is(e, market.ErrInvalid) {
		t.Fatal(e)
	}
	assertFeed(t, freshFeed, 0)
}

func TestMarketOutageRequiresNewSession(t *testing.T) {
	d, _, _ := marketSchema(t)
	ctx := t.Context()
	k := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
	apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	s := openSession(t, d.b, k)
	requireOK(t, s.Receive(ctx, fullBook(t, d.a, s, 1)))
	assertFeed(t, s, 1)
	requireOK(t, d.b.Close(ctx))
	if e := s.Receive(ctx, fullBook(t, d.a, s, 2)); e == nil {
		t.Fatal("missing connection failure")
	}
	// Neither publishing nor DB invalidation could commit. The process cannot
	// use even the last good book. A restart must take a new DB generation.
	assertFeed(t, s, 0)
	expect(t, d.a, "(SELECT active AND sequence_no=1 FROM market_heads)")
	recovered := openSession(t, d.a, k)
	requireOK(t, recovered.Receive(ctx, fullBook(t, d.a, recovered, 1)))
	assertFeed(t, recovered, 1)
}

func TestMarketReconnectAndOldWriterContend(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		d, _, _ := marketSchema(t)
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		k := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
		apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
		s := openSession(t, d.b, k)
		requireOK(t, s.Receive(ctx, fullBook(t, d.a, s, 10)))
		delayed := fullBook(t, d.a, s, 11)
		tx, err := d.a.Begin(ctx)
		requireOK(t, err)
		r, err := db.New(tx).OpenMarket(ctx, db.OpenMarketParams{Venue: k.Venue, Symbol: k.Pair})
		requireOK(t, err)
		if r.Generation != 2 {
			t.Fatal(r)
		}
		pid := int32(d.b.PgConn().PID())
		result := make(chan error, 1)
		go func() { result <- s.Receive(ctx, delayed) }()
		var blocked bool
		for !blocked {
			requireOK(t, tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", pid).Scan(&blocked))
		}
		if rollback {
			requireOK(t, tx.Rollback(ctx))
			requireOK(t, <-result)
			assertFeed(t, s, 11)
		} else {
			requireOK(t, tx.Commit(ctx))
			if err = <-result; !errors.Is(err, market.ErrStale) {
				t.Fatal(err)
			}
			assertFeed(t, s, 0)
			expect(t, d.a, "(SELECT active AND generation=2 AND sequence_no=0 FROM market_heads)")
		}
		cancel()
		t.Logf("blocked old generation=1 pid=%d reconnect rollback=%t", pid, rollback)
	}
}

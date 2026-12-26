//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	rates "github.com/ckanner/lp-mm/backend/internal/domain/convert"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// coinMarket is the row of the market that the terms name, written by the store
// as the worker does it.
type coinMarket struct {
	*walletTables
	key     market.Source
	store   *postgres.Store
	session int64
	version int64
}

func openCoinMarket(t *testing.T) *coinMarket {
	t.Helper()
	d := openConversions(t)
	m := &coinMarket{walletTables: d, store: postgres.New(d.a), key: market.Source{Venue: "anchor", Pair: "BTC/USDT"}}
	m.fresh(t)
	return m
}

func (m *coinMarket) reopen(t *testing.T) {
	t.Helper()
	var err error
	m.session, err = m.store.OpenFeed(t.Context(), m.key)
	requireOK(t, err)
	m.version = 0
}

// fresh begins a session with a good range, whatever happened before.
func (m *coinMarket) fresh(t *testing.T) {
	t.Helper()
	m.reopen(t)
	m.publish(t, "0.9995", "1.0005")
}

// book is an image of now with a range next to it.
func (m *coinMarket) book(t *testing.T, bid, ask string) market.Snapshot {
	t.Helper()
	m.version++
	at := orderClock(t, m.database)
	b := market.Snapshot{Source: m.key, Session: m.session, Version: m.version, Origin: "testnet", At: at,
		Bids: []market.Level{{Price: units(t, "70000"), Quantity: units(t, "1")}}, Asks: []market.Level{{Price: units(t, "70001"), Quantity: units(t, "1")}}}
	if bid != "" {
		b.Peg = market.Peg{Bid: units(t, bid), Ask: units(t, ask), At: at, Until: at.Add(market.PegTTL), Version: m.version, Sources: "bitstamp,kraken"}
	}
	return b
}

func (m *coinMarket) publish(t *testing.T, bid, ask string) {
	t.Helper()
	requireOK(t, m.store.PublishBook(t.Context(), m.book(t, bid, ask)))
}

// quote and its order, both still to be sent.
func (m *coinMarket) quoted(t *testing.T, id string) string {
	t.Helper()
	m.run(t, convertQuote("q-"+id, "w1", "BUY", "20"))
	return convert("C-"+id, "q-"+id, "w1").sql()
}

func (m *coinMarket) price(t *testing.T, side rates.Side) (p postgres.ConvertPrice, err error) {
	t.Helper()
	err = postgres.New(m.b).WithinFacts(t.Context(), func(f *postgres.Facts) (err error) {
		p, err = f.ConvertPrice(t.Context(), "issuer", side)
		return err
	})
	return p, err
}

type fence struct {
	version int64
	reason  string
	open    bool
}

// fence is the current one of BUY. Both directions share a market, so they move together
// unless the terms of one change.
func (m *coinMarket) fence(t *testing.T) (f fence) {
	t.Helper()
	requireOK(t, m.b.QueryRow(t.Context(), "SELECT f.version,f.reason,s.usable_until_us>0 FROM wallet_convert_states s JOIN wallet_convert_fences f ON (f.entity_id,f.pair,f.side,f.version)=(s.entity_id,s.pair,s.side,s.fence_version) WHERE s.side='BUY'").
		Scan(&f.version, &f.reason, &f.open))
	return f
}

// moved checks that exactly one fence began, for this reason.
func (m *coinMarket) moved(t *testing.T, from fence, reason string, open bool) fence {
	t.Helper()
	f := m.fence(t)
	if f != (fence{from.version + 1, reason, open}) {
		t.Fatalf("want the next fence %s, got %+v after %+v", reason, f, from)
	}
	return f
}

func (m *coinMarket) stays(t *testing.T, from fence) {
	t.Helper()
	if f := m.fence(t); f != from {
		t.Fatalf("the fence moved from %+v to %+v", from, f)
	}
}

// waits runs the second statement while the first is not committed. It has to wait for
// it, so a lock that is missing shows. then runs before the first commits.
func (d *walletTables) waits(t *testing.T, first string, second func() error, then func(pgx.Tx) error) error {
	t.Helper()
	ctx, done := t.Context(), make(chan error, 1)
	requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, walletSQL(first)); err != nil {
			return err
		}
		go func() { done <- second() }()
		for end := time.Now().Add(3 * time.Second); ; time.Sleep(2 * time.Millisecond) {
			var blocked bool
			if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", int32(d.b.PgConn().PID())).Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				break
			}
			select {
			case err := <-done:
				t.Fatal("nobody waited", err)
			default:
			}
			if time.Now().After(end) {
				t.Fatal("neither waiting nor done")
			}
		}
		if then == nil {
			return nil
		}
		return then(tx)
	}))
	return <-done
}

func (d *walletTables) second(t *testing.T, sql string) func() error {
	return func() error { return d.try(t.Context(), d.b, sql) }
}

const (
	nextTerms  = "(SELECT max(version)+1 FROM wallet_convert_policies WHERE side='BUY')"
	settleNow  = "SET CONSTRAINTS wallet_convert_orders_settled IMMEDIATE;"
	bookNow    = "SET CONSTRAINTS wallet_convert_book IMMEDIATE;"
	termsNow   = "SET CONSTRAINTS wallet_convert_policies_fence IMMEDIATE;"
	sameBook   = "UPDATE market_books SET levels=levels WHERE venue='anchor';"
	brokenBook = "UPDATE market_heads SET sequence_no=sequence_no+1 WHERE venue='anchor';UPDATE market_books SET sequence_no=sequence_no+1,levels=levels-'Peg' WHERE venue='anchor';"
)

func TestConvertPolicyTerms(t *testing.T) {
	d := openConversions(t)
	terms := convertTerms("BUY", "2")
	given := func(text string) string {
		return swapped(terms, "'anchor','BTC/USDT',100,1,5,60000,90000", text)
	}
	hedged := swapped(terms, "warn_rate,", "warn_rate,venue_account,venue_deviation_bps,", ",0.8,true", ",0.8,'desk',20,true", "ANCHORED_FIXED", "LIVE_HEDGE", "'BTC/USDT'", "'USDT/USD'")
	d.refuse(t, []refusal{
		{"quote that ends before anybody has read it", "23514 wallet_convert_policies_quote_ttl_ms", given("'anchor','BTC/USDT',100,1,5,4999,90000")},
		{"price that ends before its quote", "23514 wallet_convert_policy_age", given("'anchor','BTC/USDT',100,1,5,60000,64999")},
		{"rate with too many decimal places", "23514 wallet_convert_policy_digits", swapped(terms, "0.002,0.002", "0.00200001,0.002")},
		{"price with too many decimal places", "23514 wallet_convert_policies_price_scale", given("'anchor','BTC/USDT',100,1,11,60000,90000")},
		{"any distance from one dollar", "23514 wallet_convert_policies_max_deviation_bps", given("'anchor','BTC/USDT',1001,1,5,60000,90000")},
		{"no source at all", "23514 wallet_convert_policies_min_sources", given("'anchor','BTC/USDT',100,0,5,60000,90000")},
		{"market that nobody writes", "23503", given("'nowhere','BTC/USDT',100,1,5,60000,90000")},
		{"fixed spread on another market", "23514 wallet_convert_policy_market", given("'anchor','USDT/USD',100,1,5,60000,90000")},
		{"fixed spread with an account of a venue", "23514 wallet_convert_policy_market", swapped(hedged, "LIVE_HEDGE", "ANCHORED_FIXED", "'USDT/USD',100", "'BTC/USDT',100")},
		{"hedge without an account", "23514 wallet_convert_policy_market", swapped(hedged, "'desk',20", "NULL,20")},
		{"hedge at any distance", "23514 wallet_convert_policy_market", swapped(hedged, "'desk',20", "'desk',NULL")},
		{"hedge at the price of another market", "23514 wallet_convert_policy_market", swapped(hedged, "'USDT/USD',100", "'BTC/USDT',100")},
	})
	d.run(t, given("'anchor','BTC/USDT',100,1,5,5000,10000"))
	// Terms for a hedge can be stored, but nothing opens them yet.
	k := market.Source{Venue: "anchor", Pair: market.StableDollar}
	apply(t.Context(), d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	_, err := postgres.New(d.a).OpenFeed(t.Context(), k)
	requireOK(t, err)
	d.run(t, swapped(hedged, "'BUY',2,", "'BUY',3,"), swapped(steadyBook, "venue='anchor'", "venue='anchor' AND pair='USDT/USD'"))
	expect(t, d.b, "(SELECT usable_until_us=0 AND market_sequence=1 FROM wallet_convert_states WHERE side='BUY')")
	d.refuse(t, []refusal{{"quote for a hedge", "LP013 wallet_convert_market", convertQuote("q1", "w1", "BUY", "200")}})
}

// A price may be used only in the stretch in which it was read.
func TestConvertFence(t *testing.T) {
	m := openCoinMarket(t)
	refused := func(t *testing.T, want, order string) {
		t.Helper()
		m.refuse(t, []refusal{{want, "LP013 " + want, order}})
	}
	// elapse moves everything that the market said into the past.
	elapse := func(t *testing.T, by string) {
		t.Helper()
		m.run(t, "SET LOCAL session_replication_role=replica;UPDATE market_heads SET opened_us=opened_us-"+by+",captured_us=captured_us-"+by+" WHERE venue='anchor';UPDATE wallet_convert_states SET usable_until_us=usable_until_us-"+by)
	}
	t.Run("band", func(t *testing.T) {
		for _, c := range []struct {
			bid, ask string
			open     bool
		}{{"0.99", "1.01", true}, {"0.989999", "1", false}, {"0.99", "1", true}, {"1", "1.010001", false}, {"1", "1.01", true}} {
			if m.publish(t, c.bid, c.ask); m.fence(t).open != c.open {
				t.Error(c)
			}
		}
	})
	t.Run("range lost and back", func(t *testing.T) {
		m.fresh(t)
		order, was := m.quoted(t, "returns"), m.fence(t)
		m.publish(t, "0.9995", "1.0101")
		was = m.moved(t, was, "BROKEN", false)
		refused(t, "wallet_convert_market", order)
		refused(t, "wallet_convert_market", convertQuote("q", "w1", "BUY", "20"))
		m.publish(t, "0.9995", "1.0101")
		m.stays(t, was)
		m.publish(t, "0.9995", "1.0005")
		m.moved(t, was, "RESTORED", true)
		refused(t, "wallet_convert_fence", order)
	})
	t.Run("silence", func(t *testing.T) {
		m.fresh(t)
		order, was := m.quoted(t, "silence"), m.fence(t)
		elapse(t, "6000000")
		refused(t, "wallet_convert_market", order)
		m.publish(t, "0.9995", "1.0005")
		m.moved(t, was, "GAP", true)
		refused(t, "wallet_convert_fence", order)
	})
	t.Run("margin", func(t *testing.T) {
		m.fresh(t)
		left := func(ms string) string {
			return "UPDATE wallet_convert_states SET usable_until_us=(extract(epoch FROM clock_timestamp())*1000000)::bigint+" + ms + "000;" + sameBook
		}
		was := m.fence(t)
		m.run(t, left("950"))
		m.stays(t, was)
		m.run(t, left("450"))
		m.moved(t, was, "GAP", true)
	})
	t.Run("steady", func(t *testing.T) {
		m.fresh(t)
		order, was := m.quoted(t, "steady"), m.fence(t)
		for range 20 {
			m.publish(t, "0.9994", "1.0006")
		}
		m.stays(t, was)
		m.run(t, order)
	})
	t.Run("new session", func(t *testing.T) {
		m.fresh(t)
		order, was := m.quoted(t, "session"), m.fence(t)
		m.reopen(t)
		refused(t, "wallet_convert_market", order)
		if _, err := m.price(t, rates.Buy); !errors.Is(err, orders.ErrUnavailable) {
			t.Error("a price before the first book", err)
		}
		m.publish(t, "0.9995", "1.0005")
		m.moved(t, was, "SESSION", true)
		refused(t, "wallet_convert_fence", order)
		order = m.quoted(t, "closed")
		requireOK(t, m.store.CloseFeed(t.Context(), m.key, m.session))
		refused(t, "wallet_convert_market", order)
		if _, err := m.price(t, rates.Sell); !errors.Is(err, orders.ErrUnavailable) {
			t.Error("a price of a market that was closed", err)
		}
	})
	t.Run("age of the book", func(t *testing.T) {
		for until, want := range map[string]string{"9000000": "5000000", "2000000": "2000000"} {
			m.reopen(t)
			m.run(t, swapped(steadyBook, "interval '1 hour'", "interval '0'", "'Until',captured_us", "'Until',captured_us+"+until))
			expect(t, m.b, "(SELECT bool_and(s.usable_until_us=h.captured_us+"+want+") FROM wallet_convert_states s,market_heads h WHERE h.venue='anchor')")
		}
	})
	t.Run("harmless", func(t *testing.T) {
		m.fresh(t)
		m.publish(t, "", "")
		if m.fence(t).open {
			t.Error("open without a range")
		}
		b := m.book(t, "0.9995", "1.0005")
		b.Origin = market.SyntheticOrigin
		requireOK(t, m.store.PublishBook(t.Context(), b))
		if m.fence(t).open {
			t.Error("open at a price that nobody quoted")
		}
		for _, levels := range []string{"{}", `{"Origin":"testnet","Peg":{}}`, `{"Origin":"testnet","Peg":{"Bid":"1","Ask":"1","Until":9000000000000000}}`} {
			if m.run(t, "UPDATE market_books SET levels='"+levels+"' WHERE venue='anchor'"); m.fence(t).open {
				t.Error("open with", levels)
			}
		}
		m.publish(t, "0.9995", "1.0005")
		m.run(t, swapped(convertTerms("BUY", nextTerms), ",100,1,5,", ",100,2,5,"))
		if !m.fence(t).open {
			t.Error("closed with two sources")
		}
		m.run(t, swapped(convertTerms("BUY", nextTerms), ",100,1,5,", ",100,3,5,"))
		if m.fence(t).open {
			t.Error("open with a source missing")
		}
	})
	t.Run("terms", func(t *testing.T) {
		m.fresh(t)
		m.run(t, convertQuote("q-sale", "w1", "SELL", "20"))
		was := m.fence(t)
		m.run(t, convertTerms("BUY", nextTerms))
		was = m.moved(t, was, "POLICY", true)
		m.run(t, convert("C-sale", "q-sale", "w1").sql()) // The other direction goes on.
		m.run(t, swapped(convertTerms("BUY", nextTerms), "true", "false"))
		m.moved(t, was, "POLICY", false)
		m.run(t, convertTerms("BUY", nextTerms))
	})
	// The range was good when it was written, and over when it became visible.
	t.Run("late commit", func(t *testing.T) {
		m.reopen(t)
		ctx := t.Context()
		tx, err := m.a.Begin(ctx)
		requireOK(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		b := m.book(t, "0.9995", "1.0005")
		b.Peg.Until = b.At.Add(500 * time.Millisecond)
		requireOK(t, postgres.New(nested{tx}).PublishBook(ctx, b))
		_, err = tx.Exec(ctx, "SELECT pg_sleep(0.55)")
		requireOK(t, err)
		requireOK(t, tx.Commit(ctx))
		if m.fence(t).open {
			t.Fatal("open at a price that is over")
		}
	})
}

func TestConvertFenceRace(t *testing.T) {
	m := openCoinMarket(t)
	stop := func(id string) string {
		return "INSERT INTO execution_controls SELECT 'issuer',max(revision)+1,'" + id + "','manager','','',true,0,ARRAY['spot-1'] FROM execution_controls;"
	}
	resume := "INSERT INTO execution_controls SELECT 'issuer',max(revision)+1,'again-'||max(revision),'manager','','session-2',false,max(revision),ARRAY['spot-1'] FROM execution_controls"
	const accepted = "EXISTS(SELECT FROM wallet_convert_orders WHERE order_id=$1)"
	t.Run("conversion first", func(t *testing.T) {
		m.fresh(t)
		order, was := m.quoted(t, "first"), m.fence(t)
		requireOK(t, m.waits(t, settleNow+order, m.second(t, brokenBook), nil))
		expect(t, m.b, accepted, "C-first")
		m.moved(t, was, "BROKEN", false)
	})
	t.Run("market first", func(t *testing.T) {
		m.fresh(t)
		if err := m.waits(t, bookNow+brokenBook, m.second(t, m.quoted(t, "second")), nil); !refusedBy(err, "LP013 wallet_convert_market") {
			t.Fatal(err)
		}
	})
	// Whoever waited for the direction decides by the terms of now.
	t.Run("stricter terms", func(t *testing.T) {
		m.fresh(t)
		requireOK(t, m.waits(t, termsNow+swapped(convertTerms("BUY", nextTerms), ",100,1,5,", ",1,1,5,"), m.second(t, sameBook), nil))
		if m.fence(t).open {
			t.Fatal("open by terms that were replaced")
		}
	})
	t.Run("terms not yet approved", func(t *testing.T) {
		m.fresh(t)
		requireOK(t, pgx.BeginFunc(t.Context(), m.a, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), convertTerms("BUY", nextTerms)); err != nil {
				return err
			}
			if err := m.try(t.Context(), m.b, "SET LOCAL lock_timeout='1s';"+sameBook); err != nil {
				t.Error("the market waited for an approval", err)
			}
			return nil
		}))
	})
	t.Run("one order of locks", func(t *testing.T) {
		m.fresh(t)
		requireOK(t, m.waits(t, termsNow+convertTerms("SELL", "2"), m.second(t, sameBook), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), convertTerms("BUY", nextTerms))
			return err
		}))
	})
	// Terms that move to a market wait for the book that is on its way to it.
	second := market.Source{Venue: "second", Pair: "BTC/USDT"}
	apply(t.Context(), m.a, configureMarket(second, feedPolicy(), 0)).check(t, nil, false)
	_, err := m.store.OpenFeed(t.Context(), second)
	requireOK(t, err)
	elsewhere := swapped(steadyBook, "venue='anchor'", "venue='second'")
	m.run(t, elsewhere)
	moved := func() string { return swapped(convertTerms("BUY", nextTerms), "'anchor'", "'second'") }
	t.Run("terms beside a book", func(t *testing.T) {
		m.fresh(t)
		requireOK(t, m.waits(t, bookNow+elsewhere, m.second(t, moved()), nil))
		expect(t, m.b, "(SELECT (s.market_generation,s.market_sequence)=(h.generation,h.sequence_no) FROM wallet_convert_states s,market_heads h WHERE s.side='BUY' AND h.venue='second')")
		m.run(t, m.quoted(t, "moved"))
		m.run(t, convertTerms("BUY", nextTerms))
		// This one still has to look at the directions when it commits.
		requireOK(t, m.waits(t, steadyBook, m.second(t, convertTerms("BUY", nextTerms)), nil))
	})
	t.Run("one order of markets", func(t *testing.T) {
		m.fresh(t)
		requireOK(t, m.waits(t, termsNow+moved(), m.second(t, steadyBook), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), swapped(convertTerms("SELL", "2"), ",'SELL',2,", ",'SELL',(SELECT max(version)+1 FROM wallet_convert_policies WHERE side='SELL'),"))
			return err
		}))
		m.run(t, convertTerms("BUY", nextTerms))
	})
	// Whatever else moves money of this customer waits for the conversion, and one that
	// waited sees what became of the account.
	t.Run("one customer", func(t *testing.T) {
		m.fresh(t)
		first, second := m.quoted(t, "customer"), m.quoted(t, "suspended")
		requireOK(t, m.waits(t, first, m.second(t, "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR SHARE"), nil))
		if err := m.waits(t, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'", m.second(t, second), nil); !refusedBy(err, "LP013 not open for conversions") {
			t.Fatal("a suspended customer converted", err)
		}
		m.run(t, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")
	})
	// Sharing the account before taking it alone would end in a deadlock with whoever
	// did the same.
	t.Run("shared account", func(t *testing.T) {
		m.fresh(t)
		order := m.quoted(t, "shared")
		err := m.waits(t, "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR SHARE", m.second(t, order), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
			return err
		})
		if !refusedBy(err, "LP013 not open for conversions") {
			t.Fatal(err)
		}
		m.run(t, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")
	})
	// One snapshot shows the market from before the wait, so it is not allowed.
	t.Run("one snapshot", func(t *testing.T) {
		for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
			m.fresh(t)
			order := m.quoted(t, strings.ReplaceAll(string(level), " ", "-"))
			tx, err := m.a.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
			requireOK(t, err)
			_, err = tx.Exec(t.Context(), "SELECT count(*) FROM market_heads")
			requireOK(t, err)
			requireOK(t, m.try(t.Context(), m.b, brokenBook))
			_, err = tx.Exec(t.Context(), walletSQL(order))
			requireOK(t, err)
			if err = tx.Commit(t.Context()); !refusedBy(err, "25001 committed while it waited") {
				t.Error(level, "converted on a market that had ended", err)
			}
		}
	})
	// A conversion that stood behind a stop looks at the clock after that.
	t.Run("market that ends meanwhile", func(t *testing.T) {
		m.fresh(t)
		order := m.quoted(t, "meanwhile")
		m.run(t, "UPDATE wallet_convert_states SET usable_until_us=(extract(epoch FROM clock_timestamp())*1000000)::bigint+700000")
		err := m.waits(t, "SELECT FROM execution_locks FOR UPDATE", m.second(t, order), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), "SELECT pg_sleep(0.75)")
			return err
		})
		if !refusedBy(err, "LP013 wallet_convert_market") {
			t.Fatal("a market that had ended", err)
		}
	})
	// The lock of the stop is the last one, so nobody holds it who still waits.
	t.Run("stop beside a market that hangs", func(t *testing.T) {
		m.fresh(t)
		other := m.another(t)
		err := m.waits(t, bookNow+brokenBook, m.second(t, m.quoted(t, "hangs")), func(pgx.Tx) error {
			return m.try(t.Context(), other, "SET LOCAL lock_timeout='200ms';SELECT FROM execution_locks FOR UPDATE;"+stop("beside"))
		})
		if !refusedBy(err, "LP013 wallet_convert_halted") {
			t.Fatal(err)
		}
		m.run(t, resume)
	})
	// Without the shared lock the stop would be done at once, and the conversion
	// would still be accepted after it.
	t.Run("stop behind a conversion", func(t *testing.T) {
		m.fresh(t)
		order, other := m.quoted(t, "behind"), m.another(t)
		m.run(t, `CREATE FUNCTION zz_wait() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock_shared(99); RETURN NULL; END $$;
 CREATE CONSTRAINT TRIGGER zz_wait AFTER INSERT ON wallet_convert_orders DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION zz_wait()`)
		_, err := other.Exec(t.Context(), "SELECT pg_advisory_lock(99)")
		requireOK(t, err)
		blocked := func(who, by *pgx.Conn) {
			t.Helper()
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
				var is bool
				requireOK(t, other.QueryRow(t.Context(), "SELECT $1=ANY(pg_blocking_pids($2))", int32(by.PgConn().PID()), int32(who.PgConn().PID())).Scan(&is))
				if is {
					return
				}
			}
			t.Error("nobody waited")
		}
		converted, stopped := make(chan error, 1), make(chan error, 1)
		go func() { converted <- m.try(t.Context(), m.a, order) }()
		blocked(m.a, other)
		go func() {
			stopped <- m.try(t.Context(), m.b, "SELECT FROM execution_locks FOR UPDATE;"+stop("behind"))
		}()
		blocked(m.b, m.a)
		_, err = other.Exec(t.Context(), "SELECT pg_advisory_unlock(99)")
		requireOK(t, errors.Join(err, <-converted, <-stopped))
		expect(t, m.b, accepted+" AND (SELECT halted FROM execution_controls ORDER BY revision DESC LIMIT 1)", "C-behind")
	})
}

// A second place that shares this lock could make a stop wait for a queue.
func TestConvertStopOneHolder(t *testing.T) {
	d := openConversions(t)
	expect(t, d.b, "(SELECT array_agg(proname::text)=ARRAY['wallet_convert_settled'] FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND prosrc ~* 'execution_locks[^;]*FOR (KEY )?SHARE')")
	files, err := filepath.Glob("../../db/queries/*.sql")
	requireOK(t, err)
	for _, name := range files {
		raw, err := os.ReadFile(name)
		requireOK(t, err)
		for sql := range strings.SplitSeq(string(raw), ";") {
			if strings.Contains(sql, "execution_locks") && strings.Contains(sql, "SHARE") && !strings.Contains(sql, "LOCK TABLE") {
				t.Error("another holder", name, sql)
			}
		}
	}
	if len(files) == 0 {
		t.Fatal("no queries")
	}
}

// The commit of a book took longer than its fence allows for. The publisher has
// done its work and goes on, and the prices from before it are over.
func TestConvertLatePublish(t *testing.T) {
	m := openCoinMarket(t)
	m.run(t, `CREATE FUNCTION slow_book() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.45); RETURN NULL; END $$;
 CREATE CONSTRAINT TRIGGER zz_slow AFTER INSERT OR UPDATE ON market_books DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION slow_book()`)
	order, was := m.quoted(t, "late"), m.fence(t)
	m.publish(t, "0.9995", "1.0005")
	was = m.moved(t, was, "LATE", true)
	m.refuse(t, []refusal{{"price from before", "LP013 wallet_convert_fence", order}})
	// Nothing could be noted, so the next book does it.
	m.run(t, `CREATE FUNCTION no_fence() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no'; END $$;
 CREATE TRIGGER no_fence BEFORE INSERT ON wallet_convert_fences FOR EACH ROW EXECUTE FUNCTION no_fence()`)
	m.publish(t, "0.9995", "1.0005")
	m.stays(t, was)
	m.run(t, "DROP TRIGGER no_fence ON wallet_convert_fences;DROP TRIGGER zz_slow ON market_books")
	m.publish(t, "0.9995", "1.0005")
	was = m.moved(t, was, "LATE", true)
	m.publish(t, "0.9995", "1.0005")
	m.stays(t, was)
	// Both directions depend on this market, and none on another.
	expect(t, m.b, "wallet_convert_watch('anchor','BTC/USDT','LATE')=2 AND wallet_convert_watch('second','BTC/USDT','LATE')=0")
}

// insert writes the quote that this price gives.
func (m *coinMarket) insert(t *testing.T, p postgres.ConvertPrice, id string, side rates.Side, paid string) error {
	t.Helper()
	ref, err := rates.Reference(side, p.Seen)
	requireOK(t, err)
	a, err := p.Terms.Convert(side, units(t, paid), ref)
	requireOK(t, err)
	_, err = m.a.Exec(t.Context(), `INSERT INTO wallet_convert_quotes(entity_id,quote_id,wallet_account_id,pair,side,policy_version,halt_version,fence_version,market_generation,market_sequence,price_source,price_version,price_observed_at,reference_price,rate,from_amount,fee_amount,to_amount)
 VALUES('issuer',$1,'w1','USDT/USD',$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::text::numeric,$12::text::numeric,$13::text::numeric,$14::text::numeric,$15::text::numeric)`,
		id, string(side), p.Policy, p.Halt, p.Fence, p.MarketSession, p.Sequence, p.Source(), p.Version(), p.Seen.At, ref.String(), a.Rate.String(), paid, a.Fee.String(), a.Net.String())
	return err
}

// What the program computes is what the database accepts, and the price, its row
// and the fence are of one moment.
func TestConvertPriceBeforeFence(t *testing.T) {
	m := openCoinMarket(t)
	m.publish(t, "0.99921", "0.99933")
	for side, bound := range map[rates.Side]string{rates.Buy: "0.99933", rates.Sell: "0.99921"} {
		p, err := m.price(t, side)
		requireOK(t, err)
		if ref, _ := rates.Reference(side, p.Seen); ref.String() != bound || p.Source() != "peg:bitstamp/kraken" || p.MarketSession != m.session || p.Sequence != m.version {
			t.Fatal(side, p)
		}
		for i, paid := range []string{"10", "33.33", "200.01", "4999.99"} {
			requireOK(t, m.insert(t, p, string(side)+string(rune('a'+i)), side, paid))
		}
	}
	// Neither a stop nor closed terms leave a price.
	for _, end := range []string{convertStop, swapped(convertTerms("BUY", nextTerms), "true", "false") + termsNow} {
		tx, err := m.b.Begin(t.Context())
		requireOK(t, err)
		_, err = tx.Exec(t.Context(), end)
		requireOK(t, err)
		err = postgres.New(nested{tx}).WithinFacts(t.Context(), func(f *postgres.Facts) error {
			_, err := f.ConvertPrice(t.Context(), "issuer", rates.Buy)
			return err
		})
		if !errors.Is(err, orders.ErrUnavailable) {
			t.Error("a price while nothing may be quoted", end, err)
		}
		requireOK(t, tx.Rollback(t.Context()))
	}
	old, err := m.price(t, rates.Buy)
	requireOK(t, err)
	next := old
	next.Sequence++
	if err := m.insert(t, next, "early", rates.Buy, "20"); !refusedBy(err, "LP013 wallet_convert_price") {
		t.Fatal("a book that is not there yet", err)
	}
	m.publish(t, "", "")
	if _, err := m.price(t, rates.Buy); !errors.Is(err, orders.ErrUnavailable) {
		t.Fatal("a price without a range", err)
	}
	m.publish(t, "0.99921", "0.99933")
	if err := m.insert(t, old, "old", rates.Buy, "20"); !refusedBy(err, "LP013 wallet_convert_fence") {
		t.Fatal(err)
	}
	mixed := old
	mixed.Fence = m.fence(t).version
	if err := m.insert(t, mixed, "mixed", rates.Buy, "20"); !refusedBy(err, "LP013 wallet_convert_price") {
		t.Fatal("an old price with the fence of now", err)
	}

	// The market breaks and returns while the statement that reads the price runs.
	var schema string
	requireOK(t, m.a.QueryRow(t.Context(), "SELECT current_schema()").Scan(&schema))
	trap := pgx.Identifier{schema + "_trap"}.Sanitize()
	m.run(t, "CREATE SCHEMA "+trap+";CREATE VIEW "+trap+".execution_controls AS SELECT e.* FROM execution_controls e CROSS JOIN LATERAL (SELECT pg_advisory_xact_lock_shared(98) WHERE e.revision>0) w")
	t.Cleanup(func() {
		if _, err := m.b.Exec(context.WithoutCancel(t.Context()), "DROP SCHEMA "+trap+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	_, err = m.b.Exec(t.Context(), "SET search_path="+trap+","+pgx.Identifier{schema}.Sanitize())
	requireOK(t, err)
	was := m.fence(t).version
	var seen postgres.ConvertPrice
	requireOK(t, m.waits(t, "SELECT pg_advisory_xact_lock(98)", func() (err error) {
		seen, err = m.price(t, rates.Buy)
		return err
	}, func(pgx.Tx) error {
		other := m.another(t)
		for _, sql := range []string{brokenBook, swapped(steadyBook, "interval '1 hour'", "interval '0'", "'Until',captured_us", "'Until',captured_us+5000000")} {
			if err := m.try(t.Context(), other, sql); err != nil {
				return err
			}
		}
		return nil
	}))
	if seen.Fence != was || seen.Sequence != old.Sequence+2 {
		t.Fatal("a price and a fence of two moments", seen, was)
	}
	if err := m.insert(t, seen, "torn", rates.Buy, "20"); !refusedBy(err, "LP013 wallet_convert_fence") {
		t.Fatal("a price from before the break was quoted", err)
	}
}

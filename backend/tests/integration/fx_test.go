//go:build integration

package integration

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	localfx "github.com/ckanner/lp-mm/backend/internal/adapters/fx"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
)

type fxFrame struct {
	kind string
	seq  int
	body string
}

const fxLogin = "98=0|108=30|"
const fxEUR = "55=EUR/USD|268=2|269=0|270=1.1200|271=20000|269=1|270=1.1210|271=22000|"
const fxJPY = "55=USD/JPY|268=2|269=0|270=149.990|271=10000|269=1|270=150.000|271=10000|"

func (f fxFrame) wire(binding fx.Binding, now time.Time) string {
	const layout = "20060102-15:04:05.000000"
	body := fmt.Sprintf("35=%s|49=%s|56=%s|34=%d|", f.kind, binding.Sender, binding.Target, f.seq)
	if f.kind == "4" {
		body += "43=Y|"
	}
	body += "52=" + now.Format(layout) + "|"
	if f.kind == "4" {
		body += "122=" + now.Add(-time.Second).Format(layout) + "|"
	}
	body = strings.ReplaceAll(body+f.body, "|", "\x01")
	msg := fmt.Sprintf("8=FIX.4.4\x019=%d\x01%s", len(body), body)
	var check byte
	for _, b := range []byte(msg) {
		check += b
	}
	return msg + fmt.Sprintf("10=%03d\x01", check)
}

// A loopback-only, receive-only local peer. Do not record raw frames.
func fxReplay(t *testing.T, store *postgres.Store, b fx.Binding, frames []fxFrame, read func(*marketdata.Session, int64) error) error {
	t.Helper()
	dictionary, err := localfx.Local44()
	requireOK(t, err)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	requireOK(t, err)
	defer func() { _ = ln.Close() }()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = c.Close() }()
		msg := ""
		for _, f := range frames {
			msg += f.wire(b, time.Now().UTC())
		}
		_, err = c.Write([]byte(msg))
		done <- err
	}()
	r := localfx.Replay{Binding: b, Dictionary: dictionary, Port: uint16(ln.Addr().(*net.TCPAddr).Port), ReadTimeout: 3 * time.Second}
	err = r.RunOnce(t.Context(), store, read)
	_ = ln.Close()
	if sendErr := <-done; sendErr != nil {
		t.Fatalf("peer: %v; receiver: %v", sendErr, err)
	}
	return err
}

func fxMarket(t *testing.T) (*database, fx.Binding, market.Policy, string) {
	d, _, _ := marketSchema(t)
	up, down := extendSchema(t, d, "00007_fx")
	requireOK(t, d.migrate(t.Context(), down))
	expect(t, d.b, "to_regclass('fx_receive_events') IS NULL AND to_regclass('market_heads') IS NOT NULL")
	requireOK(t, d.migrate(t.Context(), up))
	b := fx.Binding{Source: market.Source{Venue: "demo", Pair: "EUR/USD"}, Sender: "EURFEED", Target: "DESK"}
	var at time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&at))
	p := feedPolicy()
	p.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: at.Add(-time.Hour).UnixMicro(), End: at.Add(time.Hour).UnixMicro()}}}
	return d, b, p, down
}

func TestFXGapReconnectAndDirection(t *testing.T) {
	d, b, p, down := fxMarket(t)
	ctx := t.Context()
	apply(ctx, d.a, configureMarket(b.Source, p, 0)).check(t, nil, false)
	var current *marketdata.Session
	seen := []int64{}
	observe := func(s *marketdata.Session, n int64) error {
		current = s
		snap, err := s.Current(ctx)
		requireOK(t, err)
		if snap.Version != n || snap.Session != int64(s.ID()) || snap.PolicyRevision != 1 || snap.Source != b.Source ||
			!snap.ValidUntil.Equal(p.Deadline(snap.At)) || !snap.Complete(1) || snap.Bids[0].Quantity.String() != "20000" {
			t.Fatal(snap)
		}
		expect(t, d.b, "(SELECT next_in=$1 AND logged_on FROM fx_receive_heads) AND (SELECT sequence_no=$2 AND active FROM market_heads) AND (SELECT sequence_no=$2 FROM market_books)", n+1, n)
		received, err := units(t, "14000").Div(snap.Bids[0].Price, 2, amount.Ceiling)
		requireOK(t, err)
		cost, err := received.Mul(snap.Asks[0].Price)
		requireOK(t, err)
		if received.String() != "12500" || cost.String() != "14012.5" {
			t.Fatal(received, cost)
		}
		seen = append(seen, n)
		return nil
	}
	first := []fxFrame{{"A", 1, fxLogin}, {"W", 2, fxEUR}, {"0", 3, ""}, {"W", 5, fxEUR}}
	if e := fxReplay(t, postgres.New(d.a), b, first, observe); !errors.Is(e, localfx.ErrSequence) || len(seen) != 1 || seen[0] != 2 {
		t.Fatal(e, seen)
	}
	if _, e := current.Current(ctx); !errors.Is(e, market.ErrUnavailable) {
		t.Fatal(e)
	}
	if _, e := postgres.New(d.b).LoadBook(ctx, b.Source, 1); !errors.Is(e, market.ErrStale) {
		t.Fatal(e)
	}
	expect(t, d.b, "(SELECT NOT active AND generation=1 AND sequence_no=2 FROM market_heads) AND (SELECT next_in=4 FROM fx_receive_heads) AND (SELECT count(*)=3 FROM fx_receive_events)")
	// New connection and store. A high Logon alone never advances the cursor.
	bad := []fxFrame{{"A", 6, fxLogin}, {"4", 4, "123=Y|36=8|"}}
	if e := fxReplay(t, postgres.New(d.b), b, bad, observe); !errors.Is(e, localfx.ErrSequence) || len(seen) != 1 {
		t.Fatal(e, seen)
	}
	expect(t, d.a, "(SELECT NOT active AND generation=2 AND sequence_no=0 FROM market_heads) AND (SELECT next_in=4 AND NOT logged_on FROM fx_receive_heads)")
	reconnect := []fxFrame{{"A", 6, fxLogin}, {"4", 4, "123=Y|36=7|"}, {"W", 7, fxEUR}, {"5", 8, ""}}
	requireOK(t, fxReplay(t, postgres.New(d.a), b, reconnect, observe))
	if len(seen) != 2 || seen[1] != 7 || current.ID() != 3 {
		t.Fatal(seen, current.ID())
	}
	expect(t, d.b, "(SELECT string_agg(kind,'' ORDER BY sequence_no)='AW04W5' FROM fx_receive_events) AND (SELECT next_in=9 AND NOT logged_on FROM fx_receive_heads) AND (SELECT NOT active AND generation=3 AND sequence_no=7 FROM market_heads)")
	_, err := d.b.Exec(ctx, "DELETE FROM fx_receive_events")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
	t.Log("EUR/USD 1.1200 bid × 12500 EUR = 14000 USD, ask 1.1210 × 12500 EUR = 14012.50 USD; seq 1,2,3,5 rejected at 5, expected 4, rejected invalid gap, accepted gap 4→7, fresh W7, logout 8, next 9")
}

func TestFXClosedHoursAndSpot(t *testing.T) {
	d, b, p, _ := fxMarket(t)
	ctx := t.Context()
	spot := market.Source{Venue: "spot", Pair: "BTC/USDT"}
	apply(ctx, d.a, configureMarket(spot, feedPolicy(), 0)).check(t, nil, false)
	crypto := openSession(t, d.a, spot)
	requireOK(t, crypto.Receive(ctx, fullBook(t, d.b, crypto, 1)))
	apply(ctx, d.a, configureMarket(b.Source, p, 0)).check(t, nil, false)
	jpy := fx.Binding{Source: market.Source{Venue: b.Venue, Pair: "USD/JPY"}, Sender: "JPYFEED", Target: b.Target}
	apply(ctx, d.a, configureMarket(jpy.Source, p, 0)).check(t, nil, false)
	store := postgres.New(d.a)
	var calls int
	receive := func(s *marketdata.Session, n int64) error {
		calls++
		q, err := s.Current(ctx)
		requireOK(t, err)
		yen, err := units(t, "7007").Mul(q.Asks[0].Price)
		requireOK(t, err)
		if q.Pair != "USD/JPY" || n != 2 || yen.String() != "1051050" {
			t.Fatal(n, q, yen)
		}
		closed := p
		closed.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: p.Hours.Sessions[0].Start - 3600000000, End: p.Hours.Sessions[0].Start}}}
		for _, k := range []market.Source{b.Source, jpy.Source} {
			apply(ctx, d.b, configureMarket(k, closed, 1)).check(t, nil, false)
			if _, e := store.OpenFeed(ctx, k); !errors.Is(e, market.ErrUnavailable) {
				t.Fatal(k, e)
			}
		}
		if _, e := s.Current(ctx); !errors.Is(e, market.ErrStale) {
			t.Fatal(e)
		}
		assertFeed(t, crypto, 1)
		return nil
	}
	err := fxReplay(t, store, jpy, []fxFrame{{"A", 1, fxLogin}, {"W", 2, fxJPY}, {"W", 3, fxJPY}}, receive)
	if !errors.Is(err, market.ErrStale) || calls != 1 {
		t.Fatal(err, calls)
	}
	expect(t, d.b, "(SELECT next_in=3 FROM fx_receive_heads) AND (SELECT count(*)=1 FROM market_heads WHERE active AND venue='spot')")
	assertFeed(t, crypto, 1)
	t.Log("USD/JPY ask 150 × 7007 USD = 1051050 JPY; EUR and JPY closed, late W3 rejected, BTC/USDT remains live")
}

func TestFXAuthorityAndAtomicity(t *testing.T) {
	d, b, p, _ := fxMarket(t)
	ctx := t.Context()
	first, second := postgres.New(d.a), postgres.New(d.b)
	open := func(store *postgres.Store) int64 {
		id, err := store.OpenFeed(ctx, b.Source)
		requireOK(t, err)
		return id
	}
	stale := func(e error) {
		t.Helper()
		if !errors.Is(e, market.ErrStale) {
			t.Fatalf("wanted stale session, got %v", e)
		}
	}
	apply(ctx, d.a, configureMarket(b.Source, feedPolicy(), 0)).check(t, nil, false)
	_, e := first.BindFX(ctx, b, open(first))
	stale(e)
	apply(ctx, d.a, configureMarket(b.Source, p, 1)).check(t, nil, false)
	id := open(first)
	n, e := first.BindFX(ctx, b, id)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
	now := func() time.Time {
		var at time.Time
		requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at))
		return at.UTC()
	}
	a := fx.Event{Binding: b, Kind: fx.Logon, Generation: id, Sequence: 1, Next: 2, SentAt: now()}
	wrong := a
	wrong.Kind = fx.Heartbeat
	stale(first.RecordFX(ctx, wrong))
	wrong = a
	wrong.SentAt = a.SentAt.Add(time.Hour)
	stale(first.RecordFX(ctx, wrong))
	wrong = a
	wrong.SentAt = a.SentAt.Add(-time.Hour)
	stale(first.RecordFX(ctx, wrong))
	wrong = a
	wrong.Target = "OTHER"
	stale(first.RecordFX(ctx, wrong))
	wrong = a
	wrong.Sequence = 3
	wrong.Next = 4
	stale(first.RecordFX(ctx, wrong))
	requireOK(t, first.RecordFX(ctx, a))
	stale(second.RecordFX(ctx, a))

	w := fx.Event{Binding: b, Kind: fx.Snapshot, Generation: id, Sequence: 2, Next: 3, SentAt: now(),
		Bids: []market.Level{{Price: units(t, "1.12"), Quantity: units(t, "10000")}},
		Asks: []market.Level{{Price: units(t, "1.121"), Quantity: units(t, "10000")}}}
	direct := w.Book()
	direct.Origin = "fix"
	code(t, first.PublishBook(ctx, direct), "LP035")
	execute(t, d.b, `CREATE FUNCTION fail_fx_book() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected FX storage failure' USING ERRCODE='LP008'; END $$;
 CREATE TRIGGER fail_fx BEFORE INSERT ON market_books FOR EACH ROW EXECUTE FUNCTION fail_fx_book()`)
	code(t, first.RecordFX(ctx, w), "LP008")
	expect(t, d.b, `(SELECT next_in=2 FROM fx_receive_heads) AND (SELECT count(*)=1 FROM fx_receive_events)
 AND NOT EXISTS (SELECT FROM market_books) AND (SELECT active AND sequence_no=0 FROM market_heads)`)
	execute(t, d.b, "DROP TRIGGER fail_fx ON market_books")
	id2 := open(second)
	if id2 <= id {
		t.Fatal(id2)
	}
	w.SentAt = now()
	stale(first.RecordFX(ctx, w))
	stale(first.RecordFX(ctx, fx.Event{Binding: b, Generation: id, Sequence: 2, Next: 3, SentAt: now(), Kind: fx.Heartbeat}))
	wrongPeer := b
	wrongPeer.Sender = "UNKNOWN"
	_, e = second.BindFX(ctx, wrongPeer, id2)
	stale(e)
	n, e = second.BindFX(ctx, b, id2)
	if e != nil || n != 2 {
		t.Fatal(n, e)
	}
	_, e = second.BindFX(ctx, b, id2)
	stale(e)
	w.Generation = id2
	stale(second.RecordFX(ctx, w))
	a.Generation = id2
	a.Sequence = 2
	a.Next = 3
	a.SentAt = now()
	requireOK(t, second.RecordFX(ctx, a))
	stale(first.RecordFX(ctx, fx.Event{Binding: b, Generation: id, Sequence: 3, Next: 4, SentAt: now(), Kind: fx.Heartbeat}))
	requireOK(t, first.CloseFeed(ctx, b.Source, id))
	w.Sequence = 3
	w.Next = 4
	w.SentAt = now()
	requireOK(t, second.RecordFX(ctx, w))
	expect(t, d.a, `(SELECT next_in=4 FROM fx_receive_heads) AND (SELECT count(*)=3 FROM fx_receive_events)
 AND (SELECT active AND sequence_no=3 FROM market_heads)`)
	stale(first.RecordFX(ctx, w))
	t.Log("explicit hours, identity and generation bound; injected market write failure rolled back cursor, event and book together; stale writer rejected")
}

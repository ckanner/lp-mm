package bootstrap

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestPublicSelection(t *testing.T) {
	var s publicSelection
	at := time.Unix(1000, 0).UTC()
	var saved []market.Snapshot
	book := func(i int, seq int64, ask, qty string) market.Snapshot {
		return market.Snapshot{Origin: []string{"binance", "bitstamp", "kraken"}[i], Source: feed(), Session: 7, Version: seq, At: at,
			Bids: []market.Level{{Price: fixed("100"), Quantity: fixed(qty)}}, Asks: []market.Level{{Price: fixed(ask), Quantity: fixed(qty)}}}
	}
	down := market.Snapshot{}
	check := func(i int, b market.Snapshot, want string, count int, err error) {
		t.Helper()
		e := s.update(i, b, at, func(v market.Snapshot) error {
			saved = append(saved, v)
			if v.Version != int64(len(saved)) || v.Session != 7 || v.At.After(at) {
				t.Fatal("lease", v)
			}
			return nil
		})
		if e != err || len(saved) != count || s.head.Origin != want {
			t.Fatal("route", e, len(saved), s.head.Origin)
		}
	}
	check(1, down, "", 0, nil)
	check(1, book(1, 98, "101", "0.0001"), "", 0, nil)
	check(1, book(1, 99, "101", "0.001"), "bitstamp", 1, nil)
	at = at.Add(time.Millisecond)
	check(2, book(2, 1, "102", "1"), "kraken", 2, nil)
	at = at.Add(time.Millisecond)
	check(0, book(0, 900, "103", "1"), "kraken", 2, nil)
	check(1, down, "kraken", 2, nil)
	check(1, book(1, 99, "100.1", "1"), "kraken", 2, nil)
	at = at.Add(time.Millisecond)
	check(2, down, "binance", 3, nil)
	if !s.head.At.Equal(at.Add(-time.Millisecond)) || s.head.Asks[0].Price.String() != "103" {
		t.Fatal("refreshed or mixed levels")
	}
	check(0, book(0, 901, "103", "0.0001"), "binance", 3, venue.ErrUnavailable)
	s = publicSelection{}
	saved = nil
	check(0, book(0, 900, "103", "1"), "binance", 1, nil)
	at = at.Add(time.Millisecond)
	check(1, book(1, 98, "102", "1"), "bitstamp", 2, nil)
	late := book(2, 1, "101", "1")
	late.At = at.Add(-time.Millisecond)
	check(2, late, "bitstamp", 2, nil)
	check(1, down, "bitstamp", 2, venue.ErrUnavailable)
	at = at.Add(4 * time.Second)
	check(0, book(0, 901, "104", "1"), "binance", 3, nil)
	if e := s.update(0, book(0, 902, "103", "1"), at, func(market.Snapshot) error { return errStep }); e != errStep || s.head.Version != 3 {
		t.Fatal("publish error", e)
	}
	check(0, book(0, 902, "103", "1"), "binance", 3, venue.ErrUnavailable)
}

func TestPublicMultiplex(t *testing.T) {
	for _, mode := range []string{"binance", "kraken", "bitstamp"} {
		if !errors.Is(liveDepth(t.Context(), mode, 0, nil), venue.ErrInvalid) {
			t.Fatal(mode)
		}
	}
	c, cancel := context.WithCancel(t.Context())
	cancel()
	if pushPublic(c, nil, publicEvent{}) != context.Canceled {
		t.Fatal("send after stop")
	}
	var readers sync.WaitGroup
	defer readers.Wait()
	if multiplex(c, 1, func(ctx context.Context, _ string, _ uint64, _ func(venue.Book) error) error { return ctx.Err() }, nil, &readers) != context.Canceled {
		t.Fatal("reads not stopped")
	}
	synctest.Test(t, func(t *testing.T) {
		var workers sync.WaitGroup
		defer workers.Wait()
		trace := &seedTrace{t: t}
		r := persistentService{localSites: testSites(t, trace), mode: "multi"}
		attempts := 0
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			if mode != "kraken" {
				return venue.ErrUnavailable
			}
			attempts++
			if attempts == 1 {
				return send(venue.Book{Pair: "BTC/USD", Session: id})
			}
			if attempts == 2 {
				return send(venue.Book{Pair: symbol, Session: id - 1})
			}
			if err := send(venue.Book{Pair: symbol, Session: id, Version: 81, At: time.Now().UTC(),
				Bids: []venue.Level{{Price: fixed("88"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("99"), Quantity: fixed("2")}}}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		start := time.Now()
		err := r.streamBooks(t.Context(), 42, func(context.Context) error { return errConfig }, read, &workers)
		workers.Wait()
		if err != errConfig || attempts != 3 || time.Since(start) != 3*time.Second || len(trace.books) != 1 || trace.books[0].Origin != "kraken" || trace.books[0].Version != 1 {
			t.Fatal(err, attempts, time.Since(start), trace.books)
		}
		if multiplex(t.Context(), 42, read, func(market.Snapshot) error { return errStep }, &workers) != errStep {
			t.Fatal("storage error lost")
		}
	})
}

func TestPublicNoRollback(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		var s publicSelection
		origin := []string{"binance", "bitstamp", "kraken"}
		at := time.Now()
		apply := func(i int, ask string) {
			t.Helper()
			at = at.Add(time.Millisecond)
			b := market.Snapshot{}
			if ask != "" {
				b = market.Snapshot{Source: feed(), Origin: origin[i], Version: s.latest[i].Version + 1, Session: 9, At: at,
					Bids: []market.Level{{Price: fixed("100"), Quantity: fixed("1")}},
					Asks: []market.Level{{Price: fixed(ask), Quantity: fixed("1")}}}
			}
			if err := s.update(i, b, at, func(market.Snapshot) error { return nil }); err != nil {
				t.Fatal("lost healthy feed", err)
			}
		}
		apply(0, "102")
		apply(1, "101")
		if disconnect {
			apply(2, "103")
			apply(1, "")
			if s.head.Origin != "kraken" {
				t.Fatal(s.head)
			}
		} else {
			apply(1, "103")
			if s.head.Origin != "bitstamp" || s.head.Asks[0].Price.String() != "103" {
				t.Fatal(s.head)
			}
		}
		if s.head.Version != 3 || (disconnect && s.head.OriginSince != 3) || (!disconnect && s.head.OriginSince != 2) {
			t.Fatal(s.head)
		}
	}
}

func TestPublicDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &seedTrace{t: t}
		db := &persistentDB{revision: 19, btc: "1", usdt: "5000"}
		r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}, mode: "multi"}
		r.trading = postgres.New(db)
		r.pin = func(context.Context, int64) error { return nil }
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			if mode != "kraken" {
				<-ctx.Done()
				time.Sleep(2 * time.Second)
				return ctx.Err()
			}
			if err := send(venue.Book{Pair: symbol, Session: id, Version: 81, At: time.Now().UTC(),
				Bids: []venue.Level{{Price: fixed("88"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("99"), Quantity: fixed("2")}}}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		start := time.Now()
		err := r.runFeed(t.Context(), func(context.Context) error { return errConfig }, read)
		if err != errConfig || !db.closedAt.Equal(start) || time.Since(start) != 2*time.Second || len(trace.books) != 1 {
			t.Fatal("head not invalidated before shutdown", db.closedAt, start, err)
		}
	})
}

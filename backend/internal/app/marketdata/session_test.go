package marketdata_test

import (
	"context"
	"errors"
	"io"
	"math"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type fake struct {
	id                         int64
	open, close, publish, read error
	loads, writes, stops       int
	saved                      market.Snapshot
}

func (f *fake) OpenFeed(context.Context, market.Source) (int64, error) { return f.id, f.open }
func (f *fake) CloseFeed(ctx context.Context, _ market.Source, _ int64) error {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		panic("cleanup must have its own bounded live context")
	}
	f.stops++
	return f.close
}
func (f *fake) PublishBook(_ context.Context, b market.Snapshot) error {
	f.writes++
	if f.publish == nil {
		f.saved = b
	}
	return f.publish
}
func (f *fake) LoadBook(context.Context, market.Source, int64) (market.Snapshot, error) {
	f.loads++
	return f.saved, f.read
}

var key = market.Source{Venue: "alpha", Pair: "BTC/USDT"}

func n(s string) amount.Decimal {
	v, e := amount.ParsePositive(s, 18)
	if e != nil {
		panic(e)
	}
	return v
}
func book() venue.Book {
	return venue.Book{Pair: key.Pair, Session: 7, Version: 1,
		Bids: []venue.Level{{Price: n("10"), Quantity: n("1")}}, Asks: []venue.Level{{Price: n("11"), Quantity: n("3")}}}
}
func start(t *testing.T, f *fake, k market.Source) *marketdata.Session {
	t.Helper()
	s, e := marketdata.Open(t.Context(), f, k)
	if e != nil || s.ID() != uint64(f.id) {
		t.Fatal(s, e)
	}
	return s
}
func TestReadinessRequiresFreshAuthority(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		k    market.Source
		f    fake
		want error
	}{
		{market.Source{}, fake{id: 1}, market.ErrInvalid}, {key, fake{open: io.EOF}, io.EOF}, {key, fake{}, market.ErrStale},
	} {
		if s, err := marketdata.Open(ctx, &tc.f, tc.k); s != nil || !errors.Is(err, tc.want) {
			t.Fatal(tc, s, err)
		}
	}
	t.Cleanup(func() { market.SyntheticOrigin = "" })
	market.SyntheticOrigin = "fixture"
	db := &fake{id: 7}
	s := start(t, db, key)
	if _, e := s.Current(ctx); e != market.ErrUnavailable || db.loads != 0 {
		t.Fatal(e)
	}
	b := book()
	b.Session = 6
	if e := s.Receive(ctx, b); e != market.ErrStale || db.writes != 0 || db.stops != 0 {
		t.Fatal(e)
	}
	b = book()
	if err := s.Receive(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.Asks[0].Price = n("100")
	got, err := s.Current(ctx)
	if err != nil || got.Asks[0].Price != n("11") || got.Version != 1 || got.Origin != "fixture" {
		t.Fatal(got, err)
	}
	db.saved.Version = 77
	if got, err = s.Current(ctx); err != nil || got.Version != 77 || db.loads != 2 {
		t.Fatal(got, err)
	}
	db.saved.Venue = "foreign"
	if _, err = s.Current(ctx); err != market.ErrStale {
		t.Fatal(err)
	}
	db.read = io.EOF
	if _, err = s.Current(ctx); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	db.read = nil
	db.publish, db.close = io.ErrUnexpectedEOF, io.EOF
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	err = s.Receive(canceled, b)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, io.EOF) || db.stops != 1 {
		t.Fatal(err)
	}
	if _, err = s.Current(ctx); err != market.ErrUnavailable || db.loads != 4 {
		t.Fatal(err, db.loads)
	}
	if err = s.Receive(ctx, book()); err != market.ErrStale {
		t.Fatal(err)
	}
	if err = s.Close(ctx); err != nil || db.stops != 1 {
		t.Fatal(err)
	}
}
func TestMalformedSnapshotClosesSession(t *testing.T) {
	for _, edit := range []func(*venue.Book){func(b *venue.Book) { b.Version = 0 }, func(b *venue.Book) { b.Version = math.MaxUint64 },
		func(b *venue.Book) { b.Pair = "X/Y" }, func(b *venue.Book) { b.Asks = make([]venue.Level, 1001) }} {
		db := &fake{id: 7}
		s := start(t, db, key)
		b := book()
		edit(&b)
		if e := s.Receive(t.Context(), b); !errors.Is(e, market.ErrInvalid) || db.writes != 0 || db.stops != 1 {
			t.Fatal(e)
		}
	}
}
func TestIndependentVenues(t *testing.T) {
	ctx := t.Context()
	var sessions []*marketdata.Session
	for _, venueName := range []string{"bad", "small", "usable", "other"} {
		db := &fake{id: 7}
		k := key
		k.Venue = venueName
		b := book()
		switch venueName {
		case "bad":
			db.read = market.ErrStale
		case "small":
			b.Asks[0].Quantity = n("0.3")
		case "other":
			k.Pair = "ETH/USDT"
			b.Pair = k.Pair
		}
		s := start(t, db, k)
		if e := s.Receive(ctx, b); e != nil {
			t.Fatal(e)
		}
		sessions = append(sessions, s)
	}
	sessions = append(sessions, sessions[2])
	got, e := marketdata.Candidates(ctx, sessions, key.Pair, "BUY", n("1"))
	if e != nil || len(got) != 1 || got[0].Venue != "usable" {
		t.Fatal(got, e)
	}
	got, e = marketdata.Candidates(ctx, sessions, key.Pair, "BUY", n("3.1"))
	if got != nil || !errors.Is(e, market.ErrUnavailable) || !errors.Is(e, market.ErrDepth) || !errors.Is(e, market.ErrStale) {
		t.Fatal(got, e)
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if got, e = marketdata.Candidates(c, sessions, key.Pair, "BUY", n("1")); got != nil || !errors.Is(e, context.Canceled) {
		t.Fatal(got, e)
	}
	for _, s := range sessions {
		if e = s.Close(ctx); e != nil {
			t.Fatal(e)
		}
	}
}

package simvenue_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestReplayClock(t *testing.T) {
	cfg := simvenue.Fixture(49)
	cfg.Start = cfg.Start.In(time.FixedZone("fixture", 3600)).Add(321 * time.Nanosecond)
	s := start(t, cfg)
	if _, err := s.SendOnce(t.Context(), order(cfg)); err != nil {
		t.Fatal(err)
	}
	for i, e := range s.Trace() {
		if e.At != cfg.Start.Add(time.Duration(i)*time.Millisecond) {
			t.Fatal("default replay clock changed", e)
		}
	}
}

func TestLiveClockRollback(t *testing.T) {
	cfg := simvenue.Fixture(49)
	cfg.Start = cfg.Start.In(time.FixedZone("fixture", -3600)).Add(876 * time.Nanosecond)
	var now time.Time
	cfg.Now = func() time.Time { return now }
	s := start(t, cfg)
	startAt := cfg.Start.UTC().Truncate(time.Microsecond)
	book, err := s.Depth(t.Context(), cfg.Book.Pair)
	if err != nil || book.At != startAt {
		t.Fatal(book, err)
	}
	now = cfg.Start.Add(-time.Hour)
	s.Reconnect()
	now = time.Time{}
	balances(t, s)
	for i, e := range s.Trace() {
		if e.At != startAt.Add(time.Duration(i)*time.Microsecond) {
			t.Fatal("clock rollback changed event order", e)
		}
	}
}

func TestLiveClockAcrossOrders(t *testing.T) {
	ctx := t.Context()
	cfg := simvenue.Fixture(49)
	cfg.Mode = simvenue.LostReply
	now := cfg.Start.Add(time.Second + 987*time.Nanosecond).In(time.FixedZone("fixture", 3600))
	samples := 0
	cfg.Now = func() time.Time {
		samples++
		return now
	}
	s := start(t, cfg)
	book, err := s.Depth(ctx, cfg.Book.Pair)
	if err != nil || book.At != now.UTC().Truncate(time.Microsecond) {
		t.Fatal(book, err)
	}
	o := order(cfg)
	o.Quantity = number("2")
	send := func() venue.Fill {
		t.Helper()
		now = now.Add(time.Minute)
		claimed := now.UTC().Truncate(time.Microsecond)
		index := len(s.Trace())
		if _, err := s.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
		events := s.Trace()
		if len(events) <= index {
			t.Fatal("no write evidence", events)
		}
		write := events[index]
		if write.Kind != "WRITE" || write.Key != o.Key || write.At != claimed {
			t.Fatal("write did not sample its own claim boundary", claimed, write)
		}
		if _, err := s.Lookup(ctx, o.Key); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
		s.Reconnect()
		e, err := s.Lookup(ctx, o.Key)
		if err != nil || e.State != venue.Filled || e.Order != o || e.At != claimed.Add(2*time.Microsecond) {
			t.Fatal(e, err)
		}
		fills, err := s.Fills(ctx, o.Key)
		if err != nil || len(fills) != 1 || fills[0].At != e.At || fills[0].OrderID != e.OrderID || fills[0].Price != o.Limit {
			t.Fatal(fills, err)
		}
		return fills[0]
	}
	first := send()
	book, err = s.Depth(ctx, o.Key.Pair)
	if err != nil || book.Session != 2 || len(book.Asks) != 1 || book.Asks[0] != cfg.Book.Asks[1] {
		t.Fatal(book, err)
	}
	o.Key.ClientID, o.Quantity, o.Limit = "second", number("1"), book.Asks[0].Price
	second := send()
	if first.OrderID == second.OrderID || !second.At.After(first.At) {
		t.Fatal(first, second)
	}
	book, err = s.Depth(ctx, o.Key.Pair)
	if err != nil || book.Session != 3 || len(book.Asks) != 1 || book.Asks[0].Quantity != number("2") {
		t.Fatal(book, err)
	}
	if got := balances(t, s); got[0] != (venue.Balance{Asset: "BTC", Available: number("13")}) ||
		got[1] != (venue.Balance{Asset: "USDT", Available: number("789999")}) {
		t.Fatal(got)
	}
	if again, err := s.Redeliver(first.Key, first.TradeID); err != nil || again != first {
		t.Fatal(again, err)
	}
	if stats := s.Stats(); stats.Sends != 2 || stats.Writes != 2 || samples != len(s.Trace()) {
		t.Fatal("clock sampled outside committed trace", samples, len(s.Trace()), stats)
	}
}

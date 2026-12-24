package bootstrap

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestSignalWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		opened := time.Now().UTC()
		type capture struct {
			source string
			s      ops.Signal
		}
		saved := make(chan capture, 10)
		store := func(ctx context.Context, source string, s ops.Signal) error {
			saved <- capture{source, s}
			return errStep
		}
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			if mode == "binance" {
				return venue.ErrUnavailable
			}
			if mode == "kraken" {
				return send(venue.Book{Pair: symbol, Session: id})
			}
			err := send(venue.Book{Pair: symbol, Session: id, Version: 9, At: opened, Bids: []venue.Level{{Price: fixed("1"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("2"), Quantity: fixed("1")}}})
			if err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		watch, stop := watchPublic(ctx, "multi", read, store)
		if watch(ctx, "testnet", 1, nil) != venue.ErrInvalid || watch(ctx, "kraken", 1, nil) != venue.ErrUnknown || watch(ctx, "binance", 1, nil) != venue.ErrUnavailable {
			t.Fatal("wrong public isolation")
		}
		child, cancel := context.WithCancel(ctx)
		sent := make(chan bool)
		done := make(chan error)
		go func() { done <- watch(child, "bitstamp", 1, func(venue.Book) error { sent <- true; return nil }) }()
		<-sent
		for range 2 {
			for _, source := range []string{"binance", "bitstamp", "kraken"} {
				v := <-saved
				if v.source != source+"-market" || v.s.At != opened || v.s.Until != opened.Add(4*time.Second) || v.s.Pending {
					t.Error(v)
				}
				if source == "bitstamp" {
					if v.s.State != "ONLINE" || v.s.LastOnline != opened {
						t.Error("unselected feed or retry", v)
					}
				} else if v.s.State != "DISCONNECTED" || !v.s.LastOnline.IsZero() {
					t.Error(v)
				}
			}
		}
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("reader did not stop")
		}
		stop()
		<-saved
		final := <-saved
		if final.s.At != opened.Add(2*time.Second) || final.s.LastOnline != opened || final.s.State != "DISCONNECTED" {
			t.Fatal(final)
		}
	})
}

func TestObservationOrder(t *testing.T) {
	m := &marketSignals{latest: map[string]ops.Signal{}}
	at := time.Now().UTC().Truncate(time.Microsecond)
	m.observe("kraken", at, "ONLINE")
	m.observe("kraken", at, "DISCONNECTED")
	m.observe("kraken", at.Add(time.Nanosecond), "ONLINE")
	m.observe("kraken", at.Add(-time.Second), "ONLINE")
	if s := m.latest["kraken"]; s.State != "DISCONNECTED" || s.LastOnline != at {
		t.Fatal(s)
	}
	for _, mode := range []string{"testnet", synthetic} {
		read, stop := watchPublic(t.Context(), mode, func(context.Context, string, uint64, func(venue.Book) error) error { return errStep }, nil)
		if read(t.Context(), mode, 7, nil) != errStep {
			t.Fatal(mode)
		}
		stop()
	}
	r := persistentService{mode: "binance"}
	err := r.streamBooks(t.Context(), 42, nil, func(_ context.Context, _ string, id uint64, send func(venue.Book) error) error {
		return send(venue.Book{Session: id + 1, Pair: symbol})
	}, nil)
	if err != errDepthDisconnected {
		t.Fatal(err)
	}
}

func TestMarketSignalBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &marketSignals{latest: map[string]ops.Signal{}}
		started := time.Now()
		for _, source := range []string{"binance", "bitstamp", "kraken"} {
			m.observe(source, started, "ONLINE")
		}
		var saved []string
		m.flush(t.Context(), func(c context.Context, key string, _ ops.Signal) error {
			if key == "binance-market" {
				<-c.Done()
				return c.Err()
			}
			if c.Err() == nil {
				saved = append(saved, key)
			}
			return c.Err()
		})
		if len(saved) != 2 || saved[0] != "bitstamp-market" || saved[1] != "kraken-market" || time.Since(started) != 300*time.Millisecond {
			t.Fatal(saved, time.Since(started))
		}
	})
}

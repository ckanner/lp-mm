package simvenue_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestPartialWholeLots(t *testing.T) {
	for _, c := range []struct {
		side                              venue.Side
		step, requested, first, remaining string
	}{
		{venue.Buy, "0.00000001", "0.01000001", "0.004", "0.00600001"},
		{venue.Sell, "0.00000001", "0.01000002", "0.004", "0.00600002"},
		{venue.Buy, "0.05", "0.45", "0.15", "0.3"},
		{venue.Sell, "0.05", "0.5", "0.2", "0.3"},
	} {
		cfg := simvenue.Fixture(49)
		cfg.Mode, cfg.FillStep = simvenue.PartialDisconnect, number(c.step)
		s := start(t, cfg)
		o := order(cfg)
		o.Side, o.Quantity = c.side, number(c.requested)
		if o.Side == venue.Sell {
			o.Limit = cfg.Book.Bids[0].Price
		}
		ctx := t.Context()
		if _, err := s.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
		s.Reconnect()
		f, err := s.Fills(ctx, o.Key)
		if err != nil || len(f) != 1 || f[0].Quantity != number(c.first) {
			t.Fatalf("%s %s: partial fill not on grid", c.side, c.requested)
		}
		held := number(c.remaining)
		wallet := balances(t, s)
		if o.Side == venue.Buy {
			feeFree, err := held.Mul(o.Limit)
			if err != nil || wallet[1].Frozen != feeFree {
				t.Fatal("wrong quote hold")
			}
		} else if wallet[0].Frozen != held {
			t.Fatal("wrong base hold")
		}
		if err := s.Complete(o.Key); err != nil {
			t.Fatal(err)
		}
		all, err := s.Fills(ctx, o.Key)
		if err != nil || len(all) != 2 || all[0] != f[0] || all[1].Quantity != held || s.Stats().Writes != 1 {
			t.Fatal("remaining fill changed")
		}
		for _, b := range balances(t, s) {
			if b.Frozen.Sign() != 0 {
				t.Fatal("retained a completed hold")
			}
		}
	}
}

func TestRejectOffGridBeforeWrite(t *testing.T) {
	cfg := simvenue.Fixture(49)
	cfg.Mode = simvenue.PartialDisconnect
	cfg.FillStep = number("0.01").Neg()
	if _, err := simvenue.New(cfg); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("accepted negative step")
	}
	cfg.FillStep = number("0.05")
	for _, levels := range [][]venue.Level{cfg.Book.Bids, cfg.Book.Asks} {
		value := levels[1].Quantity
		levels[1].Quantity = number("0.07")
		if _, err := simvenue.New(cfg); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("accepted off-grid depth")
		}
		levels[1].Quantity = value
	}
	s := start(t, cfg)
	before := balances(t, s)
	for _, v := range []string{"0.16", "0.05", "0.1"} {
		o := order(cfg)
		o.Quantity = number(v)
		if _, err := s.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("accepted an invalid split", v, err)
		}
	}
	after := balances(t, s)
	if s.Stats().Writes != 0 || before[0] != after[0] || before[1] != after[1] {
		t.Fatal("invalid split consumed balance or quota")
	}
}

// The count of lots can need 56 digits while every reported value still
// fits the 38-digit public contract. Do not route it through an int64.
func TestMaximumLots(t *testing.T) {
	cfg := simvenue.Fixture(49)
	cfg.Mode = simvenue.PartialDisconnect
	cfg.FillStep = number("0.000000000000000001")
	zeros := strings.Repeat("0", 37)
	full, first, rest := number("5"+zeros), number("2"+zeros), number("3"+zeros)
	cfg.BaseBalance, cfg.QuoteBalance = full, number("0")
	cfg.Book.Bids = []venue.Level{{Price: number("1"), Quantity: full}}
	cfg.Book.Asks = []venue.Level{{Price: number("2"), Quantity: full}}
	s := start(t, cfg)
	o := order(cfg)
	o.Side, o.Quantity, o.Limit = venue.Sell, full, number("1")
	if _, err := s.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	s.Reconnect()
	fills, err := s.Fills(t.Context(), o.Key)
	b := balances(t, s)
	if err != nil || len(fills) != 1 || fills[0].Quantity != first || b[0].Frozen != rest || b[1].Available != first {
		t.Fatal("truncated lot count")
	}
	if err := s.Complete(o.Key); err != nil {
		t.Fatal(err)
	}
	b = balances(t, s)
	if b[0].Frozen.Sign() != 0 || b[0].Available.Sign() != 0 || b[1].Available != full {
		t.Fatal("truncated proceeds")
	}
}

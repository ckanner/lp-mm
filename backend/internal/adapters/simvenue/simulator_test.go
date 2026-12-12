package simvenue_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func number(s string) amount.Decimal {
	n, err := amount.Parse(s, 18)
	if err != nil {
		panic(err)
	}
	return n
}

func order(cfg simvenue.Config) venue.Order {
	return venue.Order{
		Key:  venue.Key{Venue: cfg.Venue, Account: cfg.Account, Pair: cfg.Book.Pair, ClientID: "H-7016"},
		Side: venue.Buy, Quantity: number("1"), Limit: cfg.Book.Asks[0].Price,
	}
}

func start(t *testing.T, cfg simvenue.Config) *simvenue.Simulator {
	t.Helper()
	s, err := simvenue.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func balances(t *testing.T, s venue.AccountReader) []venue.Balance {
	t.Helper()
	b, err := s.Balances(t.Context())
	if err != nil || len(b) != 2 {
		t.Fatalf("balances %v: %v", b, err)
	}
	return b
}

func TestIOCContract(t *testing.T) {
	cfg := simvenue.Fixture(21)
	s := start(t, cfg)
	ctx := t.Context()
	o := order(cfg)
	// Use the ports available to each caller. The reconciler has no Sender.
	var send venue.Sender = s
	var query venue.OrderLookup = s
	var book venue.MarketData = s
	snap, err := book.Depth(ctx, o.Key.Pair)
	if err != nil || snap.Asks[0].Price != o.Limit || snap.Bids[0].Price.Cmp(o.Limit) >= 0 {
		t.Fatal(snap, err)
	}
	b0 := balances(t, s)
	e, err := send.SendOnce(ctx, o)
	if err != nil || e.Order != o || e.OrderID == "" || e.State != venue.Filled || e.Filled != o.Quantity {
		t.Fatal(e, err)
	}
	if got, err := query.Lookup(ctx, o.Key); err != nil || got != e {
		t.Fatal(got, err)
	}
	f, err := query.Fills(ctx, o.Key)
	if err != nil || len(f) != 1 || f[0].TradeID == "" || f[0].At.IsZero() || f[0].Key != o.Key || f[0].OrderID != e.OrderID || f[0].Quantity != o.Quantity || f[0].Price != o.Limit || f[0].Fee.Sign() != 0 || f[0].FeeAsset != "USDT" {
		t.Fatal(f, err)
	}
	b1 := balances(t, s)
	base, _ := b0[0].Available.Add(o.Quantity)
	quote, _ := b0[1].Available.Sub(o.Limit)
	if b1[0].Available != base || b1[1].Available != quote || b1[1].Frozen.Sign() != 0 {
		t.Fatal(b1)
	}
	if _, err := send.SendOnce(ctx, o); !errors.Is(err, venue.ErrDuplicate) {
		t.Fatal(err)
	}
	o.Side = venue.Sell
	if _, err := send.SendOnce(ctx, o); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	if got := s.Stats(); got.Sends != 3 || got.Writes != 1 || got.Lookups != 1 {
		t.Fatal(got)
	}
}

func TestFortyPercentRecovery(t *testing.T) {
	for _, finish := range []bool{true, false} {
		cfg := simvenue.Fixture(17)
		cfg.Mode = simvenue.PartialDisconnect
		replay := func() []simvenue.Event {
			ctx := t.Context()
			s := start(t, cfg)
			o := order(cfg)
			if got, err := s.SendOnce(ctx, o); got.State != venue.Unknown || !errors.Is(err, venue.ErrUnavailable) {
				t.Fatal(got, err)
			}
			if got, err := s.Lookup(ctx, o.Key); got.State != venue.Unknown || !errors.Is(err, venue.ErrUnavailable) {
				t.Fatal(got, err)
			}
			s.Reconnect()
			part, err := s.Lookup(ctx, o.Key)
			if err != nil || part.State != venue.Partial || part.Filled != number("0.4") {
				t.Fatal(part, err)
			}
			f, err := s.Fills(ctx, o.Key)
			if err != nil || len(f) != 1 || f[0].Quantity != part.Filled {
				t.Fatal(f, err)
			}
			first := f[0]
			f[0].TradeID = "caller mutation"
			if b := balances(t, s); b[1].Frozen != number("42000") {
				t.Fatal(b)
			}
			expected := venue.Canceled
			if finish {
				expected = venue.Filled
				if err := s.Complete(o.Key); err != nil {
					t.Fatal(err)
				}
			} else {
				var cancel venue.Canceler = s
				if e, err := cancel.Cancel(ctx, o.Key); err != nil || e.State != expected {
					t.Fatal(e, err)
				}
			}
			final, err := s.Lookup(ctx, o.Key)
			if err != nil || final.State != expected || final.OrderID != part.OrderID || !final.At.After(part.At) {
				t.Fatal(final, err)
			}
			if err := s.Complete(o.Key); !errors.Is(err, simvenue.ErrTerminal) {
				t.Fatal(err)
			}
			if again, err := s.Cancel(ctx, o.Key); err != nil || again != final {
				t.Fatal(again, err)
			}
			all, err := s.Fills(ctx, o.Key)
			if err != nil || len(all) == 0 || all[0] != first {
				t.Fatal(all, err)
			}
			if finish {
				if len(all) != 2 || all[1].TradeID == first.TradeID || all[1].Quantity != number("0.6") || final.Filled != o.Quantity {
					t.Fatal(all, final)
				}
			} else if len(all) != 1 || final.Filled != part.Filled {
				t.Fatal(all, final)
			}
			if b := balances(t, s); b[1].Frozen.Sign() != 0 {
				t.Fatal(b)
			}
			duplicate, err := s.Redeliver(o.Key, first.TradeID)
			if err != nil || duplicate != first {
				t.Fatal(duplicate, err)
			}
			facts, err := s.Fills(ctx, o.Key)
			if err != nil || !reflect.DeepEqual(facts, all) {
				t.Fatal(facts, err)
			}
			if got := s.Stats(); got.Writes != 1 || got.Sends != 1 || got.Lookups != 3 {
				t.Fatal(got)
			}
			events := s.Trace()
			for i, e := range events {
				if e.Sequence != uint64(i+1) || e.Seed != cfg.Seed || i > 0 && !e.At.After(events[i-1].At) {
					t.Fatal(events)
				}
			}
			last := "CANCEL"
			if finish {
				last = "FILL"
			}
			want := []string{"BOOK", "WRITE", "ACCEPT", "FILL", "DISCONNECT", "RECONNECT", "BOOK", "LOOKUP", "FILLS", "BALANCES", last, "LOOKUP", "FILLS", "BALANCES", "DUPLICATE", "FILLS"}
			kinds := make([]string, len(events))
			for i, e := range events {
				kinds[i] = e.Kind
			}
			if !reflect.DeepEqual(kinds, want) {
				t.Fatalf("event chronology: %v", kinds)
			}
			raw, err := json.Marshal(events)
			if err != nil || !strings.Contains(string(raw), first.TradeID) || !strings.Contains(string(raw), "0.4") {
				t.Fatal(string(raw), err)
			}
			return events
		}
		a, b := replay(), replay()
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("nondeterministic replay: %v %v", a, b)
		}
	}
}

func TestLostReplyAndLookupGap(t *testing.T) {
	cfg := simvenue.Fixture(11)
	cfg.Mode = simvenue.LostReply
	cfg.EmptyLookups = 2
	s := start(t, cfg)
	o := order(cfg)
	ctx := t.Context()
	if e, err := s.SendOnce(ctx, o); e.State != venue.Unknown || !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(e, err)
	}
	s.Reconnect()
	for range 2 {
		e, err := s.Lookup(ctx, o.Key)
		if err != nil || e.State != venue.Unknown || e.OrderID != "" || e.Filled.Sign() != 0 {
			t.Fatal(e, err)
		}
	}
	e, err := s.Lookup(ctx, o.Key)
	if err != nil || e.State != venue.Filled || e.Filled != o.Quantity || s.Stats().Writes != 1 {
		t.Fatal(e, err)
	}
}

func TestRejectAndNoCross(t *testing.T) {
	ctx := t.Context()
	cfg := simvenue.Fixture(9)
	o := order(cfg)
	cfg.Mode = simvenue.Reject
	s := start(t, cfg)
	if e, err := s.SendOnce(ctx, o); err != nil || e.State != venue.Rejected || e.Filled.Sign() != 0 || e.Reason == "" {
		t.Fatal(e, err)
	}
	cfg.Mode = simvenue.Match
	s = start(t, cfg)
	o.Limit = number("60000")
	if e, err := s.SendOnce(ctx, o); err != nil || e.State != venue.Canceled || e.Filled.Sign() != 0 {
		t.Fatal(e, err)
	}
}

func TestConcurrentDuplicate(t *testing.T) {
	cfg := simvenue.Fixture(10)
	s := start(t, cfg)
	o := order(cfg)
	var g sync.WaitGroup
	ctx := t.Context()
	for range 32 {
		g.Go(func() {
			if _, err := s.SendOnce(ctx, o); err != nil && !errors.Is(err, venue.ErrDuplicate) {
				t.Error(err)
			}
		})
	}
	g.Wait()
	if stats := s.Stats(); stats.Sends != 32 || stats.Writes != 1 {
		t.Fatal(stats)
	}
}

func TestCanceledContext(t *testing.T) {
	cfg := simvenue.Fixture(12)
	s := start(t, cfg)
	o := order(cfg)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e, err := s.SendOnce(ctx, o); !errors.Is(err, context.Canceled) || e.State != venue.Unknown || s.Stats().Writes != 0 {
		t.Fatal(e, err)
	}
}

func TestVenueRejectsBadFixtures(t *testing.T) {
	for _, mutate := range []func(*simvenue.Config){
		func(c *simvenue.Config) { c.Book.Pair = "BTC/BTC" },
		func(c *simvenue.Config) { c.Book.Pair = "BTC/USDT/ETH" },
		func(c *simvenue.Config) { c.Venue = "" },
		func(c *simvenue.Config) { c.EmptyLookups = -1 },
		func(c *simvenue.Config) { c.Mode = 200 },
		func(c *simvenue.Config) { c.BaseBalance = c.BaseBalance.Neg() },
		func(c *simvenue.Config) { c.Book.Asks = nil },
		func(c *simvenue.Config) { c.Book.Asks[0].Price = c.Book.Bids[0].Price },
		func(c *simvenue.Config) { c.Book.Bids[1].Price = c.Book.Bids[0].Price },
		func(c *simvenue.Config) { c.Book.Asks[0].Quantity = amount.Decimal{} },
	} {
		cfg := simvenue.Fixture(19)
		mutate(&cfg)
		if _, err := simvenue.New(cfg); !errors.Is(err, venue.ErrInvalid) {
			t.Fatalf("invalid fixture accepted: %+v", cfg)
		}
	}
}

func TestInvalidCommandsNeverWrite(t *testing.T) {
	cfg := simvenue.Fixture(31)
	ctx := t.Context()
	s := start(t, cfg)
	huge := number(strings.Repeat("9", 38))
	product, err := huge.Mul(huge)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*venue.Order){
		func(o *venue.Order) { o.Key.Venue = "another" },
		func(o *venue.Order) { o.Key.Pair = "ETH/USDT" },
		func(o *venue.Order) { o.Key.Account = "another" },
		func(o *venue.Order) { o.Key.ClientID = "" },
		func(o *venue.Order) { o.Side = "INVALID" },
		func(o *venue.Order) { o.Limit = amount.Decimal{} },
		func(o *venue.Order) { o.Limit = product },
		func(o *venue.Order) { o.Quantity = o.Quantity.Neg() },
	} {
		o := order(cfg)
		mutate(&o)
		if e, err := s.SendOnce(ctx, o); !errors.Is(err, venue.ErrInvalid) || e.State != venue.Unknown {
			t.Fatalf("%v: %v %v", o, e, err)
		}
	}
	if s.Stats().Writes != 0 {
		t.Fatal("invalid request submitted")
	}
	k := order(cfg).Key
	if e, err := s.Lookup(ctx, k); err != nil || e.State != venue.Unknown {
		t.Fatal(e, err)
	}
	if _, err := s.Depth(ctx, "BTC/USD"); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, k); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if err := s.Complete(k); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := s.Redeliver(k, "missing"); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := s.Fills(ctx, k); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
}

func TestOfflineAndHiddenEvidence(t *testing.T) {
	cfg := simvenue.Fixture(30)
	cfg.Mode = simvenue.PartialDisconnect
	cfg.EmptyLookups = 1
	s := start(t, cfg)
	ctx := t.Context()
	o := order(cfg)
	if _, err := s.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Fills(ctx, o.Key); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Balances(ctx); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, o.Key); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if err := s.Complete(o.Key); err != nil {
		t.Fatal(err)
	}
	s.Reconnect()
	if _, err := s.Cancel(ctx, o.Key); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := s.Fills(ctx, o.Key); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if e, err := s.Lookup(ctx, o.Key); err != nil || e.State != venue.Unknown {
		t.Fatal(e, err)
	}
	if e, err := s.Lookup(ctx, o.Key); err != nil || e.State != venue.Filled {
		t.Fatal(e, err)
	}
	if _, err := s.Redeliver(o.Key, "foreign"); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if s.Stats().Writes != 1 {
		t.Fatal("unexpected resubmission")
	}
}

func TestDepthAndBalanceIsolation(t *testing.T) {
	cfg := simvenue.Fixture(32)
	s := start(t, cfg)
	ctx := t.Context()
	o := order(cfg)
	before, err := s.Depth(ctx, cfg.Book.Pair)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Book.Bids[0].Price = number("1")
	before.Bids[0].Price = number("2")
	balances(t, s)[0].Available = amount.Decimal{}
	s.Trace()[0].Kind = "caller mutation"
	o.Side = venue.Sell
	o.Limit = number("69999")
	o.Quantity = number("3")
	got, err := s.SendOnce(ctx, o)
	if err != nil || got.State != venue.Canceled || got.Filled != number("2") {
		t.Fatal(got, err)
	}
	after, err := s.Depth(ctx, cfg.Book.Pair)
	if err != nil || after.Version <= before.Version || len(after.Bids) != 1 || after.Bids[0].Price != number("69998") {
		t.Fatal(after, err)
	}
	if rows := balances(t, s); rows[0].Available != number("8") || rows[0].Frozen.Sign() != 0 || rows[1].Available != number("1139998") {
		t.Fatal(rows)
	}
	if s.Trace()[0].Kind != "BOOK" {
		t.Fatal("trace aliased")
	}
	o.Key.ClientID = "H-2"
	o.Quantity = number("9")
	if e, err := s.SendOnce(ctx, o); err != nil || e.State != venue.Rejected || e.Reason != "INSUFFICIENT_BALANCE" {
		t.Fatal(e, err)
	}
	s.Reconnect()
	if next, err := s.Depth(ctx, cfg.Book.Pair); err != nil || next.Session <= after.Session || next.Version != 1 || next.Bids[0] != after.Bids[0] {
		t.Fatal(next, err)
	}
}

func TestMultiLevelPriceImprovement(t *testing.T) {
	cfg := simvenue.Fixture(33)
	s := start(t, cfg)
	o := order(cfg)
	o.Quantity = number("3")
	o.Limit = number("70002")
	e, err := s.SendOnce(t.Context(), o)
	if err != nil || e.State != venue.Filled || e.Filled != o.Quantity {
		t.Fatal(e, err)
	}
	f, err := s.Fills(t.Context(), o.Key)
	if err != nil || len(f) != 2 || f[0].Price != number("70000") || f[1].Price != number("70001") || f[0].TradeID == f[1].TradeID {
		t.Fatal(f, err)
	}
	rows := balances(t, s)
	if rows[0].Available != number("13") || rows[1].Available != number("789999") || rows[1].Frozen.Sign() != 0 {
		t.Fatal(rows)
	}
}

func TestCancelRacesLateFill(t *testing.T) {
	cfg := simvenue.Fixture(34)
	cfg.Mode = simvenue.PartialDisconnect
	s := start(t, cfg)
	ctx := t.Context()
	o := order(cfg)
	if _, err := s.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	s.Reconnect()
	var wg sync.WaitGroup
	var fillErr, cancelErr error
	wg.Go(func() { fillErr = s.Complete(o.Key) })
	wg.Go(func() { _, cancelErr = s.Cancel(ctx, o.Key) })
	wg.Wait()
	if cancelErr != nil {
		t.Fatal(cancelErr)
	}
	e, err := s.Lookup(ctx, o.Key)
	if err != nil || !e.State.Terminal() {
		t.Fatal(e, err)
	}
	rows := balances(t, s)
	if rows[1].Frozen.Sign() != 0 {
		t.Fatal(rows)
	}
	switch e.State {
	case venue.Filled:
		if fillErr != nil || e.Filled != o.Quantity || rows[1].Available != number("930000") {
			t.Fatal(e, rows, fillErr)
		}
	case venue.Canceled:
		if !errors.Is(fillErr, simvenue.ErrTerminal) || e.Filled != number("0.4") || rows[1].Available != number("972000") {
			t.Fatal(e, rows, fillErr)
		}
	default:
		t.Fatalf("invalid terminal state %v", e)
	}
}

func TestNoPrecisionLossBeforeWrite(t *testing.T) {
	tiny := "0.000000000000000001"
	maximum := number(strings.Repeat("9", 38))
	for _, tc := range []struct {
		name            string
		mode            simvenue.Mode
		qty, ask, limit string
	}{
		{"40 percent quantity", simvenue.PartialDisconnect, tiny, "70000", "70000"},
		{"limit notional", simvenue.Match, tiny, "70000.01", "70000.01"},
		{"better execution price", simvenue.Match, tiny, "70000.01", "70001"},
		{"40 percent cash", simvenue.PartialDisconnect, "0.00000000000000001", "70000.1", "70000.1"},
		{"late fill cash", simvenue.PartialDisconnect, "0.00000000000000001", "70000", "70001"},
		{"reserve balance", simvenue.Match, tiny, "70000", "70000"},
		{"credited wallet", simvenue.Match, "0.1", "70000", "70000"},
		{"residual depth", simvenue.Match, "0.1", "70000", "70000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := simvenue.Fixture(21)
			cfg.Mode = tc.mode
			cfg.Book.Asks[0].Price = number(tc.ask)
			switch tc.name {
			case "late fill cash":
				cfg.Book.Asks[0].Quantity = number("0.000000000000000004")
				cfg.Book.Asks[1].Price = number("70000.01")
			case "reserve balance":
				cfg.QuoteBalance = maximum
			case "credited wallet":
				cfg.BaseBalance = maximum
			case "residual depth":
				cfg.Book.Asks[0].Quantity = maximum
			}
			s := start(t, cfg)
			o := order(cfg)
			o.Quantity, o.Limit = number(tc.qty), number(tc.limit)
			before := balances(t, s)
			events := len(s.Trace())
			e, err := s.SendOnce(t.Context(), o)
			if !errors.Is(err, venue.ErrInvalid) || e.State != venue.Unknown || s.Stats().Writes != 0 || len(s.Trace()) != events {
				t.Fatalf("unrepresentable order escaped: %+v %+v %v", s.Stats(), e, err)
			}
			after := balances(t, s)
			book, err := s.Depth(t.Context(), o.Key.Pair)
			if err != nil || before[0] != after[0] || before[1] != after[1] || book.Version != 1 || book.Asks[0] != cfg.Book.Asks[0] {
				t.Fatalf("failed validation mutated balances or book: %+v %+v %v", after, book, err)
			}
			if got, err := s.Lookup(t.Context(), o.Key); err != nil || got.State != venue.Unknown {
				t.Fatal(got, err)
			}
		})
	}
}

func TestNoInterleavingWhilePartial(t *testing.T) {
	cfg := simvenue.Fixture(23)
	cfg.Mode = simvenue.PartialDisconnect
	s := start(t, cfg)
	ctx := t.Context()
	a := order(cfg)
	a.Quantity = number("2")
	b := a
	b.Key.ClientID = "B"
	if _, err := s.SendOnce(ctx, a); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	s.Reconnect()
	if _, err := s.SendOnce(ctx, a); !errors.Is(err, venue.ErrDuplicate) {
		t.Fatal(err)
	}
	changed := a
	changed.Quantity = number("1")
	if _, err := s.SendOnce(ctx, changed); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.SendOnce(ctx, b); !errors.Is(err, venue.ErrUnavailable) || s.Stats().Writes != 1 {
		t.Fatalf("second order consumed paused depth %+v %v", s.Stats(), err)
	}
	if err := s.Complete(b.Key); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if err := s.Complete(a.Key); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Lookup(ctx, a.Key); err != nil || e.State != venue.Filled || e.Filled != a.Quantity {
		t.Fatal(e, err)
	}
	b.Limit = number("70001")
	if _, err := s.SendOnce(ctx, b); !errors.Is(err, venue.ErrUnavailable) || s.Stats().Writes != 2 {
		t.Fatalf("script stayed paused %+v %v", s.Stats(), err)
	}
}

func TestSmallestRepresentableFill(t *testing.T) {
	cfg := simvenue.Fixture(21)
	s := start(t, cfg)
	o := order(cfg)
	o.Quantity = number("0.000000000000000001")
	e, err := s.SendOnce(t.Context(), o)
	if err != nil || e.State != venue.Filled || e.Filled != o.Quantity || s.Stats().Writes != 1 {
		t.Fatal("valid small notional rejected", e, err)
	}
	b := balances(t, s)
	if b[0].Available != number("10.000000000000000001") || b[1].Available != number("999999.99999999999993") {
		t.Fatal("small fill rounded", b)
	}
}

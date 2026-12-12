package spot

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func n(s string) amount.Decimal {
	d, err := amount.Parse(s, amount.MaxScale)
	if err != nil {
		panic(err)
	}
	return d
}

type source struct {
	book                  venue.Book
	e                     venue.Evidence
	fills                 []venue.Fill
	err, historyErr       error
	sends, books, queries int
}

func (s *source) Depth(context.Context, string) (venue.Book, error) { s.books++; return s.book, s.err }
func (s *source) SendOnce(context.Context, venue.Order) (venue.Evidence, error) {
	s.sends++
	return s.e, s.err
}
func (s *source) Lookup(context.Context, venue.Key) (venue.Evidence, error) {
	s.queries++
	return s.e, s.err
}
func (s *source) Fills(context.Context, venue.Key) ([]venue.Fill, error) {
	return s.fills, s.historyErr
}

func fixture() (Route, venue.Order, *source) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	r := Route{Venue: "sim", Account: "local/b1/a", Enabled: true, AuthoritativeHistory: true,
		Starts: now, Ends: now.Add(time.Hour), MaxAge: time.Second, Now: func() time.Time { return now },
		Rules: Rules{Pair: "BTC/USDT", Price: Grid{n("1"), n("1000"), n("0.25")}, Quantity: Grid{n("0.1"), n("10"), n("0.1")},
			MinNotional: n("10"), MaxNotional: n("1000")}}
	key := venue.Key{Venue: r.Venue, Account: r.Account, Pair: r.Rules.Pair, ClientID: "H-1"}
	o := venue.Order{Key: key, Side: venue.Buy, Quantity: n("1"), Limit: n("100.5")}
	e := venue.Evidence{Order: o, OrderID: "1", State: venue.Filled, Filled: o.Quantity, At: now}
	f := venue.Fill{Key: key, OrderID: e.OrderID, TradeID: "2", Quantity: o.Quantity, Price: n("100.25"), Fee: n("0.05"), FeeAsset: "BNB", At: now}
	return r, o, &source{e: e, fills: []venue.Fill{f},
		book: venue.Book{Pair: key.Pair, Session: 1, Version: 9, At: now,
			Bids: []venue.Level{{Price: n("100"), Quantity: n("1")}, {Price: n("99"), Quantity: n("2")}},
			Asks: []venue.Level{{Price: n("100.25"), Quantity: n("0.5")}, {Price: n("100.5"), Quantity: n("2")}}}}
}

func TestOrderGrid(t *testing.T) {
	r, o, _ := fixture()
	for _, tc := range []struct {
		q, p string
		ok   bool
	}{
		{"0.1", "100", true}, {"0.1", "99.75", false}, {"10", "100", true}, {"10.1", "100", false},
		{"1", "1000", true}, {"0.1", "1000.25", false}, {"1", "100.24", false}, {"1.01", "100", false},
		{"10", "100.25", false}, {"0", "100", false}, {"1", "0", false},
	} {
		o.Quantity, o.Limit = n(tc.q), n(tc.p)
		if r.Rules.Accepts(o) != tc.ok {
			t.Errorf("grid %+v", tc)
		}
	}
	o.Quantity, o.Limit = n("1"), n("100")
	r.Rules.MaxNotional = amount.Decimal{}
	o.Key.ClientID = strings.Repeat("x", 36)
	if !r.Rules.Accepts(o) {
		t.Fatal("valid upper ID bound")
	}
	o.Key.ClientID += "x"
	if r.Rules.Accepts(o) {
		t.Fatal("overlong identifier")
	}
}

func TestPreflight(t *testing.T) {
	r, o, s := fixture()
	b := s.book
	funds := []venue.Balance{{Asset: "BTC", Available: n("1")}, {Asset: "USDT", Available: n("100.5"), Frozen: n("10")}, {Asset: "BNB", Available: n("0.05")}}
	if err := r.Preflight(o, b, funds, FeeReserve{"BNB", n("0.05")}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fee  FeeReserve
		want error
	}{
		{FeeReserve{"USDT", n("0.01")}, venue.ErrUnavailable}, {FeeReserve{"BNB", n("0.051")}, venue.ErrUnavailable},
		{FeeReserve{"", n("0.01")}, venue.ErrInvalid}, {FeeReserve{"BNB", n("1").Neg()}, venue.ErrInvalid},
	} {
		if err := r.Preflight(o, b, funds, tc.fee); !errors.Is(err, tc.want) {
			t.Errorf("fee %+v: %v", tc, err)
		}
	}
	if !errors.Is(r.Preflight(o, b, append(funds, funds[0]), FeeReserve{}), venue.ErrInvalid) {
		t.Fatal("duplicate balance")
	}
	if !errors.Is(r.Preflight(o, b, nil, FeeReserve{}), venue.ErrUnavailable) {
		t.Fatal("missing funds")
	}
	o.Limit = n("100.25")
	if !errors.Is(r.Preflight(o, b, funds, FeeReserve{}), venue.ErrUnavailable) {
		t.Fatal("used depth outside buy limit")
	}
	o.Side = venue.Sell
	if !errors.Is(r.Preflight(o, b, funds, FeeReserve{}), venue.ErrUnavailable) {
		t.Fatal("used depth outside sell limit")
	}
	o.Limit = n("100")
	if err := r.Preflight(o, b, funds, FeeReserve{}); err != nil {
		t.Fatal(err)
	}
	b.At = b.At.Add(-r.MaxAge)
	if !errors.Is(r.Preflight(o, b, funds, FeeReserve{}), venue.ErrUnavailable) {
		t.Fatal("stale book")
	}
}

func TestWindowAndFreshness(t *testing.T) {
	ctx := t.Context()
	r, o, s := fixture()
	if _, err := r.Depth(ctx, s); err != nil {
		t.Fatal(err)
	}
	if e, err := r.SendOnce(ctx, s, o); err != nil || e != s.e {
		t.Fatal(e, err)
	}
	for _, change := range []func(*Route){
		func(x *Route) { x.Now = nil }, func(x *Route) { x.AuthoritativeHistory = false }, func(x *Route) { x.Enabled = false },
		func(x *Route) { x.Starts = x.Now().Add(time.Nanosecond) }, func(x *Route) { x.Ends = x.Now() },
		func(x *Route) { x.SendAfter = x.Now().Add(time.Nanosecond) },
	} {
		frozen := r
		change(&frozen)
		if _, err := frozen.Depth(ctx, s); !errors.Is(err, venue.ErrUnavailable) {
			t.Error(err)
		}
		if _, err := frozen.SendOnce(ctx, s, o); !errors.Is(err, venue.ErrUnavailable) {
			t.Error(err)
		}
	}
	bad := o
	bad.Side = "HOLD"
	if _, err := r.SendOnce(ctx, s, bad); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if s.sends != 1 || s.books != 1 {
		t.Fatal("disabled route reached the venue")
	}
	s.err = context.Canceled
	if _, err := r.Depth(ctx, s); !errors.Is(err, s.err) {
		t.Fatal(err)
	}
	if e, err := r.SendOnce(ctx, s, o); !errors.Is(err, s.err) || e.State != venue.Unknown {
		t.Fatal(e, err)
	}
	s.err = nil
	s.e.Order.Key.ClientID = "different"
	if e, err := r.SendOnce(ctx, s, o); !errors.Is(err, venue.ErrUnknown) || e.State != venue.Unknown {
		t.Fatal(e, err)
	}
	for _, change := range []func(*venue.Book){
		func(b *venue.Book) { b.At = b.At.Add(time.Nanosecond) }, func(b *venue.Book) { b.At = b.At.Add(-r.MaxAge) },
		func(b *venue.Book) { b.Version = 0 }, func(b *venue.Book) { b.Session = math.MaxUint64 }, func(b *venue.Book) { b.Bids = nil },
		func(b *venue.Book) { b.Asks[0] = b.Asks[1] }, func(b *venue.Book) { b.Bids[0].Price = b.Asks[0].Price },
		func(b *venue.Book) { b.Bids[0].Quantity = amount.Decimal{} },
	} {
		_, _, x := fixture()
		change(&x.book)
		if _, err := r.Depth(ctx, x); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(x.book, err)
		}
	}
}

func TestEvidence(t *testing.T) {
	r, o, s := fixture()
	e := s.e
	for _, tc := range []struct {
		state       venue.State
		filled, why string
		ok          bool
	}{
		{venue.Unknown, "0", "", false}, {venue.Accepted, "0", "", true}, {venue.Partial, "0.4", "", true},
		{venue.Partial, "1", "", false}, {venue.Filled, "1", "", true}, {venue.Filled, "1.1", "", false},
		{venue.Canceled, "1", "", false}, {venue.Canceled, "0.4", "", true},
		{venue.Rejected, "0", "", false}, {venue.Rejected, "0", "NO_FUNDS", true},
	} {
		e.State, e.Filled, e.Reason = tc.state, n(tc.filled), tc.why
		if ValidStatus(e) != tc.ok {
			t.Errorf("incorrect status %+v", tc)
		}
	}
	f := s.fills[0]
	for _, mutate := range []func(*venue.Fill){
		func(x *venue.Fill) { x.Key.Account = "other" }, func(x *venue.Fill) { x.OrderID = "other" },
		func(x *venue.Fill) { x.TradeID = "" }, func(x *venue.Fill) { x.Price = n("101") },
		func(x *venue.Fill) { x.FeeAsset = "" }, func(x *venue.Fill) { x.Fee = n("0.051") },
		func(x *venue.Fill) { x.TradeID = "extra" },
	} {
		other := f
		mutate(&other)
		if _, err := Reconcile(o, s.e, []venue.Fill{f, other}); !errors.Is(err, venue.ErrConflict) {
			t.Fatal(other, err)
		}
	}
	if _, err := Reconcile(venue.Order{}, s.e, s.fills); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	ctx := t.Context()
	r.Enabled = false
	s.fills = append(s.fills, f)
	got, unique, err := r.Recover(ctx, s, o)
	if err != nil || got != s.e || !slices.Equal(unique, []venue.Fill{f}) {
		t.Fatal(got, unique, err)
	}
	check := func(want error) {
		t.Helper()
		x, fs, err := r.Recover(ctx, s, o)
		if x.State != venue.Unknown || len(fs) != 0 || !errors.Is(err, want) {
			t.Fatal(x, fs, err)
		}
	}
	s.fills = nil
	check(venue.ErrUnknown)
	s.historyErr = context.DeadlineExceeded
	check(context.DeadlineExceeded)
	s.e.State = venue.Unknown
	check(venue.ErrUnknown)
	s.err = context.Canceled
	check(context.Canceled)
	r.ReadAfter = r.Now().Add(time.Second)
	check(venue.ErrUnavailable)
	if s.sends != 0 || s.queries != 5 {
		t.Fatalf("recovery calls %d %d", s.sends, s.queries)
	}
}

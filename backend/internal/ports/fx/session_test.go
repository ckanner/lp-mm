package fx

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func TestDirectionalPairs(t *testing.T) {
	b := Binding{Source: market.Source{Venue: "demo"}, Sender: "FEED", Target: "DESK"}
	for _, pair := range []string{"EUR/USD", "GBP/USD", "AUD/USD", "USD/JPY", "USD/CAD", "USD/CHF", "USD/HKD", "USD/SGD"} {
		b.Pair = pair
		if !b.Valid() {
			t.Error(pair)
		}
	}
	for _, pair := range []string{"USD/EUR", "JPY/USD", "BTC/USD", "USD/USD", "USD/CNY", "EUR/JPY", "USD/JPY/"} {
		b.Pair = pair
		if b.Valid() {
			t.Error(pair)
		}
	}
	b.Pair, b.Target = "EUR/USD", b.Sender
	if b.Valid() {
		t.Fatal("sender must differ from receiver")
	}
}

func TestIncomingSequence(t *testing.T) {
	b := Binding{Source: market.Source{Venue: "demo", Pair: "EUR/USD"}, Sender: "FEED", Target: "DESK"}
	e := Event{Binding: b, Generation: 1, Sequence: 1, Next: 2, Kind: Logon, SentAt: time.Unix(1, 0)}
	for _, tc := range []struct {
		kind string
		next int64
		ok   bool
	}{
		{Logon, 2, true}, {GapFill, 2, false}, {GapFill, 5, true}, {Heartbeat, 3, false}, {Logout, 2, true},
		{Snapshot, 2, false}, {"D", 2, false}, {"", 0, false},
	} {
		e.Kind, e.Next = tc.kind, tc.next
		if e.Valid() != tc.ok {
			t.Error(tc)
		}
	}
	one, _ := amount.Parse("1", 0)
	two, _ := amount.Parse("2", 0)
	e.Next, e.Kind = 2, Heartbeat
	e.Bids = []market.Level{{Price: one, Quantity: one}}
	e.Asks = []market.Level{{Price: two, Quantity: one}}
	if e.Valid() {
		t.Fatal("administrative message changed prices")
	}
	e.Kind = Snapshot
	if !e.Valid() || e.Book().Session != e.Generation || e.Book().Version != e.Sequence {
		t.Fatal(e)
	}
	e.SentAt = e.SentAt.Add(time.Nanosecond)
	if e.Valid() {
		t.Fatal("unrepresentable timestamp")
	}
}

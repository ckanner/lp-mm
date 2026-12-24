package orders

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func TestBookMarkDirections(t *testing.T) {
	b := market.Snapshot{Origin: "kraken", Source: market.Source{Venue: "A", Pair: "BTC/USDT"}, Session: 1, Version: 9, At: now,
		Bids: []market.Level{{Price: n("0.3"), Quantity: n("1")}}, Asks: []market.Level{{Price: n("0.7"), Quantity: n("1")}},
		Peg: market.Peg{Bid: n("0.999999999999999999"), Ask: n("1.000000000000000001"), At: now.Add(-time.Second), Until: now.Add(time.Minute), Version: 1, Sources: "bitstamp"}}
	m, ok := BookMark(b)
	// A long never gains and a short never saves from rounding.
	if !ok || m.Long != n("0.299999999999999999") || m.Short != n("0.700000000000000001") || m.Source != "kraken+bitstamp" || m.Version != 9 || !m.At.Equal(b.Peg.At) {
		t.Fatal(m, ok)
	}
	late := b
	late.Peg.At = now.Add(time.Second)
	if m, _ = BookMark(late); !m.At.Equal(now) {
		t.Fatal("mark is newer than its book", m)
	}
	dollar := b
	dollar.Pair, dollar.Peg = "EUR/USD", market.Peg{}
	if m, ok = BookMark(dollar); !ok || m.Long != n("0.3") || m.Short != n("0.7") || m.Source != "kraken" {
		t.Fatal("dollar book scaled", m)
	}
	dollar.Pair = "USD/JPY"
	if m, ok = BookMark(dollar); !ok || m.Long != n("1") || m.Short != n("1") {
		t.Fatal("dollar base repriced", m)
	}
	for name, spoil := range map[string]func(*market.Snapshot){
		"no range":    func(b *market.Snapshot) { b.Peg = market.Peg{} },
		"other quote": func(b *market.Snapshot) { b.Pair = "BTC/USDC" },
		"no bids":     func(b *market.Snapshot) { b.Bids = nil },
		"no asks":     func(b *market.Snapshot) { b.Asks = nil },
		"unversioned": func(b *market.Snapshot) { b.Version = 0 },
	} {
		x := b
		spoil(&x)
		if _, ok = BookMark(x); ok {
			t.Fatal(name)
		}
	}
}

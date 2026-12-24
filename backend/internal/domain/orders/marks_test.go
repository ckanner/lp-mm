package orders

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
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
	stable := DollarBook(b)
	if m, ok = BookMark(stable); !ok || stable.Pair != market.StableDollar || stable.Venue != "A" || !stable.ValidUntil.Equal(b.Peg.Until) ||
		m.Long != b.Peg.Bid || m.Short != b.Peg.Ask || m.Source != "bitstamp" || m.Version != 1 || !m.At.Equal(b.Peg.At) {
		t.Fatal("wrong price of the coin itself", stable, m)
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

func TestCounterRate(t *testing.T) {
	stable := catalog.Observation{Price: n("0.998"), High: n("1.001"), Origin: "kraken", Version: 7, At: now, Until: now.Add(time.Second)}
	fx := map[string]Control{
		"EUR/USD": {At: now, Until: now.Add(2 * time.Second), USDPerQuote: n("1"), USDPerBase: risk.Mark{Long: n("1.12"), Short: n("1.13"), Source: "fix", Version: 5, At: now}},
		"USD/JPY": {At: now, Until: now.Add(2 * time.Second), USDPerQuote: n("0.0067"), USDPerBase: risk.Mark{Long: n("1"), Short: n("1"), Source: "fix", Version: 6, At: now}},
	}
	value := func(pair, leg string, op catalog.Conversion) (capacity.Valuation, string) {
		p := catalog.Plan{Key: catalog.Key{Entity: "desk", Institution: "org", Pair: pair}, FX: leg, FXOp: op}
		v := CounterRate(p, stable, fx)
		cash, err := v.Convert(n("1000"), now)
		if err != nil {
			return v, ""
		}
		return v, cash.String()
	}
	// The customer owes the counter currency, so its dearer side is charged.
	for _, tc := range []struct {
		pair, leg string
		op        catalog.Conversion
		cash      string
		want      capacity.Valuation
	}{
		{"BTC/USDT", "", catalog.NoFX, "1001", capacity.Valuation{From: "USDT", Into: "USD", Rate: "1.001", Source: "kraken", Revision: 7, FromUS: now.UnixMicro(), UntilUS: now.Add(time.Second).UnixMicro()}},
		{"BTC/USD", "", catalog.NoFX, "1000", capacity.Valuation{From: "USD", Into: "USD", Rate: "1", Source: "USD", Revision: 1, FromUS: now.UnixMicro(), UntilUS: now.Add(time.Second).UnixMicro()}},
		{"BTC/EUR", "EUR/USD", catalog.Divide, "1130", capacity.Valuation{From: "EUR", Into: "USD", Rate: "1.13", Source: "fix", Revision: 5, FromUS: now.UnixMicro(), UntilUS: now.Add(2 * time.Second).UnixMicro()}},
		{"BTC/JPY", "USD/JPY", catalog.Multiply, "6.7", capacity.Valuation{From: "JPY", Into: "USD", Rate: "0.0067", Source: "fix", Revision: 6, FromUS: now.UnixMicro(), UntilUS: now.Add(2 * time.Second).UnixMicro()}},
	} {
		if v, cash := value(tc.pair, tc.leg, tc.op); v != tc.want || cash != tc.cash {
			t.Fatal(tc.pair, v, cash)
		}
	}
	if v, cash := value("BTC/HKD", "USD/HKD", catalog.Multiply); cash != "" || v.Live(now) {
		t.Fatal("valued without a rate", v)
	}
}

package pricing_test

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

func TestReferenceSpread(t *testing.T) {
	a := source("alpha", "BTC/USDT", "100", "101")
	a.Origin = "kraken"
	b := a
	b.Origin = "bitstamp"
	b.Asks = []market.Level{row("100.5", "0.025"), row("101.500000000000000001", "1")}
	check := func(want string, q string, books ...market.Snapshot) {
		t.Helper()
		got, ok := pricing.BestReference(books, a.Source, n(q), now, 4*time.Second)
		if got.Origin != want || ok != (want != "") {
			t.Fatal("reference", got.Origin, want)
		}
	}
	check("kraken", "0.05", a, b)
	check("bitstamp", "0.04", a, b)
	b.Asks[1] = row("101.5", "1")
	check("bitstamp", "0.05", a, b)
	check("bitstamp", "0.05", b, a)
	check("", "0", a)
	for _, mutate := range []func(*market.Snapshot){
		func(x *market.Snapshot) { x.At = now.Add(time.Nanosecond) },
		func(x *market.Snapshot) { x.At = now.Add(-4 * time.Second) },
		func(x *market.Snapshot) { x.ValidUntil = now },
		func(x *market.Snapshot) { x.Bids = []market.Level{row("100", "0.049")} },
		func(x *market.Snapshot) { x.Asks = []market.Level{row("101", "0.049")} },
		func(x *market.Snapshot) { x.Bids = x.Asks },
		func(x *market.Snapshot) { x.Pair = "ETH/USDT" },
		func(x *market.Snapshot) { x.Origin = "" },
	} {
		bad := a
		mutate(&bad)
		check("", "0.05", bad)
	}
}

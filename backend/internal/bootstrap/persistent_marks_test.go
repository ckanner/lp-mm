package bootstrap

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func TestLiveControlWindow(t *testing.T) {
	r := testSites(t, &seedTrace{t: t})
	all := r.snapshot(1).Controls
	at := time.Unix(1000, 0).UTC()
	configured := all[symbol]
	configured.USDPerBase, _ = orders.BookMark(pricedBook(1, 1, at))
	all[symbol] = configured
	b := pricedBook(1, 4, at)
	check := func(name string, b market.Snapshot, from, until time.Time) {
		t.Helper()
		c, ok := priced(all, b)[symbol]
		if !ok || !c.At.Equal(from) || !c.Until.Equal(until) || c.USDPerQuote != b.Peg.Ask || c.USDPerBase.Short.String() != "70007" || c.USDPerBase.Long.String() != "69983.001" || c.Config.Revision != all[symbol].Config.Revision {
			t.Fatal(name, c)
		}
	}
	check("the book ends first", b, at, at.Add(market.BookTTL))
	b.Peg.At, b.Peg.Until = at.Add(time.Second), at.Add(2*time.Second)
	check("the range ends first", b, at.Add(time.Second), at.Add(2*time.Second))
	local := pricedBook(1, 4, at)
	if local.Origin = market.SyntheticOrigin; local.Origin != "" {
		check("the injected book is not aged", local, at, at.Add(time.Minute))
	}
	req, ok := hedgeInput(all[symbol].Config, local, local.Peg.Until.Add(-time.Microsecond))
	in, marks := req.Risk, req.Marks
	if coin := marks[market.StableDollar]; !ok || !req.PricedUntil.Equal(local.Peg.Until) || len(marks) != 2 || marks[symbol] != in.USDPerBase || coin.Long != local.Peg.Bid || coin.Short != local.Peg.Ask || !coin.Valid() {
		t.Fatal("a coin position would stop every hedge", marks)
	}
	if late, ok := hedgeInput(all[symbol].Config, local, local.Peg.Until); ok || late.Marks != nil {
		t.Fatal("an expired range still priced a hedge", late)
	}
	for name, spoil := range map[string]func(*market.Snapshot){
		"no range": func(b *market.Snapshot) { b.Peg = market.Peg{} },
		"no price": func(b *market.Snapshot) { b.Asks = nil },
	} {
		x := pricedBook(1, 4, at)
		if spoil(&x); len(priced(all, x)) != 0 {
			t.Fatal(name, "kept a control")
		}
	}
	if len(all) != 1 || (all[symbol].USDPerBase == (orders.Control{}).USDPerBase) {
		t.Fatal("configured control lost")
	}
}

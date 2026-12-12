package pricing_test

import (
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

var now = time.Unix(15000, 0)

func n(s string) amount.Decimal {
	d, err := amount.Parse(s, 18)
	if err != nil {
		panic(err)
	}
	return d
}
func ptr(s string) *amount.Decimal       { x := n(s); return &x }
func row(price, qty string) market.Level { return market.Level{Price: n(price), Quantity: n(qty)} }
func source(venue, pair, bid, ask string) market.Snapshot {
	return market.Snapshot{Source: market.Source{Venue: venue, Pair: pair}, Session: 1, Version: 77, PolicyRevision: 2,
		At: now.Add(-time.Second), ValidUntil: now.Add(time.Second), Bids: []market.Level{row(bid, "1000000")}, Asks: []market.Level{row(ask, "1000000")}}
}
func plan() catalog.Plan {
	return catalog.Plan{Key: catalog.Key{Entity: "desk", Institution: "client", Pair: "BTC/USDT"}, Revision: 10,
		Spot: "BTC/USDT", QuantityScale: 2, PriceScale: 2, AmountScale: 2}
}
func rules(p catalog.Plan, targets ...string) pricing.Rules {
	r := pricing.Rules{Key: p.Key, Revision: 3, GlobalBPS: ptr("10"), Caps: pricing.BaseCaps{Single: n("10"), Customer: n("10"), Daily: n("10"), Settlement: n("10")}}
	for _, q := range targets {
		r.Tiers = append(r.Tiers, pricing.Tier{Through: n(q)})
	}
	return r
}
func build(t *testing.T, p catalog.Plan, r pricing.Rules, books []market.Snapshot, q pricing.Request) pricing.Ladder {
	t.Helper()
	ladder, err := pricing.Build(p, r, books, now, q)
	if err != nil || ladder.Plan != p || ladder.Side != q.Side || ladder.RuleRevision != r.Revision || len(ladder.Levels) == 0 || len(ladder.Levels) > 5 {
		t.Fatal(ladder, err)
	}
	for i, x := range ladder.Levels {
		if i > 0 {
			prev := ladder.Levels[i-1]
			if prev.Quantity.Cmp(x.Quantity) >= 0 || q.Side == "BUY" && x.Price.Cmp(prev.Price) < 0 || q.Side == "SELL" && x.Price.Cmp(prev.Price) > 0 {
				t.Fatal("crossed ladder", ladder)
			}
		}
	}
	return ladder
}
func reject(t *testing.T, p catalog.Plan, r pricing.Rules, b []market.Snapshot, q pricing.Request, want error) {
	t.Helper()
	got, err := pricing.Build(p, r, b, now, q)
	if !errors.Is(err, want) || len(got.Levels) != 0 || got.Plan.Revision != 0 {
		t.Fatal("expected rejection", want, "got", err, got)
	}
}
func TestChooseFinalCustomerPrice(t *testing.T) {
	p := plan()
	r := rules(p, "0.2", "0.5", "1")
	books := []market.Snapshot{source("A", p.Pair, "99.9", "100"), source("B", p.Pair, "99.85", "100.05")}
	r.CustomerBPS = map[string]amount.Decimal{"A": n("20"), "B": n("5")}
	for _, side := range []string{"BUY", "SELL"} {
		for range 2 {
			x := build(t, p, r, books, pricing.Request{Side: side}).Levels[0]
			want := "100.11"
			if side == "SELL" {
				want = "99.8"
			}
			if x.Price != n(want) || x.Spot.Venue != "B" || x.Spot.Version != 77 || x.Spot.PolicyRevision != 2 || x.BaseBPS != n("5") || x.SpreadSource != pricing.CustomerVenue {
				t.Fatal(x)
			}
			if side == "BUY" && (x.UnitCost != "2001/20" || x.Amount != n("20.03")) {
				t.Fatal(x)
			}
			slices.Reverse(books)
		}
	}
	q := pricing.Request{Side: "BUY"}
	r.CustomerBPS["A"] = n("0")
	r.PairBPS = ptr("9")
	x := build(t, p, r, books, q).Levels[0]
	if x.SpreadSource != pricing.CustomerVenue || x.Price != n("100") {
		t.Fatal(x)
	}
	r.CustomerBPS = nil
	x = build(t, p, r, books, q).Levels[0]
	if x.SpreadSource != pricing.PairDefault || x.Price != n("100.09") {
		t.Fatal(x)
	}
	r.PairBPS = nil
	x = build(t, p, r, books, q).Levels[0]
	if x.SpreadSource != pricing.GlobalDefault || x.Price != n("100.10") {
		t.Fatal(x)
	}
	r.GlobalBPS = nil
	reject(t, p, r, books, q, pricing.ErrNoQuote)
	r.PairBPS = ptr("0")
	books[0].Asks[0].Price = n("100.001")
	books[1].Asks[0].Price = n("100.009")
	slices.Reverse(books)
	if x = build(t, p, r, books, q).Levels[0]; x.Price != n("100.01") || x.Spot.Venue != "A" {
		t.Fatal("indeterministic price tie", x)
	}
}

func TestLevelDepthAndSpreads(t *testing.T) {
	p := plan()
	a := source("A", p.Pair, "95", "100")
	a.Asks = []market.Level{row("100", "0.2"), row("104", "0.3")}
	a.Bids = []market.Level{row("95", "0.2"), row("91", "0.3")}
	r := rules(p, "0.2", "0.5", "1")
	r.Tiers[1].ExtraBPS = n("5")
	r.Tiers[2].ExtraBPS = n("10")
	for _, v := range []struct {
		side  string
		cost  pricing.Ratio
		price string
	}{{"BUY", "512/5", "102.56"}, {"SELL", "463/5", "92.46"}} {
		x := build(t, p, r, []market.Snapshot{a}, pricing.Request{Side: v.side})
		if len(x.Levels) != 2 || x.Levels[1].UnitCost != v.cost || x.Levels[1].Price != n(v.price) || x.Levels[1].ExtraBPS != n("5") {
			t.Fatal(x)
		}
	}
	b := source("B", p.Pair, "94", "101")
	for _, side := range []string{"BUY", "SELL"} {
		x := build(t, p, r, []market.Snapshot{a, b}, pricing.Request{Side: side})
		if len(x.Levels) != 3 || x.Levels[0].Spot.Venue != "A" || x.Levels[1].Spot.Venue != "B" || x.Levels[2].Spot.Venue != "B" {
			t.Fatal(x)
		}
	}
}

func TestFXCostAndSide(t *testing.T) {
	for _, tc := range []struct {
		pair, fx, side, q, price, total string
		op                              catalog.Conversion
		places                          int
	}{
		{"BTC/EUR", "EUR/USD", "BUY", "0.2", "62562.5", "12512.5", catalog.Divide, 2},
		{"BTC/EUR", "EUR/USD", "SELL", "0.2", "62376.45", "12475.29", catalog.Divide, 2},
		{"BTC/JPY", "USD/JPY", "BUY", "0.1", "10510500", "1051050", catalog.Multiply, 0},
		{"BTC/USD", "", "BUY", "0.1", "70070", "7007", catalog.NoFX, 2},
		{"USDT/EUR", "EUR/USD", "BUY", "100", "0.9", "90", catalog.Divide, 2},
		{"USDT/USD", "", "BUY", "100", "1.01", "101", catalog.NoFX, 2},
	} {
		p := plan()
		p.Pair, p.FX, p.FXOp, p.AmountScale = tc.pair, tc.fx, tc.op, tc.places
		p.AnchorAsset, p.AnchorRate, p.FiatRevision = "USDT", n("1"), 4
		if strings.HasPrefix(p.Pair, "USDT/") {
			p.Spot = ""
		}
		books := []market.Snapshot{source("spot", "BTC/USDT", "69994", "70000"), source("broker", "EUR/USD", "1.12", "1.121"), source("broker", "USD/JPY", "149", "150")}
		r := rules(p, tc.q)
		r.Caps = pricing.BaseCaps{Single: n("200"), Customer: n("200"), Settlement: n("200"), Daily: n("200")}
		x := build(t, p, r, books, pricing.Request{Side: tc.side}).Levels[0]
		if x.Price != n(tc.price) || x.Amount != n(tc.total) || x.FX.Pair != tc.fx || x.Spot.Pair != p.Spot {
			t.Fatalf("case=%+v level=%+v", tc, x)
		}
		if tc.fx != "" {
			reject(t, p, r, books[:1], pricing.Request{Side: tc.side}, pricing.ErrNoQuote)
			for i := 1; i < len(books); i++ {
				books[i].Bids[0].Quantity = n("0.1")
				books[i].Asks[0].Quantity = n("0.1")
			}
			reject(t, p, r, books, pricing.Request{Side: tc.side}, pricing.ErrNoQuote)
		}
	}
	p := plan()
	p.Pair = "BTC/EUR"
	p.FX = "EUR/USD"
	p.FXOp = catalog.Divide
	p.AnchorAsset, p.AnchorRate, p.FiatRevision = "USDT", n("1"), 4
	s := source("spot", "BTC/USDT", "69994", "70000")
	fx := source("broker", "EUR/USD", "1.12", "1.121")
	fx.Bids[0].Quantity = n("12500") // Costs fit, but 12,512.50 EUR of actual exposure would not.
	r := rules(p, "0.2")
	q := pricing.Request{Side: "BUY"}
	reject(t, p, r, []market.Snapshot{s, fx}, q, pricing.ErrNoQuote)
	reject(t, p, r, []market.Snapshot{s, fx, fx}, q, pricing.ErrInvalid)
}

func TestSpecifiedSizeAndCaps(t *testing.T) {
	p := plan()
	r := rules(p, "1", "2", "3", "4", "5")
	r.PairBPS = ptr("0")
	b := []market.Snapshot{source("A", p.Pair, "9", "10")}
	x := build(t, p, r, b, pricing.Request{Side: "BUY", Quantity: ptr("2.1")})
	if len(x.Levels) != 5 || x.Levels[2].Quantity != n("2.1") || x.Levels[4].Quantity != n("4") || x.ExactQuantity != n("2.1") {
		t.Fatal(x)
	}
	x = build(t, p, r, b, pricing.Request{Side: "BUY", Quantity: ptr("2")})
	if len(x.Levels) != 5 || x.Levels[4].Quantity != n("5") {
		t.Fatal(x)
	}
	x = build(t, p, r, b, pricing.Request{Side: "BUY", Amount: ptr("23.99")})
	if x.ExactQuantity != n("2.39") || x.Levels[2].Amount != n("23.90") {
		t.Fatal(x)
	}
	x = build(t, p, r, b, pricing.Request{Side: "SELL", Amount: ptr("23.99")})
	if x.ExactQuantity != n("2.66") || x.Levels[2].Amount != n("23.94") {
		t.Fatal(x)
	}
	for _, limited := range []func(*pricing.BaseCaps){func(c *pricing.BaseCaps) { c.Daily = n("1.5") }, func(c *pricing.BaseCaps) { c.Customer = n("1.5") }, func(c *pricing.BaseCaps) { c.Settlement = n("1.5") }, func(c *pricing.BaseCaps) { c.Single = n("1.5") }} {
		v := r
		limited(&v.Caps)
		x = build(t, p, v, b, pricing.Request{Side: "BUY"})
		if len(x.Levels) != 1 || x.Levels[0].Quantity != n("1") {
			t.Fatal(x)
		}
		reject(t, p, v, b, pricing.Request{Side: "BUY", Quantity: ptr("2")}, pricing.ErrNoQuote)
	}
	for _, q := range []pricing.Request{{Side: "BUY", Amount: ptr("0")}, {Side: "BUY", Quantity: ptr("1.001")}, {Side: "BUY", Amount: ptr("1"), Quantity: ptr("1")}, {Side: "LONG"}} {
		reject(t, p, r, b, q, pricing.ErrInvalid)
	}
	reject(t, p, r, b, pricing.Request{Side: "BUY", Quantity: ptr("5.01")}, pricing.ErrNoQuote)
	reject(t, p, r, b, pricing.Request{Side: "BUY", Amount: ptr("0.01")}, pricing.ErrNoQuote)
}

func TestInvalidMarketAndRules(t *testing.T) {
	p := plan()
	r := rules(p, "1")
	q := pricing.Request{Side: "SELL"}
	a := source("spot", p.Pair, "1.01", "1.02")
	for _, edit := range []func(*market.Snapshot){
		func(s *market.Snapshot) { s.Version = 0 }, func(s *market.Snapshot) { s.PolicyRevision = 0 }, func(s *market.Snapshot) { s.At = now.Add(1) }, func(s *market.Snapshot) { s.ValidUntil = now }, func(s *market.Snapshot) { s.Bids = nil },
	} {
		x := a
		edit(&x)
		reject(t, p, r, []market.Snapshot{x}, q, pricing.ErrNoQuote)
	}
	reject(t, p, r, []market.Snapshot{a, a}, q, pricing.ErrInvalid)
	for _, edit := range []func(*pricing.Rules){func(x *pricing.Rules) { x.Revision = 0 }, func(x *pricing.Rules) { x.Key.Institution = "another" }, func(x *pricing.Rules) { x.Tiers = nil },
		func(x *pricing.Rules) { x.GlobalBPS = ptr("10000") }, func(x *pricing.Rules) { x.Tiers = append(x.Tiers, x.Tiers[0]) },
		func(x *pricing.Rules) {
			x.Tiers = []pricing.Tier{{Through: n("1"), ExtraBPS: n("10")}, {Through: n("2")}}
		},
	} {
		x := r
		edit(&x)
		reject(t, p, x, []market.Snapshot{a}, q, pricing.ErrInvalid)
	}
	v := r
	v.Caps.Daily = amount.Decimal{}
	reject(t, p, v, []market.Snapshot{a}, q, pricing.ErrNoQuote)
	v = r
	v.GlobalBPS = ptr("9999")
	reject(t, p, v, []market.Snapshot{a}, q, pricing.ErrNoQuote)
	huge := source("a", p.Pair, "0.01", strings.Repeat("9", 38))
	reject(t, p, r, []market.Snapshot{huge}, pricing.Request{Side: "BUY"}, pricing.ErrNoQuote)
	// Price, quantity and cash ticks can differ by many decimal places.
	p.QuantityScale, p.PriceScale, p.AmountScale = 18, 18, 18
	x := build(t, p, r, []market.Snapshot{a}, pricing.Request{Side: "BUY", Quantity: ptr("0.000000000000000001")})
	if x.Levels[0].Amount != n("0.000000000000000002") {
		t.Fatal(x)
	}

}

func TestBudgetSearchDoesNotAssumeSellAmountsIncrease(t *testing.T) {
	p := plan()
	p.AmountScale = 0
	r := rules(p, "1", "3")
	r.PairBPS = ptr("0")
	r.Tiers[1].ExtraBPS = n("9000")
	books := []market.Snapshot{source("A", p.Pair, "2", "3")}
	x := build(t, p, r, books, pricing.Request{Side: "SELL", Amount: ptr("2")})
	if x.ExactQuantity != n("1") {
		t.Fatal(x)
	}
	// Independent exhaustive price and payout oracle, using integer ticks.
	p.QuantityScale, p.PriceScale, p.AmountScale = 1, 2, 2
	r = rules(p, "1.1", "2.2", "3.3")
	r.PairBPS = ptr("50")
	r.Tiers[1].ExtraBPS = n("100")
	r.Tiers[2].ExtraBPS = n("3000")
	books = []market.Snapshot{source("A", p.Pair, "8.03", "8.09")}
	books[0].Bids = []market.Level{row("8.03", "1.4"), row("6.01", "2")}
	books[0].Asks = []market.Level{row("8.09", "1.4"), row("9.01", "2")}
	for _, side := range []string{"BUY", "SELL"} {
		for budget := 1; budget <= 3500; budget += 19 {
			var want int
			for q := 1; q <= 33; q++ {
				a, b := 803, 601
				if side == "BUY" {
					a, b = 809, 901
				}
				spread := 50
				if q > 11 {
					spread += 100
				}
				if q > 22 {
					spread = 3050
				}
				if side == "SELL" {
					spread = -spread
				}
				nom := (min(q, 14)*a + max(0, q-14)*b) * (10000 + spread)
				den := q * 10000
				price := nom / den
				if side == "BUY" {
					price = (nom + den - 1) / den
				}
				payout := q * price / 10
				if side == "BUY" {
					payout = (q*price + 9) / 10
				}
				if payout > 0 && payout <= budget {
					want = q
				}
			}
			raw := big.NewRat(int64(budget), 100).FloatString(2)
			got, e := pricing.Build(p, r, books, now, pricing.Request{Side: side, Amount: ptr(raw)})
			expected := big.NewRat(int64(want), 10).FloatString(1)
			if got.ExactQuantity != n(expected) || (want == 0) != errors.Is(e, pricing.ErrNoQuote) {
				t.Fatalf("budget=%d side=%s expected=%s got=%v err=%v", budget, side, expected, got, e)
			}
		}
	}
}

func TestFXClosureIsolation(t *testing.T) {
	books := []market.Snapshot{source("spot", "BTC/USDT", "69994", "70000"), source("broker", "EUR/USD", "1.12", "1.121"), source("broker", "USD/JPY", "149", "150")}
	books[1].ValidUntil, books[2].ValidUntil = now, now
	for _, side := range []string{pricing.Buy, pricing.Sell} {
		for _, pair := range []string{"BTC/USDT", "BTC/USD", "BTC/EUR", "BTC/JPY"} {
			p := plan()
			p.Pair = pair
			if pair != "BTC/USDT" {
				p.AnchorAsset, p.AnchorRate, p.FiatRevision = "USDT", n("1"), 1
			}
			switch pair {
			case "BTC/EUR":
				p.FX, p.FXOp = "EUR/USD", catalog.Divide
			case "BTC/JPY":
				p.FX, p.FXOp, p.AmountScale = "USD/JPY", catalog.Multiply, 0
			}
			r := rules(p, "0.1")
			if p.FX != "" {
				reject(t, p, r, books, pricing.Request{Side: side}, pricing.ErrNoQuote)
				continue
			}
			build(t, p, r, books, pricing.Request{Side: side})
		}
	}
}

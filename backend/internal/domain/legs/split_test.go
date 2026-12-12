package legs_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

func n(s string) amount.Decimal {
	d, e := amount.ParseSigned(s, 18)
	if e != nil {
		panic(e)
	}
	return d
}
func ref(pair string, rate pricing.Ratio) pricing.Reference {
	if pair == "" {
		return pricing.Reference{}
	}
	return pricing.Reference{Source: market.Source{Venue: "test", Pair: pair}, Session: 7, Version: 1, PolicyRevision: 1, Rate: rate}
}
func example(pair string) (catalog.Plan, pricing.Level) {
	p := catalog.Plan{Key: catalog.Key{Entity: "desk", Institution: "client", Pair: pair}, Revision: 1, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Spot: "BTC/USDT"}
	if pair != "BTC/USDT" {
		p.AnchorAsset = "USDT"
		p.AnchorRate = n("1")
		p.FiatRevision = 1
	}
	if strings.HasPrefix(pair, "USDT/") {
		p.Spot = ""
	}
	if strings.HasSuffix(pair, "/EUR") {
		p.FX, p.FXOp = "EUR/USD", catalog.Divide
	}
	if strings.HasSuffix(pair, "/JPY") {
		p.FX, p.FXOp, p.AmountScale = "USD/JPY", catalog.Multiply, 0
	}
	return p, pricing.Level{Spot: ref(p.Spot, "70000"), FX: ref(p.FX, "28/25"), Quantity: n("0.2"), Price: n("62562.5"), Amount: n("12512.5")}
}
func checkClosure(t *testing.T, a legs.Allocation) {
	t.Helper()
	totals := map[string]amount.Decimal{}
	add := func(asset string, d amount.Decimal) {
		x, e := totals[asset].Add(d)
		if e != nil {
			t.Fatal(e)
		}
		totals[asset] = x
	}
	add(a.Receivable.Currency, a.Receivable.Amount.Neg())
	add(a.Payable.Currency, a.Payable.Amount)
	for _, leg := range a.Legs {
		add(leg.Base, leg.Quantity)
		add(leg.Quote, leg.Value)
		value, _ := leg.Price.Mul(leg.Quantity)
		delta, _ := value.Add(leg.Value)
		if delta != leg.Residual || leg.Quantity.Sign()*leg.Value.Sign() != -1 || leg.Instrument != leg.Base+"/"+leg.Quote || leg.Price.Sign() != 1 {
			t.Fatal(leg)
		}
	}
	if a.Anchor.Asset != "" {
		add(a.Anchor.Asset, a.Anchor.Quantity)
		add("USD", a.Anchor.USD)
		value, _ := a.Anchor.Rate.Mul(a.Anchor.Quantity)
		diff, _ := value.Add(a.Anchor.USD)
		if diff != a.Anchor.Residual {
			t.Fatal(a.Anchor)
		}
	}
	for c, d := range totals {
		if d.Sign() != 0 {
			t.Fatal("unexplained", c, d, a)
		}
	}
}

func TestLegMatrix(t *testing.T) {
	for _, tc := range []struct{ pair, side, qty, price, cash, spotRate, spotQty, spotCash, fxQty, fxCash string }{
		{"BTC/EUR", "BUY", "0.2", "62562.5", "12512.5", "70000", "-0.2", "14000", "12512.5", "-14000"},
		{"BTC/EUR", "SELL", "0.2", "62376.45", "12475.29", "69994", "0.2", "-13998.8", "-12475.29", "13998.8"},
		{"BTC/JPY", "BUY", "0.1", "10510500", "1051050", "70000", "-0.1", "7000", "-7000", "1051050"},
		{"BTC/USD", "BUY", "0.1", "70070", "7007", "70000", "-0.1", "7007", "", ""},
		{"BTC/USDT", "SELL", "0.1", "69930", "6993", "70000", "0.1", "-6993", "", ""},
		{"USDT/EUR", "BUY", "10.03", "0.9", "9.03", "", "", "", "9.03", "-10.03"},
		{"USDT/USD", "BUY", "10.03", "1.01", "10.14", "", "", "", "", ""},
	} {
		p, level := example(tc.pair)
		level.Quantity, level.Price, level.Amount = n(tc.qty), n(tc.price), n(tc.cash)
		if p.Spot != "" {
			level.Spot.Rate = pricing.Ratio(tc.spotRate)
		}
		if p.FXOp == catalog.Multiply {
			level.FX.Rate = "150"
		}
		a, e := legs.Split(p, tc.side, level, level.Quantity)
		if e != nil || a.Amount != level.Amount || a.Price != level.Price || a.Quantity != level.Quantity {
			t.Fatal(tc, e, a)
		}
		checkClosure(t, a)
		i := 0
		if tc.spotQty != "" {
			if a.Legs[i].Quantity != n(tc.spotQty) || a.Legs[i].Value != n(tc.spotCash) || a.Legs[i].Instrument != p.Spot {
				t.Fatal(a)
			}
			i++
		}
		if tc.fxQty != "" {
			if a.Legs[i].Quantity != n(tc.fxQty) || a.Legs[i].Value != n(tc.fxCash) || a.Legs[i].Instrument != p.FX {
				t.Fatal(a)
			}
			i++
		}
		if len(a.Legs) != i {
			t.Fatal("unexpected synthetic order", a)
		}
		if tc.pair == "USDT/EUR" && a.CashRounding != n("0.003") {
			t.Fatal("cash residual", a)
		}
		if tc.pair == "BTC/EUR" && tc.side == "BUY" {
			proceeds, _ := a.Legs[1].Quantity.Mul(n("1.12"))
			net, _ := proceeds.Add(a.Legs[1].Value)
			if proceeds != n("14014") || net != n("14") || a.Legs[1].Residual.Sign() == 0 {
				t.Fatal(proceeds, net, a)
			}
		}
	}
}

func TestLockedTierAndProRata(t *testing.T) {
	p, level := example("BTC/EUR")
	level.Spot.Rate = "210001/3"
	a, err := legs.Split(p, pricing.Buy, level, n("0.1"))
	if err != nil || a.Amount != n("6256.25") || a.Legs[0].Value != n("7000.033333333333333333") || a.Legs[1].Value != a.Legs[0].Value.Neg() {
		t.Fatal(a, err)
	}
	checkClosure(t, a)
	// The value halfway between adjacent 18-place units goes to even.
	for _, v := range []struct {
		rate pricing.Ratio
		want string
	}{{"2000000000000000001/200000000000000000", "1"}, {"2000000000000000003/200000000000000000", "1.000000000000000002"}} {
		level.Spot.Rate = v.rate
		x, e := legs.Split(p, "BUY", level, n("0.1"))
		if e != nil || x.Legs[0].Value != n(v.want) {
			t.Fatal(v, x, e)
		}
	}
}

func TestConfirmedFillFromPricing(t *testing.T) {
	p, _ := example("BTC/EUR")
	now := time.Unix(123, 0)
	book := func(pair, bid, ask string) market.Snapshot {
		return market.Snapshot{Source: market.Source{Venue: "fixture", Pair: pair}, Session: 1, Version: 2, PolicyRevision: 3, At: now, ValidUntil: now.Add(time.Second),
			Bids: []market.Level{{Price: n(bid), Quantity: n("25000")}}, Asks: []market.Level{{Price: n(ask), Quantity: n("25000")}}}
	}
	bps := n("10")
	cap := n("1")
	r := pricing.Rules{Key: p.Key, Revision: 2, GlobalBPS: &bps, Caps: pricing.BaseCaps{Daily: cap, Single: cap, Settlement: cap, Customer: cap}, Tiers: []pricing.Tier{{Through: n("0.2")}}}
	for _, side := range []string{"BUY", "SELL"} {
		quote, e := pricing.Build(p, r, []market.Snapshot{book("BTC/USDT", "69994", "70000"), book("EUR/USD", "1.12", "1.121")}, now, pricing.Request{Side: side})
		if e != nil {
			t.Fatal(e)
		}
		a, e := legs.Split(p, side, quote.Levels[0], n("0.2"))
		if e != nil {
			t.Fatal(e)
		}
		checkClosure(t, a)
		if side == "SELL" && a.Payable.Amount != n("12475.29") || side == "BUY" && a.Receivable.Amount != n("12512.5") {
			t.Fatal(a)
		}
	}
}

func TestInvalidAndOutOfRangeLegs(t *testing.T) {
	check := func(p catalog.Plan, l pricing.Level, q amount.Decimal) {
		t.Helper()
		if a, e := legs.Split(p, pricing.Buy, l, q); !errors.Is(e, legs.ErrInvalid) || len(a.Legs) != 0 || a.Amount.Sign() != 0 {
			t.Fatalf("invalid split %+v %v", a, e)
		}
	}
	p, l := example("BTC/EUR")
	check(p, l, n("0.3"))
	l.Amount = n("12512.49")
	check(p, l, n("0.1"))
	p, l = example("BTC/EUR")
	l.Spot.Rate = "1e6"
	check(p, l, l.Quantity)
	l.Spot.Rate = "1/1000000000000000000"
	check(p, l, l.Quantity)
	l.Spot.Rate = "1"
	p.AnchorRate = n("0.000000000000000001")
	check(p, l, l.Quantity)
	for _, pair := range []string{"BTC/USDT", "USDT/EUR"} {
		p, l = example(pair)
		p.QuantityScale, p.PriceScale = 18, 0
		l.Quantity = n("0.000000000000000001")
		l.Price = n(strings.Repeat("9", 38))
		l.Amount = n("100000000000000000000")
		check(p, l, l.Quantity)
	}
}

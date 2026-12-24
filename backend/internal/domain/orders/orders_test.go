package orders

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

var now = time.Unix(100, 0).UTC()

func n(s string) amount.Decimal {
	x, err := amount.ParseSigned(s, 18)
	if err != nil {
		panic(err)
	}
	return x
}

func flat(v string) risk.Mark {
	return risk.Mark{Long: n(v), Short: n(v), Source: "kraken", Version: 1, At: now}
}

func example(t *testing.T) (Gate, pricing.Rules) {
	t.Helper()
	k := catalog.Key{Entity: "desk", Institution: "org", Pair: "BTC/USDT"}
	p := Policy{ClientAccount: "client", TradingAccount: "trading", GlobalBPS: "10", ManualBPS: "30", TTL: 30 * time.Second, SettleWithin: time.Hour,
		Tiers: []Tier{{"1", "0"}, {"2", "10"}}, Routes: []Route{{Venue: "A", Pair: k.Pair, Account: "wallet", Inventory: "stock"}}, CustomerBPS: map[string]string{"A": "10"},
		Valuation: capacity.Valuation{From: "USDT", Into: "USD", Rate: "1", Revision: 1, FromUS: 1, UntilUS: now.Add(time.Hour).UnixMicro()}}
	r, e := p.Rules(k, 1)
	if e != nil {
		t.Fatal(e)
	}
	state := capacity.State{Ceiling: n("500"), Near: n("490"), Available: n("490")}
	limits := capacity.Limits{Global: capacity.Global{Currency: "USD", Zone: "UTC", Single: "300", Day: "500"},
		Direction: capacity.Direction{Asset: "BTC", Long: "2", Short: "2", Threshold: "1"}, Net: "0", Daily: "0"}
	limit := risk.Limit{MaxQuantity: n("3"), MaxUSD: n("300")}
	cfg := risk.Config{Revision: 1, Long: limit, Short: limit, BandsSet: true, Minimum: n("0.01"), MaxGrossUSD: n("400"), MaxLossUSD: n("10"),
		NormalTolerance: n("0.01"), ForcedTolerance: n("0.03"), MaxExcess: time.Minute}
	in := risk.Input{Config: cfg, Position: risk.Position{Key: risk.Key{Entity: k.Entity, Instrument: k.Pair}}, At: now, Bid: n("99"), Ask: n("100"), USDPerBase: flat("100"), USDPerQuote: n("1"), VenueAvailable: true}
	b := market.Snapshot{Source: market.Source{Venue: "A", Pair: k.Pair}, Session: 2, Version: 3, PolicyRevision: 4, At: now.Add(-time.Second), ValidUntil: now.Add(time.Second),
		Bids: []market.Level{{Price: n("99"), Quantity: n("3")}}, Asks: []market.Level{{Price: n("100"), Quantity: n("1")}, {Price: n("101"), Quantity: n("2")}}}
	return Gate{Plan: catalog.Plan{Key: k, Revision: 1, Spot: k.Pair, QuantityScale: 2, PriceScale: 2, AmountScale: 2}, Policy: p, Limits: limits, Capacity: state, At: now,
		Books: []market.Snapshot{b}, Controls: map[string]risk.Input{k.Pair: in}}, r
}
func TestInputsAndLimit(t *testing.T) {
	g, r := example(t)
	s := Scope{Entity: "desk", Institution: "client", Subject: "client", Actor: "user", Channel: Customer, AuthorizationRevision: 1}
	if !s.Valid() || !ValidID("C_1") || ValidID("-x") {
		t.Fatal(s)
	}
	s.CanAdjust = true
	if s.Valid() {
		t.Fatal("manual customer")
	}
	s.Channel = Trader
	if !s.Valid() {
		t.Fatal("authorized trader")
	}
	for _, bad := range []func(*Policy){
		func(p *Policy) { p.ManualBPS = "10000" }, func(p *Policy) { p.Routes = append(p.Routes, p.Routes[0]) },
		func(p *Policy) { p.CustomerBPS = map[string]string{"x": ""} }, func(p *Policy) { p.Tiers = []Tier{{"2", "1"}, {"1", "2"}} },
	} {
		p := g.Policy
		bad(&p)
		if _, e := p.Rules(g.Plan.Key, 1); e != ErrInvalid {
			t.Fatal(e)
		}
	}
	k := g.Plan.Pair
	for _, req := range []Request{{k, "BUY", "1", "2"}, {k, "BUY", "-1", ""}, {k, "BUY", "", "0.001"}} {
		if _, e := g.Build(r, req); e != ErrInvalid {
			t.Fatal(req, e)
		}
	}
	q, e := (Request{Pair: k, Side: "SELL", Amount: "400"}).Pricing(g.Plan)
	if e != nil {
		t.Fatal(e)
	}
	g.Limits.Net = "-1.25"
	rr, trim, e := Cap(r, g.Plan, q, g.Policy.Valuation, g.Limits, g.Capacity)
	if e != nil || *trim.Amount != n("300") || rr.Caps.Single != n("0.75") {
		t.Fatal(e, rr.Caps, trim)
	}
	g.Limits.Daily = g.Limits.Day
	if _, _, e = Cap(r, g.Plan, q, g.Policy.Valuation, g.Limits, g.Capacity); e != ErrLimit {
		t.Fatal(e)
	}
	g.Limits.Short = "0"
	if _, e = g.Build(r, Request{Pair: k, Side: "SELL"}); e != ErrLimit {
		t.Fatal(e)
	}
}
func TestCumulativeTerms(t *testing.T) {
	g, r := example(t)
	ladder, e := g.Build(r, Request{Pair: g.Plan.Pair, Side: "BUY"})
	if e != nil || len(ladder.Levels) != 2 {
		t.Fatal(ladder, e)
	}
	terms := Terms{ID: "Q1", Pair: g.Plan.Pair, Side: "BUY", Levels: ladder.Levels, Revision: 1, ExpiresAt: now.Add(time.Second)}
	x := Intent{"C1", "Q1", "1", "100.10"}
	a, next, e := terms.Select(g.Plan, x, now)
	q := next.Project(now)
	if e != nil || a.Amount != n("100.1") || q.RemainingQuantity != "1" || len(q.Levels) != 1 || q.Levels[0].Price != "100.71" || q.Revision != 2 {
		t.Fatal(a, q, e)
	}
	_, _, e = next.Select(g.Plan, x, now)
	var c *Conflict
	if !errors.As(e, &c) || c.Error() != "PRICE_CHANGED" || c.Current.Revision != 2 {
		t.Fatal(e)
	}
	x.SeenPrice = "100.71"
	a, last, e := next.Select(g.Plan, x, now)
	if e != nil || a.Amount != n("100.71") || !last.Closed || last.Project(now).RemainingQuantity != "0" {
		t.Fatal(a, last, e)
	}
	_, _, e = last.Select(g.Plan, x, now)
	if !errors.As(e, &c) || c.Code != "INSUFFICIENT_REMAINING" {
		t.Fatal(e)
	}
	if _, _, e = terms.Select(g.Plan, x, terms.ExpiresAt); e != ErrExpired {
		t.Fatal(e)
	}
	x.SeenPrice = "0"
	if _, _, e = terms.Select(g.Plan, x, now); e != ErrInvalid {
		t.Fatal(e)
	}
	x.SeenPrice = "100.1"
	terms.SingleUse = true
	if _, z, e := terms.Select(g.Plan, x, now); e != nil || !z.Closed || z.Used != n("1") {
		t.Fatal(z, e)
	}
	terms.Levels[0].Amount = n("100")
	if _, _, e = terms.Select(g.Plan, x, now); e != ErrInvalid {
		t.Fatal(e)
	}
}

func TestAdjustmentAndInventory(t *testing.T) {
	g, _ := example(t)
	l := pricing.Level{Quantity: n("0.11"), Price: n("100.1"), UnitCost: "20001/200"}
	for _, tc := range []struct {
		side, price string
		want        error
		total       string
	}{
		{"BUY", "100", ErrLimit, ""}, {"BUY", "101", ErrLimit, ""}, {"SELL", "100.01", ErrLimit, ""}, {"SELL", "99.99", nil, "10.99"},
		{"BUY", "100.01", nil, "11.01"}, {"BUY", "1e2", ErrInvalid, ""},
	} {
		x, e := Adjust(g.Plan, tc.side, l, tc.price, "30")
		if e != tc.want || e == nil && x.Amount != n(tc.total) {
			t.Fatal(tc, x, e)
		}
	}
	b := g.Books[0]
	if _, ok := LimitBook(b, n("0"), true); ok {
		t.Fatal("zero funds")
	}
	buy, ok := LimitBook(b, n("150.5"), true)
	if !ok || len(buy.Asks) != 2 || buy.Asks[1].Quantity != n("0.5") || b.Asks[1].Quantity != n("2") {
		t.Fatal(buy)
	}
	sell, ok := LimitBook(b, n("1.25"), false)
	if !ok || sell.Bids[0].Quantity != n("1.25") {
		t.Fatal(sell)
	}
	g.Plan.FX = "EUR/USD"
	g.Plan.FXOp = catalog.Divide
	if SpendsQuote(g.Plan, "BUY", g.Plan.FX) || !SpendsQuote(g.Plan, "BUY", g.Plan.Spot) {
		t.Fatal(g.Plan)
	}
	g.Plan.FXOp = catalog.Multiply
	leg := legs.Leg{Instrument: g.Plan.FX, Source: pricing.Reference{Source: b.Source}, Quantity: n("4"), Value: n("-297")}
	if !g.covered(leg) {
		t.Fatal("should cover quote amount")
	}
	leg.Value = n("297.01")
	if g.covered(leg) {
		t.Fatal("uncovered quote amount")
	}
}
func TestProjectedRisk(t *testing.T) {
	g, r := example(t)
	key := g.Plan.Pair
	req := Request{Pair: key, Side: "BUY", Quantity: "1"}
	check := func(g Gate, want error) {
		t.Helper()
		if _, e := g.Build(r, req); e != want {
			t.Fatalf("got %v, want %v", e, want)
		}
	}
	in := g.Controls[key]
	c := Control{At: now, Until: now.Add(time.Second), Config: in.Config, USDPerBase: in.USDPerBase, USDPerQuote: in.USDPerQuote}
	if !c.Valid(in.Position.Key, now) || c.Valid(in.Position.Key, c.Until) {
		t.Fatal("freshness")
	}
	check(g, nil)
	bad := g
	bad.Books = nil
	check(bad, ErrUnavailable)
	bad = g
	bad.Capacity.Available = n("100")
	check(bad, ErrLimit)
	req.Quantity = ""
	check(bad, ErrLimit)
	req.Quantity = "1"
	bad = g
	bad.Controls = nil
	check(bad, ErrUnavailable)
	for _, change := range []func(*risk.Input){
		func(x *risk.Input) { x.Halted = true },
		func(x *risk.Input) { x.Config.Short.MaxQuantity = n("0.99") },
		func(x *risk.Input) { x.Config.Short.MaxUSD = n("99.99") },
		func(x *risk.Input) { x.OtherUSD = n("300.01") },
	} {
		x := in
		change(&x)
		g.Controls[key] = x
		check(g, ErrLimit)
	}
	g.Controls[key] = in
	ladder, e := g.Build(r, req)
	if e != nil {
		t.Fatal(e)
	}
	a, e := legs.Split(g.Plan, "BUY", ladder.Levels[0], n("1"))
	if e != nil {
		t.Fatal(e)
	}
	a.Anchor = legs.Bridge{Asset: "USDT", USD: n("-100")}
	g.Policy.LongUSD, g.Policy.ShortUSD = "100", "100"
	if e = g.Check(a); e != nil {
		t.Fatal(e)
	}
	g.NetUSD = n("-0.01")
	if e = g.Check(a); e != ErrLimit {
		t.Fatal(e)
	}
	g.NetUSD = n("0")
	g.At = g.Books[0].ValidUntil
	if e = g.Check(a); e != ErrUnavailable {
		t.Fatal(e)
	}
}

func TestTradingSpreadBound(t *testing.T) {
	g, _ := example(t)
	p := g.Policy
	p.GlobalBPS = "9990"
	check := func(valid bool) {
		t.Helper()
		if _, e := p.Rules(g.Plan.Key, 1); (e == nil) != valid {
			t.Fatal(p, e)
		}
	}
	check(true)
	delete(p.CustomerBPS, "A")
	check(false)
	p.PairBPS = "9989.999999999999999999"
	check(true)
	p.CustomerBPS["A"] = "9990"
	check(false)
	p.Routes[0].Disabled = true
	check(true)
}

func TestLadderConversion(t *testing.T) {
	g, _ := example(t)
	p := g.Policy
	ok := func() bool { return p.WithinSingle("BTC/USDT", n("100"), "500", "210", "USD", g.At) }
	p.Valuation.Into = "HKD"
	hkd := p.WithinSingle("BTC/USDT", n("100"), "500", "210", "HKD", g.At)
	p.Valuation.Into = "USD"
	if !ok() || hkd || p.WithinSingle("BTC/USDT", n("0"), "500", "210", "USD", g.At) || p.WithinSingle("BTC/USDT", n("100"), "500", "209.99", "USD", g.At) ||
		p.WithinSingle("BTC/USDT", n("100"), "501", "210", "USD", g.At) || p.WithinSingle("BTC/USDT", n("100"), "", "210", "USD", g.At) || p.WithinSingle("BTC/USD", n("100"), "500", "210", "USD", g.At) ||
		p.WithinSingle("BTC/USDT", n("100"), "500", "0", "USD", g.At) {
		t.Fatal("invalid price, buffer or limit")
	}
	p.Valuation.UntilUS = g.At.UnixMicro()
	if ok() {
		t.Fatal("expired conversion")
	}
	p.Valuation.UntilUS = g.At.Add(time.Hour).UnixMicro()
	for _, tiers := range [][]Tier{nil, {{"2", "0"}, {"2", "0"}}, {{"0.1", "0"}, {"0.2", "0"}, {"0.3", "0"}, {"0.4", "0"}, {"0.5", "0"}}} {
		p.Tiers = tiers
		if ok() {
			t.Fatal(tiers)
		}
	}
}

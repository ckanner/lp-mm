package postgres

import (
	"encoding/json"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

func validRouteBook(s board.Source) routeBook {
	b, _, def := marketExample()
	return routeBook{Route: checkup.Route{Venue: s.Venue, Pair: s.Instrument, Account: s.Account, Inventory: s.Inventory}, WithinDepth: true, Stock: map[string]string{"BTC": "1", "USDT": "100000"}, Source: s, UntilUS: nextHour, Revision: 1, Generation: b.Session, SequenceNo: b.Version,
		OpenedUS: orderUS - 100, CapturedUS: orderUS - 1, Definition: def,
		Levels: asJSON(storedLevels{Origin: b.Origin, Peg: &storedPeg{Bid: "1", Ask: "1", Sources: "kraken", At: orderUS - 1, Until: orderUS + 1000000, Version: 1}, Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)})}
}

// The tier and limit samples assume a dollar price of 100 for the base.
func pricedRouteBook(s board.Source) routeBook {
	c := validRouteBook(s)
	c.Levels = asJSON(storedLevels{Origin: "kraken", Peg: &storedPeg{Bid: "1", Ask: "1", Sources: "kraken", At: orderUS - 1, Until: orderUS + 1000000, Version: 1}, Bids: []priceLevel{{"99", "2"}}, Asks: []priceLevel{{"100", "1"}}})
	return c
}

func TestBoardBookValidity(t *testing.T) {
	b, _ := frameFixture(t)
	r := b.Current.Routes[0]
	good := validRouteBook(b.Profile.Sources[0])
	if live, bad := good.inspect(orderUS); !live || bad {
		t.Fatal("healthy route unavailable")
	}
	for reason, change := range map[string]func(*routeBook){
		"stock":         func(v *routeBook) { v.Stock = nil },
		"head":          func(v *routeBook) { v.Revision = 0 },
		"session":       func(v *routeBook) { v.Generation = 0 },
		"sequence":      func(v *routeBook) { v.SequenceNo = 0 },
		"opened":        func(v *routeBook) { v.OpenedUS = 0 },
		"future":        func(v *routeBook) { v.CapturedUS = orderUS + 1 },
		"deadline":      func(v *routeBook) { v.UntilUS = orderUS },
		"specification": func(v *routeBook) { v.Source.SpecUS++ },
		"venue":         func(v *routeBook) { v.Source.Venue = "other" },
		"instrument":    func(v *routeBook) { v.Source.Instrument = "ETH/USDT" },
		"account":       func(v *routeBook) { v.Route.Account = "other" },
		"inventory":     func(v *routeBook) { v.Route.Inventory = "other" },
		"customer":      func(v *routeBook) { v.Route.Disabled = true },
		"disabled":      func(v *routeBook) { v.Source.Enabled = "false" },
		"feed":          func(v *routeBook) { v.Definition = asJSON("invalid") },
		"extra": func(v *routeBook) {
			v.Levels = json.RawMessage(`{"Origin":"kraken","Bids":[{"Price":"1","Quantity":"1"}],"Asks":[{"Price":"2","Quantity":"1"}],"extra":{}}`)
		},
	} {
		bad := good
		change(&bad)
		if live, _ := bad.inspect(orderUS); live {
			t.Errorf("accepted %s", reason)
		}
	}

	for _, tc := range []struct {
		asset, free string
		want        bool
	}{
		{"BTC", "0.000000000000000001", true}, {"USDT", "0.000000000000000001", false},
		// Ask 2 becomes 2.002 after fees. Two quote units of 10^-18
		// cannot pay for one base unit afterwards, while three can.
		{"USDT", "0.000000000000000002", false}, {"USDT", "0.000000000000000003", true},
		{"BTC", "", false}, {"USDT", "1", true}, {"USDT", "-1", false}, {"ETH", "100", false},
	} {
		one := good
		one.Stock = map[string]string{tc.asset: tc.free}
		if live, bad := one.inspect(orderUS); live != tc.want || bad {
			t.Fatalf("unexpected capped depth for %v: live=%t bad=%t", tc, live, bad)
		}
	}

	fx := good
	fx.Stock = nil
	fx.Route.Pair, fx.Source.Instrument = "EUR/USD", "EUR/USD"
	fx.Source.FeeBasis, fx.Source.FeeRate, fx.Source.FeePerBase = "PER_BASE", "0", "0.01"
	fx.Source.Collateral = "margin"
	if live, bad := fx.inspect(orderUS); !live || bad {
		t.Fatal("FX route incorrectly required spot inventory")
	}

	// QUOTE preserves received quantity. RECEIVED may lose the last unit.
	tiny := good
	tiny.Levels = json.RawMessage(`{"Origin":"kraken","Bids":[{"Price":"69990","Quantity":"1"}],"Asks":[{"Price":"70000","Quantity":"1"},{"Price":"70001","Quantity":"0.000000000000000001"}]}`)
	if live, bad := tiny.inspect(orderUS); !live || bad {
		t.Fatal("quote-currency fee rejected a valid size")
	}
	tiny.Source.FeeBasis = "RECEIVED"
	if live, bad := tiny.inspect(orderUS); live || bad {
		t.Fatal("zero net size")
	}

	raw := asJSON(good)
	other := r
	other.Venue = "unrelated"
	for _, bad := range []json.RawMessage{asJSON("invalid"), asJSON(nil), asJSON(tiny)} {
		routes := []checkup.Source{other, r}
		checkRouteBooks(routes, []json.RawMessage{raw, bad}, orderUS)
		if routes[0].Available || !routes[1].Available {
			t.Fatal("corrupt evidence escaped its route")
		}
	}
	routes := []checkup.Source{r, r, r}
	routes[0].Available = false
	routes[1].Enabled = false
	routes[2].FeeRate = "0"
	checkRouteBooks(routes, []json.RawMessage{raw}, orderUS)
	if routes[0].Available || routes[1].Available || routes[2].Available {
		t.Fatal("suspended or mismatched route reactivated")
	}
	routes = []checkup.Source{r}
	checkRouteBooks(routes, nil, orderUS)
	if routes[0].Available {
		t.Fatal("missing evidence")
	}
}

func TestBoardBookDiagnostics(t *testing.T) {
	b, _ := frameFixture(t)
	good := validRouteBook(b.Profile.Sources[0])
	r := b.Current.Routes[0]
	bad := good
	bad.Levels = asJSON(storedLevels{})
	route := checkup.Route{Venue: r.Venue, Pair: r.Instrument, Account: good.Source.Account, Inventory: good.Source.Inventory}
	test := func(book routeBook, want bool) {
		t.Helper()
		routes := []checkup.Source{r}
		invalid := checkRouteBooks(routes, []json.RawMessage{asJSON(book)}, orderUS)
		if routes[0].Available || invalid.Rejects(route, true) != want {
			t.Fatalf("invalid=%v want=%v", invalid, want)
		}
	}
	test(bad, true)
	// The inventory lock happens before decoding. The board source gate,
	// including its schedule and enabled switch, is checked afterwards.
	bad.Stock = nil
	test(bad, false)
	bad.Stock = map[string]string{"USDT": ""}
	bad.Source.Enabled = "false"
	test(bad, true)
	stale := good
	stale.CapturedUS = orderUS + 1
	test(stale, false)
	limited := good
	limited.WithinDepth = false
	test(limited, false)

	p := orderFixture(t).policy
	entry := b.one("PAIR_BPS", "client", r.Instrument)
	extra := p.Routes[0]
	extra.Venue = "other"
	p.Routes = append(p.Routes, extra)
	route.Venue = extra.Venue
	b.invalidBooks = checkup.BookFailures{{Route: route, Stock: true}}
	check := func(invalid bool) {
		t.Helper()
		entry.Policy = asJSON(p)
		pair, err := b.pair(entry)
		if err != nil || pair.Blocked != invalid || pair.BookInvalid != invalid || !pair.Quoting || len(pair.Legs) != 1 {
			t.Fatalf("mixed pair %v, %v", pair, err)
		}
		leg := pair.Legs[0]
		if leg.Blocked != invalid || leg.BookInvalid != invalid || len(leg.Venues) != 1 || leg.Venues[0] != r.Venue {
			t.Fatal("healthy venue lost or damage hidden", leg)
		}
	}
	check(true)
	p.Routes[1].Disabled = true
	check(false)
	p.Routes[1].Disabled = false
	p.Routes[1].Account = "different"
	check(false)
	p.Routes[1] = extra
	p.Routes[1].Pair = "ETH/USDT"
	b.invalidBooks[0].Route.Pair = "ETH/USDT"
	check(false)
}

func TestBoardSpreadSelection(t *testing.T) {
	b, _ := frameFixture(t)
	fixture := orderFixture(t)
	entry := b.one("PAIR_BPS", "client", fixture.source.Pair)
	p := fixture.policy
	p.GlobalBPS, p.PairBPS = "", ""
	p.CustomerBPS = map[string]string{"other": "10"}
	check := func(blocked bool) {
		t.Helper()
		entry.Policy = asJSON(p)
		pair, err := b.pair(entry)
		if err != nil || pair.Blocked != blocked || pair.BookInvalid || !pair.Quoting {
			t.Fatalf("wrong spread decision: %+v, %v", pair, err)
		}
	}
	check(true)
	p.CustomerBPS[fixture.source.Venue] = "0"
	check(false)

	var product catalog.Product
	if err := json.Unmarshal(b.Resources[0].Policy, &product); err != nil {
		t.Fatal(err)
	}
	product.FX, product.Spot = product.Spot, ""
	b.Resources[0].Policy = asJSON(product)
	check(false)
	product.FX = ""
	b.Resources[0].Policy = asJSON(product)
	check(true)
	p.GlobalBPS = "0"
	check(false)
}

func TestQuotePrices(t *testing.T) {
	frame, _ := frameFixture(t)
	p := frame.Profile.Sources[0]
	at := func(ask, peg string, until int64) json.RawMessage {
		c := pricedRouteBook(p)
		c.Levels = asJSON(storedLevels{Origin: "kraken", Peg: &storedPeg{Bid: "1", Ask: peg, Sources: "kraken", At: orderUS - 1, Until: until, Version: 1}, Bids: []priceLevel{{"99", "2"}}, Asks: []priceLevel{{ask, "1"}}})
		return asJSON(c)
	}
	none := pricedRouteBook(p)
	none.Levels = json.RawMessage(`{"Origin":"kraken"}`)
	got := quotePrices([]json.RawMessage{at("101", "1.01", orderUS+1), at("100", "1.02", orderUS+1), at("900", "1.5", orderUS), json.RawMessage("[]"), asJSON(none)}, orderUS)
	if len(got) != 2 || got["BTC"].String() != "102.01" || got["USDT"].String() != "1.02" {
		t.Fatal("a cheaper, expired or unreadable source set the limit price", got)
	}
	if got = quotePrices([]json.RawMessage{at("900", "1.5", orderUS)}, orderUS); len(got) != 0 {
		t.Fatal("expired range priced an asset", got)
	}
}

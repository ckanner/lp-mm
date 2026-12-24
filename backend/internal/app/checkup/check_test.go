package checkup

import (
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"slices"
	"testing"
	"time"
)

func data() Input {
	at := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	return Input{AsOf: at, Snapshot: Snapshot{
		Entity: "issuer", SettingsRevision: "rev-A",
		Profile: Profile{
			Venues:     []Venue{{"spot", true, "0"}, {"fx", true, "0.001"}},
			Routes:     []Source{{"spot", "BTC/USDT", true, true, at.Add(-24 * time.Hour).Format(time.RFC3339), ""}, {"fx", "EUR/USD", true, true, at.Format(time.RFC3339), ""}},
			Limits:     []Limit{{"BTC/USDT", true, "0", "1", "1", "1"}, {"EUR/USD", true, "0", "0", "2", "3"}},
			AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01",
		},
		ApprovedAnchor: AnchorTerms{Rate: "1", Lower: "0.99", Upper: "1.01", BankCurrencies: []string{"EUR"}},
		Products:       []Product{{Party: "client", Pair: "BTC/EUR", Spot: "BTC/USDT", FX: "EUR/USD", Settlement: "USDT", Rate: "1", Lower: "0.99", Upper: "1.01", Revision: 1, Enabled: true, PermitAnchor: true}},
		Policies:       []Policy{{Party: "client", Subject: "customer", Pair: "BTC/EUR", PairBPS: "0", Revision: 1, CustomerBPS: map[string]string{}, Routes: []Route{{"spot", "BTC/USDT", "spotacct", "inventory", false}, {"fx", "EUR/USD", "fxacct", "position", false}}}},
		Customers:      []Customer{{"client", "100", 1, true}},
		Externals: []External{
			{"bank", "BANK", "wire", "bankacct", true, 1, []Binding{{"BANK", "BANK", "wire", "bankacct", "EUR", "bank", true, 1}}},
			{"venue", "CEX", "spot", "spotacct", true, 1, []Binding{{"VENUE", "VENUE", "spot", "spotacct", "BTC", "inventory", true, 1}, {"VENUE", "VENUE", "spot", "spotacct", "USDT", "inventory", true, 1}}},
			{"broker", "BROKER", "fx", "fxacct", true, 1, []Binding{{"BROKER_POSITION", "BROKER", "fx", "fxacct.position", "EUR", "position", true, 1}, {"BROKER_POSITION", "BROKER", "fx", "fxacct.position", "USD", "position", true, 1}, {"BROKER_MARGIN", "BROKER", "fx", "fxacct.margin", "EUR", "margin", true, 1}, {"BROKER_MARGIN", "BROKER", "fx", "fxacct.margin", "USD", "margin", true, 1}}},
		},
		Fiats: []Fiat{{"EUR", 1, true}},
	}}
}

func evaluate(t *testing.T, in Input) Report {
	t.Helper()
	r, e := Evaluate(in)
	if e != nil || r.Complete != (r.Red == 0) || r.Red+r.Yellow != len(r.Items) {
		t.Fatal(r, e)
	}
	return r
}

func TestSeverityAndGuides(t *testing.T) {
	first := evaluate(t, data())
	if !first.Complete || len(first.Items) != 0 || len(first.Guides) != 5 {
		t.Fatal(first)
	}
	for n, id := range []string{"VENUE", "BANK", "FIAT", "PAIR", "CUSTOMER"} {
		g := first.Guides[n]
		if g.ID != id || g.Steps[0].Section != "dictionaries" || g.Steps[1].Section != "externals" || g.Steps[len(g.Steps)-2].Section != "checkup" || g.Steps[len(g.Steps)-1].Section != "settings" {
			t.Fatal(g)
		}
	}
	for i, tc := range []struct {
		code   string
		change func(*Input)
	}{
		{"NO_ROUTE", func(x *Input) { x.Profile.Routes[1].Available = false }},
		{"MISSING_SPREAD", func(x *Input) { x.Policies[0].PairBPS = "" }},
		{"POSITION_LIMIT", func(x *Input) { x.Profile.Limits[0].ShortLimit = "0.999999999999999999" }},
		{"ACCOUNT_BINDING", func(x *Input) {
			x.Externals = append(x.Externals, External{ID: "orphan", Kind: "BANK", Provider: "wire", Alias: "new", Enabled: true, Revision: 1})
		}},
		{"FIAT_BANK", func(x *Input) { x.Externals = x.Externals[1:] }},
		{"VENUE_FEE", func(x *Input) { x.Profile.Venues[0].FeeRate = "" }},
		{"ANCHOR_RATE", func(x *Input) { x.Profile.AnchorRate = "" }},
		{"CUSTOMER_LIMIT", func(x *Input) { x.Customers[0].Limit = "" }},
		{"NO_RECIPIENT", func(x *Input) { x.Customers[0].Recipient = false }},
		{"POSITION_BAND", func(x *Input) { x.Profile.Limits[1].LongBand = "" }},
		{"STALE_SPEC", func(x *Input) { x.AsOf = x.AsOf.Add(time.Microsecond) }},
		{"DEPEG_THRESHOLD", func(x *Input) { x.Profile.DepegUpper = "" }},
	} {
		t.Run(tc.code, func(t *testing.T) {
			x := data()
			tc.change(&x)
			r := evaluate(t, x)
			if len(r.Items) != 1 || r.Items[0].Code != tc.code || r.Complete != (i >= 7) || r.Red == 1 != (i < 7) || r.Yellow == 1 != (i >= 7) {
				t.Fatalf("%+v", r)
			}
			item := r.Items[0]
			if item.Revision != r.Revision || item.AsOf != r.AsOf || item.ID == "" || item.Description == "" || item.Section == "" {
				t.Fatal(item)
			}
			x.SettingsRevision = "rev-B"
			again := evaluate(t, x)
			if again.Revision == r.Revision || again.Items[0].ID != item.ID {
				t.Fatal("unstable diagnosis")
			}
		})
	}
}

func TestSettingsAuthorizationAndBindings(t *testing.T) {
	for _, change := range []func(*Input){
		func(x *Input) { x.Entity = "" },
		func(x *Input) { x.Profile.Venues = append(x.Profile.Venues, x.Profile.Venues[0]) },
		func(x *Input) { x.Profile.Routes[0].Instrument = "BTC" },
		func(x *Input) { x.Profile.Limits = append(x.Profile.Limits, x.Profile.Limits[0]) },
		func(x *Input) { x.Externals = append(x.Externals, x.Externals[1]) },
	} {
		x := data()
		change(&x)
		if _, e := Evaluate(x); e == nil {
			t.Fatal("ambiguous snapshot accepted")
		}
	}
	for _, change := range []func(*Input){
		func(x *Input) { x.Profile = Profile{} },
		func(x *Input) { x.SettingsRevision = "" },
		func(x *Input) { x.Products[0].Enabled = false },
		func(x *Input) { x.Products[0].Rate = "0.9" },
		func(x *Input) { x.Products[0].FX = "" }, func(x *Input) { x.Products[0].Spot = "" },
		func(x *Input) { x.Profile.Limits[0].LongBand = "-1" },
		func(x *Input) { x.Profile.Limits[0].Enabled = false },
		func(x *Input) { x.Profile.Limits = x.Profile.Limits[1:] },
		func(x *Input) { x.Profile.Venues[0].FeeRate = "1" },
		func(x *Input) { x.Profile.Venues[0].Enabled = false },
		func(x *Input) { x.Profile.Venues = append(x.Profile.Venues, Venue{Venue: "unknown", Enabled: true}) },
		func(x *Input) { x.Profile.Routes[0].Enabled = false },
		func(x *Input) { x.Policies = nil },
		func(x *Input) { x.Policies[0].Routes[0].Account = "wrong" },
		func(x *Input) { x.Policies[0].PairBPS = "10000" },
		func(x *Input) { x.Policies[0].PairBPS = ""; x.Policies[0].CustomerBPS["other"] = "0" },
		func(x *Input) { x.Policies[0].Routes[0].Disabled = true },
		func(x *Input) { x.Externals[1].Accounts[0].Owner = "other" },
		func(x *Input) { x.Externals[1].Accounts[0].Role = "BANK" },
		func(x *Input) { x.Externals[1].Accounts = x.Externals[1].Accounts[1:] },
		func(x *Input) { x.Externals[0].Accounts[0].Category = "VENUE" },
		func(x *Input) { x.Externals[2].Accounts[0].Category = "MARGIN" },
		func(x *Input) { x.Externals[2].Accounts[1].Subaccount = "fxacct.margin" },
		func(x *Input) { x.Externals[2].Accounts = x.Externals[2].Accounts[1:] },
		func(x *Input) { x.Externals[2].Accounts = x.Externals[2].Accounts[:3] },
		func(x *Input) { x.Externals[2].Accounts = append(x.Externals[2].Accounts, x.Externals[2].Accounts[0]) },
		func(x *Input) { x.Externals[2].Kind = "MARGIN" },
	} {
		x := data()
		change(&x)
		r := evaluate(t, x)
		if r.Complete || r.Red == 0 {
			t.Fatal("unsafe green", r)
		}
	}
	if !fxMatches("JPY", "USDT", "USD/JPY") || !fxMatches("USD", "USDT", "") || fxMatches("UNKNOWN", "USDT", "EUR/USD") {
		t.Fatal("invalid FX direction")
	}
}

func TestFallbackAndTime(t *testing.T) {
	x := data()
	p := &x.Policies[0]
	p.PairBPS = ""
	p.GlobalBPS = "0"
	if !evaluate(t, x).Complete {
		t.Fatal("global zero missing")
	}
	p.GlobalBPS = ""
	p.CustomerBPS["spot"] = "0"
	x.Profile.Venues[0].FeeRate = ""
	x.Profile.Routes[0].FeeRate = "0"
	x.Profile.Limits = append(x.Profile.Limits, Limit{"ETH/USDT", true, "0", "0", "2", "2"})
	if !evaluate(t, x).Complete {
		t.Fatal("explicit zero missing")
	}
	x.Profile.Routes[0].SpecAt = "invalid"
	x.Profile.Routes[1].SpecAt = x.AsOf.Add(time.Microsecond).Format(time.RFC3339Nano)
	r := evaluate(t, x)
	if r.Yellow != 2 || !r.Complete || r.Items[0].ID == r.Items[1].ID {
		t.Fatal(r)
	}
	slices.Reverse(x.Profile.Routes)
	if evaluate(t, x).Items[0].ID != r.Items[0].ID {
		t.Fatal("unstable order")
	}
	x.Products[0].Spot = ""
	x.Products[0].Pair = "USDT/EUR"
	p.Pair = x.Products[0].Pair
	p.CustomerBPS["fx"] = "10"
	if !evaluate(t, x).Complete {
		t.Fatal("FX-only source failed")
	}
}

func TestDeduplicateAccountWarnings(t *testing.T) {
	in := data()
	in.Policies[0].Routes[0].Account = "another"
	second := in.Policies[0]
	second.Subject = "subject2"
	in.Policies = append(in.Policies, second)
	r := evaluate(t, in)
	binding, route := 0, 0
	for _, v := range r.Items {
		if v.Code == "ACCOUNT_BINDING" {
			binding++
		}
		if v.Code == "NO_ROUTE" {
			route++
		}
	}
	if binding != 1 || route != 2 {
		t.Fatal("account and policy scopes collapsed")
	}
}

func TestConfigurationRefresh(t *testing.T) {
	x := data()
	x.Profile.Venues[1].FeeRate = ""
	first := evaluate(t, x)
	x.AsOf = x.AsOf.Add(-time.Second)
	x.Profile.Routes[1].SpecAt = x.AsOf.Format(time.RFC3339)
	refreshed := evaluate(t, x)
	if refreshed.Revision == first.Revision || refreshed.Items[0].ID != first.Items[0].ID {
		t.Fatal("diagnostics not comparable")
	}
	x.RegistryRevision++
	if evaluate(t, x).Revision == refreshed.Revision {
		t.Fatal("registry revision ignored")
	}
	x.Profile.Venues[1].FeeRate = "0"
	x.Profile.Routes[1].SpecAt = x.AsOf.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	same := evaluate(t, x)
	x.AsOf = x.AsOf.Add(time.Microsecond)
	later := evaluate(t, x)
	if same.Revision != later.Revision || same.AsOf == later.AsOf || same.Yellow != 0 || later.Yellow != 1 {
		t.Fatal("timestamp and config versions conflated")
	}
	x.Profile.Limits[1].ShortBand = "0"
	x.Profile.Limits[1].ShortLimit = "0"
	if evaluate(t, x).Complete {
		t.Fatal("zero maximum")
	}
}

func TestInspectionQuoteTerms(t *testing.T) {
	in := data()
	in.Profile.Buffers = map[string]string{"BTC/EUR": "500"}
	in.Currency, in.Single = "USD", "100"
	p := &in.Policies[0]
	p.Valuation = capacity.Valuation{From: "EUR", Into: "USD", Rate: "1", Revision: 1, FromUS: 1, UntilUS: in.AsOf.Add(time.Second).UnixMicro()}
	p.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "10"}}
	if result := evaluate(t, in); result.Red != 1 || result.Items[0].Code != "TIER_LIMIT" {
		t.Fatal(result)
	}
	price, _ := amount.Parse("100", 0)
	in.Prices = map[string]amount.Decimal{"BTC": price}
	if result := evaluate(t, in); result.Red != 1 || result.Items[0].Code != "TIER_LIMIT" {
		t.Fatal("left out the buffer", result)
	}
	in.Single = "105"
	p.GlobalBPS = "9990"
	if result := evaluate(t, in); !result.Complete {
		t.Fatal("overridden default", result)
	}
	p.PairBPS = ""
	if result := evaluate(t, in); result.Red != 1 || result.Items[0].Code != "MISSING_SPREAD" {
		t.Fatal("unusable deep tier", result)
	}
	p.CustomerBPS["spot"] = "9989.999999999999999999"
	if result := evaluate(t, in); !result.Complete {
		t.Fatal("venue override", result)
	}
	in.AsOf = in.AsOf.Add(time.Second)
	if result := evaluate(t, in); result.Complete || result.Items[0].Code != "TIER_LIMIT" {
		t.Fatal("expired conversion", result)
	}
}

func TestInspectionInvalidBooks(t *testing.T) {
	in := data()
	current := in.Policies[0].Routes[0]
	in.Profile.Routes[0].Available = false
	missing := evaluate(t, in)
	in.InvalidBooks = BookFailures{{Route: current, Stock: true}}
	damaged := evaluate(t, in)
	if damaged.Revision == missing.Revision || damaged.Complete || damaged.Red != 2 || damaged.Items[0].Code != "BOOK_INVALID" || damaged.Items[1].Code != "NO_ROUTE" {
		t.Fatal("unavailable and invalid must remain distinct", damaged)
	}
	loc := Location{Party: "client", Subject: "customer", Pair: "BTC/EUR", Instrument: current.Pair, Venue: current.Venue, Section: "pairs"}
	if damaged.Items[0].Location != loc || damaged.Items[0].Severity != "RED" {
		t.Fatal("wrong diagnostic", damaged.Items[0])
	}
	// Same public market with a different ledger or account may not reach
	// the decoder. Never attribute its failure to this customer's route.
	for _, f := range []func(*Route){
		func(r *Route) { r.Account = "other" }, func(r *Route) { r.Inventory = "other" },
		func(r *Route) { r.Pair = "ETH/USDT" }, func(r *Route) { r.Venue = "unused" },
	} {
		other := current
		f(&other)
		in.InvalidBooks = BookFailures{{Route: other, Stock: true}}
		if report := evaluate(t, in); report.Red != 1 || report.Items[0].Code != "NO_ROUTE" {
			t.Fatal("wrong route implicated", report)
		}
	}
	in.InvalidBooks = BookFailures{{Route: current, Stock: true}}
	in.InvalidBooks[0].Stock = false
	if in.InvalidBooks.Rejects(current, true) || !in.InvalidBooks.Rejects(current, false) {
		t.Fatal("only spot requires stock before decoding a feed")
	}
	in.InvalidBooks[0].Stock = true
	in.Policies[0].Routes[0].Disabled = true
	if report := evaluate(t, in); report.Red != 1 || report.Items[0].Code != "NO_ROUTE" {
		t.Fatal("disabled customer route implicated", report)
	}
}

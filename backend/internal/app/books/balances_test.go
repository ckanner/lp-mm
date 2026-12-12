package books

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
)

func viewFixture() View {
	// Spring-forward day in New York: a full business date despite 23 hours.
	at := time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC).UnixMicro()
	c := Customer{Party: "client", Currency: "EUR", Net: "32", OpenIn: "41", OpenOut: "9", Unapplied: "0",
		Oldest: time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC).UnixMicro(), Claims: []Claim{{"1", "1", "3"}, {"1", "2", "3"}}}
	rule := capacity.Policy{Mode: capacity.Credit, Currency: "USD", Absolute: "200", Near: "180", CreditLine: "100", FromUS: 1, UntilUS: at + 1}
	return View{AtUS: at, Zone: "America/New_York", Customers: []Customer{c}, Rules: map[string]Plan{"client": {Policy: rule, Used: "2"}},
		Rows: []Balance{{Kind: "ACCOUNT", LedgerKey: "asset", Category: "VENUE", Currency: "BTC", Amount: "0"},
			{Kind: "BROKER", LedgerKey: "position", Category: "BROKER", Currency: "JPY", Amount: "-100"},
			{Kind: "FEE", Category: "FEE", Currency: "USDT", Amount: "-0.00004", Day: "2026-03-08"}}}
}
func TestBalanceBusinessDaysAndPreview(t *testing.T) {
	v := viewFixture()
	rows, e := v.Project()
	if e != nil || len(rows) != 4 {
		t.Fatal(rows, e)
	}
	x := rows[0]
	if x.Kind != "CUSTOMER" || x.Amount != "32" || *x.AgeDays != "1" || *x.OldestAt != "2026-03-08T05:00:00.000Z" ||
		*x.UtilizationPct != "2" || *x.Limit != "100" || *x.Used != "2" || *x.ShadowRelease != "0.99" || x.ShadowState != "PREVIEW" ||
		rows[1].ShadowState != "NONE" || rows[2].Amount != "-100" || rows[3].Amount != "-0.00004" {
		t.Fatal(x, rows)
	}
	if v.Rules["client"].Used != "2" {
		t.Fatal("preview mutated exposure")
	}
	if result, e := shadow([]Claim{{"1200", "2", "3"}, {"1", "1", "3"}}, 0); e != nil || result != "800" {
		t.Fatal(result, e)
	}
}
func TestConservativePreview(t *testing.T) {
	for _, test := range []struct {
		state  string
		mutate func(c *Customer, p *Plan)
	}{
		{"UNAVAILABLE", func(c *Customer, p *Plan) { *p = Plan{} }},
		{"UNAVAILABLE", func(c *Customer, p *Plan) { p.Policy.UntilUS-- }},
		{"UNAVAILABLE", func(c *Customer, p *Plan) { p.Policy.Frozen = true }},
		{"UNAVAILABLE", func(c *Customer, p *Plan) { c.Disputed = true }},
		{"UNALLOCATED", func(c *Customer, p *Plan) { c.Unapplied = "-12" }},
		{"UNALLOCATED", func(c *Customer, p *Plan) { c.Pending = true }},
		{"NONE", func(c *Customer, p *Plan) { c.Claims = nil; c.OpenIn, c.OpenOut, c.Oldest = "0", "0", 0 }},
		{"DEPOSIT", func(c *Customer, p *Plan) {
			p.Policy.Mode, p.Policy.CreditLine, p.Policy.Rating, p.Policy.Multiplier = capacity.Deposit, "", "A", "2"
			p.Policy.Conversions = map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}
		}},
	} {
		v := viewFixture()
		p := v.Rules["client"]
		test.mutate(&v.Customers[0], &p)
		v.Rules["client"] = p
		rows, err := v.Project()
		if err != nil || rows[0].ShadowState != test.state || rows[0].ShadowRelease != nil {
			t.Fatal(test.state, rows, err)
		}
		if test.state == "DEPOSIT" && (*rows[0].Limit != "0" || rows[0].UtilizationPct != nil) {
			t.Fatal("invented percentage")
		}
		if p.Policy.Currency == "" && (rows[0].Limit != nil || rows[0].Used != nil) {
			t.Fatal("invented credit")
		}
	}
}
func TestRejectInvalidAggregates(t *testing.T) {
	for _, mutate := range []func(*View){
		func(v *View) { v.Zone = "unknown" }, func(v *View) { v.Customers[0].OpenOut = "-3" },
		func(v *View) { v.Customers[0].Oldest = 0 }, func(v *View) { v.Customers[0].Oldest = v.AtUS + 1 },
		func(v *View) { v.Customers[0].Claims[0].Received = "4" }, func(v *View) { v.Customers[0].Claims[0].Due = "0" },
		func(v *View) { p := v.Rules["client"]; p.Used = "NaN"; v.Rules["client"] = p },
		func(v *View) { v.Rows[0].Amount = "5e-5" }, func(v *View) { v.Rows[1].Category = "MARGIN" }, func(v *View) { v.Rows[0].Category = "INVALID" },
	} {
		v := viewFixture()
		mutate(&v)
		if rows, err := v.Project(); err != ErrRecord || rows != nil {
			t.Fatal(rows, err)
		}
	}
}

package policyboard

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func setupFixture() PairSetup {
	p := catalog.Product{Enabled: true, PrecisionSet: true, Spot: pair, QuantityScale: 4, PriceScale: 2, AmountScale: 2,
		Hours: catalog.Calendar{Always: true}, Settlement: catalog.Stable{Approved: true, SettlementApproved: true, PermitAnchor: true,
			Asset: "USDT", Source: "observed", Rate: "1", Lower: "0.99", Upper: "1.01", HoldingLimit: "20000"}}
	v := orders.Policy{ClientAccount: "client-settle", TradingAccount: "firm", TTL: time.Second, SettleWithin: time.Hour,
		GlobalBPS: "8", CustomerBPS: map[string]string{"alpha": "7"}, LongUSD: "500", ShortUSD: "600",
		Tiers:     []orders.Tier{{Through: "0.2", ExtraBPS: "1"}},
		Routes:    []orders.Route{{Venue: "alpha", Pair: pair, Account: "demo", Inventory: "inventory"}},
		Valuation: capacity.Valuation{From: "USD", Into: "USD", Rate: "1", Revision: 1, FromUS: cut, UntilUS: cut + 100}}
	return PairSetup{ID: "standard", Party: "client", Pair: "BTC/USD", Currency: "USD", BankID: "bank", BankKey: "wire", Product: p, Policies: []SetupPolicy{{"client", v}}}
}

func TestApprovedSetupBoundaries(t *testing.T) {
	x, r := setupFixture(), sample()
	if !x.ValidFor(r, cut) || x.ValidFor(r, cut-1) || x.ValidFor(r, cut+100) {
		t.Fatal("valuation validity")
	}
	for i, edit := range []func(*PairSetup, *Runtime){
		func(x *PairSetup, _ *Runtime) { x.ID = "UNCONFIGURED" },
		func(x *PairSetup, _ *Runtime) { x.ID = "client.1:HK" },
		func(x *PairSetup, _ *Runtime) { x.Currency = "HKD" },
		func(x *PairSetup, _ *Runtime) { x.Policies = nil },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Subject = "dealer" },
		func(x *PairSetup, _ *Runtime) { x.Policies = append(x.Policies, x.Policies[0]) },
		func(x *PairSetup, _ *Runtime) { x.Product.Settlement.Approved = false },
		func(x *PairSetup, _ *Runtime) { x.Product.Settlement.PermitAnchor = false },
		func(x *PairSetup, _ *Runtime) { x.Product.Settlement.Upper = "1.02" },
		func(x *PairSetup, _ *Runtime) { x.Product.FX = "USD/JPY" },
		func(x *PairSetup, _ *Runtime) { x.Product.AmountScale = 0 },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.LongUSD = "0" },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.Valuation.From = "EUR" },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.Tiers[0].Through = "0.20001" },
		func(x *PairSetup, _ *Runtime) {
			x.Policies[0].Policy.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "0"}, {Through: "2", ExtraBPS: "0"}, {Through: "3", ExtraBPS: "0"}, {Through: "4", ExtraBPS: "0"}, {Through: "5", ExtraBPS: "0"}}
		},
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.Routes = nil },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.Routes[0].Disabled = true },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.Routes[0].Inventory = "other" },
		func(x *PairSetup, _ *Runtime) { x.Policies[0].Policy.CustomerBPS["other"] = "5" },
		func(_ *PairSetup, r *Runtime) { r.Limits = nil },
		func(_ *PairSetup, r *Runtime) { r.UntilUS = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro() },
	} {
		v, b := setupFixture(), sample()
		edit(&v, &b)
		if v.ValidFor(b, cut) {
			t.Fatalf("accepted invalid setup case %d", i)
		}
	}
	// A direct stable/USD anchor has no exchange leg or venue override.
	x.Pair, x.Product.Spot = "USDT/USD", ""
	p := &x.Policies[0].Policy
	p.Routes, p.CustomerBPS = nil, nil
	if !x.ValidFor(r, cut) {
		t.Fatal("supported direct anchor")
	}
	p.GlobalBPS = "9999"
	if x.ValidFor(r, cut) {
		t.Fatal("unpriceable direct anchor")
	}
}

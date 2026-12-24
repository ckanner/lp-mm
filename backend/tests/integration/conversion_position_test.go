//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// A stable coin held against the dollar belongs to the conversion workflow.
// It counts at its observed price, no hedger picks it up, and the institutions
// keep trading. Only without that price do the quotes stop.
func TestConversionPosition(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	extendSchema(t, d, "00025_fix_execution") // The view also lists broker orders.
	ctx := t.Context()
	coin := risk.Key{Entity: s.Entity, Instrument: market.StableDollar}
	apply(ctx, d.a, riskPost(riskFill(t, coin, 1, "-5000", "1.001", 0))).check(t, nil, false)
	store := postgres.New(d.a)
	wakes, err := store.DueRisk(ctx, s.Entity, orderClock(t, d).Add(time.Hour), postgres.RiskWake{}, 2)
	requireOK(t, err)
	expect(t, d.b, "(SELECT wake_us>0 AND net=-5000 FROM positions WHERE instrument='USDT/USD')")
	if len(wakes) != 0 {
		t.Fatal("an automatic hedger would pick up the conversion", wakes)
	}

	view := func() ops.Risk {
		t.Helper()
		var r ops.Risk
		requireOK(t, store.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			r, err = f.TraderRisk(ctx, ops.Operator{Entity: s.Entity, Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1})
			return err
		}))
		return r
	}
	find := func(r ops.Risk) ops.Position {
		t.Helper()
		for _, p := range r.Positions {
			if p.Pair == market.StableDollar {
				return p
			}
		}
		t.Fatal("conversion position hidden", r)
		return ops.Position{}
	}
	// The fixture book carries a range of exactly one dollar.
	if p := find(view()); p.Net != "-5000" || p.Unrealized == nil || *p.Unrealized != "5" || p.Sendable == nil || *p.Sendable != "0" {
		t.Fatal("wrong valuation of the coin", p)
	}

	req := orders.Request{Pair: "BTC/USDT", Side: "BUY", Quantity: "0.1"}
	coinPrice := s.Observations["USDT"]
	coinPrice.Price, coinPrice.High = units(t, "0.999"), units(t, "1.0005")
	s.Observations["USDT"] = coinPrice
	q := orderQuote(t, d, s, req, nil)
	apply(ctx, d.a, executeOrder(s, orders.Intent{ClientOrderID: "beside-coin", QuoteID: q.QuoteID, Quantity: "0.1", SeenPrice: q.Levels[1].Price}, new(orders.Receipt))).check(t, nil, false)
	// 5000 short at the 1.0005 ask joins the gross of the new position.
	expect(t, d.b, "(SELECT detail->>'other_usd'='5002.5' AND detail #>> '{portfolio,USDT/USD,USDPerBase}'='1.0005' FROM risk_actions WHERE instrument='BTC/USDT' ORDER BY id DESC LIMIT 1)")

	for name, spoil := range map[string]func(*catalog.Observation){
		"expired": func(o *catalog.Observation) { o.Until = orderClock(t, d) },
		"missing": func(o *catalog.Observation) { *o = catalog.Observation{} },
	} {
		o := coinPrice
		spoil(&o)
		s.Observations["USDT"] = o
		if q := orderQuote(t, d, s, req, orders.ErrUnavailable); q.QuoteID != "" {
			t.Fatal(name, "coin price still quotes")
		}
	}
	execute(t, d.a, "UPDATE market_heads SET active=false")
	if p := find(view()); p.Unrealized != nil {
		t.Fatal("coin valued without a range", p)
	}
}

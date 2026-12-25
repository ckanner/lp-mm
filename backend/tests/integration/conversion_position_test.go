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

// A stable coin held against the dollar belongs to the conversion workflow. No
// hedger picks it up, and it takes nothing from the limit of the institutions,
// with a price or without. The view shows it, and says that no terms cover it.
func TestConversionPosition(t *testing.T) {
	d, _ := opsSchema(t) // The view also lists broker orders and ended hedges.
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	coin := risk.Key{Entity: s.Entity, Instrument: market.StableDollar}
	apply(ctx, d.a, riskPost(riskFill(t, coin, 1, "-5000", "1.001", 0))).check(t, nil, false)
	store := postgres.New(d.a)
	wakes, err := store.DueRisk(ctx, s.Entity, risk.TradingDesk, orderClock(t, d).Add(time.Hour), postgres.RiskWake{}, 2)
	requireOK(t, err)
	expect(t, d.b, "(SELECT wake_us>0 AND net=-5000 FROM positions WHERE instrument='USDT/USD')")
	if len(wakes) != 0 {
		t.Fatal("an automatic hedger would pick up the conversion", wakes)
	}
	wakes, err = store.DueRisk(ctx, s.Entity, risk.ConversionDesk, orderClock(t, d).Add(time.Hour), postgres.RiskWake{}, 2)
	if err != nil || len(wakes) != 1 || wakes[0].Key != coin {
		t.Fatal("the desk of the conversions does not find its position", wakes, err)
	}

	req := orders.Request{Pair: "BTC/USDT", Side: "BUY", Quantity: "0.1"}
	coinPrice := s.Observations["USDT"]
	coinPrice.Price, coinPrice.High = units(t, "0.999"), units(t, "1.0005")
	s.Observations["USDT"] = coinPrice
	q := orderQuote(t, d, s, req, nil)
	apply(ctx, d.a, executeOrder(s, orders.Intent{ClientOrderID: "beside-coin", QuoteID: q.QuoteID, Quantity: "0.1", SeenPrice: q.Levels[1].Price}, new(orders.Receipt))).check(t, nil, false)
	// 5000 short is worth 5002.5 at the 1.0005 ask. None of it joins the gross of the new position.
	expect(t, d.b, "(SELECT detail->>'other_usd'='0' AND detail->'portfolio'='{}' AND detail #>> '{apart,USDT/USD,USDPerBase}'='1.0005' FROM risk_actions WHERE instrument='BTC/USDT' ORDER BY id DESC LIMIT 1)")

	// The institutions settle in the coin here. Without its price they have none of
	// their own, whatever is held. TestWalletConvertRecon decides without any.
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
	// The view reads the limit of the conversions, which came later.
	laterMigrations(t, d, "00026_ops_system", convertMigration)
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
	expect(t, d.b, "(SELECT net=-5000 AND state=-1 FROM wallet_convert_usage($1))", s.Entity)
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
	r := view()
	// The coin has no dollar limit of its own, and hides nobody else's.
	if len(r.Alerts) != 0 || r.Aggregate.Limit == nil || r.Aggregate.Exposure == nil || r.Aggregate.Combined == nil || *r.Aggregate.Exposure == *r.Aggregate.Combined {
		t.Fatal("the desks were mixed", r.Aggregate)
	}
	if p := find(r); p.Net != "-5000" || p.Unrealized == nil || *p.Unrealized != "5" || p.Sendable == nil || *p.Sendable != "0" {
		t.Fatal("wrong valuation of the coin", p)
	}
	// Held alone it brings no book of its own. The range comes from another pair.
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	for _, change := range []string{"SET LOCAL session_replication_role=replica", "DELETE FROM position_heads WHERE instrument<>'USDT/USD'"} {
		_, err = tx.Exec(ctx, change)
		requireOK(t, err)
	}
	requireOK(t, tx.Commit(ctx))
	r = view()
	if p := find(r); len(r.Positions) != 1 || p.Unrealized == nil || *p.Unrealized != "5" {
		t.Fatal("the coin alone has no value", r.Positions)
	}
	execute(t, d.a, "UPDATE market_heads SET active=false")
	if p := find(view()); p.Unrealized != nil {
		t.Fatal("coin valued without a range", p)
	}
}

// The limit of the institutions no longer covers everything that is held, so
// the sum has to be seen. The view and the exporter agree on it, and neither
// makes a number out of a missing price.
func TestExposureTotal(t *testing.T) {
	d := openTables(t, "00044_hedge_endings").database
	ctx := t.Context()
	store := postgres.New(d.a)
	execute(t, d.a, "INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING")
	expect(t, d.b, "wallet_total_exposure('issuer')=0")
	hold := func(id int64, pair, quantity string) {
		t.Helper()
		k := risk.Key{Entity: "issuer", Instrument: pair}
		execute(t, d.a, "INSERT INTO position_heads(entity_id,instrument) VALUES('issuer',$1) ON CONFLICT DO NOTHING", pair)
		apply(ctx, d.a, riskPost(riskFill(t, k, id, quantity, "1", 0))).check(t, nil, false)
	}
	live := map[market.Source]market.Snapshot{}
	publish := func(k market.Source, origin, bid, ask string, age time.Duration, peg bool) {
		t.Helper()
		b, open := live[k]
		if !open {
			apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
			var err error
			b.Session, err = store.OpenFeed(ctx, k)
			requireOK(t, err)
		}
		now := orderClock(t, d)
		b.Origin, b.Source, b.Version, b.At, b.Peg = origin, k, b.Version+1, now, market.Peg{}
		b.Bids, b.Asks = []market.Level{{Price: units(t, bid), Quantity: units(t, "1")}}, []market.Level{{Price: units(t, ask), Quantity: units(t, "1")}}
		if peg {
			b.Peg = market.Peg{Bid: units(t, "0.99"), Ask: units(t, "1.02"), At: now, Until: now.Add(market.PegTTL), Version: b.Version, Sources: "kraken"}
		}
		live[k] = b
		requireOK(t, store.PublishBook(ctx, b))
		if age > 0 {
			execute(t, d.a, "UPDATE market_heads SET opened_us=1,captured_us=captured_us-$1::bigint WHERE venue=$2 AND pair=$3", age.Microseconds(), k.Venue, k.Pair)
		}
	}
	total := func(want string) {
		t.Helper()
		var got string
		requireOK(t, d.b.QueryRow(ctx, "SELECT coalesce(trim_scale(wallet_total_exposure('issuer'))::text,'unknown')").Scan(&got))
		var r ops.Risk
		requireOK(t, store.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			r, err = f.TraderRisk(ctx, ops.Operator{Entity: "issuer", Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1})
			return err
		}))
		shown := "unknown"
		if r.Aggregate.Combined != nil {
			shown = *r.Aggregate.Combined
		}
		if got != want || shown != want {
			t.Fatal("want", want, "exported", got, "shown", shown)
		}
	}
	btc, eth := market.Source{Venue: "alpha", Pair: "BTC/USDT"}, market.Source{Venue: "alpha", Pair: "ETH/USD"}
	hold(1, "USDT/USD", "-500")
	total("unknown")
	publish(btc, "testnet", "100", "110", 0, true)
	total("510") // 500 short at 1.02. The coin needs the range and no book of its own.
	const late = "UPDATE market_books SET levels=jsonb_set(levels,'{Peg,Until}','1') WHERE pair='BTC/USDT'"
	unpriced := func(changes ...string) {
		t.Helper()
		tx, err := d.a.Begin(ctx)
		requireOK(t, err)
		for _, change := range append([]string{"SET LOCAL session_replication_role=replica"}, changes...) {
			_, err = tx.Exec(ctx, change)
			requireOK(t, err)
		}
		var unknown bool
		requireOK(t, tx.QueryRow(ctx, "SELECT wallet_total_exposure('issuer') IS NULL").Scan(&unknown))
		requireOK(t, tx.Rollback(ctx))
		if !unknown {
			t.Fatal("a price that is not live was counted", changes)
		}
	}
	unpriced(late) // A short position is valued at the upper end of the range,
	hold(2, "BTC/USDT", "2")
	total("708")                                                             // 2 long at 100 and 0.99 is 198.
	unpriced(late, "DELETE FROM position_heads WHERE instrument='USDT/USD'") // and a long one at the lower end.
	hold(3, "ETH/USD", "-3")
	total("unknown") // One position without a price takes the sum away.
	publish(eth, "kraken", "10", "12", 0, false)
	total("744")
	// The worst venue counts.
	publish(market.Source{Venue: "beta", Pair: "ETH/USD"}, "bitstamp", "9", "20", 0, false)
	total("768")
	publish(eth, "kraken", "10", "12", 0, false)
	publish(market.Source{Venue: "beta", Pair: "ETH/USD"}, "bitstamp", "9", "20", 6*time.Second, false)
	var got string
	requireOK(t, d.b.QueryRow(ctx, "SELECT coalesce(trim_scale(wallet_total_exposure('issuer'))::text,'unknown')").Scan(&got))
	if got != "744" {
		t.Fatal("a book of six seconds ago still counts", got)
	}
	unpriced("UPDATE market_heads SET active=false WHERE venue='alpha' AND pair='ETH/USD'")
	unpriced("UPDATE market_books SET levels=jsonb_set(levels,'{Origin}','\"local\"') WHERE venue='alpha' AND pair='ETH/USD'")
	unpriced("INSERT INTO position_heads(entity_id,instrument,net,average,open_cost,revision,lot_count,lot_total) VALUES('issuer','ETH/EUR',1,1,1,1,1,1)")
	expect(t, d.b, "wallet_total_exposure('other')=0")
}

//go:build integration

package integration

import (
	"os"
	"slices"
	"strings"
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

// The exporter has numbers only. An unknown sum has to leave it as -1, since the
// alert waits for that, and least() alone would make the upper bound of it.
func TestExposureExported(t *testing.T) {
	d := openTables(t, "00044_hedge_endings").database
	ctx := t.Context()
	source, err := os.ReadFile("../../../scripts/metrics.py")
	requireOK(t, err)
	var ask string
	for line := range strings.Lines(string(source)) {
		if strings.Contains(line, "total_exposure('issuer')") {
			ask = "SELECT " + strings.TrimSuffix(strings.TrimSpace(line), ",")
		}
	}
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	shown := func(want int64, change string) {
		t.Helper()
		_, err := tx.Exec(ctx, change)
		requireOK(t, err)
		var got int64
		requireOK(t, tx.QueryRow(ctx, ask).Scan(&got))
		if got != want {
			t.Fatal("exported", got, "want", want)
		}
	}
	shown(0, "SET LOCAL session_replication_role=replica")
	shown(-1, "INSERT INTO position_heads(entity_id,instrument,net,average,open_cost,revision,lot_count,lot_total) VALUES('issuer','ETH/EUR',1,1,1,1,1,1)")
	sum := func(total string) string {
		return "CREATE OR REPLACE FUNCTION total_exposure(org text, synthetic text DEFAULT '', OUT own numeric, OUT total numeric) LANGUAGE sql STABLE AS 'SELECT 0::numeric," + total + "::numeric'"
	}
	shown(511, sum("510.2"))
	shown(1e18, sum("1e30"))
}

// The limit of the institutions no longer covers everything that is held, so
// the sum has to be seen. The view and the exporter agree on it, and neither
// makes a number out of a missing price.
func TestExposureTotal(t *testing.T) {
	d := openTables(t, "00044_hedge_endings").database
	ctx := t.Context()
	store := postgres.New(d.a)
	execute(t, d.a, "INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING")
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
	exported := func() (own, all string) {
		t.Helper()
		requireOK(t, d.b.QueryRow(ctx, "SELECT coalesce(own::text,'unknown'),coalesce(total::text,'unknown') FROM total_exposure('issuer')").Scan(&own, &all))
		return own, all
	}
	total := func(mine, want string) {
		t.Helper()
		own, got := exported()
		var r ops.Risk
		requireOK(t, store.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			r, err = f.TraderRisk(ctx, ops.Operator{Entity: "issuer", Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1})
			return err
		}))
		text := func(v *string) string {
			if v == nil {
				return "unknown"
			}
			return *v
		}
		if shown := text(r.Aggregate.Combined); got != want || shown != want {
			t.Fatal("want", want, "exported", got, "shown", shown)
		}
		// The page leaves the figure of the institutions out as long as they hold nothing.
		shown, listed := text(r.Aggregate.Exposure), mine
		if !slices.ContainsFunc(r.Positions, func(p ops.Position) bool { return p.Pair != market.StableDollar }) {
			listed = "unknown"
		}
		if own != mine || shown != listed {
			t.Fatal("want for the institutions", mine, "exported", own, "shown", shown)
		}
	}
	total("0", "0") // Nobody holds anything, and both readers know it.
	btc, eth := market.Source{Venue: "alpha", Pair: "BTC/USDT"}, market.Source{Venue: "alpha", Pair: "ETH/USD"}
	hold(1, "USDT/USD", "-500")
	total("0", "unknown") // An unpriced conversion leaves the figure of the institutions alone.
	publish(btc, "testnet", "100", "110", 0, true)
	total("0", "510") // 500 short at 1.02. The coin needs the range and no book of its own.
	// The testnet has one, whose price is worth nothing outside of it. Neither
	// the sum nor the profit may take it, with a range beside it or without.
	coin := market.Source{Venue: "alpha", Pair: market.StableDollar}
	for _, ranged := range []bool{true, false} {
		publish(coin, "testnet", "3", "5", 0, ranged)
		total("0", "510")
		var r ops.Risk
		requireOK(t, store.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			r, err = f.TraderRisk(ctx, ops.Operator{Entity: "issuer", Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1})
			return err
		}))
		if len(r.Positions) != 1 || r.Positions[0].Unrealized == nil || *r.Positions[0].Unrealized != "-10" {
			t.Fatal("valued at the price of the testnet", r.Positions)
		}
	}
	const late = "UPDATE market_books SET levels=jsonb_set(levels,'{Peg,Until}','1') WHERE pair='BTC/USDT'"
	after := func(want string, changes ...string) {
		t.Helper()
		tx, err := d.a.Begin(ctx)
		requireOK(t, err)
		for _, change := range append([]string{"SET LOCAL session_replication_role=replica"}, changes...) {
			_, err = tx.Exec(ctx, change)
			requireOK(t, err)
		}
		var got string
		requireOK(t, tx.QueryRow(ctx, "SELECT coalesce(total::text,'unknown') FROM total_exposure('issuer')").Scan(&got))
		requireOK(t, tx.Rollback(ctx))
		if got != want {
			t.Fatal("a price that is not live was counted, or a live one was not", got, want, changes)
		}
	}
	unpriced := func(changes ...string) { t.Helper(); after("unknown", changes...) }
	unpriced(late) // A short position is valued at the upper end of the range,
	hold(2, "BTC/USDT", "2")
	total("198", "708")                                                      // 2 long at 100 and 0.99 is 198.
	unpriced(late, "DELETE FROM position_heads WHERE instrument='USDT/USD'") // and a long one at the lower end.
	hold(3, "ETH/USD", "-3")
	total("unknown", "unknown") // One position without a price takes the sum away.
	publish(eth, "kraken", "10", "12", 0, false)
	total("234", "744")
	// The worst venue counts.
	publish(market.Source{Venue: "beta", Pair: "ETH/USD"}, "bitstamp", "9", "20", 0, false)
	total("258", "768")
	publish(eth, "kraken", "10", "12", 0, false)
	publish(market.Source{Venue: "beta", Pair: "ETH/USD"}, "bitstamp", "9", "20", 6*time.Second, false)
	if _, got := exported(); got != "744" {
		t.Fatal("a book of six seconds ago still counts", got)
	}
	unpriced("UPDATE market_heads SET active=false WHERE venue='alpha' AND pair='ETH/USD'")
	unpriced("UPDATE market_books SET levels=jsonb_set(levels,'{Origin}','\"local\"') WHERE venue='alpha' AND pair='ETH/USD'")
	unpriced("INSERT INTO position_heads(entity_id,instrument,net,average,open_cost,revision,lot_count,lot_total) VALUES('issuer','ETH/EUR',1,1,1,1,1,1)")
	expect(t, d.b, "(SELECT own=0 AND total=0 FROM total_exposure('other'))")

	// A pair that holds dollars is worth what it is, without any market.
	publish(btc, "testnet", "100", "110", 0, true)
	publish(eth, "kraken", "10", "12", 0, false)
	hold(4, "USD/JPY", "-7")
	total("241", "751")
	// The book of a broker lives as long as its policy says, here ten seconds.
	fx := market.Source{Venue: "broker", Pair: "EUR/USD"}
	hold(5, "EUR/USD", "10")
	total("unknown", "unknown")
	publish(fx, "fix", "1.1", "1.2", 6*time.Second, false)
	total("252", "762")
	policy := func(field, value string) string {
		return "UPDATE market_source_versions SET definition=jsonb_set(definition,'{" + field + "}','" + value + "') WHERE pair='EUR/USD'"
	}
	const always, past = "9000000000000000", "2"
	session := func(start, end string) string {
		return policy("Hours", `{"Always":false,"Sessions":[{"Start":`+start+`,"End":`+end+`}]}`)
	}
	unpriced(policy("TTL", "6000000000"))
	after("762", policy("TTL", "9000000000"))
	after("762", session("1", always))
	unpriced(session("1", past))                                               // The session is over,
	unpriced(session(past, always))                                            // or began after the feed.
	unpriced(policy("Pauses", `[{"Start":1,"End":`+past+`}]`))                 // A pause ends the feed,
	after("762", policy("Pauses", `[{"Start":`+always+`,"End":`+always+`1}]`)) // and one to come does not.
	// What an amount cannot hold is rounded up: 10.000000000000000001 at 1.1 is 1.1 more in the last place.
	hold(6, "EUR/USD", "0.000000000000000001")
	total("252.000000000000000002", "762.000000000000000002")
}

//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

func orderSchema(t *testing.T) (*database, string) {
	t.Helper()
	d, _ := dispatchSchema(t)
	extendSchema(t, d, "00006_capacity")
	up, down := extendSchema(t, d, "00012_orders")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	extendSchema(t, d, "00013_funding")
	extendSchema(t, d, "00014_settlement")
	extendSchema(t, d, "00015_recovery")
	return d, down
}
func tradingRule(s orders.Scope, pair string, p orders.Policy, expected int64) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutTradingPolicy(ctx, catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: pair}, s.Subject, p, expected, "manager")
	}
}
func orderClock(t *testing.T, d *database) time.Time {
	t.Helper()
	var at time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&at))
	return at.UTC()
}

// evenPeg is a test range at parity. It outlives the books that carry it.
func evenPeg(t *testing.T, at time.Time) market.Peg {
	t.Helper()
	return market.Peg{Bid: units(t, "1"), Ask: units(t, "1"), At: at.UTC(), Until: at.UTC().Add(time.Hour), Version: 1, Sources: market.SyntheticOrigin}
}
func publishOrderBook(t *testing.T, d *database, key market.Source, gen, version int64, bid string, asks ...[2]string) {
	t.Helper()
	at := orderClock(t, d)
	b := market.Snapshot{Origin: market.SyntheticOrigin, Peg: evenPeg(t, at), Source: key, Session: gen, Version: version, At: at, Bids: []market.Level{{Price: units(t, bid), Quantity: units(t, "1000000")}}}
	for _, x := range asks {
		b.Asks = append(b.Asks, market.Level{Price: units(t, x[0]), Quantity: units(t, x[1])})
	}
	requireOK(t, postgres.New(d.a).PublishBook(t.Context(), b))
}

// configureOrders builds an offline, isolated issuer with server-owned live
// sessions and balances. The customer request only carries pair/side/size.
func configureOrders(t *testing.T, d *database) (orders.Scope, orders.Policy) {
	t.Helper()
	return configureOrderClient(t, d, "")
}

// Earlier migrations use the historical fixture. The managed path supplies
// an already opened client and never seeds a second budget or ledger.
func configureOrderClient(t *testing.T, d *database, settlement string) (orders.Scope, orders.Policy) {
	t.Helper()
	ctx := t.Context()
	_, startErr := postgres.New(d.a).ChangeExecution(ctx, hedge.Command{Entity: "issuer", ID: "start", Actor: "manager", Writer: "session-1", CanResume: true, Reconciled: true, Required: []string{"spot-1"}})
	requireOK(t, startErr)
	stockFixture(t, d, "200000")
	now := orderClock(t, d)
	begin, end := now.Add(-time.Hour), now.Add(time.Hour)
	for _, currency := range []string{"BTC", "USDT", "EUR", "USD"} {
		a := postgres.Account{Entity: "issuer", Key: "settle", Category: "CLIENT", Owner: "client", Subaccount: "trade", Currency: currency}
		if settlement == "" {
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
		if currency == "EUR" || currency == "USD" {
			a.Key, a.Category, a.Owner, a.Subaccount = "desk", "TRADING", "issuer", "main"
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
	}
	apply(ctx, d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	if settlement == "" {
		settlement = "settle"
		apply(ctx, d.a, limitsFor("client", 0, credit("200000"))).check(t, nil, false)
	}
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	source := feedPolicy()
	source.TTL = time.Minute
	source.MaxLevels = 5
	apply(ctx, d.a, configureMarket(key, source, 0)).check(t, nil, false)
	session, err := postgres.New(d.a).OpenFeed(ctx, key)
	requireOK(t, err)
	publishOrderBook(t, d, key, session, 1, "69990", [2]string{"70000", "0.05"}, [2]string{"70039.96", "0.05"}, [2]string{"70079.96", "1"})
	instrument := catalog.Key{Entity: "issuer", Institution: "client", Pair: key.Pair}
	p := catalog.Product{Enabled: true, PrecisionSet: true, Spot: key.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	apply(ctx, d.a, instrumentWrite(instrument, p, 0, "operator")).check(t, nil, false)
	limit := risk.Limit{MaxQuantity: units(t, "2"), MaxUSD: units(t, "200000")}
	control := orders.Control{At: begin, Until: end, USDPerBase: flat(t, "70000"), USDPerQuote: units(t, "1"),
		Config: risk.Config{Revision: 1, BandsSet: true, Long: limit, Short: limit, Minimum: units(t, "0.0001"), MaxGrossUSD: units(t, "300000"),
			MaxLossUSD: units(t, "1000"), NormalTolerance: units(t, "0.01"), ForcedTolerance: units(t, "0.02"), MaxExcess: 10 * time.Second}}
	s := orders.Scope{Entity: "issuer", Institution: "client", Subject: "client", Actor: "user", Channel: orders.Customer, AuthorizationRevision: 1, CanQuote: true, CanTrade: true, CanRead: true, CanExport: true,
		Live: map[market.Source]int64{key: session}, Controls: map[string]orders.Control{key.Pair: control},
		Observations: map[string]catalog.Observation{"USDT": {Entity: "issuer", Asset: "USDT", Source: "observed", At: begin, Until: end, InventoryKnown: true, Inventory: units(t, "200000"), Price: units(t, "1"), High: units(t, "1"), Origin: market.SyntheticOrigin, Version: 1}}}
	policy := orders.Policy{ClientAccount: settlement, TradingAccount: "desk", GlobalBPS: "10", ManualBPS: "30", LongUSD: "200000", ShortUSD: "200000", TTL: 30 * time.Second, SettleWithin: 24 * time.Hour,
		Tiers:     []orders.Tier{{Through: "0.05", ExtraBPS: "0"}, {Through: "0.1", ExtraBPS: "0"}, {Through: "0.2", ExtraBPS: "0"}},
		Routes:    []orders.Route{{Venue: key.Venue, Pair: key.Pair, Account: "demo", Inventory: "inventory"}},
		Valuation: capacity.Valuation{From: "USDT", Into: "USD", Revision: 2, Rate: "1", FromUS: begin.UnixMicro(), UntilUS: end.UnixMicro()}}
	apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
	return s, policy
}
func orderQuote(t *testing.T, d *database, s orders.Scope, req orders.Request, want error) orders.Quote {
	t.Helper()
	var q orders.Quote
	ctx := t.Context()
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		q, err = f.RequestQuote(ctx, s, req)
		return err
	})
	if !errors.Is(err, want) || (q.QuoteID != "") != (want == nil) {
		t.Fatal(q, err, want)
	}
	return q
}
func executeOrder(s orders.Scope, x orders.Intent, out *orders.Receipt) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		r, err := f.PlaceOrder(ctx, s, x)
		*out = r
		return postgres.Result{ID: r.Revision, Replay: r.Replay}, err
	}
}
func readQuote(t *testing.T, c *pgx.Conn, s orders.Scope, id string, want error) orders.Quote {
	t.Helper()
	var q orders.Quote
	ctx := t.Context()
	err := postgres.New(c).WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		q, err = f.LookupQuote(ctx, s, id)
		return err
	})
	if !errors.Is(err, want) {
		t.Fatal(q, err, want)
	}
	return q
}

func TestOrderPricingReplayAndScopes(t *testing.T) {
	d, down := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	if q.Revision != 1 || q.MaxQuantity != "0.2" || len(q.Levels) != 3 || q.Levels[0].Price != "70070" || q.Levels[1].Price != "70090" {
		t.Fatal(q)
	}
	intent := orders.Intent{ClientOrderID: "trade1", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070.00"}
	var one, two orders.Receipt
	id, wait := d.contend(t, executeOrder(s, intent, &one), executeOrder(s, intent, &two), false)
	if wait.check(t, nil, true) != id || one.Amount != "3503.5" || one.Mismatch || two.Mismatch || one.FillID != two.FillID || one.RemainingQuantity != "0.15" {
		t.Fatal(one, two)
	}
	expect(t, d.b, `(SELECT count(*) FROM order_receipts)=1 AND (SELECT count(*) FROM obligations)=1 AND
 (SELECT count(*) FROM budget_decisions)=1 AND (SELECT used FROM capacity_usage)=3503.5 AND
 (SELECT count(*) FROM risk_events)=1 AND (SELECT sum(net) FROM positions)=-0.05 AND (SELECT count(*) FROM hedge_tasks)=1`)
	other := s
	other.Subject = "different"
	readQuote(t, d.b, other, q.QuoteID, orders.ErrMissing)
	apply(ctx, d.a, executeOrder(other, intent, &two)).check(t, orders.ErrMissing, false)
	intent.ClientOrderID = "trade2"
	conflict := apply(ctx, d.a, executeOrder(s, intent, &two))
	var price *orders.Conflict
	if !errors.As(conflict.err, &price) || price.Code != "PRICE_CHANGED" || price.Current.Revision != 2 || price.Current.Levels[0].Quantity != "0.05" || price.Current.Levels[0].Price != "70090" {
		t.Fatal(conflict, price)
	}
	expect(t, d.a, "(SELECT count(*) FROM order_intents)=1 AND (SELECT count(*) FROM budget_claims)=1")
	source := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, source, s.Live[source], 2, "70090", [2]string{"70100", "0.5"})
	intent.SeenPrice = "70090"
	apply(ctx, d.a, executeOrder(s, intent, &two)).check(t, nil, false)
	if two.Amount != "3504.5" || two.Price != "70090" || two.RemainingQuantity != "0.1" || two.Revision != 3 {
		t.Fatal(two)
	}
	expect(t, d.a, "(SELECT used FROM capacity_usage)=7008 AND (SELECT count(*) FROM position_events)=2 AND (SELECT count(*) FROM risk_legs)=2")
	intent.Quantity = "0.1"
	intent.QuoteID = "changed"
	s.Live = nil
	apply(ctx, d.a, executeOrder(s, intent, &two)).check(t, nil, true)
	if !two.Mismatch || two.QuoteID != q.QuoteID || two.Quantity != "0.05" {
		t.Fatal(two)
	}
	expect(t, d.a, "(SELECT count(*) FROM trading_audit WHERE event='REPLAY_MISMATCH')=1 AND (SELECT count(*) FROM order_receipts)=2")
	orderQuote(t, d, s, orders.Request{Pair: q.Pair, Side: "BUY"}, orders.ErrUnavailable)
	code(t, d.migrate(ctx, down), "LP007")
}

func TestOrderExpiryAndClosedQuote(t *testing.T) {
	d, _ := orderSchema(t)
	s, p := configureOrders(t, d)
	ctx := t.Context()
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	q := orderQuote(t, d, s, req, nil)
	x := orders.Intent{ClientOrderID: "ok", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	var got orders.Receipt
	apply(ctx, d.a, executeOrder(s, x, &got)).check(t, nil, false)
	execute(t, d.a, `CREATE TABLE order_clock(at_time timestamptz NOT NULL);
 INSERT INTO order_clock VALUES (clock_timestamp());
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM order_clock; $$;`)
	holder := func(ctx context.Context, _ *postgres.Facts) (postgres.Result, error) {
		_, err := d.a.Exec(ctx, `UPDATE quote_usage SET used=used WHERE quote_id=$1`, q.QuoteID)
		if err != nil {
			return postgres.Result{}, err
		}
		_, err = d.a.Exec(ctx, "UPDATE order_clock SET at_time=$1", q.ExpiresAt)
		return postgres.Result{ID: 1}, err
	}
	next := x
	next.ClientOrderID = "retry"
	next.SeenPrice = "70090"
	_, late := d.contend(t, holder, executeOrder(s, next, &got), false)
	late.check(t, orders.ErrExpired, false)
	apply(ctx, d.a, executeOrder(s, x, &got)).check(t, nil, true)
	expect(t, d.b, "NOT EXISTS(SELECT FROM order_intents WHERE client_order_id='retry')")
	p.SingleUse = true
	apply(ctx, d.a, tradingRule(s, req.Pair, p, 1)).check(t, nil, false)
	q = orderQuote(t, d, s, req, nil)
	next.QuoteID, next.SeenPrice = q.QuoteID, "70070"
	y := next
	y.ClientOrderID = "second"
	var other orders.Receipt
	_, blocked := d.contend(t, executeOrder(s, next, &got), executeOrder(s, y, &other), false)
	var conflict *orders.Conflict
	if !errors.As(blocked.err, &conflict) || conflict.Code != "INSUFFICIENT_REMAINING" || conflict.Current.RemainingQuantity != "0" || got.UsedQuantity != "0.05" || got.RemainingQuantity != "0" || len(got.RemainingLevels) > 0 {
		t.Fatal(blocked, got, conflict)
	}
	expect(t, d.b, "(SELECT count(*) FROM order_receipts)=2 AND (SELECT sum(used) FROM quote_usage)=0.1")
}

func TestOrderRollbackAndCapacity(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	q := orderQuote(t, d, s, req, nil)
	x := orders.Intent{ClientOrderID: "retry", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: q.Levels[2].Price}
	execute(t, d.a, `CREATE FUNCTION break_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'forced rollback' USING ERRCODE='LP005'; END $$;
 CREATE TRIGGER fail_receipt BEFORE INSERT ON order_receipts FOR EACH ROW EXECUTE FUNCTION break_receipt();`)
	var got, second orders.Receipt
	apply(ctx, d.a, executeOrder(s, x, &got)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT used FROM quote_usage)=0 AND NOT EXISTS(SELECT FROM order_intents)
 AND NOT EXISTS(SELECT FROM budget_claims) AND NOT EXISTS(SELECT FROM daily_limits) AND (SELECT used FROM capacity_usage)=0
 AND NOT EXISTS(SELECT FROM position_events) AND NOT EXISTS(SELECT FROM hedge_tasks) AND NOT EXISTS(SELECT FROM risk_events)
 AND NOT EXISTS(SELECT FROM obligations) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')`)
	execute(t, d.a, `DROP TRIGGER fail_receipt ON order_receipts`)
	y := x
	y.ClientOrderID = "other"
	_, blocked := d.contend(t, executeOrder(s, x, &got), executeOrder(s, y, &second), false)
	var conflict *orders.Conflict
	if !errors.As(blocked.err, &conflict) || conflict.Code != "INSUFFICIENT_REMAINING" || got.RemainingQuantity != "0" {
		t.Fatal(blocked.err, got)
	}
	q = orderQuote(t, d, s, req, nil)
	x.QuoteID = q.QuoteID
	x.ClientOrderID = "rollback"
	y = x
	y.ClientOrderID = "winner"
	_, secondOut := d.contend(t, executeOrder(s, x, &got), executeOrder(s, y, &second), true)
	secondOut.check(t, nil, false)
	expect(t, d.b, `(SELECT count(*) FROM order_receipts)=2 AND NOT EXISTS(SELECT FROM order_intents WHERE client_order_id='rollback')
 AND (SELECT sum(used) FROM quote_usage)=0.4 AND (SELECT sum(net_qty) FROM budget_heads)=0.4`)
}

func overrideQuote(t *testing.T, d *database, s orders.Scope, x orders.Override, want error) orders.Quote {
	t.Helper()
	var q orders.Quote
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { var e error; q, e = f.AdjustQuote(t.Context(), s, x); return e })
	if !errors.Is(err, want) || (q.QuoteID != "") != (want == nil) {
		t.Fatal(q, err, want)
	}
	return q
}
func TestOrderTraderAdjustments(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Override{QuoteID: q.QuoteID, Quantity: "0.05", Price: "70050", Reason: "approved exception"}
	overrideQuote(t, d, s, x, orders.ErrForbidden)
	trader := s
	trader.Actor, trader.Channel, trader.CanAdjust = "trader", orders.Trader, true
	for _, price := range []string{"69999.99", "70300"} {
		x.Price = price
		overrideQuote(t, d, trader, x, orders.ErrLimit)
	}
	x.Price = "70050"
	manual := overrideQuote(t, d, trader, x, nil)
	if len(manual.Levels) != 1 || manual.Levels[0].Price != "70050" || manual.ExpiresAt.After(q.ExpiresAt) {
		t.Fatal(manual)
	}
	readQuote(t, d.a, s, manual.QuoteID, orders.ErrMissing)
	intent := orders.Intent{ClientOrderID: "manual", QuoteID: manual.QuoteID, Quantity: "0.05", SeenPrice: "70050"}
	var got orders.Receipt
	apply(ctx, d.a, executeOrder(s, intent, &got)).check(t, orders.ErrMissing, false)
	apply(ctx, d.a, executeOrder(trader, intent, &got)).check(t, nil, false)
	if got.Price != "70050" || got.Amount != "3502.5" {
		t.Fatal(got)
	}
	expect(t, d.b, `(SELECT count(*) FROM order_quotes)=2 AND (SELECT used FROM quote_usage WHERE quote_id=$1)=0 AND
 (SELECT actor='trader' AND channel='TRADER' AND snapshot->>'PriorPrice'='70070' AND reason='approved exception' FROM order_quotes WHERE quote_id=$2)
 AND (SELECT actor='trader' AND channel='TRADER' FROM order_intents)`, q.QuoteID, manual.QuoteID)
	trader.Live = nil
	overrideQuote(t, d, trader, x, orders.ErrUnavailable)
}

func TestOrderHistoryAndAuthority(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	ctx := t.Context()
	var a, b orders.Receipt
	apply(ctx, d.a, executeOrder(s, orders.Intent{ClientOrderID: "1", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}, &a)).check(t, nil, false)
	apply(ctx, d.a, executeOrder(s, orders.Intent{ClientOrderID: "2", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70090"}, &b)).check(t, nil, false)
	requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		x, err := f.LookupOrder(ctx, s, "1")
		if err != nil || x.Revision != 2 || x.OrderID != a.OrderID || x.RemainingQuantity != "0.15" {
			t.Fatal(x, err)
		}
		y, err := f.GetOrder(ctx, s, b.OrderID)
		if err != nil || y.FillID != b.FillID {
			t.Fatal(y, err)
		}
		filter := orders.Filter{Pair: q.Pair, Limit: 1, From: a.FilledAt, Until: b.FilledAt.Add(time.Microsecond)}
		page, err := f.ListOrders(ctx, s, filter)
		if err != nil || len(page.Items) != 1 || page.Items[0].OrderID != b.OrderID || page.Next == "" {
			t.Fatal(page, err)
		}
		filter.Cursor = page.Next
		page, err = f.ListOrders(ctx, s, filter)
		if err != nil || len(page.Items) != 1 || page.Items[0].OrderID != a.OrderID || page.Next != "" {
			t.Fatal(page, err)
		}
		other := s
		other.Subject = "second"
		if _, err = f.GetOrder(ctx, other, b.OrderID); !errors.Is(err, orders.ErrMissing) {
			t.Fatal(err)
		}
		if _, err = f.ListOrders(ctx, other, filter); !errors.Is(err, orders.ErrInvalid) {
			t.Fatal(err)
		}
		denied := s
		denied.CanExport = false
		if _, err = f.Confirmation(ctx, denied, b.OrderID); !errors.Is(err, orders.ErrForbidden) {
			t.Fatal(err)
		}
		x, err = f.Confirmation(ctx, s, b.OrderID)
		if x.OrderID != b.OrderID {
			t.Fatal(x)
		}
		return err
	}))
	expect(t, d.a, "(SELECT count(*) FROM trading_audit WHERE event='CONFIRMATION')=1")
}
func TestOrderLinkGenerationAndEmergencyStop(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	req := orders.Request{Pair: btcRisk.Instrument, Side: "SELL"}
	q := orderQuote(t, d, s, req, nil)
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	x := orders.Intent{ClientOrderID: "sell", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	gen, err := postgres.New(d.a).OpenFeed(ctx, src)
	requireOK(t, err)
	var out orders.Receipt
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, orders.ErrUnavailable, false)
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	s.Live[src] = gen
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	publishOrderBook(t, d, src, gen, 2, "69990", [2]string{"70000", "1"})
	// The recovered feed prices again, but not for a quote of the lost one.
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, orders.ErrUnavailable, false)
	expect(t, d.a, "NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM customer_trades)")
	q = orderQuote(t, d, s, req, nil)
	x.QuoteID, x.SeenPrice = q.QuoteID, q.Levels[0].Price
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, nil, false)
	if out.Side != "SELL" {
		t.Fatal(out)
	}
	_, err = postgres.New(d.a).ChangeExecution(ctx, hedge.Command{Entity: "issuer", ID: "halt", Actor: "manager", CanHalt: true, Halt: true})
	requireOK(t, err)
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, nil, true)
	x.ClientOrderID = "blocked"
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, orders.ErrUnavailable, false)
}

func TestOrderFXQuoteAndLegs(t *testing.T) {
	d, _ := orderSchema(t)
	s, p := configureOrders(t, d)
	ctx := t.Context()
	key, product, _ := catalogFixture(t)
	product.Settlement.Source = "observed"
	product.Settlement.HoldingLimit = "300000"
	apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, fiatWrite("issuer", true, 0, "operator")).check(t, nil, false)
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, src, s.Live[src], 2, "69990", [2]string{"70000", "1"})
	fx := market.Source{Venue: "broker", Pair: "EUR/USD"}
	apply(ctx, d.a, configureMarket(fx, feedPolicy(), 0)).check(t, nil, false)
	gen, e := postgres.New(d.a).OpenFeed(ctx, fx)
	requireOK(t, e)
	s.Live[fx] = gen
	publishOrderBook(t, d, fx, gen, 1, "1.12", [2]string{"1.121", "200000"})
	c := s.Controls[src.Pair]
	c.USDPerBase = flat(t, "1.12")
	c.Config.Long.MaxQuantity, c.Config.Short.MaxQuantity = units(t, "200000"), units(t, "200000")
	s.Controls[fx.Pair] = c
	s.BrokerLimits = map[market.Source]orders.BrokerLimit{fx: {Base: units(t, "100000"), Quote: units(t, "100000"), At: c.At, Until: c.Until}}
	p.Routes = append(p.Routes, orders.Route{Venue: fx.Venue, Pair: fx.Pair, Account: "broker", Inventory: "margin"})
	p.Valuation.From, p.Valuation.Rate = "EUR", "1.12"
	apply(ctx, d.a, tradingRule(s, key.Pair, p, 0)).check(t, nil, false)
	req := orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "0.2"}
	q := orderQuote(t, d, s, req, nil)
	var out orders.Receipt
	x := orders.Intent{ClientOrderID: "fx", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: "62562.5"}
	apply(ctx, d.a, executeOrder(s, x, &out)).check(t, nil, false)
	if out.Amount != "12512.5" {
		t.Fatal(out)
	}
	expect(t, d.a, `(SELECT count(*) FROM risk_legs)=2 AND (SELECT net FROM positions WHERE instrument='EUR/USD')=12512.5 AND
 (SELECT net FROM positions WHERE instrument='BTC/USDT')=-0.2 AND (SELECT used FROM capacity_usage)=14014
 AND (SELECT receivable=12512.5 AND payable=0.2 FROM obligations) AND (SELECT count(*) FROM journals WHERE event_kind='CLIENT_TRADE')=1`)
	checkQuoteValuations(t, d, s, req)
	requireOK(t, postgres.New(d.a).CloseFeed(ctx, fx, gen))
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
}

// Drop only the caller's COMMIT acknowledgement. The server already wrote
// the transaction. Recovery must look up the original business key.
type orderDropReply struct{ *pgx.Conn }
type orderDropTx struct{ pgx.Tx }

func (c orderDropReply) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	return orderDropTx{tx}, err
}
func (tx orderDropTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	return errors.New("injected loss of successful commit acknowledgement")
}

func TestOrderDisconnectAndLostReply(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "lost", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	c := connect(t, d.cfg)
	pid, socket := int32(c.PgConn().PID()), c.PgConn().Conn()
	// A write to the final receipt waits after the financial effects.
	// The test closes only its own connection, leaving the server intact.
	execute(t, d.b, "BEGIN; LOCK TABLE order_receipts IN SHARE MODE")
	out := make(chan outcome, 1)
	go func() { out <- apply(ctx, c, executeOrder(s, x, &orders.Receipt{})) }()
	for {
		var waiting bool
		requireOK(t, d.b.QueryRow(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))
          AND EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND relation='risk_events'::regclass AND granted AND mode='RowExclusiveLock')`, pid).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case r := <-out:
			t.Fatalf("order ended before receipt write: %+v", r)
		default:
		}
	}
	requireOK(t, socket.Close())
	execute(t, d.b, "ROLLBACK")
	if r := <-out; r.err == nil {
		t.Fatal("expected interrupted connection")
	}
	// Wait until the original writer has released its locks, then inspect
	// every fact on a different connection.
	execute(t, d.a, "BEGIN; LOCK TABLE order_receipts IN SHARE MODE; COMMIT")
	expect(t, d.b, `NOT EXISTS(SELECT FROM customer_trades) AND NOT EXISTS(SELECT FROM order_intents) AND NOT EXISTS(SELECT FROM obligations)
     AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM budget_claims) AND (SELECT used FROM quote_usage)=0
     AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE') AND (SELECT used FROM capacity_usage)=0`)
	lookup := func(f *postgres.Facts) error { _, e := f.LookupOrder(ctx, s, x.ClientOrderID); return e }
	if e := postgres.New(d.b).WithinFacts(ctx, lookup); !errors.Is(e, orders.ErrMissing) {
		t.Fatal(e)
	}
	err := postgres.New(orderDropReply{d.a}).WithinFacts(ctx, func(f *postgres.Facts) error { _, e := f.PlaceOrder(ctx, s, x); return e })
	if !errors.Is(err, postgres.ErrCommitUnknown) {
		t.Fatal(err)
	}
	var found, replay orders.Receipt
	requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		var e error
		found, e = f.LookupOrder(ctx, s, x.ClientOrderID)
		return e
	}))
	apply(ctx, d.b, executeOrder(s, x, &replay)).check(t, nil, true)
	if replay.OrderID != found.OrderID || replay.FillID != found.FillID || found.Amount != "3503.5" || replay.Mismatch {
		t.Fatal(found, replay)
	}
	expect(t, d.b, `(SELECT count(*) FROM order_receipts)=1 AND (SELECT used FROM quote_usage)=0.05 AND (SELECT used FROM capacity_usage)=3503.5
    AND (SELECT count(*) FROM customer_trades)=1 AND (SELECT count(*) FROM risk_events)=1 AND (SELECT count(*) FROM obligations)=1
    AND (SELECT count(*) FROM journals WHERE event_kind='CLIENT_TRADE')=1`)
}

func TestOrderMultiQuoteBudget(t *testing.T) {
	for _, customer := range []bool{true, false} {
		name := "daily"
		if customer {
			name = "institution"
		}
		t.Run(name, func(t *testing.T) {
			d, _ := orderSchema(t)
			s, p := configureOrders(t, d)
			ctx := t.Context()
			src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
			publishOrderBook(t, d, src, s.Live[src], 2, "99.99", [2]string{"100", "3"})
			p.GlobalBPS = "0"
			p.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "0"}}
			apply(ctx, d.a, tradingRule(s, src.Pair, p, 1)).check(t, nil, false)
			if customer {
				apply(ctx, d.a, limitsFor("client", 1, credit("100"))).check(t, nil, false)
			} else {
				apply(ctx, d.a, limitsFor("", 1, dailyRule("100"))).check(t, nil, false)
			}
			intent := func(id, q string) orders.Intent {
				quote := orderQuote(t, d, s, orders.Request{Pair: src.Pair, Side: "BUY", Quantity: q}, nil)
				return orders.Intent{ClientOrderID: id, QuoteID: quote.QuoteID, Quantity: q, SeenPrice: "100"}
			}
			var initial, first, second orders.Receipt
			apply(ctx, d.a, executeOrder(s, intent("seed", "0.8"), &initial)).check(t, nil, false)
			a, b := intent("a", "0.15"), intent("b", "0.15")
			_, loser := d.contend(t, executeOrder(s, a, &first), executeOrder(s, b, &second), false)
			loser.check(t, orders.ErrLimit, false)
			if a.QuoteID == b.QuoteID || initial.Amount != "80" || first.Amount != "15" || second.OrderID != "" {
				t.Fatal(initial, first, second)
			}
			expect(t, d.b, `(SELECT count(*) FROM order_receipts)=2 AND (SELECT used FROM capacity_usage)=95 AND (SELECT sum(consumed) FROM daily_limits)=95
            AND (SELECT sum(used) FROM quote_usage)=0.95 AND (SELECT count(*) FROM obligations)=2 AND (SELECT sum(net) FROM positions)=-0.95`)
		})
	}
}

func TestOrderManualSourceRecovery(t *testing.T) {
	d, _ := orderSchema(t)
	s, p := configureOrders(t, d)
	ctx := t.Context()
	a := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	b := market.Source{Venue: "beta", Pair: a.Pair}
	stock := postgres.Stock{Entity: "issuer", Venue: b.Venue, Account: "demo", LedgerKey: "other", Asset: "USDT", Available: units(t, "100000"), Observed: orderClock(t, d)}
	stock.Expires = stock.Observed.Add(time.Minute)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "other", Category: "VENUE", Owner: b.Venue, Subaccount: "demo", Currency: "USDT"})).check(t, nil, false)
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "beta", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "other", Currency: "USDT", Side: "D", Amount: "100000"}, {Account: "capital", Currency: "USDT", Side: "C", Amount: "100000"}}})).check(t, nil, false)
	apply(ctx, d.a, stockChange(stock, 0)).check(t, nil, false)
	apply(ctx, d.a, configureMarket(b, feedPolicy(), 0)).check(t, nil, false)
	store := postgres.New(d.a)
	var err error
	s.Live[b], err = store.OpenFeed(ctx, b)
	requireOK(t, err)
	publishOrderBook(t, d, b, s.Live[b], 1, "70050", [2]string{"70100", "1"})
	p.Routes = append(p.Routes, orders.Route{Venue: b.Venue, Pair: b.Pair, Account: "demo", Inventory: "other"})
	apply(ctx, d.a, tradingRule(s, a.Pair, p, 1)).check(t, nil, false)
	price := func(want string) {
		t.Helper()
		q := orderQuote(t, d, s, orders.Request{Pair: a.Pair, Side: "BUY", Quantity: "0.05"}, nil)
		if q.Levels[0].Price != want {
			t.Fatal(q, want)
		}
	}
	price("70070")
	old := s.Live[a]
	requireOK(t, store.CloseFeed(ctx, a, old))
	price("70170.1")
	apply(ctx, d.a, configureMarket(a, market.Policy{}, 1)).check(t, nil, false)
	if _, e := store.OpenFeed(ctx, a); !errors.Is(e, market.ErrUnavailable) {
		t.Fatal(e)
	}
	price("70170.1")
	apply(ctx, d.a, configureMarket(a, feedPolicy(), 2)).check(t, nil, false)
	s.Live[a], err = store.OpenFeed(ctx, a)
	requireOK(t, err)
	price("70170.1")
	publishOrderBook(t, d, a, s.Live[a], 1, "69990", [2]string{"70000", "1"})
	late := market.Snapshot{Origin: market.SyntheticOrigin, Source: a, Session: old, Version: 99, At: orderClock(t, d), Bids: []market.Level{{Price: units(t, "97"), Quantity: units(t, "1")}}, Asks: []market.Level{{Price: units(t, "99"), Quantity: units(t, "1")}}}
	if e := store.PublishBook(ctx, late); !errors.Is(e, market.ErrStale) {
		t.Fatal(e)
	}
	price("70070")
}

func TestOrderDecisionAtClose(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	now := orderClock(t, d)
	closeAt := now.Add(time.Second)
	var product catalog.Product
	requireOK(t, d.a.QueryRow(ctx, "SELECT definition FROM instrument_versions WHERE institution_id='client' AND pair=$1 ORDER BY revision DESC LIMIT 1", btcRisk.Instrument).Scan(&product))
	product.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: now.Add(-time.Minute).UnixMicro(), End: closeAt.UnixMicro()}}}
	k := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: btcRisk.Instrument}
	apply(ctx, d.a, instrumentWrite(k, product, 1, "operator")).check(t, nil, false)
	// Advance only after the gate and before Admit reads the primary's
	// valuation clock. No wall-clock sleeps or coarse deadline assumptions.
	execute(t, d.a, `CREATE TABLE order_clock(at_time timestamptz NOT NULL,decision timestamptz NOT NULL);
    CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM order_clock; $$;
    CREATE FUNCTION advance_to_decision() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN UPDATE order_clock SET at_time=decision;RETURN NEW; END $$;
    CREATE TRIGGER use_decision BEFORE INSERT ON customer_trades FOR EACH ROW EXECUTE FUNCTION advance_to_decision();`)
	_, err := d.a.Exec(ctx, "INSERT INTO order_clock VALUES ($1,$2)", now, closeAt)
	requireOK(t, err)
	q := orderQuote(t, d, s, orders.Request{Pair: k.Pair, Side: "BUY"}, nil)
	if !q.ExpiresAt.After(closeAt) {
		t.Fatal("fixture must isolate market close from quote expiry")
	}
	intent := orders.Intent{ClientOrderID: "closing", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	var r orders.Receipt
	apply(ctx, d.a, executeOrder(s, intent, &r)).check(t, orders.ErrClosed, false)
	expect(t, d.b, `(SELECT used FROM quote_usage)=0 AND (SELECT used FROM capacity_usage)=0
     AND NOT EXISTS(SELECT FROM order_intents) AND NOT EXISTS(SELECT FROM customer_trades)
     AND NOT EXISTS(SELECT FROM budget_claims) AND NOT EXISTS(SELECT FROM daily_limits)
     AND NOT EXISTS(SELECT FROM risk_legs) AND NOT EXISTS(SELECT FROM order_receipts)
     AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')`)
	_, err = d.a.Exec(ctx, "UPDATE order_clock SET decision=$1", closeAt.Add(-time.Microsecond))
	requireOK(t, err)
	apply(ctx, d.a, executeOrder(s, intent, &r)).check(t, nil, false)
	if !r.FilledAt.Equal(closeAt.Add(-time.Microsecond)) {
		t.Fatal(r)
	}
}

// Suppress the third row of a batch without returning a PostgreSQL error.
// A short insert must stop the order before any audit or receipt is accepted.
func TestOrderShortJournal(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "short", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	execute(t, d.a, `CREATE FUNCTION skip_line() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.line_no=3 THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER skip_third BEFORE INSERT ON entries FOR EACH ROW EXECUTE FUNCTION skip_line();`)
	var r orders.Receipt
	apply(ctx, d.a, executeOrder(s, x, &r)).check(t, postgres.ErrUnbalanced, false)
	expect(t, d.b, `(SELECT used FROM quote_usage)=0 AND (SELECT used FROM capacity_usage)=0
 AND NOT EXISTS(SELECT FROM customer_trades) AND NOT EXISTS(SELECT FROM order_intents)
 AND NOT EXISTS(SELECT FROM daily_limits) AND NOT EXISTS(SELECT FROM capacity_holds)
 AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM obligations)
 AND NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')`)
	execute(t, d.a, "DROP TRIGGER skip_third ON entries")
	apply(ctx, d.a, executeOrder(s, x, &r)).check(t, nil, false)
	apply(ctx, d.a, executeOrder(s, x, &r)).check(t, nil, true)
	expect(t, d.b, `(SELECT count(*) FROM entries e JOIN journals j ON j.id=e.journal_id WHERE j.event_kind='CLIENT_TRADE')=4
 AND (SELECT count(*) FROM obligations)=1 AND (SELECT used FROM capacity_usage)=3503.5`)
}

func TestOrderReceiptAuditRollback(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	ctx := t.Context()
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "audit", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	// This credit line already has the correct ceiling. Any UPDATE OF
	// ceiling would rewrite the row twice, even though only used changes.
	execute(t, d.a, `CREATE FUNCTION fail_rewrite() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'redundant ceiling update'; END $$;
 CREATE TRIGGER redundant BEFORE UPDATE OF ceiling ON capacity_usage FOR EACH ROW EXECUTE FUNCTION fail_rewrite();
 CREATE FUNCTION suppress_row() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;`)
	var r orders.Receipt
	for _, table := range []string{"order_receipts", "trading_audit"} {
		execute(t, d.a, "CREATE TRIGGER suppress BEFORE INSERT ON "+table+" FOR EACH ROW EXECUTE FUNCTION suppress_row()")
		apply(ctx, d.a, executeOrder(s, x, &r)).check(t, postgres.ErrConflict, false)
		if r.OrderID != "" {
			t.Fatal("returned a receipt for a rolled-back intent")
		}
		expect(t, d.b, `(SELECT used FROM quote_usage)=0 AND (SELECT used FROM capacity_usage)=0
 AND NOT EXISTS(SELECT FROM customer_trades) AND NOT EXISTS(SELECT FROM order_intents)
 AND NOT EXISTS(SELECT FROM daily_limits) AND NOT EXISTS(SELECT FROM capacity_holds)
 AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM obligations)
 AND NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM trading_audit WHERE event='FILLED')`)
		execute(t, d.a, "DROP TRIGGER suppress ON "+table)
	}
	apply(ctx, d.a, executeOrder(s, x, &r)).check(t, nil, false)
	apply(ctx, d.a, executeOrder(s, x, &r)).check(t, nil, true)
	expect(t, d.b, `(SELECT count(*) FROM trading_audit WHERE event='FILLED')=1
 AND EXISTS(SELECT FROM trading_audit WHERE event='FILLED' AND reference=$1 AND actor=$2
 AND channel=$3 AND auth_revision=$4 AND entity_id=$5 AND institution_id=$6 AND subject_id=$7)
 AND (SELECT count(*) FROM order_receipts)=1 AND (SELECT used FROM capacity_usage)=3503.5`,
		r.OrderID, s.Actor, s.Channel, s.AuthorizationRevision, s.Entity, s.Institution, s.Subject)
}

func TestOrderLeaseOwnership(t *testing.T) {
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	generation := s.Live[market.Source{Venue: "alpha", Pair: btcRisk.Instrument}]
	visible := "EXISTS(SELECT FROM (" + postgres.LeasedMarketHeads() + ") h WHERE h.venue='alpha' AND h.generation=$1)"
	execute(t, d.a, "BEGIN; SELECT pg_advisory_xact_lock(7101072)")
	execute(t, d.b, "BEGIN")
	execute(t, d.b, "SELECT pg_advisory_xact_lock($1::bigint)", -generation)
	expect(t, d.b, "NOT "+visible, generation) // same database, separate owners
	execute(t, d.b, "ROLLBACK")
	execute(t, d.a, "SELECT pg_advisory_xact_lock($1::bigint)", -generation-1)
	expect(t, d.b, "NOT "+visible, generation) // wrong generation
	execute(t, d.a, "SELECT pg_advisory_xact_lock($1::bigint)", -generation)
	expect(t, d.b, visible, generation)
	execute(t, d.a, "COMMIT")
	expect(t, d.b, "NOT "+visible, generation) // previous read cannot authorize another
}

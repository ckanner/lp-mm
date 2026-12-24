//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Local, synthetic sources only. Use one committed customer order, both
// execution protocols and the operations read model on the same database.
type fiatSite struct {
	*boardBench
	spot    postgres.HedgeRequest
	api     *cex.Client
	sim     *simvenue.Simulator
	brokers map[string]*brokerTrial
	closeAt time.Time
}

// Prepare the funded and registered execution accounts without preinstalling
// a fiat product, a subject policy, a fiat switch or a board approval.
func emptyFiatSite(t *testing.T, untilClose time.Duration, clearing ...string) *fiatSite {
	t.Helper()
	ctx := t.Context()
	if clearing == nil {
		clearing = []string{"BTC", "USDT", "USD", "EUR", "JPY"}
	}
	d := boardWithClearing(t, clearing...)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange"} {
		extendSchema(t, d.database, name)
	}
	x := &fiatSite{boardBench: d, brokers: make(map[string]*brokerTrial)}
	for _, ccy := range []string{"EUR", "JPY"} {
		d.save(t, registry.DictionaryChange{Edit: regEdit("add-" + ccy), Kind: "CURRENCY", Code: ccy, Name: ccy})
	}
	bank := regBank()
	bank.Assets = append(bank.Assets, "JPY")
	d.save(t, bank)
	for _, a := range []postgres.Account{
		{Entity: "issuer", Key: "settle", Owner: "client", Subaccount: "trade", Currency: "JPY", Category: "CLIENT"},
		{Entity: "issuer", Key: "desk", Owner: "issuer", Subaccount: "main", Currency: "JPY", Category: "TRADING"},
		{Entity: "issuer", Key: "capital", Owner: "issuer", Subaccount: "main", Currency: "JPY", Category: "EQUITY"},
		{Entity: "issuer", Key: "expense", Owner: "issuer", Subaccount: "main", Currency: "JPY", Category: "FEE"},
		{Entity: "issuer", Key: "capital", Owner: "issuer", Subaccount: "main", Currency: "USD", Category: "EQUITY"},
		{Entity: "issuer", Key: "expense", Owner: "issuer", Subaccount: "main", Currency: "USD", Category: "FEE"},
	} {
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	}
	x.addSpot(t)
	d.scope.BrokerLimits = make(map[market.Source]orders.BrokerLimit)
	x.closeAt = orderClock(t, d.database).Add(untilClose)
	return x
}

func (x *fiatSite) fiatInputs(t *testing.T, ccy string) (catalog.Key, catalog.Product, orders.Policy) {
	t.Helper()
	k, product := anchorDefinition()
	k.Pair = "BTC/" + ccy
	p := x.storedTradingPolicy(t)
	p.Routes = []orders.Route{{Venue: x.spot.Routes[0].Venue, Account: x.spot.Routes[0].Account, Inventory: "test-stock", Pair: btcRisk.Instrument}}
	if ccy != "USD" {
		product.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: x.closeAt.Add(-time.Hour).UnixMicro(), End: x.closeAt.UnixMicro()}}}
		product.FX = "EUR/USD"
		if ccy == "JPY" {
			product.FX, product.AmountScale = "USD/JPY", 0
		}
		b := x.addBroker(t, product.FX, "fx-"+ccy)
		x.brokers[ccy] = b
		p.Routes = append(p.Routes, orders.Route{Venue: b.a.Venue, Pair: b.a.Pair, Account: b.a.Alias, Inventory: b.a.Position})
	}
	x.approval.Marks = append(x.approval.Marks, board.Mark{Pair: k.Pair, BufferBPS: "500"})
	return k, product, p
}

func newFiatSite(t *testing.T, untilClose time.Duration, currencies ...string) *fiatSite {
	t.Helper()
	x := emptyFiatSite(t, untilClose)
	d, ctx := x.boardBench, t.Context()
	for _, ccy := range currencies {
		k, product, p := x.fiatInputs(t, ccy)
		apply(ctx, d.a, instrumentWrite(k, product, 0, "operator")).check(t, nil, false)
		apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.SetFiat(ctx, "issuer", ccy, true, 0, "operator")
		}).check(t, nil, false)
		apply(ctx, d.a, tradingRule(d.scope, k.Pair, p, 0)).check(t, nil, false)
	}
	requireOK(t, d.importPolicy(t, d.approval))
	return x
}

func (x *fiatSite) addSpot(t *testing.T) {
	t.Helper()
	bridge := new(fixtureBridge)
	srv := httptest.NewUnstartedServer(bridge)
	t.Cleanup(srv.Close)
	rules := startTrial(t, false, simvenue.Match, "desk", 0).r.Rules
	api, err := cex.NewManagedLoopback("http://"+srv.Listener.Addr().String(), "legs", "desk", rules, time.Now)
	requireOK(t, err)
	x.api = api
	key := api.Key(hedge.Intent{Key: btcRisk, Trigger: "spot-legs"}.ClientID())
	cfg := simvenue.Fixture(89)
	cfg.Venue, cfg.Account, cfg.Start, cfg.Now = key.Venue, key.Account, brokerNow().Truncate(time.Millisecond), time.Now
	cfg.Book.Bids = []venue.Level{{Price: units(t, "69994"), Quantity: units(t, "1000000")}}
	cfg.Book.Asks = []venue.Level{{Price: units(t, "70000"), Quantity: units(t, "1")}}
	x.sim, err = simvenue.New(cfg)
	requireOK(t, err)
	bridge.key, bridge.s = key, x.sim
	srv.Start()
	req := fixtureAccount(t, x.database, x.scope, key, rules)
	req.Intent.Trigger = "spot-legs"
	req.Routes[0].FeeRate = riskUnits(t, "0")
	req.Risk.Bid = units(t, "69994")
	x.spot = req
	src := market.Source{Venue: key.Venue, Pair: key.Pair}
	x.scope.Live[src] = req.Routes[0].Session
	publishOrderBook(t, x.database, src, x.scope.Live[src], 2, "69994", [2]string{"70000", "1"})
	x.save(t, registry.DictionaryChange{Edit: regEdit("new-loop"), Kind: "VENUE", Code: key.Venue, Name: "Local loopback"})
	reg := regSpot()
	reg.Edit = regEdit("new-loop-spot")
	reg.ID, reg.Provider, reg.AccountAlias, reg.Assets = "spot-loop", key.Venue, key.Account, []string{"BTC", "USDT"}
	x.save(t, reg)
	a := x.approval.Sources[0]
	a.Venue, a.Account, a.Inventory, a.ExternalID, a.Revision = key.Venue, key.Account, "test-stock", reg.ID, req.Routes[0].Revision
	x.approval.Sources = append(x.approval.Sources, a)
}

func (x *fiatSite) addBroker(t *testing.T, pair, name string) *brokerTrial {
	t.Helper()
	ctx := t.Context()
	base, counter, _ := strings.Cut(pair, "/")

	x.save(t, registry.DictionaryChange{Edit: regEdit("add-" + name), Kind: "VENUE", Code: name, Name: "Local FX"})
	v := registry.ExternalChange{Edit: regEdit("open-" + name), ID: "broker-" + name, Name: "Local broker", Provider: name, AccountAlias: "paper-" + name, Kind: "BROKER", Assets: []string{base, counter}}
	x.save(t, v)
	a := broker.Account{Binding: fx.Binding{Source: market.Source{Venue: name, Pair: pair}, Sender: "TRADES", Target: "DESK"}, Entity: "issuer", Alias: v.AccountAlias, Trading: "desk", Expense: "expense"}
	requireOK(t, x.a.QueryRow(ctx, `SELECT max(account_key) FILTER(WHERE role='BROKER_POSITION'),max(account_key) FILTER(WHERE role='BROKER_MARGIN')
 FROM registry_bindings WHERE entity_id='issuer' AND external_id=$1`, v.ID).Scan(&a.Position, &a.Collateral))
	apply(ctx, x.a, post(postgres.Journal{Entity: a.Entity, Kind: "OPENING", Reference: "margin-" + name, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: a.Collateral, Currency: counter, Side: "D", Amount: "50000"}, {Account: "capital", Currency: counter, Side: "C", Amount: "50000"},
	}})).check(t, nil, false)
	b := &brokerTrial{t: t, d: x.database, db: postgres.New(x.a), a: a, control: hedge.NewGate(a.Entity, "spot-1", "session-1")}
	b.policy(true, 0)
	b.x = broker.Statement{Account: a, Deposit: units(t, "50000"), Credit: units(t, "100000")}
	b.observe("opening-"+name, true)
	key := risk.Key{Entity: a.Entity, Instrument: pair}
	b.r = broker.Request{Intent: hedge.Intent{Key: key, Trigger: "original-" + name}, Risk: riskCase(t, key, 0), Marks: map[string]risk.Mark{btcRisk.Instrument: flat(t, "70000")}, Revision: 1, Interval: time.Microsecond,
		MarginPerBase: units(t, "1"), Rules: spot.Rules{Pair: pair, Quantity: spot.Grid{Min: units(t, "0.01"), Step: units(t, "0.01"), Max: units(t, "50000")},
			Price: spot.Grid{Min: units(t, "0.0001"), Step: units(t, "0.0001"), Max: units(t, "200")}, MinNotional: units(t, "0.01")}}
	pol := feedPolicy()
	pol.TTL = time.Minute
	pol.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: brokerNow().Add(-time.Hour).UnixMicro(), End: brokerNow().Add(time.Hour).UnixMicro()}}}
	apply(ctx, x.a, configureMarket(a.Source, pol, 0)).check(t, nil, false)
	gen, err := b.db.OpenFeed(ctx, a.Source)
	requireOK(t, err)
	b.r.MarketSession = gen
	bind := a.Binding
	bind.Sender = "PRICES"
	seq, err := b.db.BindFX(ctx, bind, gen)
	requireOK(t, err)
	requireOK(t, b.db.RecordFX(ctx, fx.Event{Binding: bind, Generation: gen, Sequence: seq, Next: seq + 1, Kind: fx.Logon, SentAt: brokerNow()}))
	c := x.scope.Controls[btcRisk.Instrument]
	c.USDPerBase = flat(t, "1.12")
	bid, ask := "1.12", "1.121"
	if base == "USD" {
		c.USDPerBase, c.USDPerQuote = flat(t, "1"), units(t, "0.006666666666666666")
		bid, ask = "149.99", "150"
	}
	fiatBook(t, b, seq+1, bid, ask)
	b.connect(1)
	b.r.Risk.USDPerBase, b.r.Risk.USDPerQuote = c.USDPerBase, c.USDPerQuote
	x.spot.Marks[pair] = c.USDPerBase
	x.scope.Live[a.Source], x.scope.Controls[pair] = gen, c
	x.scope.BrokerLimits[a.Source] = orders.BrokerLimit{Base: b.x.Credit, Quote: units(t, "15000000"), At: b.x.At, Until: b.x.Until}
	source := x.approval.Sources[0]
	source.Venue, source.Instrument, source.Account, source.ExternalID, source.Inventory, source.Collateral, source.FeeBasis, source.FeePerBase = a.Venue, pair, a.Alias, v.ID, a.Position, a.Collateral, "PER_BASE", "0"
	source.Schedules = map[string]market.Policy{"normal": pol}
	x.approval.Sources = append(x.approval.Sources, source)

	l := x.approval.Limits[0]
	l.Instrument, l.LongLimit, l.ShortLimit, l.ShortWaitMS = pair, "50000", "50000", "60000"
	x.approval.Limits = append(x.approval.Limits, l)
	requireOK(t, b.control.Sync(ctx, b.db))
	return b
}

func fiatBook(t *testing.T, b *brokerTrial, seq int64, bid, ask string) {
	t.Helper()
	bind := b.a.Binding
	bind.Sender = "PRICES"
	requireOK(t, b.db.RecordFX(t.Context(), fx.Event{Binding: bind, Generation: b.r.MarketSession, Sequence: seq, Next: seq + 1, Kind: fx.Snapshot, SentAt: brokerNow(),
		Bids: []market.Level{{Price: units(t, bid), Quantity: units(t, "100000")}}, Asks: []market.Level{{Price: units(t, ask), Quantity: units(t, "100000")}}}))
}

// Rates in the immutable quote are exact fractions. A risk mark is the
// implied price for the signed allocated legs, not the market rate.
type fiatExample struct {
	name, ccy, side, qty, price, cash, usage             string
	unitCost, spotRate, spotCash, bridge, fxRate, fxMark string
}

func TestFiatLegs(t *testing.T) {
	for _, tc := range []fiatExample{
		{"L03", "USD", "BUY", "0.1", "70070", "7007", "7007", "70000", "70000", "7000", "7007", "", ""},
		{"L01", "EUR", "BUY", "0.2", "62562.5", "12512.5", "14014", "62500", "70000", "14000", "14000", "28/25", "1.118881118881118881"},
		{"L02", "JPY", "BUY", "0.1", "10510500", "1051050", "7007", "10500000", "70000", "7000", "7000", "150", "150.15"},
		{"L06", "EUR", "SELL", "0.2", "62376.45", "12475.29", "13972.33", "69994000/1121", "69994", "13998.8", "13998.8", "1121/1000", "1.122122211187074609"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currencies := []string{tc.ccy}
			if tc.ccy == "USD" {
				// A healthy USD/JPY route must not turn an accounting
				// conversion into a request to buy or sell dollars.
				currencies = append(currencies, "JPY")
			}
			x := newFiatSite(t, time.Hour, currencies...)
			d := x.database
			pair := "BTC/" + tc.ccy
			if tc.ccy == "JPY" {
				orderQuote(t, d, x.scope, orders.Request{Pair: pair, Side: tc.side, Amount: "1051050.01"}, orders.ErrInvalid)
				expect(t, d.b, "NOT EXISTS(SELECT FROM order_quotes) AND NOT EXISTS(SELECT FROM capacity_holds)")
				// The same input field must work when the JPY budget is an integer.
				budget := orderQuote(t, d, x.scope, orders.Request{Pair: pair, Side: tc.side, Amount: tc.cash}, nil)
				if !slices.Contains(budget.Levels, orders.Level{Quantity: tc.qty, Price: tc.price}) || budget.UsedQuantity != "0" {
					t.Fatal("integer JPY budget did not buy the expected lot", budget)
				}
				expect(t, d.b, `EXISTS(SELECT FROM order_quotes q JOIN quote_usage u USING(quote_id),
 jsonb_array_elements(q.snapshot->'Levels') tier
 WHERE q.quote_id=$1 AND u.used=0 AND u.revision=1 AND tier->>'Quantity'=$2 AND tier->>'Amount'=$3)
 AND NOT EXISTS(SELECT FROM capacity_holds)`, budget.QuoteID, tc.qty, tc.cash)
			}
			q := orderQuote(t, d, x.scope, orders.Request{Pair: pair, Side: tc.side, Quantity: tc.qty}, nil)
			if len(q.Levels) != 3 || !slices.Contains(q.Levels, orders.Level{Quantity: tc.qty, Price: tc.price}) {
				t.Fatal("wrong exact quote", q)
			}
			intent := orders.Intent{ClientOrderID: "local-" + tc.name, QuoteID: q.QuoteID, Quantity: tc.qty, SeenPrice: tc.price}
			var order orders.Receipt
			apply(t.Context(), d.a, executeOrder(x.scope, intent, &order)).check(t, nil, false)
			if order.Amount != tc.cash || order.Price != tc.price || order.Side != tc.side || order.Pair != pair || order.Quantity != tc.qty || order.ClientOrderID != intent.ClientOrderID || order.QuoteID != q.QuoteID || order.Replay || order.Mismatch {
				t.Fatal("wrong original fiat receipt", order)
			}
			t.Logf("receipt %s %s %s %s at %s", tc.name, order.Quantity, order.Pair, order.Amount, order.Price)

			x.checkClient(t, tc, order)
			x.dispatchSpot(t, tc)
			rows := x.dispatchFX(t, tc)
			var replay orders.Receipt
			apply(t.Context(), d.b, executeOrder(x.scope, intent, &replay)).check(t, nil, true)
			replay.Replay = false
			if !reflect.DeepEqual(replay, order) {
				t.Fatal("customer receipt changed after hedging", replay, order)
			}
			x.checkClient(t, tc, order)
			if tc.ccy == "USD" {
				riskCurrencies(t, d, x.scope.Entity).check(t, "USD", "7007", "0", "", "0", "")
			}
			x.checkTrace(t, tc, order, rows)
		})
	}
}

// L05. Freeze only the isolated admission clock at the exact product close.
// Fresh, tradable broker snapshots keep arriving. Old quotes are unexpired.
// Both directions are checked before allowing any other fill on this ledger.
// An FX leg carries a dollar limit and no buffer. Its band is tested at the
// live price itself, 1.121, and only when it is widened.
func TestFXLimits(t *testing.T) {
	x := newFiatSite(t, time.Hour, "EUR")
	band, limit := ops.ResourceID("issuer", "LONG_BAND", "", "", "EUR/USD"), ops.ResourceID("issuer", "LONG_USD", "", "", "EUR/USD")
	a := x.approval
	a.Choices[band], a.Choices[limit] = []string{"30000", "40000", "40001"}, []string{"44000", "44840", "50000"}
	x.op.Grants = append(x.op.Grants, band, limit)
	line := slices.IndexFunc(a.Limits, func(l board.Limit) bool { return l.Instrument == "EUR/USD" })
	approve := func(long, usd string, ok bool) {
		t.Helper()
		requireOK(t, x.a.QueryRow(t.Context(), "SELECT max(revision) FROM ops_policy_versions").Scan(&a.Expected))
		a.Limits = slices.Clone(a.Limits)
		a.Limits[line].LongBand, a.Limits[line].LongUSD = long, usd
		a.Proof, a.UntilUS = fmt.Sprintf("fx-review-%d", a.Expected), a.UntilUS+time.Minute.Microseconds()
		if err := x.importPolicy(t, a); ok && err != nil || !ok && !errors.Is(err, postgres.ErrInvalid) {
			t.Fatal(long, usd, err)
		}
	}
	set := func(id, value, notice string, ok bool) {
		t.Helper()
		r := x.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)[0]
		got, err := x.call(t, board.Change{OperationID: "fx-" + r.Version + "-" + value, ResourceID: id, ExpectedVersion: r.Version, OldValue: r.Value, Value: value, Reason: "checked"})
		if !ok {
			opsWant(t, err, "INVALID_CONFIG")
			return
		}
		requireOK(t, err)
		if got.Notice != notice || got.NewValue != value {
			t.Fatal(got)
		}
	}
	approve("40000", "44839.99", false)
	approve("40000", "44840", true)
	set(band, "40001", "", false)
	set(limit, "44000", board.BandTightened, true)
	// The band already in force is worth more than the lowered limit. A new
	// term, and a deeper cut, still go through.
	approve("40000", "44000", true)
	approve("40000", "1000", true)
	approve("40001", "44000", false)
	set(limit, "50000", "", true)
	set(band, "40001", "", true)
	set(band, "30000", "", true)
	// Without a price a band can only be narrowed.
	execute(t, x.a, "UPDATE market_heads SET active=false WHERE pair='EUR/USD'")
	set(band, "40000", "", false)
	set(limit, "44000", board.BandTightened, true)
	approve("30000", "44000", true)
	approve("30001", "44000", false)
}

func TestFiatLegsClosed(t *testing.T) {
	x := newFiatSite(t, 15*time.Second, "EUR", "JPY", "USD")
	d, ctx := x.database, t.Context()
	type held struct {
		req    orders.Request
		intent orders.Intent
	}
	var prior []held
	for _, asset := range []string{"EUR", "JPY", "USD", "USDT"} {
		for _, side := range []string{"BUY", "SELL"} {
			req := orders.Request{Pair: "BTC/" + asset, Side: side, Quantity: "0.1"}
			q := orderQuote(t, d, x.scope, req, nil)
			if len(q.Levels) != 3 || q.Levels[1].Quantity != "0.1" || !q.ExpiresAt.After(x.closeAt) {
				t.Fatal("need unexpired pre-close quote", q)
			}
			prior = append(prior, held{req, orders.Intent{ClientOrderID: "old-" + asset + "-" + side, QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[1].Price}})
		}
	}
	execute(t, d.a, `CREATE TABLE order_clock(at_time timestamptz NOT NULL);
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM order_clock; $$`)
	execute(t, d.a, "INSERT INTO order_clock VALUES ($1)", x.closeAt)
	fiatBook(t, x.brokers["EUR"], 3, "1.12", "1.121")
	fiatBook(t, x.brokers["JPY"], 3, "149.99", "150")
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(active AND sequence_no=3 AND captured_us+60000000>extract(epoch FROM budget_now())*1000000) FROM market_heads WHERE pair IN ('EUR/USD','USD/JPY'))`)
	for _, h := range prior[:4] {
		orderQuote(t, d, x.scope, h.req, orders.ErrClosed)
		var r orders.Receipt
		apply(ctx, d.a, executeOrder(x.scope, h.intent, &r)).check(t, orders.ErrClosed, false)
		if !reflect.DeepEqual(r, orders.Receipt{}) {
			t.Fatal("market closed but received execution", r)
		}
	}
	expect(t, d.b, `(SELECT count(*)=8 AND bool_and(used=0 AND revision=1) FROM quote_usage)
 AND NOT EXISTS(SELECT FROM order_intents) AND NOT EXISTS(SELECT FROM customer_trades)
 AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM obligations) AND NOT EXISTS(SELECT FROM capacity_holds)
 AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE') AND NOT EXISTS(SELECT FROM daily_limits)`)
	for _, h := range prior[4:] {
		q := orderQuote(t, d, x.scope, h.req, nil)
		if q.QuoteID == h.intent.QuoteID || q.Pair != h.req.Pair || q.Side != h.req.Side || len(q.Levels) != 3 || q.Levels[1].Price != h.intent.SeenPrice {
			t.Fatal("unaffected quote changed", q)
		}
		var r orders.Receipt
		apply(ctx, d.a, executeOrder(x.scope, h.intent, &r)).check(t, nil, false)
		if r.QuoteID != h.intent.QuoteID || r.Pair != h.req.Pair || r.Side != h.req.Side || r.Price != h.intent.SeenPrice || !r.FilledAt.Equal(x.closeAt) || r.Replay {
			t.Fatal("valid unaffected old quote was not executable", r)
		}
	}
	expect(t, d.b, `(SELECT count(*)=4 AND bool_and(pair IN ('BTC/USD','BTC/USDT')) FROM order_receipts)
 AND (SELECT count(*)=4 AND bool_and(instrument='BTC/USDT') FROM risk_legs)
 AND NOT EXISTS(SELECT FROM venue_orders) AND NOT EXISTS(SELECT FROM fx_trade_sent WHERE kind='D')`)
}

// L05 also requires quotes actually captured after close. Use the real
// fixture clock here and a finished session, independently of the exact
// closing boundary above. No source is allowed to future-date a snapshot.
func TestFiatBooksAfterHours(t *testing.T) {
	x := newFiatSite(t, -time.Minute, "EUR", "JPY", "USD")
	fiatBook(t, x.brokers["EUR"], 3, "1.1201", "1.121")
	fiatBook(t, x.brokers["JPY"], 3, "149.98", "150")
	expect(t, x.b, `(SELECT count(*)=2 AND count(DISTINCT h.pair)=2
 AND bool_and(h.active AND h.sequence_no=3 AND e.kind='W' AND h.captured_us=e.sent_us
 AND e.sent_us>$1 AND h.captured_us<=extract(epoch FROM budget_now())*1000000
 AND h.captured_us+60000000>extract(epoch FROM budget_now())*1000000)
 FROM market_heads h JOIN fx_receive_events e USING(venue,pair,generation,sequence_no)
 WHERE h.pair IN ('EUR/USD','USD/JPY'))`, x.closeAt.UnixMicro())
	for _, asset := range []string{"EUR", "JPY"} {
		for _, side := range []string{"BUY", "SELL"} {
			orderQuote(t, x.database, x.scope, orders.Request{Pair: "BTC/" + asset, Side: side, Quantity: "0.1"}, orders.ErrClosed)
		}
	}
	expect(t, x.b, `NOT EXISTS (SELECT FROM order_quotes) AND NOT EXISTS(SELECT FROM capacity_holds)
 AND NOT EXISTS(SELECT FROM fx_dispatches) AND NOT EXISTS(SELECT FROM venue_orders)`)
	for _, asset := range []string{"USD", "USDT"} {
		for _, side := range []string{"BUY", "SELL"} {
			q := orderQuote(t, x.database, x.scope, orders.Request{Pair: "BTC/" + asset, Side: side, Quantity: "0.1"}, nil)
			if q.Pair != "BTC/"+asset || q.Side != side || len(q.Levels) != 3 {
				t.Fatal("unaffected route unavailable", q)
			}
		}
	}
}

func (x *fiatSite) checkClient(t *testing.T, tc fiatExample, r orders.Receipt) {
	t.Helper()
	in, receipt, out, payment := tc.ccy, tc.cash, "BTC", tc.qty
	if tc.side == "SELL" {
		in, receipt, out, payment = out, payment, in, receipt
	}
	expect(t, x.b, `(SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM capacity_holds) AND (SELECT count(*)=1 FROM obligations) AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=1 AND bool_and(used=$1::text::numeric AND currency='USD') FROM capacity_usage)
 AND (SELECT count(*)=1 AND bool_and(consumed=$1::text::numeric) FROM daily_limits)
 AND EXISTS(SELECT FROM order_receipts r JOIN settlement_status o ON o.trade_id=r.trade_id AND o.entity_id=r.entity_id
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 JOIN budget_decisions d ON (d.entity_id,d.id,d.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN risk_events e ON (e.entity_id,e.id)=(r.entity_id,r.fill_id)
 WHERE h.currency='USD' AND h.amount=$1::text::numeric AND d.notional=h.amount AND o.client_order_id=$2
 AND 'O'||r.trade_id=$3 AND 'F'||r.fill_id=$4 AND r.quote_id=$5 AND r.pair=$6
 AND NOT o.released AND o.received=0 AND o.delivered=0 AND o.receive_currency=$7 AND o.receivable=$8::text::numeric
 AND o.pay_currency=$9 AND o.payable=$10::text::numeric AND e.kind='CLIENT' AND e.reference=r.trade_id::text
 AND e.payload->>'Cash'=$11 AND e.payload->>'Price'=$12 AND e.payload->>'AnchorAsset'='USDT'
 AND e.payload->>'AnchorRate'='1' AND e.payload->>'CashRounding'='0')`, tc.usage, r.ClientOrderID, r.OrderID, r.FillID, r.QuoteID, r.Pair, in, receipt, out, payment, tc.cash, tc.price)
	fxSource := market.Source{}
	if b := x.brokers[tc.ccy]; b != nil {
		fxSource = b.a.Source
	}
	expect(t, x.b, `EXISTS(SELECT FROM order_quotes q JOIN quote_usage u USING(quote_id),
 jsonb_array_elements(q.snapshot->'Levels') tier
 WHERE q.quote_id=$1 AND u.used=$2::text::numeric AND u.revision=2 AND tier->>'Quantity'=$2
 AND tier->>'Price'=$3 AND tier->>'Amount'=$4 AND tier->>'UnitCost'=$5 AND tier->>'BaseBPS'='10'
 AND tier#>>'{Spot,Rate}'=$6 AND tier#>>'{FX,Rate}'=$7 AND tier#>>'{Spot,Pair}'='BTC/USDT'
 AND tier#>>'{Spot,Venue}'=$8 AND tier#>>'{FX,Venue}'=$9 AND tier#>>'{FX,Pair}'=$10)`,
		r.QuoteID, tc.qty, tc.price, tc.cash, tc.unitCost, tc.spotRate, tc.fxRate, x.spot.Routes[0].Venue, fxSource.Venue, fxSource.Pair)
	spotQty, stable := "-"+tc.qty, tc.bridge
	anchor, usd := "-"+tc.bridge, tc.bridge
	if tc.side == "SELL" {
		spotQty, stable, anchor, usd = tc.qty, "-"+tc.bridge, tc.bridge, "-"+tc.bridge
	}
	expect(t, x.b, `EXISTS(SELECT FROM risk_events e JOIN risk_legs l ON l.event_id=e.id AND l.entity_id=e.entity_id
 WHERE 'F'||e.id=$1 AND e.payload->>'AnchorQuantity'=$2 AND e.payload->>'AnchorUSD'=$3 AND e.payload->>'AnchorResidual'='0'
 AND l.instrument='BTC/USDT' AND l.quantity=$4::text::numeric AND l.counter_value=$5::text::numeric)`, r.FillID, anchor, usd, spotQty, stable)
	if tc.ccy == "USD" {
		expect(t, x.b, "(SELECT count(*)=1 FROM risk_legs WHERE 'F'||event_id=$1)", r.FillID)
		return
	}
	qty, cash := tc.cash, "-"+tc.bridge
	if tc.side == "SELL" {
		qty, cash = "-"+tc.cash, tc.bridge
	}
	if tc.ccy == "JPY" {
		qty, cash = cash, qty
	}
	expect(t, x.b, `(SELECT count(*)=2 FROM risk_legs WHERE 'F'||event_id=$1)
 AND EXISTS(SELECT FROM risk_legs WHERE 'F'||event_id=$1 AND instrument=$2 AND quantity=$3::text::numeric
 AND counter_value=$4::text::numeric AND price=$5::text::numeric)`, r.FillID, x.brokers[tc.ccy].a.Pair, qty, cash, tc.fxMark)
}

func (x *fiatSite) dispatchSpot(t *testing.T, tc fiatExample) {
	t.Helper()
	ctx := t.Context()
	req := x.spot
	price, held, principal, buy, sell := tc.spotRate, "USDT", tc.spotCash, tc.qty, "0"
	if tc.side == "SELL" {
		held, principal, buy, sell = "BTC", tc.qty, "0", tc.qty
	}
	var plan postgres.HedgeResult
	apply(ctx, x.a, reserveHedge(req, &plan)).check(t, nil, false)
	if plan.ID == 0 || plan.Decision.Sendable.Abs().String() != tc.qty {
		t.Fatal("missing spot plan", plan)
	}
	assertPending(t, x.b, btcRisk, buy, sell)
	expect(t, x.b, `(SELECT asset=$1 AND held=$2::text::numeric AND original=held AND spent=0 FROM hedge_holds)`, held, principal)
	store := postgres.New(x.b)
	gate := hedge.NewGate(x.scope.Entity, "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, store))
	sender := gate.Bind(store.CheckHedgeWrite, dispatchFixture(x.a, req, x.api).Claim, x.api, time.Now)
	sent, err := sender.Dispatch(ctx, req.Intent)
	requireOK(t, err)
	if sent.State != venue.Filled || sent.Order.Key != x.api.Key(req.Intent.ClientID()) || string(sent.Order.Side) != tc.side || sent.Order.Quantity.String() != tc.qty || sent.Order.Limit.String() != price || sent.Filled != sent.Order.Quantity {
		t.Fatal("wrong loopback LIMIT IOC", sent)
	}
	expect(t, x.b, `(SELECT held=original AND spent=0 FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_fills WHERE pair='BTC/USDT')`)
	e, fills, err := rWithClock(req).Recover(ctx, x.api, sent.Order)
	requireOK(t, err)
	if e.OrderID != sent.OrderID || len(fills) != 1 || fills[0].Price.String() != price || fills[0].Quantity != sent.Order.Quantity || fills[0].Fee.Sign() != 0 {
		t.Fatal("wrong spot evidence", e, fills)
	}
	report := hedge.Report{Intent: req.Intent, Channel: hedge.Query, Actor: "checker", Reference: "spot-confirm", Evidence: e, Fills: fills}
	reported(t, x.b, report, hedge.Applied)
	reported(t, x.a, report, hedge.Duplicate)
	assertPending(t, x.b, btcRisk, "0", "0")
	expect(t, x.b, `(SELECT held=0 AND original=spent AND spent=$1::text::numeric AND asset=$2 FROM hedge_holds)
 AND (SELECT net=0 FROM positions WHERE instrument='BTC/USDT') AND (SELECT closed FROM hedge_recovery_queue)
 AND (SELECT count(*)=1 FROM hedge_dispatches)`, principal, held)
	if stats := x.sim.Stats(); stats.Writes != 1 || stats.Sends != 1 {
		t.Fatal("unexpected spot retransmission", stats)
	}
}

type fiatExecution struct {
	side, qty, price, counter string
}

func (x *fiatSite) dispatchFX(t *testing.T, tc fiatExample) []fiatExecution {
	t.Helper()
	b := x.brokers[tc.ccy]
	var rows []fiatExecution
	switch tc.name {
	case "L03":
		expect(t, x.b, `EXISTS(SELECT FROM fx_trade_heads h JOIN fx_broker_checks c ON c.head_id=h.id
 JOIN market_heads m ON (m.venue,m.pair)=(h.venue,h.pair)
 WHERE h.pair='USD/JPY' AND h.enabled AND h.logon_seq=1 AND h.next_in=2 AND h.next_out=2 AND NOT h.review
 AND c.matched AND c.credit>0 AND c.deposit>c.used AND m.active AND m.sequence_no=2)
 AND NOT EXISTS(SELECT FROM fx_dispatches) AND NOT EXISTS(SELECT FROM fx_broker_holds)
 AND NOT EXISTS(SELECT FROM fx_trade_sent WHERE kind<>'A')`)
		return nil
	case "L01":
		rows = []fiatExecution{{"SELL", "12512.5", "1.12", "14014"}}
	case "L02":
		rows = []fiatExecution{{"BUY", "7000", "150", "1050000"}}
	case "L06":
		// 12475.29 x 1.121 = 13984.80009 USD. Reject the original
		// sub-cent route without changing either customer cash or precision.
		if e := b.link.Submit(t.Context(), b.control, b.r); !errors.Is(e, venue.ErrUnavailable) {
			t.Fatal("sub-cent USD order", e)
		}
		expect(t, x.b, `NOT EXISTS(SELECT FROM fx_trade_sent WHERE kind='D') AND NOT EXISTS(SELECT FROM fx_dispatches)
 AND NOT EXISTS(SELECT FROM fx_broker_holds) AND (SELECT net=-12475.29 AND reason='NO_EXECUTABLE_ROUTE' FROM positions WHERE instrument='EUR/USD')`)
		// Two approved position bands on separate revisions. Never loosen
		// protection, repeat the customer trade or invent fractional cash.
		rows = []fiatExecution{{"BUY", "12475.04", "1.125", "14034.42"}, {"BUY", "0.25", "1.12", "0.28"}}
	}
	for i, v := range rows {
		if tc.name == "L06" {
			if i == 1 {
				b.r.Intent.Trigger = "net-rest"
				b.x.Base, b.x.Quote = units(t, "12475.04"), riskUnits(t, "-14034.42")
				b.x.Credit, b.x.Used = units(t, "87524.96"), units(t, "12475.04")
				b.observe("after-first", true)
			}
			x.approval.Expected = int64(i + 1)
			x.approval.Proof = fmt.Sprintf("band-%d", i+1)
			x.approval.Limits[1].ShortBand = []string{"0.25", "0"}[i]
			requireOK(t, x.importPolicy(t, x.approval))
			fiatBook(t, b, int64(i+3), []string{"1.124", "1.119"}[i], v.price)
		}
		buy, sell := v.qty, "0"
		if v.side == "SELL" {
			buy, sell = "0", v.qty
		}
		v.submit(t, b)
		assertPending(t, x.b, b.r.Intent.Key, buy, sell)
		v.fill(t, b, i)
		assertPending(t, x.b, b.r.Intent.Key, "0", "0")
		expect(t, x.b, `NOT EXISTS(SELECT FROM fx_broker_holds) AND (SELECT state='FILLED' AND in_flight=0 AND filled=quantity FROM venue_orders WHERE client_order_id=$1)`, b.r.Intent.ClientID())
		if tc.name == "L06" && i == 0 {
			expect(t, x.b, `(SELECT net=-0.25 AND revision=2 FROM positions WHERE instrument='EUR/USD')
 AND (SELECT balance=-14034.42 FROM ledger_accounts WHERE account_key=$1 AND currency='USD')
 AND (SELECT balance=12475.04 FROM ledger_accounts WHERE account_key=$1 AND currency='EUR')`, b.a.Position)
		}
	}
	base, counter, _ := strings.Cut(b.a.Pair, "/")
	qty, cash := rows[0].qty, "-"+rows[0].counter
	if tc.name == "L06" {
		qty, cash = "12475.29", "-14034.7"
	}
	if rows[0].side == "SELL" {
		qty, cash = "-"+rows[0].qty, rows[0].counter
	}
	expect(t, x.b, `(SELECT net=0 FROM positions WHERE instrument=$1)
 AND (SELECT count(*)=$8 FROM fx_dispatches) AND (SELECT count(*)=$8 FROM fx_trade_sent WHERE kind='D')
 AND (SELECT balance=$2::text::numeric FROM ledger_accounts WHERE account_key=$3 AND currency=$4)
 AND (SELECT balance=$5::text::numeric FROM ledger_accounts WHERE account_key=$3 AND currency=$6)
 AND (SELECT balance=50000 FROM ledger_accounts WHERE account_key=$7 AND currency=$6)`,
		b.a.Pair, qty, b.a.Position, base, cash, counter, b.a.Collateral, len(rows))
	return rows
}

func (v fiatExecution) submit(t *testing.T, b *brokerTrial) {
	t.Helper()
	base, _, _ := strings.Cut(b.a.Pair, "/")
	b.side, b.price = "1", v.price
	if v.side == "SELL" {
		b.side = "2"
	}
	requireOK(t, b.link.Submit(t.Context(), b.control, b.r))
	b.expectTerms("D", map[string]string{}, v.qty, base)
	expect(t, b.d.b, `EXISTS(SELECT FROM fx_broker_holds h JOIN venue_orders o ON o.id=h.order_id
 WHERE o.client_order_id=$1 AND o.pair=$2 AND o.side=$3 AND o.venue=$4 AND o.venue_account=$5
 AND o.state='SENDING' AND o.filled=0 AND o.quantity=$6::text::numeric AND o.in_flight=o.quantity
 AND o.limit_price=$7::text::numeric AND h.credit=o.quantity AND h.margin=o.quantity AND h.fee_cap=0)`,
		b.r.Intent.ClientID(), b.a.Pair, v.side, b.a.Venue, b.a.Alias, v.qty, v.price)
}

func (v fiatExecution) fill(t *testing.T, b *brokerTrial, i int) {
	t.Helper()
	base, counter, _ := strings.Cut(b.a.Pair, "/")
	at := brokerNow()
	raw := fmt.Sprintf("37=BR-%d|11=%s|17=part-%d|150=F|39=2|", i+1, b.r.Intent.ClientID(), i+1)
	raw += fmt.Sprintf("1=%s|55=%s|460=4|54=%s|38=%s|40=2|44=%s|15=%s|59=3|", b.a.Alias, b.a.Pair, b.side, v.qty, v.price, base)
	raw += fmt.Sprintf("32=%s|31=%s|151=0|14=%s|6=%s|75=%s|60=%s|12=0|13=3|479=%s|", v.qty, v.price, v.qty, v.price, at.Format("20060102"), at.Format(brokerStamp), counter)
	b.apply(fxFrame{kind: "8", seq: i + 2, body: raw}.wire(b.a.Binding, at))
}

// The second L06 dispatch is on a new net-position revision. It has its
// own FIX proof and journal but must not be attributed to the customer.
func (x *fiatSite) checkResidual(t *testing.T, b *brokerTrial) {
	t.Helper()
	var id string
	requireOK(t, x.b.QueryRow(t.Context(), `SELECT 'H-'||o.id FROM venue_orders o
 JOIN fx_dispatches d ON d.entity_id=o.entity_id AND d.order_id=o.id
 JOIN risk_actions a ON (a.entity_id,a.id,a.instrument)=(d.entity_id,d.action_id,o.pair)
 JOIN venue_fills f ON f.entity_id=o.entity_id AND f.order_id=o.id
 JOIN fx_trade_received m ON (m.head_id,m.order_id,m.execution_key)=(d.head_id,o.id,f.trade_id)
 JOIN position_events p ON p.entity_id=f.entity_id AND p.venue_fill_id=f.id
 WHERE o.client_order_id=$1 AND o.fx_reference='net-rest' AND a.revision=2 AND a.reason='ELIGIBLE'
 AND f.trade_id LIKE '%-part-2' AND f.quantity=0.25 AND f.price=1.12 AND m.event_type='F' AND m.outcome='APPLIED'
 AND (SELECT count(*)=4 AND count(DISTINCT (currency,side))=4 AND bool_and((currency,amount,account_key,side) IN (
   ('EUR',0.25,$2::text,'D'),('EUR',0.25,'desk','C'),('USD',0.28,$2,'C'),('USD',0.28,'desk','D')))
 FROM entries WHERE entity_id=o.entity_id AND journal_id=p.journal_id)`, b.r.Intent.ClientID(), b.a.Position).Scan(&id))
	opsGet(t, x.database, opsAdmin(), ops.Query{Resource: "traces", ID: id}, "NOT_FOUND")
}

func (x *fiatSite) checkTrace(t *testing.T, tc fiatExample, r orders.Receipt, rows []fiatExecution) {
	t.Helper()
	tr := opsGet(t, x.database, opsAdmin(), ops.Query{Resource: "traces", ID: r.OrderID}, "").(ops.Trace)
	n := 1
	if tc.ccy != "USD" {
		n++
	}
	if tr.OrderID != r.OrderID || tr.QuoteID != r.QuoteID || tr.Party != x.scope.Institution || tr.Pair != r.Pair ||
		tr.Side != tc.side || tr.Quantity != tc.qty || tr.Amount != tc.cash || tr.Price != tc.price || tr.ObligationID == "" ||
		len(tr.Legs) != n+1 || len(tr.Evidence) != n || len(tr.Entries) != 2*(n+1) {
		t.Fatal("wrong trace scope, amounts or evidence counts", tr)
	}
	anchor, spot := tr.Legs[0], tr.Legs[n]
	if anchor.Type != "ANCHOR" || anchor.Pair != "USDT/USD" || anchor.Quantity != tc.bridge || anchor.Price != "1" || len(anchor.External) != 0 ||
		spot.Type != "SPOT" || spot.Pair != "BTC/USDT" || spot.Quantity != tc.qty || len(spot.External) != 1 {
		t.Fatal("anchor fabricated an order or wrong spot leg", anchor, spot)
	}
	spotMark := tc.spotRate
	if tc.ccy == "USD" {
		spotMark = tc.price
	}
	if spot.Price != spotMark {
		t.Fatal("wrong customer spot mark", spot)
	}
	lines := make(map[[5]string]bool)
	// Book each origin from its own party's perspective. The customer's
	// settlement account and each external asset have opposite signs.
	posting := func(origin, account, base, counter, side, qty, cash string) {
		debit, credit := account, "desk"
		if side == "SELL" {
			debit, credit = credit, debit
		}
		lines[[5]string{origin, base, qty, debit, credit}] = true
		lines[[5]string{origin, counter, cash, credit, debit}] = true
	}
	posting(r.OrderID, "settle", tc.ccy, "BTC", tc.side, tc.cash, tc.qty)
	src := x.checkExternal(t, tr, spot, x.spot.Routes[0].Venue, tc.side, tc.qty, tc.spotRate)
	posting(src, "test-stock", "BTC", "USDT", tc.side, tc.qty, tc.spotCash)
	if n == 2 {
		b, v, leg := x.brokers[tc.ccy], rows[0], tr.Legs[1]
		qty := tc.cash
		if tc.ccy == "JPY" {
			qty = "7000"
		}
		if leg.Type != "FX" || leg.Pair != b.a.Pair || leg.Quantity != qty || leg.Price != tc.fxMark || len(leg.External) != 1 {
			t.Fatal("wrong customer FX leg or misattributed residual", leg)
		}
		src = x.checkExternal(t, tr, leg, b.a.Venue, v.side, v.qty, v.price)
		base, counter, _ := strings.Cut(b.a.Pair, "/")
		posting(src, b.a.Position, base, counter, v.side, v.qty, v.counter)
		if tc.name == "L06" {
			x.checkResidual(t, b)
		}
	}
	for _, line := range tr.Entries {
		key := [5]string{line.Source, line.Asset, line.Amount, line.Debit, line.Credit}
		if !lines[key] {
			t.Fatal("duplicate or misdirected posting", line)
		}
		delete(lines, key)
	}
	if len(lines) != 0 {
		t.Fatal("missing posting", lines)
	}
	expect(t, x.b, `(SELECT count(*)=$1 AND bool_and(state='FILLED' AND in_flight=0) FROM venue_orders)
 AND (SELECT count(*)=$1 FROM venue_fills) AND (SELECT count(*)=$1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT count(*)=$1 FROM risk_events WHERE kind='VENUE') AND (SELECT count(*)=$1 AND bool_and(fee=0) FROM hedge_fill_costs)
 AND (SELECT count(*)=$2 FROM fx_trade_received WHERE outcome='APPLIED' AND event_type='F')`, 1+len(rows), len(rows))
	ledger, err := postgres.New(x.b).TrialBalance(t.Context(), x.scope.Entity)
	requireOK(t, err)
	if !ledger.Balanced {
		t.Fatal("trial balance mismatch", ledger)
	}
}

func (x *fiatSite) checkExternal(t *testing.T, tr ops.Trace, leg ops.Leg, provider, side, qty, price string) string {
	t.Helper()
	o := leg.External[0]
	if o.Venue != provider || o.Side != side || o.Requested != qty || o.Confirmed != qty || o.Held != "0" || o.State != "FILLED" || len(o.Fills) != 1 {
		t.Fatal("wrong original hedge", o)
	}
	fill := o.Fills[0]
	if fill.Quantity != qty || fill.Price != price || fill.At == "" {
		t.Fatal("wrong external execution", fill)
	}
	if leg.Type == "SPOT" {
		if fill.FillID != "0" || fill.Proof != "spot-confirm" {
			t.Fatal("wrong spot proof", fill)
		}
		expect(t, x.b, `(SELECT 'H-'||id=$1 AND plan_id IS NOT NULL FROM venue_orders WHERE client_order_id=$2)`, o.ID, x.spot.Intent.ClientID())
	} else {
		expect(t, x.b, `EXISTS(SELECT FROM fx_trade_received m JOIN fx_dispatches d USING(head_id,order_id)
 JOIN risk_actions a ON a.id=d.action_id AND a.entity_id=d.entity_id
 WHERE 'H-'||d.order_id=$1 AND 'FIX-'||m.id=$2 AND m.execution_key=$3 AND m.execution_key LIKE '%-part-1'
 AND m.outcome='APPLIED' AND m.event_type='F' AND a.instrument=$4 AND a.revision=1)`, o.ID, fill.Proof, fill.FillID, leg.Pair)
	}
	base, _, _ := strings.Cut(leg.Pair, "/")
	var voucher string
	requireOK(t, x.b.QueryRow(t.Context(), `SELECT 'V-'||id FROM venue_fills WHERE 'H-'||order_id=$1 AND trade_id=$2
 AND quantity=$3::text::numeric AND price=$4::text::numeric AND pair=$5`, o.ID, fill.FillID, qty, price, leg.Pair).Scan(&voucher))
	want := ops.Voucher{ID: voucher, Source: fill.FillID, Asset: base, Amount: qty}
	if !slices.Contains(tr.Evidence, want) {
		t.Fatal("wrong external voucher", want, tr.Evidence)
	}
	back := opsGet(t, x.database, opsAdmin(), ops.Query{Resource: "traces", ID: o.ID}, "").(ops.Trace)
	if back.OrderID != tr.OrderID || back.QuoteID != tr.QuoteID || !reflect.DeepEqual(back.Legs, tr.Legs) || !reflect.DeepEqual(back.Entries, tr.Entries) || !reflect.DeepEqual(back.Evidence, tr.Evidence) {
		t.Fatal("reverse lookup changed proof or ownership", o.ID)
	}
	check, err := postgres.New(x.b).RebuildRisk(t.Context(), risk.Key{Entity: x.scope.Entity, Instrument: leg.Pair})
	requireOK(t, err)
	if !check.Matches || check.Rebuilt.Net.Sign() != 0 {
		t.Fatal("non-flat or inconsistent risk", check)
	}
	return fill.FillID
}

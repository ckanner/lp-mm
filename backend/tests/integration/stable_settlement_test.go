//go:build integration

package integration

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Give each asset a complete, separately named observation and an approved
// zero-leg USD product. Even this configuration cannot add a payment rail.
func stableDollar(t *testing.T, asset string) (*boardBench, orders.Scope, catalog.Key) {
	t.Helper()
	b := boardSetup(t)
	d, s, p := b.database, b.scope, b.storedTradingPolicy(t)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	bankUSD(t, b)
	ctx := t.Context()
	if asset != "USDT" {
		b.save(t, registry.DictionaryChange{Edit: regEdit("add-" + asset), Kind: "CURRENCY", Code: asset, Name: asset})
		for _, a := range []postgres.Account{
			{Entity: s.Entity, Key: "suspense", Category: "CLIENT", Owner: s.Institution, Subaccount: "UNALLOCATED", Currency: asset},
			{Entity: s.Entity, Key: "settle", Category: "CLIENT", Owner: s.Institution, Subaccount: "trade", Currency: asset},
			{Entity: s.Entity, Key: "desk", Category: "TRADING", Owner: s.Entity, Subaccount: "main", Currency: asset},
			{Entity: s.Entity, Key: "reserve", Category: "VENUE", Owner: "reserve", Subaccount: "custody", Currency: asset},
			{Entity: s.Entity, Key: "capital", Category: "EQUITY", Owner: s.Entity, Subaccount: "main", Currency: asset},
		} {
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
		// The unsupported asset may still have a posted balance in an old book.
		apply(ctx, d.a, post(postgres.Journal{Entity: s.Entity, Actor: "operator", Kind: "OPENING", Reference: "reserve", Purpose: "history", Lines: []postgres.Entry{
			{Account: "reserve", Currency: asset, Side: "D", Amount: "200000"},
			{Account: "capital", Currency: asset, Side: "C", Amount: "200000"},
		}})).check(t, nil, false)
	}
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, s.Entity, "USD", true, 0, "operator")
	}).check(t, nil, false)
	key := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: asset + "/USD"}
	product := catalog.Product{Enabled: true, PrecisionSet: true, QuantityScale: 6, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: asset, Source: "seen-" + asset, Approved: true, SettlementApproved: true, HoldingLimit: "300000", PermitAnchor: true, Rate: "1", Lower: "0.99", Upper: "1.01"}}
	apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, limitsFor(s.Institution, 0, grant(asset))).check(t, nil, false)
	p.GlobalBPS = "10"
	p.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "0"}, {Through: "2", ExtraBPS: "0"}}
	p.Routes = []orders.Route{}
	apply(ctx, d.a, tradingRule(s, key.Pair, p, 0)).check(t, nil, false)
	b.approval.Marks = append(b.approval.Marks, board.Mark{Pair: key.Pair, BufferBPS: "500"})
	requireOK(t, b.importPolicy(t, b.approval))
	// Do not supply a market book, a venue route or an instrument control
	// for a product whose only price input is the approved anchor.
	s.Live, s.Controls = nil, nil
	s.Observations = map[string]catalog.Observation{asset: {Entity: s.Entity, Asset: asset, Source: product.Settlement.Source, InventoryKnown: true, At: orderClock(t, d), Until: orderClock(t, d).Add(time.Hour), Inventory: units(t, "200000"), Price: units(t, "1"), High: units(t, "1"), Origin: "fixture", Version: 1}}
	return b, s, key
}

func stableBoard(t *testing.T, b *boardBench, key catalog.Key, blocked bool) {
	t.Helper()
	pairs := b.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	i := slices.IndexFunc(pairs, func(p board.Pair) bool { return p.Pair == key.Pair })
	if i < 0 || !pairs[i].Enabled || pairs[i].Blocked != blocked || len(pairs[i].Legs) != 0 {
		t.Fatal("wrong zero-leg product state", pairs)
	}
}

func stableReadiness(t *testing.T, b *boardBench, s orders.Scope, key catalog.Key, blocked bool) {
	t.Helper()
	stableBoard(t, b, key, blocked)
	report, e := b.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	if blocked {
		if report.Complete || report.Red != 1 || len(report.Items) != 1 || report.Items[0].Code != "NO_ROUTE" || report.Items[0].Pair != key.Pair || report.Items[0].Party != s.Institution || !strings.Contains(report.Items[0].Description, "收付") {
			t.Fatal("missing payment capability not reported", report.Items)
		}
	} else if !report.Complete || len(report.Items) != 0 {
		t.Fatal("approved product blocked", report.Items)
	}
	all := lifecycleBuyer(t, b.database, s)(desk.Input{Task: desk.Pairs}).Pairs
	base, _, _ := strings.Cut(key.Pair, "/")
	if slices.ContainsFunc(all, func(p desk.Pair) bool { return p.Base == base && p.Counter == "USD" }) == blocked || !slices.ContainsFunc(all, func(p desk.Pair) bool { return p.Base == "BTC" && p.Counter == "USDT" }) {
		t.Fatal("customer list diverged from admission", all)
	}
}

func TestStableAdmission(t *testing.T) {
	for _, asset := range []string{"USDC", "RLUSD"} {
		t.Run(asset, func(t *testing.T) {
			b, s, key := stableDollar(t, asset)
			d := b.database
			// Valid catalog and independently approved anchor. The local movement
			// form still cannot book this asset on an assumed USDT network.
			plan, e := postgres.New(d.a).ResolveProduct(t.Context(), key, s.Observations[asset])
			requireOK(t, e)
			if plan.AnchorAsset != asset || plan.Spot != "" || plan.FX != "" {
				t.Fatal(plan)
			}
			leg := mv.Leg{LegID: "out", Proof: "proof", ExternalID: "wallet", ExternalVersion: "1", LedgerKey: "wallet", Channel: "ETHEREUM", Network: "ETHEREUM", Currency: asset, Amount: "-1", Reference: strings.Repeat("c", 64), RecipientID: "wallet", RecipientVersion: "1"}
			cmd := mv.Command{OperationID: "move", Kind: "DELIVERY", Party: s.Institution, Reason: "verified", Legs: []mv.Leg{leg}}
			if _, e = mv.Prepare(s.Entity, "session", cmd); !errors.Is(e, mv.ErrInvalid) {
				t.Fatal("unexpected payment authority", e)
			}
			cmd.Legs[0].Currency = "USDT"
			_, e = mv.Prepare(s.Entity, "session", cmd)
			requireOK(t, e)
			for _, side := range []string{"BUY", "SELL"} {
				orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: side, Quantity: "1"}, orders.ErrUnavailable)
			}
			stableBoard(t, b, key, true)
			// A live dollar price opens the size limits. The product stays closed
			// because nobody can pay or receive the asset, whatever it is worth.
			feed := market.Source{Venue: "alpha", Pair: asset + "/USDT"}
			priced := b.storedTradingPolicy(t)
			priced.GlobalBPS, priced.Tiers = "10", []orders.Tier{{Through: "1", ExtraBPS: "0"}, {Through: "2", ExtraBPS: "0"}}
			priced.Routes = []orders.Route{{Venue: feed.Venue, Pair: feed.Pair, Account: "demo", Inventory: "inventory"}}
			apply(t.Context(), d.a, tradingRule(s, key.Pair, priced, 1)).check(t, nil, false)
			policy := feedPolicy()
			policy.TTL = time.Minute
			apply(t.Context(), d.a, configureMarket(feed, policy, 0)).check(t, nil, false)
			session, e := postgres.New(d.a).OpenFeed(t.Context(), feed)
			requireOK(t, e)
			publishOrderBook(t, d, feed, session, 1, "0.9999", [2]string{"1.0001", "1000"})
			stableReadiness(t, b, s, key, true)
			expect(t, d.b, `NOT EXISTS(SELECT FROM order_quotes) AND NOT EXISTS(SELECT FROM order_receipts)
    AND NOT EXISTS(SELECT FROM obligations) AND NOT EXISTS(SELECT FROM capacity_holds)
    AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')`)
			riskCurrencies(t, d, s.Entity).check(t, asset, "200000", "", "200000", "", "")
			orderQuote(t, d, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}, nil)
		})
	}
}

func TestStableDollarSettlement(t *testing.T) {
	b, s, key := stableDollar(t, "USDT")
	d, ctx := b.database, t.Context()
	stableReadiness(t, b, s, key, false)
	payments := paymentBench{registryBench: b.registryBench}
	payments.op.Grants = append(payments.op.Grants, "CASH_READ", "CASH_REGISTER")
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='b' AND currency='USD'").Scan(&payments.bank))
	payments.save(t, registry.DictionaryChange{Edit: regEdit("add-ETHEREUM"), Kind: "CHANNEL", Code: "ETHEREUM", Name: "ETHEREUM", ChannelType: "CHAIN"})
	// An anchor cannot satisfy the venue check above the per-asset threshold.
	req := orders.Request{Pair: key.Pair, Side: "BUY"}
	orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "1.000001"}, orders.ErrLimit)
	q := orderQuote(t, d, s, req, nil)
	if len(q.Levels) != 1 || q.Levels[0] != (orders.Level{Quantity: "1", Price: "1.01"}) || q.MaxQuantity != "1" {
		t.Fatal("anchor exceeded no-venue limit or mispriced", q)
	}
	x := orders.Intent{QuoteID: q.QuoteID, ClientOrderID: "stable-buy", Quantity: "1", SeenPrice: "1.01"}
	var fill, replay orders.Receipt
	obs := s.Observations["USDT"]
	for _, n := range []string{"0.989999", "1.010001"} {
		depeg := obs
		depeg.Price = units(t, n)
		s.Observations["USDT"] = depeg
		orderQuote(t, d, s, req, orders.ErrUnavailable)
		apply(ctx, d.b, executeOrder(s, x, &fill)).check(t, orders.ErrUnavailable, false)
		expect(t, d.a, `NOT EXISTS(SELECT FROM order_intents) AND NOT EXISTS(SELECT FROM capacity_holds)
   AND (SELECT used=0 AND revision=1 AND NOT closed FROM quote_usage WHERE quote_id=$1)`, q.QuoteID)
	}
	// The same unexpired quote and intent succeed as soon as the observation recovers.
	s.Observations["USDT"] = obs
	apply(ctx, d.a, executeOrder(s, x, &fill)).check(t, nil, false)
	if fill.QuoteID != q.QuoteID || fill.Pair != key.Pair || fill.Side != "BUY" || fill.Price != "1.01" || fill.Amount != "1.01" || fill.Quantity != "1" || fill.Replay {
		t.Fatal(fill)
	}
	admin := opsAdmin()
	// 10 bps rounded up at the approved two-place price yields 1.01 USD.
	// The obligation and capacity are 1.01 USD, the asset quantity is one.
	check := func(bank, venue, used, net string) {
		t.Helper()
		rows := riskCurrencies(t, d, s.Entity)
		rows.check(t, "USD", "1.01", bank, "", "", "")
		rows.check(t, "USDT", "199999", "", venue, "", "")
		expect(t, d.b, `(SELECT used=$1::text::numeric FROM capacity_usage)
   AND (SELECT net_qty=$2::text::numeric FROM budget_heads WHERE asset='USDT')
   AND (SELECT consumed=1.01 FROM daily_limits)
   AND NOT EXISTS(SELECT FROM positions) AND NOT EXISTS(SELECT FROM risk_legs)
   AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM venue_orders)
   AND NOT EXISTS(SELECT FROM venue_fills)`, used, net)
	}
	check("0", "200000", "1.01", "1")
	cmd, proof := payments.inbound(t, "RECEIPT", "receive", "1.01")
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	recv := payments.submit(t, payments.confirmed(t, cmd), "")
	check("1.01", "200000", "1.01", "1")
	in := opsClaim(opsDue(t, d, admin), *recv.Journal, "receive-apply", "1.01")
	sameReceipt(t, opsDo(t, d, admin, in, ""), opsDo(t, d, admin, in, ""))
	check("1.01", "200000", "1.01", "1")
	send := exactPayment(t, &payments, "a", "USDT", "-1")
	check("1.01", "199999", "1.01", "1")
	out := opsClaim(opsDue(t, d, admin), send, "send-apply", "1")
	sameReceipt(t, opsDo(t, d, admin, out, ""), opsDo(t, d, admin, out, ""))
	check("1.01", "199999", "0", "0")
	apply(ctx, d.a, instrumentWrite(key, catalog.Product{}, 1, "operator")).check(t, nil, false)
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	apply(ctx, d.b, executeOrder(s, x, &replay)).check(t, nil, true)
	if !replay.Replay {
		t.Fatal("missing replay marker")
	}
	replay.Replay = false
	if !reflect.DeepEqual(fill, replay) {
		t.Fatal("replayed settlement changed the receipt")
	}
	trace := opsGet(t, d, admin, ops.Query{Resource: "traces", ID: fill.OrderID}, "").(ops.Trace)
	if trace.OrderID != fill.OrderID || trace.QuoteID != fill.QuoteID || trace.Price != "1.01" || trace.Amount != "1.01" || len(trace.Legs) != 1 || trace.Legs[0].Type != "ANCHOR" ||
		trace.Legs[0].Pair != key.Pair || trace.Legs[0].Quantity != "1" || trace.Legs[0].Price != "1" || len(trace.Legs[0].External) != 0 {
		t.Fatal("an accounting anchor must not acquire a fabricated order", trace.Legs)
	}
	wakes, e := postgres.New(d.b).DueRisk(ctx, s.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 2)
	requireOK(t, e)
	if len(wakes) > 0 {
		t.Fatal("no risk leg should be dispatchable", wakes)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM order_receipts) AND (SELECT count(*)=1 FROM risk_events)
  AND EXISTS(SELECT FROM risk_events WHERE kind='CLIENT' AND payload @> '{"Pair":"USDT/USD","Cash":"1.01","AnchorAsset":"USDT","AnchorQuantity":"-1","AnchorUSD":"1.01","AnchorResidual":"0.01"}')
  AND (SELECT count(*)=1 AND bool_and(released AND received=1.01 AND delivered=1) FROM settlement_status)
  AND (SELECT count(*)=2 AND count(*) FILTER (WHERE action='RECEIVE' AND effect='HOLD')=1
    AND count(*) FILTER (WHERE action='DELIVER' AND effect='RELEASE')=1 FROM settlement_actions)
  AND (SELECT count(*)=2 FROM ops_movements)
  AND NOT EXISTS(SELECT FROM ledger_accounts WHERE category='CLIENT' AND balance<>0)`)
	check("1.01", "199999", "0", "0")
}

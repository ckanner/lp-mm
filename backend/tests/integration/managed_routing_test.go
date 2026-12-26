//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/bootstrap"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type routingCase struct {
	d       *boardBench
	req     postgres.HedgeRequest
	sources []bootstrap.ReplaySource
	sims    map[string]*simvenue.Simulator
	revs    map[string]int64
	seq     *cex.KrakenSequence
	gate    *hedge.Gate
}

func (x *routingCase) add(t *testing.T, name, reason string, side venue.Side, lost bool) {
	t.Helper()
	d := x.d
	ctx := t.Context()
	cfg := simvenue.Fixture(36)
	cfg.Start, cfg.Now = time.Now(), time.Now
	cfg.Venue, cfg.Account = name+"-fixture", "loopback:routing:"+name
	cfg.BaseBalance, cfg.QuoteBalance = units(t, "2"), units(t, "20000")
	level := func(p, q string) venue.Level { return venue.Level{Price: units(t, p), Quantity: units(t, q)} }
	cfg.Book.Asks = []venue.Level{level("70000", "1")}
	cfg.Book.Bids = []venue.Level{level("69990", "1")}
	rate := "0.0001"
	fee := "0.35"
	if side == venue.Sell {
		fee = "0.34995"
	}
	if reason != "winner" {
		if side == venue.Buy {
			cfg.Book.Asks = []venue.Level{level("69980", "1")}
			cfg.Book.Bids = []venue.Level{level("69970", "1")}
		} else {
			cfg.Book.Bids = []venue.Level{level("70010", "1")}
			cfg.Book.Asks = []venue.Level{level("70020", "1")}
		}
		switch reason {
		case "fee":
			rate = "0.001"
		case "depth":
			cfg.Book.Asks[0].Quantity, cfg.Book.Bids[0].Quantity = units(t, "0.01"), units(t, "0.01")
		case "slippage":
			// Average looks attractive, but the final lot exceeds protection.
			if side == venue.Buy {
				cfg.Book.Asks = []venue.Level{level("69980", "0.049"), level("71200", "1")}
			} else {
				cfg.Book.Bids = []venue.Level{level("70010", "0.049"), level("68790", "1")}
			}
		case "inventory":
			if side == venue.Buy {
				cfg.QuoteBalance = units(t, "3499")
			} else {
				cfg.BaseBalance = units(t, "0.04")
			}
		default:
			t.Fatal(reason)
		}
	} else if lost {
		cfg.Mode, cfg.EmptyLookups = simvenue.LostReply, 1
	}
	key := venue.Key{Venue: cfg.Venue, Account: cfg.Account, Pair: cfg.Book.Pair, ClientID: x.req.Intent.ClientID()}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	x.sims[key.Venue] = sim
	local := &localExchange{sim: sim, key: key, nonces: map[string]bool{}, quoteFee: units(t, fee)}
	var handler http.Handler
	switch name {
	case "binance":
		handler = &fixtureBridge{s: sim, key: key, fee: local.quoteFee, feeAsset: "USDT"}
	case "bitstamp":
		// Bitstamp timestamps the snapshot itself. Produce a new
		// venue image after the receiver opens its database generation.
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				sim.Reconnect()
			}
			local.stamp(w, r)
		})
	case "kraken":
		protocol := krakenProtocol()
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { protocol.serve(local, w, r) })
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	d.save(t, registry.DictionaryChange{Edit: regEdit("dict-" + name), Kind: "VENUE", Code: key.Venue, Name: name})
	v := regSpot()
	v.ID, v.Provider, v.AccountAlias, v.Edit, v.Assets = name+"-account", key.Venue, key.Account, regEdit("account-"+name), []string{"BTC", "USDT"}
	d.save(t, v)
	accounts, err := v.Accounts(d.op.Entity)
	requireOK(t, err)
	inv := accounts[0].LedgerKey
	for asset, qty := range map[string]amount.Decimal{"BTC": cfg.BaseBalance, "USDT": cfg.QuoteBalance} {
		apply(ctx, d.a, post(postgres.Journal{Entity: d.scope.Entity, Kind: "OPENING", Reference: name + "-" + asset, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
			{Account: inv, Currency: asset, Side: "D", Amount: qty.String()}, {Account: "capital", Currency: asset, Side: "C", Amount: qty.String()},
		}})).check(t, nil, false)
	}
	auth := d.approval.Sources[0]
	auth.Venue, auth.Account, auth.ExternalID, auth.Inventory, auth.FeeRate = key.Venue, key.Account, v.ID, inv, rate
	d.approval.Sources = append(d.approval.Sources, auth)
	apply(ctx, d.a, configureMarket(market.Source{Venue: key.Venue, Pair: key.Pair}, auth.Schedules["normal"], 0)).check(t, nil, false)
	r := hedgeContract(t, btcRisk, 1).Routes[0]
	r.Rules.Price.Max = units(t, "100000")
	r.Rules.Quantity.Min, r.Rules.Quantity.Step = units(t, "0.001"), units(t, "0.001")
	r.Venue, r.Account, r.Inventory, r.Revision, r.FeeRate = key.Venue, key.Account, inv, auth.Revision, units(t, rate)
	x.sources = append(x.sources, bootstrap.ReplaySource{Origin: server.URL, Batch: "routing", Alias: name, Route: r})
	x.revs[key.Venue] = 0
}

func routingFixture(t *testing.T, side venue.Side, reasons [3]string, lost bool) *routingCase {
	t.Helper()
	d := boardSetup(t)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange"} {
		extendSchema(t, d.database, name)
	}
	explainTrades(t, d.database)
	req := hedgeContract(t, btcRisk, 1)
	req.Routes = nil
	req.Intent.Trigger = "route-customer"
	c := d.scope.Controls[btcRisk.Instrument]
	req.Risk.Config, req.Risk.USDPerBase = c.Config, c.USDPerBase
	req.Risk.Bid, req.Risk.Ask = units(t, "69990"), units(t, "70000")
	req.Marks = map[string]risk.Mark{btcRisk.Instrument: c.USDPerBase}
	x := &routingCase{d: d, req: req, sims: map[string]*simvenue.Simulator{}, revs: map[string]int64{}, seq: cex.NewKrakenSequence(0), gate: hedge.NewGate(d.scope.Entity, "spot-1", "session-1")}
	for i, name := range []string{"binance", "bitstamp", "kraken"} {
		x.add(t, name, reasons[i], side, lost)
	}
	requireOK(t, d.importPolicy(t, d.approval))
	return x
}

func routingSetup(t *testing.T, side venue.Side, reasons [3]string, lost bool) *routingCase {
	t.Helper()
	ctx := t.Context()
	x := routingFixture(t, side, reasons, lost)
	d, req := x.d, x.req
	q := orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: string(side), Quantity: "0.05"}, nil)
	var receipt orders.Receipt
	apply(ctx, d.a, executeOrder(d.scope, orders.Intent{ClientOrderID: req.Intent.Trigger, QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}, &receipt)).check(t, nil, false)
	store := postgres.New(d.b)
	wakes, err := store.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, orderClock(t, d.database), postgres.RiskWake{}, 2)
	requireOK(t, err)
	if len(wakes) != 1 || wakes[0].Key != btcRisk || !wakes[0].At.Equal(receipt.FilledAt) {
		t.Fatal("missing wake", wakes, receipt)
	}
	requireOK(t, x.gate.Sync(ctx, store))
	return x
}

func (x *routingCase) start(t *testing.T) *bootstrap.ManagedRouting {
	t.Helper()
	r, err := bootstrap.NewManagedRouting(btcRisk, postgres.New(x.d.a), x.sources, x.seq, time.Now)
	requireOK(t, err)
	return r
}

func routedProbe(t *testing.T, r *bootstrap.ManagedRouting, worker string) hedge.ProbeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	policy := hedge.ProbePolicy{Lease: 2 * time.Second, Initial: time.Millisecond, Maximum: 10 * time.Millisecond, EscalateAfter: time.Minute, EscalateAttempts: 4}
	for {
		result, err := r.Recover(ctx, worker, policy)
		requireOK(t, err)
		if result.ID != 0 {
			return result
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func (x *routingCase) reconcile(t *testing.T, r *bootstrap.ManagedRouting, winner, fee string, trades int) {
	t.Helper()
	d := x.d
	// All writers are quiescent. Read statements over the three independent
	// wires after taking a sealed primary cut. Alpha is only the existing
	// customer price fixture, with unchanged opening balances.
	c := reconCapture("routed")
	c.Brokers = nil
	cut := capture(t, d.database, c)
	alpha := sheet(cut, "alpha", "demo", "opening")
	for asset, q := range map[string]string{"BTC": "2", "ETH": "2", "USDT": "200000"} {
		alpha.Rows = append(alpha.Rows, datum("BALANCE", asset, asset, "AVAILABLE", q), datum("BALANCE", asset, asset, "FROZEN", "0"))
	}
	req := recon.Request{Entity: cut.Entity, Reference: "matched", Actor: "auditor", Owner: "finance", CutID: cut.ID, Sheets: []recon.Sheet{alpha}}
	winnerIndex := 0
	for _, source := range x.sources {
		route := source.Route
		wallet, err := r.Wallet(t.Context(), venue.Key{Venue: route.Venue, Account: route.Account, Pair: route.Rules.Pair})
		requireOK(t, err)
		if len(wallet) != 2 {
			t.Fatal(wallet)
		}
		report := sheet(cut, route.Venue, route.Account, "wire-"+route.Venue)
		for _, b := range wallet {
			report.Rows = append(report.Rows, datum("BALANCE", b.Asset, b.Asset, "AVAILABLE", b.Available.String()), datum("BALANCE", b.Asset, b.Asset, "FROZEN", b.Frozen.String()))
			if b.Frozen.Sign() != 0 {
				t.Fatal("hold after terminal", b)
			}
			expect(t, d.b, `(SELECT balance=$3::numeric FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$1 AND currency=$2)`, route.Inventory, b.Asset, b.Available.String())
		}
		stats := x.sims[route.Venue].Stats()
		want := 0
		if winner == route.Venue {
			want = 1
			winnerIndex = len(req.Sheets)
			k := venue.Key{Venue: route.Venue, Account: route.Account, Pair: route.Rules.Pair, ClientID: x.req.Intent.ClientID()}
			e, fills, err := r.History(t.Context(), k)
			requireOK(t, err)
			if len(fills) != 1 || e.State != venue.Filled {
				t.Fatal("missing external trade", e, fills)
			}
			trade := fills[0]
			report.Rows = append(report.Rows,
				datum("ORDER", k.Pair, k.ClientID, "STATE", string(e.State)), datum("ORDER", k.Pair, k.ClientID, "SIDE", string(e.Order.Side)),
				datum("ORDER", k.Pair, k.ClientID, "QUANTITY", e.Order.Quantity.String()), datum("ORDER", k.Pair, k.ClientID, "FILLED", e.Filled.String()),
				datum("ORDER", k.Pair, k.ClientID, "REMOTE_ID", e.OrderID), datum("FILL", k.Pair, trade.TradeID, "ORDER_ID", k.ClientID),
				datum("FILL", k.Pair, trade.TradeID, "QUANTITY", trade.Quantity.String()), datum("FILL", k.Pair, trade.TradeID, "PRICE", trade.Price.String()),
				datum("FILL", k.Pair, trade.TradeID, "FEE", trade.Fee.String()), datum("FILL", k.Pair, trade.TradeID, "FEE_ASSET", trade.FeeAsset),
				datum("FILL", k.Pair, trade.TradeID, "EXECUTED_US", strconv.FormatInt(trade.At.UnixMicro(), 10)))
		}
		req.Sheets = append(req.Sheets, report)
		if stats.Depths != 1 || stats.Sends != want || stats.Writes != want || stats.Cancels != 0 || want == 0 && stats.Lookups != 0 {
			t.Fatal(route.Venue, stats)
		}
	}
	matched := compare(t, d.database, req, nil)
	if len(matched.Checks) != 12 || len(matched.Findings) != 0 || len(matched.Cursors) != 4 {
		t.Fatal(matched.Checks, matched.Findings)
	}
	req.Reference = "fee-discrepancy"
	for i, v := range req.Sheets[winnerIndex].Rows {
		if v.Field == "FEE" {
			req.Sheets[winnerIndex].Rows[i].Value = "0.3"
		}
	}
	bad := compare(t, d.database, req, nil)
	if len(bad.Findings) != 1 || bad.Findings[0].Venue != winner || bad.Findings[0].Field != "FEE" ||
		bad.Findings[0].Observed != "0.3" || bad.Findings[0].Expected != fee {
		t.Fatal("fee discrepancy at wrong venue", bad.Findings)
	}
	expect(t, d.b, `(SELECT count(*)=$3 FROM customer_trades) AND (SELECT count(*)=1 FROM hedge_plans)
 AND (SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM venue_orders)
 AND (SELECT venue=$1 AND state='FILLED' AND filled=0.05 AND in_flight=0 FROM venue_orders)
 AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT asset='USDT' AND fee=$2::numeric FROM hedge_fill_costs)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT balance=$2::numeric FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')
 AND (SELECT bool_and(held=0) FROM hedge_holds) AND (SELECT closed AND NOT manual FROM hedge_recovery_queue)
 AND (SELECT net=0 FROM positions) AND (SELECT bool_and(NOT released) FROM settlement_status)`, winner, fee, trades)
}

func TestManagedRouting(t *testing.T) {
	for _, tc := range []struct {
		who     string
		reasons [3]string
		side    venue.Side
		lost    bool
	}{
		{"binance", [3]string{"winner", "fee", "slippage"}, venue.Buy, true},
		{"bitstamp", [3]string{"inventory", "winner", "fee"}, venue.Buy, true},
		{"kraken", [3]string{"depth", "slippage", "winner"}, venue.Buy, true},
		{"binance", [3]string{"winner", "inventory", "fee"}, venue.Sell, false},
		{"bitstamp", [3]string{"slippage", "winner", "depth"}, venue.Sell, false},
		{"kraken", [3]string{"fee", "inventory", "winner"}, venue.Sell, false},
	} {
		t.Run(tc.who+"/"+string(tc.side), func(t *testing.T) {
			ctx := t.Context()
			x := routingSetup(t, tc.side, tc.reasons, tc.lost)
			winner := tc.who + "-fixture"
			r := x.start(t)
			out, err := r.Run(ctx, x.gate, x.req, x.revs)
			o := out.Plan.Order
			if o.Key.Venue != winner || o.Key.ClientID != x.req.Intent.ClientID() || o.Side != tc.side || o.Quantity.String() != "0.05" || o != out.Reply.Order {
				t.Fatal("wrong order", out, err)
			}
			price, fee := "70000", "0.35"
			if tc.side == venue.Sell {
				price, fee = "69990", "0.34995"
			}
			if o.Limit.String() != price {
				t.Fatal(o)
			}
			if tc.lost {
				if !errors.Is(err, venue.ErrUnknown) || out.Reply.State != venue.Unknown {
					t.Fatal("lost response", err, out)
				}
				x.sims[winner].Reconnect()
				empty := routedProbe(t, r, "first")
				if empty.Reason != hedge.Empty || empty.Order != o {
					t.Fatal("first missing", empty)
				}
				expect(t, x.d.b, `(SELECT count(*)=1 FROM hedge_holds WHERE asset='USDT' AND held=3500.35 AND spent=0)
 AND (SELECT in_flight=0.05 FROM venue_orders) AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT NOT closed FROM hedge_recovery_queue)`)
				assertPending(t, x.d.b, btcRisk, "0.05", "0")
				other := x.req
				other.Intent.Trigger = "alternate"
				if _, e := r.Run(ctx, x.gate, other, x.revs); !errors.Is(e, venue.ErrUnavailable) {
					t.Fatal("changed venue on unknown", e)
				}
			} else {
				requireOK(t, err)
			}
			for i := range x.sources {
				x.sources[i].Route.Enabled = false
			}
			fresh := x.start(t)
			result := routedProbe(t, fresh, "replacement")
			if result.Reason != hedge.Received || result.Assessment.State != venue.Filled || result.Order != o || result.Manual {
				t.Fatal("original unresolved", result)
			}
			x.reconcile(t, fresh, winner, fee, 1)
			t.Logf("customer=%s side=%s winner=%s qty=0.05 price=%s fee=%s USDT writes=1 lost=%t reconciled=3", x.req.Intent.Trigger, tc.side, tc.who, price, fee, tc.lost)
		})
	}
}

func TestManagedRoutingUnavailable(t *testing.T) {
	x := routingSetup(t, venue.Buy, [3]string{"depth", "inventory", "slippage"}, false)
	result, err := x.start(t).Run(t.Context(), x.gate, x.req, x.revs)
	requireOK(t, err)
	if result.Plan.ID != 0 || result.Plan.Reason != "NO_EXECUTABLE_ROUTE" {
		t.Fatal("combined incomplete books", result)
	}
	for _, s := range x.sims {
		if s.Stats().Sends != 0 {
			t.Fatal("unexpected send")
		}
	}
	expect(t, x.d.b, `NOT EXISTS(SELECT FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_orders) AND (SELECT net=-0.05 FROM positions)`)
}

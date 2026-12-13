//go:build integration && pgrestart

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Independent, local-only statement source. Accept only the fixture's
// signed buys at the explicitly scheduled fixture quantity. Integer
// hundredths suffice for these fixed book levels.
// Neither trade IDs, quantities nor balances are copied from the database.
type pressureExchange struct {
	mu                              sync.Mutex
	key                             venue.Key
	orders                          map[string]*pressureOrder
	posts, gets, throttles, stalled int
	wallet                          map[string]int
}
type pressureOrder struct {
	pair, symbol, client, limit      string
	remote, price, quantity, initial int
	submitted                        int64
	canceled, throttle, stall        bool
	arrived                          chan struct{}
	fills                            []pressureFill
}
type pressureFill struct {
	id, qty int
	at      int64
}

func pressureCents(n int) string {
	if n%100 == 0 {
		return strconv.Itoa(n / 100)
	}
	if n%10 == 0 {
		return strconv.Itoa(n/100) + "." + strconv.Itoa(n%100/10)
	}
	return strconv.Itoa(n/100) + "." + strconv.Itoa(n%100/10) + strconv.Itoa(n%10)
}
func (b *pressureExchange) fill(o *pressureOrder, qty int) {
	b.wallet[o.pair[:3]] += qty
	b.wallet["USDT"] -= qty * o.price
	o.fills = append(o.fills, pressureFill{10*o.remote + len(o.fills), qty, time.Now().UnixMilli()})
}
func (b *pressureExchange) complete(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fill(b.orders[id], 6)
}
func (b *pressureExchange) stats() (int, int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.posts, b.gets, b.throttles
}
func (b *pressureExchange) inFlight() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stalled
}
func (b *pressureExchange) prepare(pair, id string, step, quantity int) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	o := &pressureOrder{pair: pair, client: id, symbol: pair[:3] + "USDT", price: 70000, remote: 100 + len(b.orders), quantity: quantity, initial: quantity, stall: step >= 4, arrived: make(chan struct{})}
	if step == 3 {
		o.initial = 2 * quantity / 5
	}
	if pair == "ETH/USDT" {
		o.price = 1000
	}
	b.orders[id] = o
	return o.arrived
}
func (b *pressureExchange) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ParseForm() != nil || !(&fixtureBridge{key: b.key}).signed(r.Header.Get("X-MBX-APIKEY"), r.Form) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	b.mu.Lock()
	if r.Method == http.MethodPost {
		b.posts++
	} else {
		b.gets++
	}
	status, data, stall := b.respond(r)
	if stall {
		b.stalled++
	}
	b.mu.Unlock()
	if stall {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		b.mu.Lock()
		b.stalled--
		b.mu.Unlock()
		return
	}
	if status == 429 {
		w.Header().Set("Retry-After", "1")
	}

	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func (b *pressureExchange) respond(r *http.Request) (int, any, bool) {
	form := r.Form
	symbol := form.Get("symbol")
	var o *pressureOrder
	switch r.Method + " " + r.URL.Path {
	case "POST /api/v3/order":
		o = b.orders[form.Get("newClientOrderId")]
		limit, err := amount.ParsePositive(form.Get("price"), amount.MaxScale)
		qty, qerr := amount.ParsePositive(form.Get("quantity"), amount.MaxScale)
		if err != nil || qerr != nil || o == nil || qty.String() != pressureCents(o.quantity) || o.symbol != symbol || o.submitted != 0 || form.Get("side") != "BUY" ||
			form.Get("type") != "LIMIT" || form.Get("timeInForce") != "IOC" {
			return 400, nil, false
		}
		price, _ := amount.ParsePositive(strconv.Itoa(o.price), 0)
		if limit.Cmp(price) < 0 {
			return 400, nil, false
		}
		o.limit = limit.String()
		o.submitted = time.Now().UnixMilli()
		if o.initial > 0 {
			b.fill(o, o.initial)
		}
		close(o.arrived)
		if o.stall {
			return 0, nil, true
		}
	case "GET /api/v3/account":
		rows := make([]map[string]string, 0, len(b.wallet))
		for _, a := range []string{"BTC", "ETH", "USDT"} {
			rows = append(rows, map[string]string{"asset": a, "free": pressureCents(b.wallet[a]), "locked": "0"})
		}
		return 200, map[string]any{"balances": rows}, false
	case "GET /api/v3/order":
		o = b.orders[form.Get("origClientOrderId")]
		if o == nil || o.submitted == 0 || o.symbol != symbol {
			return 400, nil, false
		}
		if o.throttle {
			o.throttle = false
			b.throttles++
			return 429, map[string]int{"code": -1003}, false
		}
	case "GET /api/v3/myTrades":
		for _, v := range b.orders {
			if v.symbol != symbol || v.submitted == 0 || strconv.Itoa(v.remote) != form.Get("orderId") {
				continue
			}
			fills := make([]map[string]any, 0, len(v.fills))
			for _, f := range v.fills {
				fills = append(fills, map[string]any{"symbol": symbol, "id": f.id, "orderId": v.remote, "qty": pressureCents(f.qty),
					"price": strconv.Itoa(v.price), "time": f.at, "commission": "0", "commissionAsset": "USDT", "isBuyer": true})
			}
			return 200, fills, false
		}
		return 400, nil, false
	default:
		return 404, nil, false
	}
	status, filled, last := o.observation()
	return 200, map[string]any{"symbol": symbol, "orderId": o.remote, "clientOrderId": o.client,
		"type": "LIMIT", "timeInForce": "IOC", "side": "BUY", "price": o.limit, "origQty": pressureCents(o.quantity),
		"executedQty": filled, "status": status, "transactTime": last, "updateTime": last}, false
}

func (o *pressureOrder) observation() (string, string, int64) {
	last := o.submitted
	var total int
	for _, fill := range o.fills {
		total += fill.qty
		last = fill.at
	}
	status, filled := "FILLED", pressureCents(total)
	switch {
	case o.canceled:
		status = "CANCELED"
	case total == 0:
		status = "NEW"
	case total < o.quantity:
		status = "PARTIALLY_FILLED"
	}
	return status, filled, last
}
func (b *pressureExchange) statements(c recon.Cut) []recon.Sheet {
	b.mu.Lock()
	defer b.mu.Unlock()
	opening := sheet(c, "alpha", "demo", "before")
	matched := sheet(c, b.key.Venue, b.key.Account, "after")
	for asset, q := range map[string]string{"BTC": "2", "ETH": "2", "USDT": "200000"} {
		opening.Rows = append(opening.Rows, datum("BALANCE", asset, asset, "AVAILABLE", q), datum("BALANCE", asset, asset, "FROZEN", "0"))
		matched.Rows = append(matched.Rows, datum("BALANCE", asset, asset, "AVAILABLE", pressureCents(b.wallet[asset])), datum("BALANCE", asset, asset, "FROZEN", "0"))
	}
	for client, o := range b.orders {
		sym := o.pair
		state, filled, _ := o.observation()
		switch state {
		case "NEW":
			state = "ACCEPTED"
		case "PARTIALLY_FILLED":
			state = "PARTIAL"
		}
		matched.Rows = append(matched.Rows, datum("ORDER", sym, client, "STATE", state), datum("ORDER", sym, client, "SIDE", "BUY"),
			datum("ORDER", sym, client, "QUANTITY", pressureCents(o.quantity)), datum("ORDER", sym, client, "FILLED", filled), datum("ORDER", sym, client, "REMOTE_ID", strconv.Itoa(o.remote)))
		for _, f := range o.fills {
			id := strconv.Itoa(f.id)
			matched.Rows = append(matched.Rows, datum("FILL", sym, id, "ORDER_ID", client), datum("FILL", sym, id, "QUANTITY", pressureCents(f.qty)),
				datum("FILL", sym, id, "PRICE", strconv.Itoa(o.price)), datum("FILL", sym, id, "EXECUTED_US", strconv.FormatInt(f.at*1000, 10)),
				datum("FILL", sym, id, "FEE", "0"), datum("FILL", sym, id, "FEE_ASSET", "NONE"))
		}
	}
	return []recon.Sheet{opening, matched}
}

type pressureRoute struct {
	api *cex.Client
	req postgres.HedgeRequest
}

func pressureRoutes(t *testing.T, d *database, s orders.Scope, policy orders.Policy, b *pressureExchange, managed bool) map[string]pressureRoute {
	ctx := t.Context()
	srv := httptest.NewUnstartedServer(b)
	t.Cleanup(srv.Close)
	rules := startTrial(t, false, simvenue.Match, "desk", 0).r.Rules
	addr := "http://" + srv.Listener.Addr().String()
	newVenue := cex.NewLoopback
	if managed {
		newVenue = cex.NewManagedLoopback
	}
	btc, err := newVenue(addr, "pressure", "desk", rules, time.Now)
	requireOK(t, err)
	b.key = btc.Key("H-1")
	b.orders = make(map[string]*pressureOrder)
	b.wallet = map[string]int{"BTC": 1000, "ETH": 1000, "USDT": 100000000}
	first := fixtureAccount(t, d, s, b.key, rules)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: "settle", Category: "CLIENT", Owner: "client", Subaccount: "trade", Currency: "ETH"})).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("ETH"))).check(t, nil, false)
	k := b.key
	key := market.Source{Venue: "alpha", Pair: "ETH/USDT"}
	a := postgres.Account{Entity: s.Entity, Key: "test-stock", Category: "VENUE", Owner: k.Venue, Subaccount: k.Account, Currency: "ETH"}
	apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	apply(ctx, d.a, post(postgres.Journal{Entity: s.Entity, Kind: "OPENING", Reference: "loop-ETH", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "test-stock", Currency: "ETH", Side: "D", Amount: "10"}, {Account: "capital", Currency: "ETH", Side: "C", Amount: "10"}}})).check(t, nil, false)
	now := orderClock(t, d)
	apply(ctx, d.a, stockChange(postgres.Stock{Entity: s.Entity, Venue: k.Venue, Account: k.Account, LedgerKey: "test-stock", Asset: "ETH",
		Available: units(t, "10"), Observed: now, Expires: now.Add(time.Minute)}, 0)).check(t, nil, false)
	feed := func(source string) int64 {
		feedKey := market.Source{Venue: source, Pair: key.Pair}
		sourcePolicy := feedPolicy()
		sourcePolicy.TTL = time.Minute
		apply(ctx, d.a, configureMarket(feedKey, sourcePolicy, 0)).check(t, nil, false)
		gen, err := postgres.New(d.a).OpenFeed(ctx, feedKey)
		requireOK(t, err)
		publishOrderBook(t, d, feedKey, gen, 1, "999", [2]string{"1000", "2"})
		return gen
	}
	s.Live[key] = feed("alpha")
	p := catalog.Product{Enabled: true, PrecisionSet: true, Spot: key.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	apply(ctx, d.a, instrumentWrite(catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: key.Pair}, p, 0, "operator")).check(t, nil, false)
	policy.Routes = []orders.Route{{Venue: key.Venue, Pair: key.Pair, Account: "demo", Inventory: "inventory"}}
	apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
	first.Marks = map[string]amount.Decimal{k.Pair: units(t, "70000"), key.Pair: units(t, "1000")}
	first.Routes[0].FeeBasis = hedge.ReceiptFee
	c := s.Controls[k.Pair]
	c.USDPerBase = first.Marks[key.Pair]
	c.Config.MaxExcess = time.Microsecond
	s.Controls[key.Pair] = c
	rules.Pair = key.Pair
	eth, err := newVenue(addr, "pressure", "desk", rules, time.Now)
	requireOK(t, err)
	second := hedgeContract(t, risk.Key{Entity: s.Entity, Instrument: key.Pair}, 1)
	second.Routes[0] = first.Routes[0]
	second.Routes[0].Rules, second.Routes[0].Session = rules, feed(k.Venue)
	second.Risk.Config, second.Risk.USDPerBase = c.Config, c.USDPerBase
	second.Risk.Bid, second.Risk.Ask = units(t, "999"), units(t, "1000")
	second.Marks = first.Marks
	srv.Start()
	return map[string]pressureRoute{k.Pair: {btc, first}, key.Pair: {eth, second}}
}

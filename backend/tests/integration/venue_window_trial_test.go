//go:build integration

package integration

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Two synthetic order/test calls validate the two sides without placing an order.
func windowTrialInput(t *testing.T) cex.PreflightInput {
	t.Helper()
	at := time.UnixMicro(1_000_000).UTC()
	rules := spot.Rules{Pair: "BTC/USDT", MinNotional: units(t, "5"),
		Price:    spot.Grid{Min: units(t, "0.01"), Max: units(t, "1000000"), Step: units(t, "0.01")},
		Quantity: spot.Grid{Min: units(t, "0.00001"), Max: units(t, "100"), Step: units(t, "0.00001")}}
	const account = "loopback/batch1/desk"
	return cex.PreflightInput{
		Entity: "issuer", Trial: "C1", Account: account, UID: 7, SpotOnly: true, Grants: []string{"USER_DATA", "TRADE"},
		Route: hedge.Route{Route: spot.Route{Venue: "binance-fixture", Account: account, Rules: rules, Enabled: true,
			AuthoritativeHistory: true, Starts: at.Add(-time.Second), Ends: at.Add(time.Second), MaxAge: time.Second},
			Revision: 1, Session: 2, Trading: "desk", Inventory: "stock", Expense: "expense",
			FeeBasis: hedge.ReceiptFee, FeeRate: units(t, "0.002"), SendInterval: time.Millisecond},
		Book: venue.Book{Pair: rules.Pair, Session: 2, Version: 5, At: at,
			Bids: []venue.Level{{Price: units(t, "47721.03"), Quantity: units(t, "1")}},
			Asks: []venue.Level{{Price: units(t, "47721.04"), Quantity: units(t, "1")}}},
		ExchangeInfo: []byte(`{"rateLimits":[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000}],
            "exchangeFilters":[],"symbols":[{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","status":"TRADING",
            "isSpotTradingAllowed":true,"orderTypes":["LIMIT"],"permissionSets":[["SPOT"]],"baseCommissionPrecision":8,"quoteCommissionPrecision":8,
            "filters":[{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.01"},
                       {"filterType":"LOT_SIZE","minQty":"0.00001","maxQty":"100","stepSize":"0.00001"},
                       {"filterType":"MIN_NOTIONAL","minNotional":"5"}]}]}`),
		ExecutionRules: []byte(`{"symbolRules":[{"symbol":"BTCUSDT","rules":[]}]}`),
		Observed:       at.Add(-time.Millisecond), Price: cex.PriceBasis{Reference: units(t, "47721")}, LimitUSDT: units(t, "10"),
		Usage: cex.TrialUsage{Verified: true, RawLeft: 5, WeightLeft: 120, OrdersLeft: 2},
	}
}

func TestVenueWindowTrial(t *testing.T) {
	ctx := t.Context()
	d := windowSchema(t)
	a := venueApproval()
	a.Batch = "batch1"
	a.Raw, a.Weight, a.ReserveRaw, a.ReserveWeight = 11, 244, 1, 4
	a.Accounts = []spot.WindowAccount{{Entity: "issuer", Account: "desk", UID: 7, Orders: 6, GapUS: 1000}}
	one, two := postgres.New(d.a), postgres.New(d.b)
	requireOK(t, one.ApproveVenueWindow(ctx, a))
	p := windowScope(a, 0)

	const discount = `"discount":{"enabledForAccount":false,"enabledForSymbol":true,"discountAsset":"BNB","discount":"0.25"}`
	const noExtra = `"specialCommissionForOrder":{"maker":"0","taker":"0"},"taxCommissionForOrder":{"maker":"0","taker":"0"},`
	replies := [5]string{
		`{"uid":7,"accountType":"SPOT","canTrade":true,"requireSelfTradePrevention":false,"permissions":["SPOT"],
          "balances":[{"asset":"BTC","free":"0.0005","locked":"0"},{"asset":"USDT","free":"100","locked":"0"}]}`,
		`{"exchangeFilters":[],"symbolFilters":[],"assetFilters":[],
          "rateLimits":[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":120,"count":60}]}`,
		`{"symbol":"BTCUSDT","standardCommission":{"maker":"0.0004","taker":"0.0009","buyer":"0.0001","seller":"0.0002"},
          "specialCommission":{"maker":"0","taker":"0","buyer":"0","seller":"0"},"taxCommission":{"maker":"0","taker":"0","buyer":"0","seller":"0"},` + discount + `}`,
		`{"standardCommissionForOrder":{"maker":"0.0005","taker":"0.001"},` + noExtra + discount + `}`,
		`{"standardCommissionForOrder":{"maker":"0.0006","taker":"0.0011"},` + noExtra + discount + `}`,
	}
	paths := [5]string{"/api/v3/account", "/api/v3/myFilters", "/api/v3/account/commission", "/api/v3/order/test", "/api/v3/order/test"}
	// This observer cannot see uncommitted debits. Even the very first GET
	// must have the same live ticket and full charge as the last POST.
	observer := connect(t, d.cfg)
	var mu sync.Mutex
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		n := int(calls.Add(1)) - 1
		round, step := n/5+1, n%5
		account := "loopback/batch1/desk"
		if n == 10 {
			account = "windowed:batch1:desk"
		}
		bridge := fixtureBridge{key: venue.Key{Account: account}}
		if r.ParseForm() != nil || !bridge.signed(r.Header.Get("X-MBX-APIKEY"), r.Form) ||
			r.Form.Get("timestamp") != strconv.Itoa(999+round) {
			t.Error("incorrect trial signature or time")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if n == 10 && r.Method == http.MethodGet && r.URL.Path == "/api/v3/order" && r.Form.Get("origClientOrderId") == "prior" && r.Form.Get("symbol") == "BTCUSDT" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"code":-2013}`)
			return
		}
		if n >= 10 || r.URL.Path != paths[step] || step < 3 && r.Method != http.MethodGet || step >= 3 && r.Method != http.MethodPost ||
			step > 0 && r.Form.Get("symbol") != "BTCUSDT" {
			t.Error("unexpected trial operation")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		id := "C" + strconv.Itoa(round)
		if step >= 3 {
			side, qty, price := "BUY", "0.00012", "47721.04"
			if step == 4 {
				side, qty, price = "SELL", "0.00011", "47721.03"
			}
			if r.Form.Get("newClientOrderId") != id+"-"+side[:1] || r.Form.Get("side") != side || r.Form.Get("quantity") != qty ||
				r.Form.Get("price") != price || r.Form.Get("type") != "LIMIT" || r.Form.Get("timeInForce") != "IOC" || r.Form.Get("computeCommissionRates") != "true" {
				t.Error("unexpected order/test parameters")
			}
		}
		var charged bool
		err := observer.QueryRow(r.Context(), `SELECT EXISTS(
          SELECT FROM venue_windows w JOIN venue_rest_calls c ON c.ticket=w.live_ticket
          JOIN venue_window_accounts a ON (a.venue,a.egress,a.revision,a.uid)=(c.venue,c.egress,c.revision,c.uid)
          WHERE c.kind='TRIAL' AND c.reference=$1 AND c.uid=7 AND c.account='desk' AND c.batch='batch1'
            AND c.raw_cost=5 AND c.weight_cost=120 AND c.orders_cost=2
            AND w.raw_left=$2 AND w.weight_left=$3 AND a.orders_left=$4)`, id, 11-round*5, 244-round*120, 6-round*2).Scan(&charged)
		if err != nil || !charged {
			t.Errorf("missing committed trial charge at request %d: %v", n+1, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = fmt.Fprint(w, replies[step])
	}))
	defer srv.Close()

	input := windowTrialInput(t)
	run := func(s *postgres.Store, id string, ms int64, wantCalls int32, replay bool) {
		t.Helper()
		in := input
		in.Trial = id
		owner := cex.TrialOwner{Entity: in.Entity, Trial: id, UID: in.UID}
		trial, err := (cex.Window{Store: s, Scope: p}).Rehearsal(srv.URL, in.Route.Rules, func() time.Time { return time.UnixMilli(ms) }, owner)
		requireOK(t, err)
		got, err := trial.Run(ctx, in)
		if calls.Load() != wantCalls {
			t.Fatalf("trial %s made %d total requests, want %d", id, calls.Load(), wantCalls)
		}
		if replay {
			if !errors.Is(err, venue.ErrUnavailable) || got != (cex.TrialEstimate{}) {
				t.Fatal("same trial reused", err)
			}
			return
		}
		requireOK(t, err)
		if got.BuyCost.String() != "5.7265248" || got.ReceivedBTC.String() != "0.00011988" || got.ReceivedUSDT.String() != "5.24353905" {
			t.Fatal("incorrect trial economics", got)
		}
	}
	run(one, "C1", 1000, 5, false)
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(kind='TRIAL' AND reference='C1' AND raw_cost=5 AND weight_cost=120 AND orders_cost=2) FROM venue_rest_calls)
      AND (SELECT live_ticket=0 AND raw_left=6 AND weight_left=124 FROM venue_windows)
      AND (SELECT orders_left=4 FROM venue_window_accounts)`)
	// A new instance on a second connection has sufficient capacity and a
	// fresh interval. Only the stable trial reference blocks another C1.
	execute(t, d.b, "UPDATE window_clock SET us=1001000")
	run(two, "C1", 1001, 5, true)
	run(two, "C2", 1001, 10, false)
	execute(t, d.b, "UPDATE window_clock SET us=1002000")
	windowClaim(t, one, p, "NEW", "fresh", postgres.ErrCapacity)
	reader, err := (cex.Window{Store: one, Scope: p}).Client(srv.URL, input.Route.Rules, func() time.Time { return time.UnixMilli(1002) })
	requireOK(t, err)
	_, err = reader.Lookup(ctx, reader.Key("prior"))
	if !errors.Is(err, venue.ErrUnknown) || calls.Load() != 11 {
		t.Fatal("protected lookup", err, calls.Load())
	}
	expect(t, d.b, `(SELECT array_agg(kind ORDER BY ticket)=ARRAY['TRIAL','TRIAL','LOOKUP']
       AND array_agg(reference ORDER BY ticket)=ARRAY['C1','C2',''] AND sum(raw_cost)=11 AND sum(weight_cost)=244 AND sum(orders_cost)=4
       FROM venue_rest_calls)
       AND (SELECT raw_left=0 AND weight_left=0 AND live_ticket=0 FROM venue_windows)
       AND (SELECT orders_left=2 FROM venue_window_accounts)
       AND NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM capacity_holds)`)
}

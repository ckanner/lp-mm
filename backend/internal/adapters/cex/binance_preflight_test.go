package cex

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const publicTrial = `{"rateLimits":[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000}],
"exchangeFilters":[{"filterType":"EXCHANGE_MAX_NUM_ALGO_ORDERS","maxNumAlgoOrders":2}],
"symbols":[{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","status":"TRADING","isSpotTradingAllowed":true,
"orderTypes":["LIMIT"],"permissionSets":[["SPOT","MARGIN"],["TRD_GRP_001"]],"baseCommissionPrecision":8,"quoteCommissionPrecision":8,
"filters":[{"filterType":"ICEBERG_PARTS","limit":10},{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.01"},
{"filterType":"LOT_SIZE","minQty":"0.00001","maxQty":"100","stepSize":"0.00001"},
{"filterType":"MIN_NOTIONAL","minNotional":"5"},{"filterType":"MARKET_LOT_SIZE","stepSize":"0"},
{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierDown":"0.8","bidMultiplierUp":"1.1","askMultiplierDown":"0.99","askMultiplierUp":"1.2","avgPriceMins":5},
{"filterType":"MAX_NUM_ORDERS","maxNumOrders":2},{"filterType":"MAX_POSITION","maxPosition":"0.00112"}]}]}`
const executionTrial = `{"symbolRules":[{"symbol":"BTCUSDT","rules":[{"ruleType":"PRICE_RANGE","bidLimitMultDown":"0.95","bidLimitMultUp":"1.05","askLimitMultDown":"0.95","askLimitMultUp":"1.05"}]}]}`
const accountTrial = `{"uid":7,"accountType":"SPOT","canTrade":true,"requireSelfTradePrevention":false,
"permissions":["SPOT","TRD_GRP_001"],"balances":[{"asset":"BTC","free":"0.0005","locked":"0.0004"},{"asset":"USDT","free":"100","locked":"1000"}]}`
const filterTrial = `{"exchangeFilters":[{"filterType":"EXCHANGE_MAX_NUM_ORDERS","maxNumOrders":5}],
"symbolFilters":[{"filterType":"PERCENT_PRICE","multiplierUp":"1.2","multiplierDown":"0.8","avgPriceMins":5}],
"assetFilters":[{"filterType":"MAX_ASSET","asset":"BTC","limit":"0.00012"},{"filterType":"MAX_ASSET","asset":"USDT","limit":"5.7265248"}]}`
const discountTrial = `"discount":{"enabledForAccount":false,"enabledForSymbol":true,"discountAsset":"BNB","discount":"0.25"}`
const commissionTrial = `{"symbol":"BTCUSDT","standardCommission":{"maker":"0.0004","taker":"0.0009","buyer":"0.0001","seller":"0.0002"},
"specialCommission":{"maker":"0","taker":"0","buyer":"0","seller":"0"},"taxCommission":{"maker":"0","taker":"0","buyer":"0","seller":"0"},` + discountTrial + `}`
const buyTrial = `{"standardCommissionForOrder":{"maker":"0.0005","taker":"0.001"},
"specialCommissionForOrder":{"maker":"0","taker":"0"},"taxCommissionForOrder":{"maker":"0","taker":"0"},` + discountTrial + `}`
const sellTrial = `{"standardCommissionForOrder":{"maker":"0.0006","taker":"0.0011"},
"specialCommissionForOrder":{"maker":"0","taker":"0"},"taxCommissionForOrder":{"maker":"0","taker":"0"},` + discountTrial + `}`

type dryRun struct {
	in                  PreflightInput
	client              *Client
	trial               *Rehearsal
	replies             [5]string
	calls, fail, expire int
}

func rehearsal(t *testing.T) *dryRun {
	d := &dryRun{replies: [5]string{accountTrial, filterTrial, commissionTrial, buyTrial, sellTrial}}
	c, o := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		d.calls++
		i := d.calls - 1
		paths := [5]string{"/api/v3/account", "/api/v3/myFilters", "/api/v3/account/commission", "/api/v3/order/test", "/api/v3/order/test"}
		if i >= len(paths) || r.URL.Path != paths[i] {
			t.Fatal("unexpected endpoint", r.URL.Path)
		}
		p := parameters(t, r)
		if i > 0 && p.Get("symbol") != "BTCUSDT" {
			t.Fatal("unexpected symbol")
		}
		if i < 3 {
			if r.Method != http.MethodGet || len(p) != 2 && i == 0 || len(p) != 3 && i != 0 {
				t.Fatal("invalid signed read")
			}
		} else {
			qty, price, side := "0.00012", "47721.04", "BUY"
			if i == 4 {
				qty, price, side = "0.00011", "47721.03", "SELL"
			}
			if r.Method != http.MethodPost || p.Get("computeCommissionRates") != "true" || p.Get("type") != "LIMIT" || p.Get("timeInForce") != "IOC" ||
				p.Get("side") != side || p.Get("quantity") != qty || p.Get("price") != price || p.Get("newClientOrderId") != "C1-"+side[:1] || len(p) != 10 {
				t.Fatal("invalid order/test form")
			}
		}
		if d.calls == d.fail {
			w.WriteHeader(503)
			return
		}
		if d.calls == d.expire {
			d.client.now = func() time.Time { return now.Add(2 * time.Millisecond) }
		}
		_, _ = fmt.Fprint(w, d.replies[i])
	})
	trial, err := NewRehearsal(c.base, "batch1", "desk", c.rules, c.now, TrialOwner{Entity: "issuer", Trial: "C1", UID: 7})
	if err != nil {
		t.Fatal(err)
	}
	trial.client.transport = c.transport
	d.client, d.trial = trial.client, trial
	d.in = PreflightInput{Entity: "issuer", Trial: "C1", Account: o.Key.Account, UID: 7, SpotOnly: true, Grants: []string{"USER_DATA", "TRADE"},
		Route: hedge.Route{Route: spot.Route{Venue: o.Key.Venue, Account: o.Key.Account, Rules: c.rules, Enabled: true, AuthoritativeHistory: true,
			Starts: now.Add(-time.Hour), Ends: now.Add(time.Hour), MaxAge: time.Second}, Trading: "desk", Inventory: "stock", Expense: "expense",
			Revision: 1, Session: 2, FeeBasis: hedge.ReceiptFee, FeeRate: value("0.002"), SendInterval: time.Second},
		Book: venue.Book{Pair: o.Key.Pair, Session: 2, Version: 5, At: now, Bids: []venue.Level{{Price: value("47721.03"), Quantity: value("1")}},
			Asks: []venue.Level{{Price: value("47721.04"), Quantity: value("1")}}},
		ExchangeInfo: []byte(publicTrial), ExecutionRules: []byte(executionTrial), Observed: now.Add(-time.Millisecond),
		Price: PriceBasis{Reference: value("47721")}, LimitUSDT: value("10"),
		Usage: TrialUsage{Verified: true, SymbolOpen: 1, AllOpen: 4, OpenBuys: value("0.0001"), HeldBTC: value("0.00039"), RawLeft: 5, WeightLeft: 120, OrdersLeft: 2}}
	return d
}
func (d *dryRun) reject(t *testing.T) {
	t.Helper()
	got, e := d.trial.Run(t.Context(), d.in)
	if e == nil || got != (TrialEstimate{}) {
		t.Fatal("unchecked trial", got, e)
	}
}

func TestPreflightBTC(t *testing.T) {
	d := rehearsal(t)
	if _, err := SymbolRules(d.in.ExchangeInfo, "BTC/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("static path accepted dynamic rules", err)
	}
	got, err := d.trial.Run(t.Context(), d.in)
	if err != nil || d.calls != 5 {
		t.Fatal(got, err, d.calls)
	}
	actual := []string{got.MinBuy.String(), got.MinSell.String(), got.FundingBuy.String(), got.BuyCost.String(), got.BuyRate.String(), got.SellRate.String(), got.ReceivedBTC.String(), got.DustBTC.String(), got.ReceivedUSDT.String()}
	expected := []string{"0.00011", "0.00011", "0.00012", "5.7265248", "0.001", "0.0011", "0.00011988", "0.00000988", "5.24353905"}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatal(actual)
	}
	for call := 1; call <= 5; call++ {
		x := rehearsal(t)
		x.fail = call
		x.reject(t)
		if x.calls != call {
			t.Fatal("retried", call)
		}
	}
	for call := 1; call <= 5; call++ {
		x := rehearsal(t)
		x.expire = call
		x.in.Observed = now.Add(-999 * time.Millisecond)
		x.reject(t)
		if x.calls != call {
			t.Error("continued after expiry", call, "got", x.calls)
		}
	}
}
func TestPreflightDenials(t *testing.T) {
	for _, edit := range []func(*PreflightInput){
		func(x *PreflightInput) { x.Account = "loopback/batch2/desk" },
		func(x *PreflightInput) { x.UID = 8 },
		func(x *PreflightInput) { x.Grants = []string{"TRADE", "WITHDRAW"} },
		func(x *PreflightInput) { x.Grants = append(x.Grants, "TRANSFER") },
		func(x *PreflightInput) { x.SpotOnly = false },
		func(x *PreflightInput) { x.Route.Enabled = false },
		func(x *PreflightInput) { x.Route.SendAfter = now.Add(time.Nanosecond) },
		func(x *PreflightInput) { x.Route.FeeBasis = hedge.QuoteFee },
		func(x *PreflightInput) { x.Route.FeeRate = value("0.001") },
		func(x *PreflightInput) { x.Route.FeeRate = value("0.0011") },
		func(x *PreflightInput) { x.Route.Session = 3 },
		func(x *PreflightInput) { x.Observed = now.Add(-time.Second) },
		func(x *PreflightInput) { x.Book.At = now.Add(time.Millisecond) },
		func(x *PreflightInput) { x.Book.Bids[0].Quantity = value("0.0001") },
		func(x *PreflightInput) { x.Usage.Unresolved = true },
		func(x *PreflightInput) { x.Usage.Verified = false },
		func(x *PreflightInput) { x.Usage.SymbolOpen++ },
		func(x *PreflightInput) { x.Usage.AllOpen++ },
		func(x *PreflightInput) { x.Usage.OrdersLeft-- },
		func(x *PreflightInput) { x.Usage.WeightLeft-- },
		func(x *PreflightInput) { x.Usage.RawLeft-- },
		func(x *PreflightInput) { x.Usage.HeldBTC = value("0.0004") },
		func(x *PreflightInput) { x.Usage.HeldUSDT = value("99") },
		func(x *PreflightInput) { x.Usage.OpenBuys = value("0.00011") },
		func(x *PreflightInput) { x.LimitUSDT = value("5.7265247") },
		func(x *PreflightInput) { x.ExchangeInfo = nil },
		func(x *PreflightInput) { x.ExecutionRules = nil },
		func(x *PreflightInput) { x.ExecutionRules = []byte(`{"symbolRules":[{"symbol":"OTHER","rules":[]}]}`) },
		func(x *PreflightInput) { x.Price = PriceBasis{} },
		func(x *PreflightInput) { x.Price = PriceBasis{NoReference: true, Minutes: 1, Average: value("47721")} },
		func(x *PreflightInput) { x.Price.Reference = value("1") },
	} {
		d := rehearsal(t)
		edit(&d.in)
		d.reject(t)
		if d.calls > 3 {
			t.Fatal("issued invalid preflight")
		}
	}
	mismatch := rehearsal(t)
	mismatch.replies[0] = replaceTrial(accountTrial, `"uid":7`, `"uid":8`)
	mismatch.reject(t)
	if mismatch.calls != 1 {
		t.Fatal("wrong response UID")
	}
	d := rehearsal(t)
	if err := d.client.RetireBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.reject(t)
	if d.calls != 0 {
		t.Fatal("retired batch")
	}
}
func replaceTrial(raw, from, to string) string {
	if !strings.Contains(raw, from) {
		panic("bad mutation target")
	}
	return strings.Replace(raw, from, to, 1)
}

func TestPreflightWireRejections(t *testing.T) {
	for n, m := range []struct {
		where    int
		from, to string
	}{
		{-1, `"TRADING"`, `"BREAK"`},
		{-1, `"permissionSets":[["SPOT","MARGIN"],["TRD_GRP_001"]]`, `"permissionSets":[["SPOT"],["ABSENT"]]`},
		{-1, `"tickSize":"0.01"`, `"tickSize":"0.1"`},
		{-1, `"stepSize":"0.00001"`, `"stepSize":"0.00002"`},
		{-1, `"minNotional":"5"`, `"minNotional":"10"`},
		{-1, `"filterType":"MIN_NOTIONAL"`, `"filterType":"NOTIONAL","maxNotional":"500"`},
		{-1, `"filterType":"MIN_NOTIONAL"`, `"filterType":"NOTIONAL","maxNotional":"0"`},
		{-1, `"maxNumOrders":2`, `"maxNumOrders":1`},
		{-1, `"maxPosition":"0.00112"`, `"maxPosition":"0.0011199"`},
		{-1, `"bidMultiplierUp":"1.1"`, `"bidMultiplierUp":"1"`},
		{-1, `"askMultiplierDown":"0.99"`, `"askMultiplierDown":"1.01"`},
		{-1, `"avgPriceMins":5`, `"avgPriceMins":null`},
		{-1, `"filterType":"MARKET_LOT_SIZE"`, `"filterType":"PRICE_FILTER"`},
		{-1, `"filterType":"MARKET_LOT_SIZE"`, `"filterType":"UNKNOWN"`},
		{-1, `"EXCHANGE_MAX_NUM_ALGO_ORDERS"`, `"OTHER"`},
		{-1, `"exchangeFilters":[`, `"exchangeFilters":[{"filterType":"EXCHANGE_MAX_NUM_ALGO_ORDERS"},`},
		{-1, `"limit":6000`, `"limit":6000,"count":5881`},
		{-1, `"REQUEST_WEIGHT"`, `"MINUTE_UNKNOWN"`},
		{-1, `"baseCommissionPrecision":8`, `"baseCommissionPrecision":0`},
		{-2, `"PRICE_RANGE"`, `"PRICE_LATER"`},
		{-2, `"askLimitMultDown":"0.95"`, `"askLimitMultDown":"1.1"`},
		{0, `"canTrade":true`, `"canTrade":false`},
		{0, `"accountType":"SPOT"`, `"accountType":"MARGIN"`},
		{0, `"canTrade":true`, `"canTrade":true,"CanTRADE":true`},
		{0, `"requireSelfTradePrevention":false`, `"requireSelfTradePrevention":true`},
		{0, `"free":"100"`, `"free":"5"`},
		{0, `"locked":"0.0004"`, `"locked":"0.00040001"`},
		{0, `"asset":"USDT"`, `"asset":"BTC"`},
		{0, `"asset":"USDT"`, `"asset":"EUR"`},
		{0, `"locked":"1000"`, `"locked":"-1"`},
		{1, `"limit":"0.00012"`, `"limit":"0.000119"`},
		{1, `"limit":"0.00012"`, `"limit":0.00012`},
		{1, `"limit":"5.7265248"`, `"limit":"5.7265247"`},
		{1, `"asset":"USDT"`, `"asset":"BTC"`},
		{1, `"assetFilters"`, `"noFilters"`},
		{1, `"maxNumOrders":5`, `"maxNumOrders":4`},
		{2, `"enabledForAccount":false`, `"enabledForAccount":true`},
		{2, `"symbol":"BTCUSDT"`, `"symbol":"ETHUSDT"`},
		{2, `"taxCommission"`, `"taxMissing"`},
		{2, `"taker":"0.0009"`, `"taker":"0.002"`},
		{2, `"seller":"0.0002"`, `"seller":"0.003"`},
		{3, `"maker":"0.0005"`, `"maker":"0.0004"`},
		{3, `"specialCommissionForOrder"`, `"unexpected"`},
		{3, `"taker":"0.001"`, `"taker":"0.0011"`},
		{3, `"enabledForAccount":false`, `"enabledForAccount":true`},
		{3, `"taxCommissionForOrder"`, `"orderId":23,"taxCommissionForOrder"`},
		{4, `"taker":"0.0011"`, `"taker":"0.001"`},
		{4, `"discount":"0.25"`, `"discount":"0.24"`},
	} {
		t.Run(fmt.Sprintf("%02d", n), func(t *testing.T) {
			d := rehearsal(t)
			switch m.where {
			case -1:
				d.in.ExchangeInfo = []byte(replaceTrial(string(d.in.ExchangeInfo), m.from, m.to))
			case -2:
				d.in.ExecutionRules = []byte(replaceTrial(string(d.in.ExecutionRules), m.from, m.to))
			default:
				d.replies[m.where] = replaceTrial(d.replies[m.where], m.from, m.to)
			}
			d.reject(t)
			if m.where < 3 && d.calls > 3 || m.where == 3 && d.calls > 4 {
				t.Fatal("continued after denial")
			}
		})
	}
}

func TestPreflightIncompleteQuota(t *testing.T) {
	for _, body := range []string{
		"null", "[]", "{}",
		`[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000}]`,
		`[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000,"count":null}]`,
		`[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000,"count":-1}]`,
	} {
		d := rehearsal(t)
		d.replies[1] = strings.Replace(filterTrial, "{", `{"rateLimits":`+body+",", 1)
		d.reject(t)
		if d.calls != 2 {
			t.Fatal("incomplete live quota reached commission check", d.calls)
		}
	}
	d := rehearsal(t)
	d.replies[1] = strings.Replace(filterTrial, "{", `{"rateLimits":[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":60,"count":0}],`, 1)
	if _, err := d.trial.Run(t.Context(), d.in); err != nil || d.calls != 5 {
		t.Fatal("confirmed zero was not accepted", err, d.calls)
	}
}

func TestPreflightRefreshQuota(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		left   int
		permit bool
	}{
		{"REQUEST_WEIGHT", 0, false}, {"REQUEST_WEIGHT", 59, false}, {"REQUEST_WEIGHT", 60, true},
		{"RAW_REQUESTS", 2, false}, {"RAW_REQUESTS", 3, true}, {"ORDERS", 1, false}, {"ORDERS", 2, true},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.kind, tc.left), func(t *testing.T) {
			d := rehearsal(t)
			limits := fmt.Sprintf(`"rateLimits":[{"rateLimitType":%q,"interval":"MINUTE","intervalNum":1,"limit":6000,"count":%d}],`, tc.kind, 6000-tc.left)
			d.replies[1] = strings.Replace(filterTrial, "{", "{"+limits, 1)
			if tc.permit {
				if _, err := d.trial.Run(t.Context(), d.in); err != nil || d.calls != 5 {
					t.Fatal("sufficient remaining quota", err, d.calls)
				}
			} else {
				d.reject(t)
				if d.calls != 2 {
					t.Fatal("post-filter request with exhausted quota", d.calls)
				}
			}
		})
	}
}

func TestPreflightDiscountPrecision(t *testing.T) {
	d := rehearsal(t)
	d.replies[3] = replaceTrial(buyTrial, `"0.25"`, `"0.25000000"`)
	d.replies[4] = replaceTrial(sellTrial, `"0.25"`, `"0.2500"`)
	got, err := d.trial.Run(t.Context(), d.in)
	if err != nil || got.BuyCost != value("5.7265248") || d.calls != 5 {
		t.Fatal("decimal scale changed the forecast", err, d.calls)
	}
}

func TestPreflightReferenceFallbackAndTaxes(t *testing.T) {
	for _, mins := range []int{5, 0} {
		d := rehearsal(t)
		d.in.Price = PriceBasis{NoReference: true, Minutes: mins, Average: value("47721"), Last: value("47721")}
		if mins == 0 {
			d.in.ExchangeInfo = []byte(replaceTrial(publicTrial, `"avgPriceMins":5`, `"avgPriceMins":0`))
			d.replies[1] = replaceTrial(filterTrial, `"avgPriceMins":5`, `"avgPriceMins":0`)
			d.in.ExecutionRules = []byte(`{"symbolRules":[{"symbol":"BTCUSDT","rules":[]}]}`)
		}
		if _, err := d.trial.Run(t.Context(), d.in); err != nil {
			t.Fatal(err)
		}
	}
	d := rehearsal(t)
	d.client.rules.MaxNotional = value("50")
	d.in.Route.Rules = d.client.rules
	d.in.ExchangeInfo = []byte(replaceTrial(publicTrial, `"filterType":"MIN_NOTIONAL"`, `"filterType":"NOTIONAL","maxNotional":"50"`))
	d.replies[2] = strings.ReplaceAll(commissionTrial, `"taker":"0","buyer"`, `"taker":"0.0001","buyer"`)
	for _, i := range []int{3, 4} {
		d.replies[i] = strings.ReplaceAll(d.replies[i], `"taker":"0"`, `"taker":"0.0001"`)
	}
	got, err := d.trial.Run(t.Context(), d.in)
	if err != nil || got.BuyRate.String() != "0.0012" || got.SellRate.String() != "0.0013" || got.ReceivedBTC.String() != "0.00011984" {
		t.Fatal(got, err)
	}
}

func TestPreflightOldestWaterline(t *testing.T) {
	d := rehearsal(t)
	d.in.Observed = now.Add(-999 * time.Millisecond)
	d.expire = 3
	d.reject(t)
	if d.calls != 3 {
		t.Fatal("expired account observation accepted")
	}
}

func TestPreflightNoClient(t *testing.T) {
	d := rehearsal(t)
	d.trial.client = nil
	d.reject(t)
}

func TestPreflightRejectsPreviousWindow(t *testing.T) {
	d := rehearsal(t)
	d.in.Route.Starts = now
	d.in.Book.At = d.in.Observed
	d.reject(t)
	if d.calls != 0 {
		t.Fatal("requested data with a previous-window observation")
	}
}

// Expire at each clock observation, including between the policy check,
// signing and dispatch. Only the in-memory recorder can receive a request.
func TestPreflightDispatchWindow(t *testing.T) {
	for _, kind := range []string{"authorization", "observations"} {
		t.Run(kind, func(t *testing.T) {
			replay := func(cut int) int {
				t.Helper()
				d := rehearsal(t)
				deadline := now.Add(time.Millisecond)
				if kind == "authorization" {
					d.in.Route.Ends = deadline
				} else {
					d.in.Observed = deadline.Add(-d.in.Route.MaxAge)
				}
				clock, reads := now, 0
				d.client.now = func() time.Time {
					reads++
					if reads == cut {
						clock = deadline
					}
					return clock
				}
				d.client.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
					if !clock.Before(deadline) {
						t.Errorf("request %d after cutoff at clock read %d: %s", d.calls+1, cut, r.URL.Path)
					}
					_, _ = fmt.Fprint(w, d.replies[d.calls])
					d.calls++
				})
				if cut > 0 {
					d.reject(t)
				} else if _, err := d.trial.Run(t.Context(), d.in); err != nil || d.calls != 5 {
					t.Fatal("incomplete control trial")
				}
				return reads
			}
			last := replay(0)
			for cut := 1; cut <= last; cut++ {
				replay(cut)
			}
		})
	}
}

// The trading window and book can outlive a request's signed timestamp.
func TestPreflightSignerClock(t *testing.T) {
	for _, delta := range []time.Duration{-time.Nanosecond, 0, 5000 * time.Millisecond, 5001 * time.Millisecond, 6 * time.Second} {
		t.Run(delta.String(), func(t *testing.T) {
			d := rehearsal(t)
			d.in.Route.MaxAge = 15 * time.Second
			d.in.Book.At = now.Add(-time.Millisecond)
			reads := 0
			d.client.now = func() time.Time {
				reads++
				if reads == 1 {
					return now
				}
				return now.Add(delta)
			}
			if !d.in.validAt(now.Add(delta)) {
				t.Fatal("invalid fixture")
			}
			err := (&windowCall{client: d.client}).requestDuring(t.Context(), http.MethodGet, "/api/v3/account", url.Values{}, &trialAccount{}, d.in.validAt)
			if delta < 0 || delta > 5*time.Second {
				if !errors.Is(err, venue.ErrUnavailable) || d.calls != 0 {
					t.Fatal("request with expired signature escaped", err, d.calls)
				}
			} else if err != nil || d.calls != 1 {
				t.Fatal("valid handoff rejected", err, d.calls)
			}
		})
	}
}
func TestPreflightThrottledReply(t *testing.T) {
	d := rehearsal(t)
	d.client.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		if d.calls == 4 {
			d.client.blockedUntil.Store(now.Add(time.Minute).UnixMilli())
		}
		_, _ = fmt.Fprint(w, d.replies[d.calls])
		d.calls++
	})
	d.reject(t)
	if d.calls != 5 {
		t.Fatal("missing sell response")
	}
}
func TestPreflightNoReferenceStillChecksShape(t *testing.T) {
	for _, change := range [][2]string{
		{`"bidLimitMultUp":"1.05",`, ""},
		{`"askLimitMultDown":"0.95"`, `"askLimitMultDown":"1.08"`},
		{`"askLimitMultUp":"1.05"`, `"askLimitMultUp":"0"`},
		{`"bidLimitMultDown":"0.95"`, `"bidLimitMultDown":"1.09"`},
	} {
		d := rehearsal(t)
		d.in.Price = PriceBasis{NoReference: true, Minutes: 5, Average: value("47721"), Last: value("47721")}
		d.in.ExecutionRules = []byte(replaceTrial(executionTrial, change[0], change[1]))
		d.reject(t)
		if d.calls > 3 {
			t.Fatal("invalid inactive range reached order/test")
		}
	}
}
func TestPreflightSpent(t *testing.T) {
	d := rehearsal(t)
	clone := *d.trial
	d.fail = 1
	d.reject(t)
	d.trial = &clone
	d.reject(t)
	if d.calls != 1 {
		t.Fatal("reissued a consumed request")
	}
}
func TestPreflightSingleUse(t *testing.T) {
	d := rehearsal(t)
	clone := *d.trial
	type result struct {
		estimate TrialEstimate
		err      error
	}
	done := make(chan result, 2)
	for _, run := range []*Rehearsal{d.trial, &clone} {
		go func() { v, e := run.Run(t.Context(), d.in); done <- result{v, e} }()
	}
	success := 0
	for range 2 {
		r := <-done
		if r.err == nil && r.estimate.BuyCost.Sign() > 0 {
			success++
		} else if !errors.Is(r.err, venue.ErrUnavailable) || r.estimate != (TrialEstimate{}) {
			t.Fatal("ambiguous replay", r)
		}
	}
	if success != 1 || d.calls != 5 {
		t.Fatal("reused quota", success, d.calls)
	}
	d.reject(t)
	if d.calls != 5 {
		t.Fatal("replayed forecast")
	}
}
func TestPreflightOwnerSetup(t *testing.T) {
	for _, owner := range []TrialOwner{{"issuer", "C1", 0}, {"", "C1", 7}, {"issuer", "", 7}} {
		if v, err := NewRehearsal("http://127.0.0.1:7", "batch1", "desk", rules(), time.Now, owner); v != nil || !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("bad owner accepted")
		}
	}
	if v, err := NewRehearsal("https://invalid.invalid", "batch1", "desk", rules(), time.Now, TrialOwner{"issuer", "C1", 7}); v != nil || !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("external origin accepted")
	}
	d := rehearsal(t)
	d.trial = &Rehearsal{}
	d.reject(t)
	d.trial = nil
	d.reject(t)
}

func TestPreflightPinnedTrial(t *testing.T) {
	for _, mutate := range []func(*dryRun){
		func(d *dryRun) { d.in.UID = 8; d.replies[0] = replaceTrial(accountTrial, `"uid":7`, `"uid":8`) },
		func(d *dryRun) { d.in.Trial = "C2" },
		func(d *dryRun) { d.in.Entity = "other" },
	} {
		d := rehearsal(t)
		mutate(d)
		d.reject(t)
		if d.calls != 0 {
			t.Fatal("changed owner sent requests", d.calls)
		}
	}
}

func TestPreflightTimestampPrecision(t *testing.T) {
	for _, tc := range []struct {
		name             string
		start, end, read time.Duration
		allowed          bool
	}{
		{"not_yet_authorized", 500 * time.Microsecond, time.Minute, 750 * time.Microsecond, false},
		{"next_whole_millisecond", 500 * time.Microsecond, time.Minute, time.Millisecond, true},
		{"actual_already_expired", 0, 500 * time.Microsecond, 750 * time.Microsecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := rehearsal(t)
			d.in.Route.SendAfter = now.Add(tc.start)
			d.in.Route.Ends = now.Add(tc.end)
			d.client.now = func() time.Time { return now.Add(tc.read) }
			d.client.transport = recorded(func(w http.ResponseWriter, r *http.Request) { d.calls++; _, _ = fmt.Fprint(w, accountTrial) })
			args := url.Values{}
			err := (&windowCall{client: d.client}).requestDuring(t.Context(), http.MethodGet, "/api/v3/account", args, &trialAccount{}, d.in.validAt)
			if tc.allowed {
				if err != nil || d.calls != 1 || args.Get("timestamp") != "1797094800124" {
					t.Fatal("first allowed millisecond refused", err, d.calls)
				}
			} else if !errors.Is(err, venue.ErrUnavailable) || d.calls != 0 || args.Get("timestamp") != "" {
				t.Fatal("signed outside the approved window", err, d.calls)
			}
		})
	}
}

func TestPreflightSigningAndHandoff(t *testing.T) {
	for _, failure := range []string{"signing", "handoff", "retired", "throttled"} {
		t.Run(failure, func(t *testing.T) {
			d := rehearsal(t)
			d.in.Route.Ends = now.Add(time.Millisecond)
			reads := 0
			d.client.now = func() time.Time {
				reads++
				if reads == 1 && failure == "signing" || reads == 2 && failure == "handoff" {
					return d.in.Route.Ends
				}
				if reads == 2 && failure == "retired" {
					d.client.retired.Store(true)
				}
				if reads == 2 && failure == "throttled" {
					d.client.blockedUntil.Store(d.in.Route.Ends.UnixMilli())
				}
				return now
			}
			args := url.Values{}
			err := (&windowCall{client: d.client}).requestDuring(t.Context(), http.MethodGet, "/api/v3/account", args, &trialAccount{}, d.in.validAt)
			if !errors.Is(err, venue.ErrUnavailable) || d.calls != 0 || (failure == "signing") != (args.Get("timestamp") == "") {
				t.Fatal("late rejection or dispatch of an unavailable request")
			}
		})
	}
}

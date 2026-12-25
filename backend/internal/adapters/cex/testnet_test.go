package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const grantJSON = `{"environment":"BINANCE_SPOT_TESTNET","apiKey":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","apiSecret":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","uid":7,"batch":"tn-01","expiresAt":"2031-02-02T00:00:00Z","maxUSDT":"10","allowOrders":true}`

func grantFile(t *testing.T, data string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "grant")
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestSpotTestnetIsolation(t *testing.T) {
	for _, s := range []string{"", strings.Repeat("x", 4097), strings.Replace(grantJSON, "BINANCE_SPOT_TESTNET", "production", 1),
		strings.Replace(grantJSON, `"10"`, `"0"`, 1), strings.Replace(grantJSON, `"uid":7`, `"uid":0`, 1),
		strings.Replace(grantJSON, `"batch"`, `"Batch":"two","batch"`, 1),
		strings.Replace(grantJSON, `"allowOrders"`, `"origin":"http://localhost","allowOrders"`, 1),
		strings.Replace(grantJSON, `"apiKey"`, `"apiKey":"key","APIKey"`, 1),
		strings.Replace(grantJSON, "2031", "1969", 1), strings.ReplaceAll(grantJSON, "aaaa", "bbbb")} {
		if c, err := NewSpotTestnet(grantFile(t, s)); err != venue.ErrInvalid || c != nil {
			t.Fatal("malformed grant accepted")
		}
	}
	name := grantFile(t, grantJSON)
	if os.Symlink(name, name+".link") != nil || os.Link(name, name+".hard") != nil {
		t.Fatal("links")
	}
	other := grantFile(t, grantJSON)
	if os.Chmod(other, 0644) != nil {
		t.Fatal("mode")
	}
	for _, path := range []string{"grant", name + "/../bad", name + ".link", name + ".hard", name, name + ".missing", other, filepath.Dir(name)} {
		if _, err := NewSpotTestnet(path); err != venue.ErrInvalid {
			t.Fatal("wrong path or file mode accepted")
		}
	}
	c, err := NewSpotTestnet(grantFile(t, grantJSON))
	if err != nil || c.Batch() != "tn-01" || c.UID() != 7 {
		t.Fatal("identity")
	}
	tr := c.state.transport.(*http.Transport)
	if tr.Proxy != nil || !tr.DisableKeepAlives || !tr.DisableCompression || tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("unsafe transport")
	}
}

const orderIDTestnet = "H-0123456789abcdeffedcba987654321001"
const receiptTestnet = `{"symbol":"BTCUSDT","orderId":75,"clientOrderId":"` + orderIDTestnet + `","transactTime":1797094800123,"updateTime":1797094800135,"side":"BUY","price":"60000.00","origQty":"0.00010","executedQty":"0.0001","status":"FILLED","type":"LIMIT","timeInForce":"IOC"}`
const fillsTestnet = `[{"symbol":"BTCUSDT","orderId":75,"id":3,"price":"60000.00","qty":"0.00010","time":1797094800123,"commission":"0.00000010","commissionAsset":"BTC","isBuyer":true}]`

type spotFixture struct {
	t       *testing.T
	c       *SpotTestnet
	o       venue.Order
	at      time.Time
	replies map[string]string
	calls   []string
	status  int
	retry   []string
	rate    string
}

func testnetFixture(t *testing.T) *spotFixture {
	t.Helper()
	c, err := NewSpotTestnet(grantFile(t, grantJSON))
	if err != nil {
		t.Fatal(err)
	}
	b := &spotFixture{t: t, c: c, at: now, status: 200, rate: "0.001", o: venue.Order{Key: venue.Key{Venue: "alpha", Account: "demo", Pair: "BTC/USDT", ClientID: orderIDTestnet}, Side: venue.Buy, Quantity: value("0.0001"), Limit: value("60000")}}
	info := strings.Replace(publicTrial, `"exchangeFilters":[{"filterType":"EXCHANGE_MAX_NUM_ALGO_ORDERS","maxNumAlgoOrders":2}]`, `"exchangeFilters":[]`, 1)
	b.replies = map[string]string{"/time": `{"serverTime":1797094800123}`, "/account": accountTrial, "/exchangeInfo": info,
		"/account/commission": strings.Replace(commissionTrial, `"seller":"0.0002"`, `"seller":"0.0001"`, 1),
		"/order/test":         buyTrial, "/order": receiptTestnet, "/myTrades": fillsTestnet}
	c.state.now = func() time.Time { return b.at }
	c.state.transport = recorded(b.handle)
	return b
}

func (b *spotFixture) handle(w http.ResponseWriter, req *http.Request) {
	t := b.t
	path := strings.TrimPrefix(req.URL.Path, "/api/v3")
	if req.URL.Scheme != "https" || req.URL.Host != "testnet.binance.vision" || path == req.URL.Path || req.URL.User != nil {
		t.Fatal("wrong destination")
	}
	b.calls = append(b.calls, req.Method+" "+path)
	if path == "/time" || path == "/exchangeInfo" {
		if req.Method != "GET" || len(req.Header) > 0 || req.URL.Query().Has("signature") || path == "/exchangeInfo" && req.URL.RawQuery != "symbol=BTCUSDT" {
			t.Fatal("signed public probe")
		}
	} else {
		payload := req.URL.RawQuery
		if req.Method == "POST" {
			if payload != "" || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Fatal("invalid form")
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			payload = string(body)
		}
		raw, sig, _ := strings.Cut(payload, "&signature=")
		values, err := url.ParseQuery(raw)
		mac := hmac.New(sha256.New, []byte(strings.Repeat("b", 32)))
		mac.Write([]byte(raw))
		if err != nil || sig != hex.EncodeToString(mac.Sum(nil)) || req.Header.Get("X-MBX-APIKEY") != strings.Repeat("a", 32) ||
			values.Get("recvWindow") != "5000" || values.Get("timestamp") != "1797094800123" {
			t.Fatal("bad signature")
		}
		if path != "/account" && values.Get("symbol") != "BTCUSDT" {
			t.Fatal("wrong symbol")
		}
		switch {
		case req.Method == "POST":
			if values.Get("type") != "LIMIT" || values.Get("timeInForce") != "IOC" || values.Get("side") != string(b.o.Side) ||
				values.Get("price") != "60000" || values.Get("quantity") != "0.0001" || values.Get("newClientOrderId") != orderIDTestnet ||
				values.Get("newOrderRespType") != "RESULT" || (path == "/order/test") != (values.Get("computeCommissionRates") == "true") {
				t.Fatal("order mismatch")
			}
		case path == "/order":
			if values.Get("origClientOrderId") != orderIDTestnet {
				t.Fatal("bad lookup")
			}
		case path == "/myTrades":
			if values.Get("orderId") != "75" || values.Get("limit") != "1000" {
				t.Fatal("bad fills query")
			}
		}
	}
	for _, retry := range b.retry {
		w.Header().Add("Retry-After", retry)
	}
	w.WriteHeader(b.status)
	_, _ = w.Write([]byte(b.replies[path]))
}

func (b *spotFixture) snapshot() {
	b.t.Helper()
	rulesGot, funds, rate, err := b.c.Snapshot(b.t.Context())
	want := rules()
	want.MaxNotional = value("10") // The grant caps an order below the exchange.
	if err != nil || rulesGot != want || rate != value(b.rate) || len(funds) != 2 || funds[0].Asset != "BTC" || funds[1].Asset != "USDT" ||
		funds[0].Available.String() != "0.0005" || funds[1].Available.String() != "100" {
		b.t.Fatal("unexpected snapshot", err)
	}
	funds[1].Available = value("0")
}

func (b *spotFixture) approved() {
	b.t.Helper()
	b.snapshot()
	if err := b.c.Validate(b.t.Context(), b.o); err != nil {
		b.t.Fatal(err)
	}
}

func TestTestnetTradeAndRecovery(t *testing.T) {
	b := testnetFixture(t)
	b.replies["/account"] = strings.Replace(accountTrial, `"balances":[`, `"balances":[{"asset":"ALT","free":"0","locked":"0"},`, 1)
	var acct trialAccount
	if json.Unmarshal([]byte(b.replies["/account"]), &acct) != nil {
		t.Fatal("account")
	}
	acct.Balances[1], acct.Balances[2] = acct.Balances[2], acct.Balances[1]
	raw, _ := json.Marshal(acct)
	b.replies["/account"] = string(raw)
	b.approved()
	copyClient := *b.c
	e, err := b.c.SendOnce(t.Context(), b.o)
	if err != nil || e.Order != b.o || e.State != venue.Filled || e.OrderID != "75" {
		t.Fatal(e, err)
	}
	if _, err = copyClient.SendOnce(t.Context(), b.o); err == nil {
		t.Fatal("copy sent twice")
	}
	if err = copyClient.Validate(t.Context(), b.o); err == nil {
		t.Fatal("reused id")
	}
	status, err := b.c.Lookup(t.Context(), b.o.Key)
	if err != nil || status.At.UnixMilli() != 1797094800135 || status.Order != b.o {
		t.Fatal(status, err)
	}
	fills, err := b.c.Fills(t.Context(), b.o.Key)
	if err != nil || len(fills) != 1 || fills[0].Key != b.o.Key || fills[0].TradeID != "3" || fills[0].Fee != value("0.0000001") {
		t.Fatal(fills, err)
	}
	if strings.Join(b.calls, ";") != "GET /time;GET /account;GET /exchangeInfo;GET /account/commission;POST /order/test;POST /order;GET /order;GET /order;GET /myTrades" {
		t.Fatal(b.calls)
	}
}

func TestTestnetSnapshotRefusal(t *testing.T) {
	for _, v := range []struct{ path, reply string }{
		{"/time", "{}"}, {"/time", ""}, {"/account", ""}, {"/account", strings.Replace(accountTrial, `"uid":7`, `"uid":9`, 1)},
		{"/account", strings.Replace(accountTrial, "true", "false", 1)}, {"/exchangeInfo", ""}, {"/exchangeInfo", "{}"},
		{"/exchangeInfo", strings.Replace(instrumentInfo, "MARKET_LOT_SIZE", "FUTURE_UNKNOWN", 1)},
		{"/exchangeInfo", strings.Replace(testnetFixture(t).replies["/exchangeInfo"], `"avgPriceMins":5`, `"avgPriceMins":"5"`, 1)},
		{"/account/commission", ""}, {"/account/commission", commissionTrial},
		{"/account/commission", strings.Replace(commissionTrial, "false", "true", 1)},
	} {
		b := testnetFixture(t)
		b.approved()
		b.replies[v.path] = v.reply
		if _, _, _, err := b.c.Snapshot(t.Context()); err == nil {
			t.Fatal(v.path)
		}
		if _, err := b.c.SendOnce(t.Context(), b.o); err == nil {
			t.Fatal("stale approval", v.path)
		}
	}
}

func TestTestnetOneShot(t *testing.T) {
	for _, mut := range []func(*spotFixture){
		func(b *spotFixture) { b.c.state.grant.AllowOrders = false },
		func(b *spotFixture) { b.c.state.grant.ExpiresAt = b.at },
		func(b *spotFixture) { b.c.state.observed = b.at.Add(-time.Minute) },
		func(b *spotFixture) { b.c.state.approvedAt = b.at.Add(-10 * time.Second) },
		func(b *spotFixture) { b.o.Side = venue.Sell },
		func(b *spotFixture) { b.o.Key.Account = "other" },
		func(b *spotFixture) { b.o.Key.ClientID = "H-1" },
		func(b *spotFixture) { b.o.Quantity = value("0.0002") },
		func(b *spotFixture) { b.o.Limit = value("60000.001") },
		func(b *spotFixture) { b.c.state.funds[1].Available = value("1") },
	} {
		b := testnetFixture(t)
		b.approved()
		mut(b)
		if _, err := b.c.SendOnce(t.Context(), b.o); err == nil || len(b.calls) != 5 {
			t.Fatal("invalid send", b.calls)
		}
	}
	b := testnetFixture(t)
	if err := b.c.Validate(t.Context(), b.o); err == nil {
		t.Fatal("no snapshot")
	}
	b.snapshot()
	if _, err := b.c.SendOnce(t.Context(), b.o); err == nil {
		t.Fatal("no trial")
	}
	b.replies["/order/test"] = ""
	if err := b.c.Validate(t.Context(), b.o); err == nil {
		t.Fatal("test failed")
	}
	b.replies["/order/test"] = sellTrial
	if err := b.c.Validate(t.Context(), b.o); err == nil {
		t.Fatal("conflicting rates")
	}
	b.o.Side = venue.Sell
	b.replies["/order/test"] = buyTrial
	b.c.state.grant.AllowOrders = false
	if !b.c.PreflightOnly() || b.c.OrdersEnabled() {
		t.Fatal("read only")
	}
	b.approved()
	if _, err := b.c.SendOnce(t.Context(), b.o); err == nil {
		t.Fatal("unexpected send")
	}
}

func TestTestnetRecoveryIsReadOnly(t *testing.T) {
	b := testnetFixture(t)
	b.c.state.grant.ExpiresAt = b.at
	if e, err := b.c.Lookup(t.Context(), b.o.Key); err != nil || e.State != venue.Filled {
		t.Fatal("overdue lookup", err)
	}
	if strings.Join(b.calls, ";") != "GET /time;GET /account;GET /order" {
		t.Fatal(b.calls)
	}
	b.replies["/myTrades"] = "[]"
	if _, err := b.c.Fills(t.Context(), b.o.Key); err != venue.ErrUnknown {
		t.Fatal("incomplete details")
	}
	b.replies["/myTrades"] = ""
	if _, err := b.c.Fills(t.Context(), b.o.Key); err == nil {
		t.Fatal("unknown fills")
	}
	b.replies["/order"] = ""
	if _, err := b.c.Fills(t.Context(), b.o.Key); err == nil {
		t.Fatal("unknown order")
	}
	if _, err := b.c.Lookup(t.Context(), venue.Key{}); err != venue.ErrInvalid {
		t.Fatal("foreign key")
	}
	b.c.state.checked = time.Time{}
	b.replies["/account"] = "{}"
	if _, err := b.c.Lookup(t.Context(), b.o.Key); err != venue.ErrConflict {
		t.Fatal("foreign user")
	}
}

// cutBody breaks off in the middle of an answer that began well.
type cutBody struct{ http.RoundTripper }

func (c cutBody) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := c.RoundTripper.RoundTrip(r)
	if err == nil {
		res.Body = io.NopCloser(io.MultiReader(strings.NewReader("{"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	}
	return res, err
}

// A server in trouble may be asked for the balances again. Whoever is refused
// is not. An order never becomes less than unknown by either.
func TestTestnetCutShort(t *testing.T) {
	out, before := new(strings.Builder), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	defer slog.SetDefault(before)
	for status, want := range map[int]error{500: venue.ErrUnavailable, 502: venue.ErrUnavailable, 503: venue.ErrUnavailable, 504: venue.ErrUnavailable,
		400: venue.ErrUnknown, 401: venue.ErrUnknown, 403: venue.ErrUnknown, 499: venue.ErrUnknown} {
		b := testnetFixture(t)
		b.approved()
		sent := len(b.calls) + 1
		b.status = status
		if _, err := b.c.SendOnce(t.Context(), b.o); !errors.Is(err, venue.ErrUnknown) || errors.Is(err, venue.ErrUnavailable) || len(b.calls) != sent {
			t.Fatal("order", status, err)
		}
		if _, _, _, err := b.c.Snapshot(t.Context()); err != want {
			t.Fatal("balances", status, err)
		}
		// The status is the only trace of the cause. No query, key or answer is told.
		if told := strings.Count(out.String(), "path=/api/v3/order status="+strconv.Itoa(status)+"\n"); (told == 1) != (status >= 500) || strings.Contains(out.String(), "signature") {
			t.Fatal("log", status, out)
		}
		out.Reset()
	}
	b := testnetFixture(t)
	b.approved()
	b.c.state.transport = cutBody{b.c.state.transport}
	if _, err := b.c.SendOnce(t.Context(), b.o); !errors.Is(err, venue.ErrUnknown) || errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("order", err)
	}
	if _, _, _, err := b.c.Snapshot(t.Context()); err != venue.ErrUnavailable {
		t.Fatal("balances", err)
	}
}

type testnetFailure struct{}

func (testnetFailure) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("sensitive test URL")
}

func TestTestnetWireFailures(t *testing.T) {
	b := testnetFixture(t)
	b.approved()
	b.status = http.StatusFound
	if _, err := b.c.SendOnce(t.Context(), b.o); err != venue.ErrUnknown || len(b.calls) != 6 {
		t.Fatal("redirect or retry", b.calls)
	}
	if _, err := b.c.SendOnce(t.Context(), b.o); err == nil || len(b.calls) != 6 {
		t.Fatal("duplicate after lost acknowledgement")
	}
	b = testnetFixture(t)
	b.approved()
	b.replies["/order"] = strings.Replace(receiptTestnet, "BUY", "SELL", 1)
	if _, err := b.c.SendOnce(t.Context(), b.o); err != venue.ErrConflict {
		t.Fatal("bad acknowledgement")
	}
	b = testnetFixture(t)
	b.approved()
	b.c.state.transport = testnetFailure{}
	if _, err := b.c.SendOnce(t.Context(), b.o); err != venue.ErrUnavailable {
		t.Fatal("transport error exposed")
	}
	if _, err := b.c.SendOnce(t.Context(), b.o); err == nil {
		t.Fatal("second attempt")
	}
	b = testnetFixture(t)
	b.status = 429
	b.retry = []string{"5"}
	get := func(ctx context.Context, path string) error {
		return b.c.state.request(ctx, http.MethodGet, path, url.Values{}, nil)
	}
	if get(t.Context(), "/api/v3/time") != venue.ErrUnavailable || b.c.OrdersEnabled() {
		t.Fatal("throttle")
	}
	if get(t.Context(), "/api/v3/time") != venue.ErrUnavailable || len(b.calls) != 1 {
		t.Fatal("no cooldown")
	}
	b.at = b.at.Add(5 * time.Second)
	if !b.c.OrdersEnabled() {
		t.Fatal("timed block")
	}
	if get(t.Context(), "/bad\n") != venue.ErrInvalid {
		t.Fatal("bad URI")
	}
	b.status = 418
	b.retry = []string{"1", "2"}
	if get(t.Context(), "/api/v3/time") != venue.ErrUnavailable || len(b.calls) != 2 {
		t.Fatal("ambiguous throttle")
	}
	// Two times are none. The pause is ten minutes and ends by itself.
	b.at = b.at.Add(10*time.Minute - time.Millisecond)
	if b.c.OrdersEnabled() {
		t.Fatal("unblocked too early")
	}
	b.at = b.at.Add(time.Millisecond)
	if !b.c.OrdersEnabled() {
		t.Fatal("blocked for ever")
	}
}

func TestTestnetDeadlineAndConcurrency(t *testing.T) {
	b := testnetFixture(t)
	b.approved()
	b.c.state.mu.Lock()
	_, err := b.c.SendOnce(t.Context(), b.o)
	b.c.state.mu.Unlock()
	if err != venue.ErrUnavailable || len(b.calls) != 5 {
		t.Fatal("blocked behind outstanding read")
	}
	b.c.state.grant.ExpiresAt = b.at.Add(time.Millisecond)
	reads := 0
	b.c.state.now = func() time.Time {
		reads++
		if reads >= 4 {
			return b.at.Add(time.Millisecond)
		}
		return b.at
	}
	if _, err = b.c.SendOnce(t.Context(), b.o); err != venue.ErrUnavailable || len(b.calls) != 5 {
		t.Fatal("write past approval")
	}
	b = testnetFixture(t)
	b.approved()
	sent := make(chan error, 2)
	for range 2 {
		go func() { _, err := b.c.SendOnce(t.Context(), b.o); sent <- err }()
	}
	if first, second := <-sent, <-sent; (first == nil) == (second == nil) || len(b.calls) != 6 {
		t.Fatal("concurrent submission")
	}
}

func TestTestnetLimitsBeforeWire(t *testing.T) {
	for _, mut := range []func(*spotFixture){
		func(b *spotFixture) { b.c.state.limit = value("5.99") },
		func(b *spotFixture) { b.o.Key.Venue = "other" },
		func(b *spotFixture) { b.o.Key.Pair = "BTC/EUR" },
		func(b *spotFixture) { b.o.Key.ClientID = "foreign" },
		func(b *spotFixture) { b.o.Quantity = value("0.00001") }, // below minimum notional
		func(b *spotFixture) { b.o.Limit = value("60000.001") },
		func(b *spotFixture) { b.c.state.funds[1].Available = value("5") },
		func(b *spotFixture) { b.o.Side = venue.Sell; b.c.state.funds[0].Available = value("0.00009") },
		func(b *spotFixture) { b.c.state.grant.ExpiresAt = b.at },
	} {
		b := testnetFixture(t)
		b.snapshot()
		mut(b)
		if err := b.c.Validate(t.Context(), b.o); err != venue.ErrInvalid || len(b.calls) != 4 {
			t.Fatal("test order crossed scope", b.calls)
		}
	}
}

func TestGrantDeadline(t *testing.T) {
	b := testnetFixture(t)
	if b.c.OrderExpiryUS() != b.c.state.grant.ExpiresAt.UnixMicro() {
		t.Fatal("missing testnet deadline")
	}
	b.c.state.grant.AllowOrders = false
	if b.c.OrderExpiryUS() != 0 {
		t.Fatal("read-only grant admitted trading")
	}
	if b.c.ExpiresUS() != b.c.state.grant.ExpiresAt.UnixMicro() {
		t.Fatal("a read-only grant still has an end")
	}
}

// The rate is what this account pays, on the dearer side. 0.001 only bounds it.
// An exchange cap below the grant's wins.
func TestTestnetSnapshotTerms(t *testing.T) {
	for _, side := range [][2]string{{`"buyer":"0.0001","seller":"0.0001"`, `"buyer":"0.0001","seller":"0"`}, {`"buyer":"0.0001","seller":"0.0001"`, `"buyer":"0","seller":"0.0001"`}, {`"taker":"0.0009","buyer":"0.0001","seller":"0.0001"`, `"taker":"0.0005","buyer":"0","seller":"0.0001"`}} {
		b := testnetFixture(t)
		b.replies["/account/commission"] = strings.Replace(b.replies["/account/commission"], side[0], side[1], 1)
		if strings.Contains(side[1], "0.0005") {
			b.rate = "0.0006"
		}
		b.snapshot()
	}
	for exchange, want := range map[string]string{"8": "8", "9000": "10"} {
		b := testnetFixture(t)
		b.replies["/exchangeInfo"] = strings.Replace(b.replies["/exchangeInfo"], `"filterType":"MIN_NOTIONAL","minNotional":"5"`, `"filterType":"NOTIONAL","minNotional":"5","maxNotional":"`+exchange+`"`, 1)
		rules, _, _, err := b.c.Snapshot(t.Context())
		if err != nil || rules.MaxNotional != value(want) {
			t.Fatal("wrong cap on one order", exchange, rules.MaxNotional, err)
		}
	}
}

func TestTestnetZeroCommission(t *testing.T) {
	const discount = `"discount":{"enabledForAccount":true,"enabledForSymbol":true,"discountAsset":null,"discount":"0.00000000"}`
	const rate = `{"maker":"0.00000000","taker":"0.00000000"}`
	const schedule = `{"maker":"0","taker":"0","buyer":"0","seller":"0"}`
	const fees = `{"symbol":"BTCUSDT","standardCommission":` + schedule + `,"specialCommission":` + schedule + `,"taxCommission":` + schedule + `,` + discount + `}`
	const test = `{"standardCommissionForOrder":` + rate + `,"specialCommissionForOrder":` + rate + `,"taxCommissionForOrder":` + rate + `,` + discount + `}`
	newClient := func() *spotFixture {
		b := testnetFixture(t)
		b.replies["/account/commission"], b.replies["/order/test"] = fees, test
		b.rate = "0"
		return b
	}
	for _, side := range []venue.Side{venue.Buy, venue.Sell} {
		b := newClient()
		b.o.Side = side
		b.approved()
	}
	for _, change := range [][2]string{
		{`"discountAsset":null,`, ""}, {`"discountAsset":null`, `"discountAsset":""`},
		{`"discountAsset":null`, `"discountAsset":"BNB"`},
		{`"enabledForAccount":true`, `"enabledForAccount":false`},
		{`"enabledForSymbol":true,`, ""}, {`"discount":"0.00000000"`, `"discount":"0.1"`},
		{`"discount":"0.00000000"`, `"discount":""`},
		{`"maker":"0`, `"maker":"0.00001`}, {`"taker":"0`, `"taker":"0.00001`},
		{`"buyer":"0"`, `"buyer":"0.00001"`}, {`"seller":"0"`, `"seller":"0.00001"`},
		{`"taxCommission":` + schedule + ",", ""}, {`"specialCommissionForOrder":` + rate + ",", ""},
	} {
		b := newClient()
		if bad := strings.Replace(fees, change[0], change[1], 1); bad != fees {
			b.replies["/account/commission"] = bad
			if _, _, _, err := b.c.Snapshot(t.Context()); err == nil {
				t.Fatal("accepted account mismatch", change[0])
			}
		}
		if bad := strings.Replace(test, change[0], change[1], 1); bad != test {
			b := newClient()
			b.approved()
			b.replies["/order/test"] = bad
			if err := b.c.Validate(t.Context(), b.o); err == nil {
				t.Fatal("accepted order mismatch", change[0])
			}
			if _, err := b.c.SendOnce(t.Context(), b.o); err == nil {
				t.Fatal("reused stale approval")
			}
		}
	}
}

func TestTestnetSigningClock(t *testing.T) {
	t.Run("midpoint", func(t *testing.T) {
		b := testnetFixture(t)
		b.replies["/time"] = `{"serverTime":1797094799923}`
		b.c.state.transport = recorded(func(w http.ResponseWriter, req *http.Request) {
			b.handle(w, req)
			if req.URL.Path == "/api/v3/time" {
				b.at = b.at.Add(400 * time.Millisecond)
			}
		})
		b.approved()
	})
	// The fixture independently checks timestamp and recvWindow on every
	// signed request. A server correction never changes local deadlines.
	for _, skew := range []time.Duration{-5 * time.Second, -3600 * time.Millisecond, 5 * time.Second} {
		b := testnetFixture(t)
		b.at = b.at.Add(skew)
		b.approved()
		b.c.state.grant.ExpiresAt = b.at
		if _, err := b.c.SendOnce(t.Context(), b.o); err != venue.ErrUnavailable || len(b.calls) != 5 {
			t.Fatal("adjusted grant expiration", skew)
		}
	}
	for _, skew := range []time.Duration{-5001 * time.Millisecond, 5001 * time.Millisecond} {
		b := testnetFixture(t)
		b.at = b.at.Add(skew)
		if _, _, _, err := b.c.Snapshot(t.Context()); err != venue.ErrUnavailable || len(b.calls) != 1 {
			t.Fatal("unbounded clock correction", skew)
		}
	}
	for _, elapsed := range []time.Duration{-time.Millisecond, time.Second + time.Millisecond} {
		b := testnetFixture(t)
		b.c.state.transport = recorded(func(w http.ResponseWriter, req *http.Request) {
			b.handle(w, req)
			b.at = b.at.Add(elapsed)
		})
		if _, _, _, err := b.c.Snapshot(t.Context()); err != venue.ErrUnavailable || len(b.calls) != 1 {
			t.Fatal("unreliable time sample", elapsed)
		}
	}
}

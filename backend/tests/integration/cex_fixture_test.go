//go:build integration

package integration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Same deterministic matching engine for native and HTTP/WS tests. This
// fixture speaks only the exercised subset, with synthetic IDs and signatures.
// It is not an exchange certification or a testnet connectivity check.
type fixtureBridge struct {
	s        *simvenue.Simulator
	key      venue.Key
	feeAsset string
	fee      amount.Decimal
}

const exchangeOrderID int64 = 9007199254740993

func (b *fixtureBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/stream" {
		b.depth(w, r)
		return
	}
	if r.ParseForm() != nil || !b.signed(r.Header.Get("X-MBX-APIKEY"), r.Form) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	q := r.Form
	if r.URL.Path != "/api/v3/account" && q.Get("symbol") != "BTCUSDT" {
		w.WriteHeader(400)
		return
	}
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	var e venue.Evidence
	var err error
	switch r.Method + " " + r.URL.Path {
	case "POST /api/v3/order":
		qty, e1 := amount.ParsePositive(q.Get("quantity"), amount.MaxScale)
		price, e2 := amount.ParsePositive(q.Get("price"), amount.MaxScale)
		if e1 != nil || e2 != nil || q.Get("type") != "LIMIT" || q.Get("timeInForce") != "IOC" || q.Get("newClientOrderId") != b.key.ClientID {
			w.WriteHeader(400)
			return
		}
		e, err = b.s.SendOnce(ctx, venue.Order{Key: b.key, Side: venue.Side(q.Get("side")), Quantity: qty, Limit: price})
		if errors.Is(err, venue.ErrUnavailable) {
			// Exercise a real broken TCP response after the simulator accepted
			// the request. Do not synthesize a refusal or a second request.
			panic(http.ErrAbortHandler)
		}
	case "GET /api/v3/order", "DELETE /api/v3/order":
		if q.Get("origClientOrderId") != b.key.ClientID {
			w.WriteHeader(400)
			return
		}
		if r.Method == http.MethodGet {
			e, err = b.s.Lookup(ctx, b.key)
		} else {
			e, err = b.s.Cancel(ctx, b.key)
		}
	case "GET /api/v3/myTrades":
		if q.Get("orderId") != strconv.FormatInt(exchangeOrderID, 10) {
			w.WriteHeader(400)
			return
		}
		order, failure := b.s.Lookup(ctx, b.key)
		fills, query := b.s.Fills(ctx, b.key)
		if failure != nil || query != nil {
			w.WriteHeader(503)
			return
		}
		out := make([]map[string]any, 0, len(fills))
		for i, f := range fills {
			if b.feeAsset != "" && i == 0 {
				f.FeeAsset, f.Fee = b.feeAsset, b.fee
			}
			out = append(out, map[string]any{"symbol": "BTCUSDT", "id": i, "orderId": exchangeOrderID,
				"qty": f.Quantity.String(), "price": f.Price.String(), "time": f.At.UnixMilli(),
				"commission": f.Fee.String(), "commissionAsset": f.FeeAsset, "isBuyer": order.Order.Side == venue.Buy})
		}
		send(out)
		return
	case "GET /api/v3/account":
		balances, failure := b.s.Balances(ctx)
		if failure != nil {
			w.WriteHeader(503)
			return
		}
		var rows []map[string]string
		for _, item := range balances {
			if item.Asset == b.feeAsset && b.s.Stats().Writes > 0 {
				item.Available, _ = item.Available.Sub(b.fee)
			}
			rows = append(rows, map[string]string{"asset": item.Asset, "free": item.Available.String(), "locked": item.Frozen.String()})
		}
		send(map[string]any{"balances": rows})
		return
	default:
		w.WriteHeader(404)
		return
	}
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if e.State == venue.Unknown {
		w.WriteHeader(400)
		send(map[string]int{"code": -2013})
		return
	}
	status := string(e.State)
	switch e.State {
	case venue.Accepted:
		status = "NEW"
	case venue.Partial:
		status = "PARTIALLY_FILLED"
	}
	body := map[string]any{"symbol": "BTCUSDT", "orderId": exchangeOrderID, "clientOrderId": e.Order.Key.ClientID,
		"type": "LIMIT", "timeInForce": "IOC", "side": e.Order.Side, "price": e.Order.Limit.String(),
		"origQty": e.Order.Quantity.String(), "executedQty": e.Filled.String(), "status": status,
		"transactTime": e.At.UnixMilli(), "updateTime": e.At.UnixMilli()}
	if r.Method == http.MethodDelete {
		body["origClientOrderId"] = e.Order.Key.ClientID
		body["clientOrderId"] = "cancel-1"
	}
	send(body)
}

func (b *fixtureBridge) signed(account string, q url.Values) bool {
	sig, err := hex.DecodeString(q.Get("signature"))
	q.Del("signature")
	mac := hmac.New(sha256.New, []byte("local-only/"+b.key.Account))
	mac.Write([]byte(q.Encode()))
	return err == nil && account == b.key.Account && q.Get("recvWindow") == "5000" &&
		q.Get("timestamp") != "" && hmac.Equal(mac.Sum(nil), sig)
}

func (b *fixtureBridge) depth(w http.ResponseWriter, r *http.Request) {
	const stream = "btcusdt@depth5@100ms"
	book, err := b.s.Depth(r.Context(), b.key.Pair)
	if err != nil || r.URL.Query().Get("streams") != stream || r.Header.Get("X-MBX-APIKEY") != "" {
		w.WriteHeader(403)
		return
	}
	up := websocket.Upgrader{}
	socket, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = socket.Close() }()
	rows := func(levels []venue.Level) [][2]string {
		out := make([][2]string, 0, len(levels))
		for _, l := range levels {
			out = append(out, [2]string{l.Price.String(), l.Quantity.String()})
		}
		return out
	}
	_ = socket.WriteJSON(map[string]any{"stream": stream, "data": map[string]any{
		"lastUpdateId": book.Version, "bids": rows(book.Bids), "asks": rows(book.Asks)}})
}

type endpoint interface {
	venue.Sender
	venue.MarketData
	venue.OrderLookup
	venue.Canceler
	venue.AccountReader
}

type trial struct {
	api endpoint
	s   *simvenue.Simulator
	r   spot.Route
	o   venue.Order
}

func startTrial(t *testing.T, wire bool, mode simvenue.Mode, alias string, empty int) trial {
	t.Helper()
	cfg := simvenue.Fixture(33)
	cfg.Mode, cfg.EmptyLookups, cfg.Account = mode, empty, alias
	now := func() time.Time { return cfg.Start.Add(time.Second) }
	r := spot.Route{Rules: spot.Rules{Pair: cfg.Book.Pair,
		Price:       spot.Grid{Min: units(t, "0.01"), Max: units(t, "1000000"), Step: units(t, "0.01")},
		Quantity:    spot.Grid{Min: units(t, "0.0001"), Max: units(t, "10"), Step: units(t, "0.0001")},
		MinNotional: units(t, "10")}, Starts: cfg.Start, Ends: cfg.Start.Add(time.Hour), Now: now,
		MaxAge: 2 * time.Second, Enabled: true, AuthoritativeHistory: true}
	key := venue.Key{Venue: cfg.Venue, Account: alias, Pair: cfg.Book.Pair, ClientID: "H-1"}
	var api endpoint
	if wire {
		// An unapproved metadata change must fail before even starting the harness.
		raw := []byte(`{"exchangeFilters":[],"symbols":[{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT",
           "status":"TRADING","isSpotTradingAllowed":true,"orderTypes":["LIMIT","MARKET"],"filters":[
           {"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.01"},
           {"filterType":"LOT_SIZE","minQty":"0.00010000","maxQty":"10","stepSize":"0.0001"},
           {"filterType":"MIN_NOTIONAL","minNotional":"10"}]}]}`)
		published, err := cex.SymbolRules(raw, cfg.Book.Pair)
		if err != nil || published != r.Rules {
			t.Fatal("binance symbol specification", published, err)
		}
		r.Rules = published
		bridge := new(fixtureBridge)
		srv := httptest.NewUnstartedServer(bridge)
		t.Cleanup(srv.Close)
		c, err := cex.NewLoopback("http://"+srv.Listener.Addr().String(), "batch01", alias, r.Rules, now)
		requireOK(t, err)
		key = c.Key(key.ClientID)
		cfg.Venue, cfg.Account = key.Venue, key.Account
		bridge.key = key
		bridge.s, err = simvenue.New(cfg)
		requireOK(t, err)
		srv.Start()
		api = c
		r.Venue, r.Account = key.Venue, key.Account
		return trial{api, bridge.s, r, venue.Order{Key: key, Side: venue.Buy, Quantity: units(t, "0.1"), Limit: units(t, "70000")}}
	}
	s, err := simvenue.New(cfg)
	requireOK(t, err)
	r.Venue, r.Account = key.Venue, key.Account
	return trial{s, s, r, venue.Order{Key: key, Side: venue.Buy, Quantity: units(t, "0.1"), Limit: units(t, "70000")}}
}

// Real TCP probe for venue-wide throttling. Even the query budget must
// observe an IP-wide ban. Once it expires, query only the original order.
func TestLoopbackThrottle(t *testing.T) {
	var posts, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			posts.Add(1)
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(http.StatusTooManyRequests)
		case http.MethodGet:
			reads.Add(1)
			if r.URL.Query().Get("origClientOrderId") != "H-1" {
				t.Error("lost original identity")
			}
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]int{"code": -2013})
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	x := startTrial(t, false, simvenue.Match, "desk", 0)
	clock := x.r.Now()
	c, err := cex.NewLoopback(srv.URL, "batch01", "desk", x.r.Rules, func() time.Time { return clock })
	requireOK(t, err)
	o := x.o
	o.Key = c.Key("H-1")
	if got, err := c.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrUnavailable) || got.State != venue.Unknown {
		t.Fatal(got, err)
	}
	clock = clock.Add(4*time.Second - time.Millisecond)
	if _, err := c.Lookup(t.Context(), o.Key); !errors.Is(err, venue.ErrUnavailable) || reads.Load() != 0 {
		t.Fatal(err)
	}
	clock = clock.Add(time.Millisecond)
	if _, err := c.Lookup(t.Context(), o.Key); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	if posts.Load() != 1 || reads.Load() != 1 {
		t.Fatal("automatic replay after backoff")
	}
}

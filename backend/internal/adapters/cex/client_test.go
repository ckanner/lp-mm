package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var now = time.UnixMilli(1797094800123).UTC()

func value(s string) amount.Decimal {
	n, err := amount.Parse(s, amount.MaxScale)
	if err != nil {
		panic(err)
	}
	return n
}

func rules() spot.Rules {
	return spot.Rules{Pair: "BTC/USDT", Price: spot.Grid{Min: value("0.01"), Max: value("1000000"), Step: value("0.01")},
		Quantity: spot.Grid{Min: value("0.00001"), Max: value("100"), Step: value("0.00001")}, MinNotional: value("5")}
}

type recorded http.HandlerFunc

func (h recorded) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	h(w, req)
	return w.Result(), nil
}

func fixture(t *testing.T, h http.HandlerFunc) (*Client, venue.Order) {
	t.Helper()
	c, err := NewLoopback("http://127.0.0.1:7", "batch1", "desk", rules(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	c.transport = recorded(h)
	o := venue.Order{Key: c.Key("H-1"), Side: venue.Buy, Quantity: value("0.1"), Limit: value("70000")}
	return c, o
}

func TestIsolation(t *testing.T) {
	for _, addr := range []string{"", "http://localhost:80", "https://testnet.binance.vision", "https://api.binance.com",
		"http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://127.0.0.1:1/path",
		"http://user@127.0.0.1:9", "http://127.0.0.1:9?redirect=true", "http://127.0.0.1:9#extra"} {
		if _, err := NewLoopback(addr, "b", "a", rules(), time.Now); !errors.Is(err, venue.ErrInvalid) {
			t.Error(addr, err)
		}
	}
	const addr = "http://127.0.0.1:7"
	if _, err := NewLoopback(addr, "", "a", rules(), time.Now); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewLoopback(addr, "b", "a/b", rules(), time.Now); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewLoopback(addr, "b", "a", spot.Rules{Pair: "BTC/BTC"}, time.Now); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewLoopback(addr, "b", "a", rules(), nil); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	c, o := fixture(t, func(http.ResponseWriter, *http.Request) { t.Error("cross-batch request reached wire") })
	next, err := NewLoopback(c.base, "batch2", "desk", rules(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	next.transport = c.transport
	if _, err := next.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := next.Lookup(t.Context(), o.Key); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := next.Fills(t.Context(), o.Key); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := next.Cancel(t.Context(), o.Key); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if err := c.request(t.Context(), "bad method", orderPath, url.Values{}, nil); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	closed, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Lookup(closed, o.Key); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestNoRetryRedirectOrDisclosure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"redirect", 307, "", venue.ErrUnavailable}, {"timeout", 504, `{"code":-1007}`, venue.ErrUnavailable},
		{"ambiguous rejection", 400, `{"code":-2010,"msg":"do-not-log"}`, venue.ErrUnavailable},
		{"unparseable", 200, "do-not-log", venue.ErrUnavailable}, {"large", 200, strings.Repeat("a", maxBytes+1), venue.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			c, o := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "http://127.0.0.1:9/redirect")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			got, err := c.SendOnce(t.Context(), o)
			if hits.Load() != 1 || err != tc.want || got.State != venue.Unknown || got.Order != o || got.Reason != "" {
				t.Fatalf("unsafe outcome %+v %v, writes %d", got, err, hits.Load())
			}
		})
	}
}

func TestRateDeadline(t *testing.T) {
	var calls atomic.Int32
	c, o := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(429)
		case 2:
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":-2013}`)
		default:
			w.Header().Set("Retry-After", "bad")
			w.WriteHeader(418)
		}
	})
	clock := now
	c.now = func() time.Time { return clock }
	if _, err := c.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	c.throttle("1")
	clock = now.Add(4*time.Second - time.Millisecond)
	if _, err := c.Balances(t.Context()); !errors.Is(err, venue.ErrUnavailable) || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	clock = now.Add(4 * time.Second)
	if e, err := c.Lookup(t.Context(), o.Key); !errors.Is(err, venue.ErrUnknown) || e.State != venue.Unknown || calls.Load() != 2 {
		t.Fatal(e, err)
	}
	if _, err := c.Cancel(t.Context(), o.Key); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	clock = now.Add(48 * time.Hour)
	if _, err := c.Lookup(t.Context(), o.Key); !errors.Is(err, venue.ErrUnavailable) || calls.Load() != 3 {
		t.Fatal("ban lost", err)
	}
}

const receipt = `{"symbol":"BTCUSDT","orderId":9007199254740993,"clientOrderId":"H-1","price":"70000.00","origQty":"0.10","executedQty":"0.10","status":"FILLED","timeInForce":"IOC","type":"LIMIT","side":"BUY","updateTime":1797094800123,"transactTime":1797094800123}`
const trades = `[{"symbol":"BTCUSDT","orderId":9007199254740993,"id":0,"qty":"0.10","price":"69999.99","commission":"0.00001","commissionAsset":"BNB","time":1797094800123,"isBuyer":true}]`
const wallets = `{"balances":[{"asset":"BTC","free":"10","locked":"0.04"},{"asset":"USDT","free":"100000.00","locked":"200"}]}`

func parameters(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	payload := r.URL.RawQuery
	if r.Method == http.MethodPost {
		if payload != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Error("unsafe POST encoding")
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		payload = string(b)
	}
	data, sig, ok := strings.Cut(payload, "&signature=")
	mac := hmac.New(sha256.New, []byte("local-only/loopback/batch1/desk"))
	mac.Write([]byte(data))
	q, err := url.ParseQuery(data)
	if !ok || err != nil || r.Header.Get("X-MBX-APIKEY") != "loopback/batch1/desk" ||
		!hmac.Equal([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil)))) ||
		q.Get("timestamp") != "1797094800123" || q.Get("recvWindow") != "5000" {
		t.Error("bad isolated signing envelope")
	}
	return q
}

func TestWire(t *testing.T) {
	ctx := t.Context()
	var posts atomic.Int32
	c, o := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := parameters(t, r)
		if r.URL.Path != "/api/v3/account" && q.Get("symbol") != "BTCUSDT" {
			t.Error("wrong symbol")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v3/order":
			posts.Add(1)
			for k, v := range map[string]string{"newClientOrderId": "H-1", "type": "LIMIT", "side": "BUY", "timeInForce": "IOC", "newOrderRespType": "RESULT", "quantity": "0.1", "price": "70000"} {
				if q.Get(k) != v {
					t.Errorf("wrong %s", k)
				}
			}
			_, _ = io.WriteString(w, receipt)
		case "GET /api/v3/order":
			if q.Get("origClientOrderId") != "H-1" {
				t.Error("lookup changed ID")
			}
			_, _ = io.WriteString(w, receipt)
		case "DELETE /api/v3/order":
			if q.Get("origClientOrderId") != "H-1" {
				t.Error("cancel changed ID")
			}
			_, _ = io.WriteString(w, strings.NewReplacer(`"clientOrderId":"H-1"`, `"clientOrderId":"cancel-1","origClientOrderId":"H-1"`, "FILLED", "CANCELED", `"executedQty":"0.10"`, `"executedQty":"0.04"`).Replace(receipt))
		case "GET /api/v3/myTrades":
			if q.Get("orderId") != "9007199254740993" || q.Get("limit") != "1000" {
				t.Error("wrong history key")
			}
			_, _ = io.WriteString(w, trades)
		case "GET /api/v3/account":
			_, _ = io.WriteString(w, wallets)
		default:
			t.Errorf("unexpected action %s", r.Method)
			w.WriteHeader(400)
		}
	})
	e, err := c.SendOnce(ctx, o)
	if err != nil || e.Order != o || e.OrderID != "9007199254740993" || e.State != venue.Filled || !e.At.Equal(now) {
		t.Fatal(e, err)
	}
	fills, err := c.Fills(ctx, o.Key)
	if err != nil || len(fills) != 1 || fills[0].TradeID != "0" || fills[0].FeeAsset != "BNB" || fills[0].Fee != value("0.00001") || fills[0].Price != value("69999.99") {
		t.Fatal(fills, err)
	}
	b, err := c.Balances(ctx)
	if err != nil || len(b) != 2 || b[0].Frozen != value("0.04") || b[1].Available != value("100000") {
		t.Fatal(b, err)
	}
	cancel, err := c.Cancel(ctx, o.Key)
	if err != nil || cancel.State != venue.Canceled || cancel.Order != o || cancel.Filled != value("0.04") || posts.Load() != 1 {
		t.Fatal(cancel, err)
	}
}

func TestInvalidEvidence(t *testing.T) {
	for _, tc := range []struct {
		status, total string
		want          venue.State
	}{
		{"NEW", "0", venue.Accepted}, {"REJECTED", "0", venue.Rejected}, {"EXPIRED", "0.04", venue.Canceled},
		{"PARTIALLY_FILLED", "0.04", venue.Partial}, {"PENDING_CANCEL", "0", venue.Unknown}, {"FILLED", "0.06", venue.Unknown},
	} {
		body := strings.NewReplacer("FILLED", tc.status, `"executedQty":"0.10"`, fmt.Sprintf(`"executedQty":"%s"`, tc.total)).Replace(receipt)
		c, o := fixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		got, err := c.Lookup(t.Context(), o.Key)
		if (err != nil) != (tc.want == venue.Unknown) || got.State != tc.want {
			t.Fatal(got, err)
		}
	}
	for _, body := range []string{
		strings.Replace(receipt, "BTCUSDT", "ETHUSDT", 1), strings.Replace(receipt, "H-1", "other", 1),
		strings.Replace(receipt, `"70000.00"`, `70000.00`, 1), strings.Replace(receipt, `"70000.00"`, `"7e4"`, 1),
		strings.Replace(receipt, `"orderId":`, `"ORDERID":2,"orderId":`, 1),
		strings.Replace(receipt, "IOC", "GTC", 1),
	} {
		c, o := fixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if got, err := c.Lookup(t.Context(), o.Key); err == nil || got.State != venue.Unknown {
			t.Fatal(got, err)
		}
	}
	for _, body := range []string{"fail", "null", "[" + strings.Repeat("{},", 999) + "{}]",
		strings.Replace(trades, `"id":0,`, "", 1), strings.Replace(trades, "true", "false", 1), strings.Replace(trades, "69999.99", "70000.01", 1)} {
		c, o := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == orderPath {
				_, _ = io.WriteString(w, receipt)
				return
			}
			_, _ = io.WriteString(w, body)
		})
		if _, err := c.Fills(t.Context(), o.Key); err == nil {
			t.Fatal("unverified history accepted")
		}
	}
	for _, body := range []string{"{}", strings.Replace(wallets, "USDT", "BTC", 1), strings.Replace(wallets, "0.04", "-1", 1)} {
		c, _ := fixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if _, err := c.Balances(t.Context()); err == nil {
			t.Error("bad balances")
		}
	}
}

func TestIncorrectReceipt(t *testing.T) {
	c, o := fixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, receipt) })
	o.Limit = value("70000.01")
	if x, err := c.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrConflict) || x.State != venue.Unknown {
		t.Fatal(x, err)
	}
}

func TestAmbiguousReplyKeys(t *testing.T) {
	for _, raw := range []string{
		`{"status":"FILLED","\u017Ftatus":"REJECTED"}`,
		`{"order":{"status":"FILLED","STATUS":"REJECTED"}}`,
		`{"order":{"id":7,"\u0069d":8}}`,
	} {
		var reply struct {
			Status string
			Order  struct {
				Status string
				ID     int
			}
		}
		if decode([]byte(raw), &reply, false) {
			t.Fatal("ambiguous field accepted")
		}
	}
}

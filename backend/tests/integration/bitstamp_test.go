//go:build integration

package integration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var stampProtocol = replayProtocol{create: func(cfg cex.ReplayAccount) (replayEndpoint, error) { return cex.NewBitstampLoopback(cfg) }, serve: (*localExchange).stamp}

func TestBitstampContract(t *testing.T)      { spotCases(t, stampProtocol.trial, directRefusal) }
func TestBitstampPairScope(t *testing.T)     { stampProtocol.pairScopes(t) }
func TestBitstampOriginalOrder(t *testing.T) { stampProtocol.restart(t) }

func (x *localExchange) stamp(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base, quote, _ := strings.Cut(strings.ToLower(x.key.Pair), "/")
	symbol := base + quote
	if r.Method == http.MethodGet && r.URL.Path == "/api/v2/order_book/"+symbol+"/" && r.Header.Get("X-Auth") == "" {
		b, err := x.sim.Depth(ctx, x.key.Pair)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		rows := func(ls []venue.Level) [][2]string {
			var out [][2]string
			for _, l := range ls {
				out = append(out, [2]string{l.Price.String(), l.Quantity.String()})
			}
			return out
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"microtimestamp": strconv.FormatInt(b.At.UnixMicro(), 10), "bids": rows(b.Bids), "asks": rows(b.Asks)})
		return
	}
	body, err := io.ReadAll(r.Body)
	key, nonce, ts, typ := r.Header.Get("X-Auth"), r.Header.Get("X-Auth-Nonce"), r.Header.Get("X-Auth-Timestamp"), r.Header.Get("Content-Type")
	x.mu.Lock()
	used := x.nonces[nonce]
	x.nonces[nonce] = true
	x.mu.Unlock()
	mac := func(raw string) []byte {
		h := hmac.New(sha256.New, []byte("bitstamp-loopback/"+x.key.Account))
		h.Write([]byte(raw))
		return h.Sum(nil)
	}
	sig, decodeErr := hex.DecodeString(r.Header.Get("X-Auth-Signature"))
	signed := mac(key + r.Method + r.Host + r.URL.Path + r.URL.RawQuery + typ + nonce + ts + "v2" + string(body))
	if err != nil || r.Method != "POST" || key != "BITSTAMP "+x.key.Account || r.Header.Get("X-Auth-Version") != "v2" ||
		len(nonce) != 36 || used || strings.ToLower(nonce) != nonce || len(ts) != 13 || decodeErr != nil || !hmac.Equal(signed, sig) {
		w.WriteHeader(403)
		return
	}
	write := func(status int, data any) {
		raw, _ := json.Marshal(data)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Server-Auth-Signature", hex.EncodeToString(mac(nonce+ts+"application/json"+string(raw))))
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	}
	const timeLayout = "2006-01-02 15:04:05.000000"
	side := func(s venue.Side) string {
		if s == venue.Sell {
			return "1"
		}
		return "0"
	}
	switch r.URL.Path {
	case "/api/v2/account_balances/":
		if len(body) != 0 || typ != "" {
			w.WriteHeader(400)
			return
		}
		balances, err := x.charged(ctx)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		var data []map[string]string
		for _, a := range balances {
			total, _ := a.Available.Add(a.Frozen)
			data = append(data, map[string]string{"currency": strings.ToLower(a.Asset), "total": total.String(), "available": a.Available.String(), "reserved": a.Frozen.String()})
		}
		write(200, data)
	case "/api/v2/buy/" + symbol + "/", "/api/v2/sell/" + symbol + "/":
		q, err := url.ParseQuery(string(body))
		if err != nil || typ != "application/x-www-form-urlencoded" || len(q) != 4 || q.Get("client_order_id") != x.key.ClientID || q.Get("ioc_order") != "true" {
			w.WriteHeader(400)
			return
		}
		e := x.write(r, strings.ToUpper(strings.Split(r.URL.Path, "/")[3]), q.Get("amount"), q.Get("price"))
		if e.State == venue.Rejected {
			write(400, map[string]string{"status": "error", "response_code": "400.009"})
			return
		}
		write(200, map[string]string{"id": strconv.FormatInt(exchangeOrderID, 10), "client_order_id": x.key.ClientID, "market": x.key.Pair, "type": side(e.Order.Side), "subtype": "LIMIT",
			"datetime": e.At.Format(timeLayout), "amount": e.Order.Quantity.String(), "price": e.Order.Limit.String()})
	case "/api/v2/order_status/":
		var q map[string]string
		if typ != "application/json" || json.Unmarshal(body, &q) != nil || len(q) != 1 || q["client_order_id"] != x.key.ClientID {
			w.WriteHeader(400)
			return
		}
		e, err := x.sim.Lookup(ctx, x.key)
		if err != nil || e.State == venue.Unknown || e.State == venue.Rejected {
			write(400, map[string]string{"status": "error", "reason": "Order not found."})
			return
		}
		trades, err := x.sim.Fills(ctx, x.key)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		parts := make([]map[string]any, 0, len(trades))
		for i, f := range trades {
			cash, _ := f.Quantity.Mul(f.Price)
			parts = append(parts, map[string]any{"tid": exchangeOrderID + int64(i), "type": json.Number(side(e.Order.Side)), "price": f.Price.String(), "fee": x.commission(i).String(), "datetime": f.At.Format(timeLayout), base: f.Quantity.String(), quote: cash.String()})
		}
		left, _ := e.Order.Quantity.Sub(e.Filled)
		status := map[venue.State]string{venue.Filled: "Finished", venue.Canceled: "Canceled", venue.Partial: "Open", venue.Accepted: "Open"}
		write(200, map[string]any{"id": exchangeOrderID, "type": side(e.Order.Side), "subtype": "LIMIT", "datetime": e.At.Format(timeLayout),
			"market": x.key.Pair, "status": status[e.State], "client_order_id": x.key.ClientID, "amount_remaining": left.String(), "transactions": parts})
	case "/api/v2/cancel_order/":
		q, err := url.ParseQuery(string(body))
		if err != nil || typ != "application/x-www-form-urlencoded" || q.Get("client_order_id") != x.key.ClientID {
			w.WriteHeader(400)
			return
		}
		_, err = x.sim.Cancel(ctx, x.key)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		write(200, map[string]any{"id": exchangeOrderID, "market": x.key.Pair, "status": "Canceled"})
	default:
		w.WriteHeader(404)
	}
}

//go:build integration

package integration

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const remoteKrakenOrder = "OABC12-ABC12-ABC123"

func remoteKrakenTrade(i int) string { return fmt.Sprintf("TABC12-ABC12-%06d", i) }
func krakenProtocol() replayProtocol {
	// Keep the nonce authority across complete adapter replacements.
	sequence := cex.NewKrakenSequence(0)
	stub := krakenServer{cuts: make(map[*localExchange]venue.Evidence), high: make(map[string]uint64)}
	return replayProtocol{create: func(cfg cex.ReplayAccount) (replayEndpoint, error) { return cex.NewKrakenLoopback(cfg, sequence) }, serve: stub.serve}
}
func TestKrakenContract(t *testing.T)      { spotCases(t, krakenProtocol().trial, directRefusal) }
func TestKrakenOriginalOrder(t *testing.T) { krakenProtocol().restart(t) }
func TestKrakenPairScope(t *testing.T)     { krakenProtocol().pairScopes(t) }

type krakenServer struct {
	mu   sync.Mutex
	cuts map[*localExchange]venue.Evidence
	high map[string]uint64
}

func krakenEpoch(at time.Time) json.Number {
	return json.Number(fmt.Sprintf("%d.%06d", at.Unix(), at.Nanosecond()/1000))
}
func (s *krakenServer) serve(x *localExchange, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	symbol, asset := "XBTUSDT", "XXBT"
	if x.key.Pair == "ETH/USDT" {
		symbol, asset = "ETHUSDT", "XETH"
	}
	result := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"error": []string{}, "result": v}) }
	if r.Method == http.MethodGet && r.URL.Path == "/0/public/Depth" && r.URL.Query().Get("pair") == symbol && r.URL.Query().Get("count") == "5" && r.Header.Get("API-Key") == "" {
		book, err := x.sim.Depth(ctx, x.key.Pair)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		rows := func(ls []venue.Level) [][3]any {
			var out [][3]any
			for _, l := range ls {
				out = append(out, [3]any{l.Price.String(), l.Quantity.String(), book.At.Unix()})
			}
			return out
		}
		result(map[string]any{symbol: map[string]any{"bids": rows(book.Bids), "asks": rows(book.Asks)}})
		return
	}
	body, e1 := io.ReadAll(r.Body)
	q, e2 := url.ParseQuery(string(body))
	sig, e3 := base64.StdEncoding.DecodeString(r.Header.Get("API-Sign"))
	nonce, e4 := strconv.ParseUint(q.Get("nonce"), 10, 64)
	digest := sha256.Sum256(append([]byte(q.Get("nonce")), body...))
	mac := hmac.New(sha512.New, []byte("kraken-loopback/"+x.key.Account))
	mac.Write(append([]byte(r.URL.Path), digest[:]...))
	s.mu.Lock()
	defer s.mu.Unlock()
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || r.Method != http.MethodPost || r.Header.Get("API-Key") != x.key.Account ||
		r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || !hmac.Equal(mac.Sum(nil), sig) || nonce <= s.high[x.key.Account] {
		w.WriteHeader(403)
		return
	}
	s.high[x.key.Account] = nonce
	wire := sha256.Sum256([]byte(strings.Join([]string{x.key.Account, symbol, x.key.ClientID}, "\x00")))
	client := hex.EncodeToString(wire[:16])
	if r.URL.Path != "/0/private/BalanceEx" && r.URL.Path != "/0/private/QueryTrades" && q.Get("cl_ord_id") != client {
		w.WriteHeader(400)
		return
	}
	switch r.URL.Path {
	case "/0/private/BalanceEx":
		balances, err := x.charged(ctx)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		out := make(map[string]any)
		for _, b := range balances {
			a := b.Asset
			if a != "USDT" {
				a = asset
			}
			total, _ := b.Available.Add(b.Frozen)
			out[a] = map[string]any{"balance": json.Number(total.String()), "hold_trade": json.Number(b.Frozen.String())}
		}
		result(out)
	case "/0/private/AddOrder":
		if len(q) != 9 || q.Get("pair") != symbol || q.Get("ordertype") != "limit" || q.Get("timeinforce") != "IOC" || q.Get("oflags") != "fciq" {
			w.WriteHeader(400)
			return
		}
		e := x.write(r, strings.ToUpper(q.Get("type")), q.Get("volume"), q.Get("price"))
		if e.State == venue.Rejected {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": []string{"EOrder:Insufficient funds"}})
			return
		}
		result(map[string]any{"txid": []string{remoteKrakenOrder}})
	case "/0/private/OpenOrders", "/0/private/ClosedOrders":
		if q.Get("trades") != "true" || q.Get("with_cursor") != "true" || q.Get("consolidate_taker") != "false" || q.Has("txid") {
			w.WriteHeader(400)
			return
		}
		// Hide a missing venue result across the two halves of one lookup.
		live := r.URL.Path == "/0/private/OpenOrders"
		group := "closed"
		if live {
			group = "open"
			e, err := x.sim.Lookup(ctx, x.key)
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			s.cuts[x] = e
		}
		e := s.cuts[x]
		if e.State == venue.Unknown || e.State == venue.Rejected || live == e.State.Terminal() {
			result(map[string]any{group: map[string]any{}})
			return
		}
		fills, err := x.sim.Fills(ctx, x.key)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		var total amount.Decimal
		ids := make([]string, 0, len(fills))
		for i, f := range fills {
			value, _ := f.Price.Mul(f.Quantity)
			total, _ = total.Add(value)
			ids = append(ids, remoteKrakenTrade(i))
		}
		status := map[venue.State]string{venue.Filled: "closed", venue.Partial: "open", venue.Canceled: "canceled", venue.Accepted: "open"}
		entry := map[string]any{"status": status[e.State], "cl_ord_id": client, "opentm": krakenEpoch(e.At.Add(-time.Second)), "vol": e.Order.Quantity.String(), "vol_exec": e.Filled.String(),
			"cost": total.String(), "fee": x.quoteFee.String(), "oflags": "fciq", "trades": ids,
			"descr": map[string]any{"pair": symbol, "type": strings.ToLower(string(e.Order.Side)), "ordertype": "limit", "price": e.Order.Limit.String(), "leverage": "none"}}
		if !live {
			entry["closetm"] = krakenEpoch(e.At)
		}
		result(map[string]any{group: map[string]any{remoteKrakenOrder: entry}})
	case "/0/private/QueryTrades":
		trades, err := x.sim.Fills(ctx, x.key)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		if q.Get("trades") != "false" || q.Get("txid") == "" || len(strings.Split(q.Get("txid"), ",")) > 20 {
			w.WriteHeader(400)
			return
		}
		selected := make(map[string]bool)
		for _, id := range strings.Split(q.Get("txid"), ",") {
			selected[id] = true
		}
		out := make(map[string]any)
		for i, f := range trades {
			id := remoteKrakenTrade(i)
			if !selected[id] {
				continue
			}
			cost, _ := f.Quantity.Mul(f.Price)
			out[id] = map[string]any{"ordertxid": remoteKrakenOrder, "pair": symbol, "type": strings.ToLower(string(s.cuts[x].Order.Side)),
				"ordertype": "limit", "time": krakenEpoch(f.At), "vol": f.Quantity.String(), "price": f.Price.String(), "cost": cost.String(), "fee": x.commission(i).String(), "margin": "0", "trade_id": exchangeOrderID + int64(i)}
		}
		result(out)
	case "/0/private/CancelOrder":
		if _, err := x.sim.Cancel(ctx, x.key); err != nil {
			panic(http.ErrAbortHandler)
		}
		result(map[string]any{"count": 1})
	default:
		w.WriteHeader(404)
	}
}

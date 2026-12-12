package cex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const krakenID = "OABC12-ABC12-ABC123"
const krakenTradeID = "TABC12-ABC12-ABC123"
const krakenEmpty = `{"error":[],"result":{"open":{}}}`
const krakenAck = `{"error":[],"result":{"txid":["OABC12-ABC12-ABC123"]}}`
const krakenBook = `{"error":[],"result":{"XBTUSDT":{"bids":[["69999","1",1700000000]],"asks":[["70000","2",1700000000]]}}}`
const krakenCash = `{"error":[],"result":{"XXBT":{"balance":1.00000001,"hold_trade":0.00000001,"credit":"0","credit_used":0},"USDT":{"balance":"100","hold_trade":"1"},"USDT.F":{"balance":"30","hold_trade":"0"}}}`
const krakenComplete = `{"error":[],"result":{"closed":{"OABC12-ABC12-ABC123":{"cl_ord_id":"CLIENT","descr":{"pair":"XBTUSDT","type":"buy","ordertype":"limit","price":"70000","leverage":"none"},"opentm":1700000000.1,"closetm":1700000001.123456,
"status":"closed","vol":"0.1","vol_exec":"0.1","cost":"7000","fee":"0","oflags":"fciq","trades":["TABC12-ABC12-ABC123"]}}}}`
const krakenTransaction = `{"error":[],"result":{"TABC12-ABC12-ABC123":{"ordertxid":"OABC12-ABC12-ABC123","pair":"XBTUSDT","type":"buy","ordertype":"limit","price":"70000","vol":"0.1","cost":"7000","fee":"0","time":1700000001.123456,"margin":"0","trade_id":9007199254740993}}}`

func krakenStub(t *testing.T, replies ...string) (*Kraken, venue.Order) {
	t.Helper()
	k, err := NewKrakenLoopback(accountConfig(), NewKrakenSequence(0))
	if err != nil {
		t.Fatal(err)
	}
	k.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		if len(replies) == 0 {
			t.Fatal("unexpected call", r.URL.Path)
		}
		reply := replies[0]
		replies = replies[1:]
		_, _ = io.WriteString(w, strings.ReplaceAll(reply, "CLIENT", k.wireID("H-1")))
	})
	o, err := k.original(t.Context(), k.Key("H-1"))
	if err != nil {
		t.Fatal(err)
	}
	return k, o
}
func TestKrakenSequence(t *testing.T) {
	ctx := t.Context()
	cfg := accountConfig()
	k, o := krakenStub(t)
	if _, err := NewKrakenLoopback(cfg, nil); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	cfg.Rules.Pair = "ETH/USDT"
	alt, err := NewKrakenLoopback(cfg, k.seq)
	if err != nil || alt.wireID(o.Key.ClientID) == k.wireID(o.Key.ClientID) || alt.symbol != "ETHUSDT" {
		t.Fatal(alt, err)
	}
	cfg.Rules.Pair = "UNKNOWN/USDT"
	if _, err = NewKrakenLoopback(cfg, k.seq); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	k.seq.gate <- struct{}{}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = k.Balances(canceled); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	<-k.seq.gate
	var mu sync.Mutex
	var last uint64
	var calls int
	k.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		q, _ := url.ParseQuery(string(data))
		current, err := strconv.ParseUint(q.Get("nonce"), 10, 64)
		mu.Lock()
		defer mu.Unlock()
		if err != nil || current <= last {
			t.Error("nonce regressed", current, last)
		}
		last = current
		calls++
		_, _ = io.WriteString(w, krakenCash)
	})
	var jobs sync.WaitGroup
	for range 32 {
		jobs.Go(func() {
			if _, err := k.Balances(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	jobs.Wait()
	if calls != 32 || last != uint64(now.UnixMilli())+31 {
		t.Fatal(calls, last)
	}
	k.seq.last = math.MaxUint64
	if _, err = k.Balances(ctx); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}
func TestKrakenAdmissionAndErrors(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		response string
		state    venue.State
		reason   string
	}{
		{krakenAck, venue.Accepted, ""},
		{`{"error":["EOrder:Insufficient funds"]}`, venue.Rejected, "INSUFFICIENT_FUNDS"},
		{`{"error":["EOrder:Cost minimum not met"]}`, venue.Rejected, "MIN_NOTIONAL"},
		{`{"error":["EOrder:Insufficient funds"],"result":{}}`, venue.Unknown, ""},
		{`{"error":["EOrder:Insufficient funds","EOrder:Unknown order"]}`, venue.Unknown, ""},
		{`{"error":["EOrder:Insufficient funds"],"filled":"0.1"}`, venue.Unknown, ""},
		{`{"error":["EAPI:Invalid nonce"]}`, venue.Unknown, ""},
		{`{"error":["EAPI:Rate limit exceeded"]}`, venue.Unknown, ""},
		{`{"error":[],"result":{"txid":["X"]}}`, venue.Unknown, ""},
		{`{"result":{}}`, venue.Unknown, ""},
	} {
		k, o := krakenStub(t, tc.response)
		e, err := k.SendOnce(ctx, o)
		if (err != nil) != (tc.state == venue.Unknown) || e.State != tc.state || e.Reason != tc.reason || e.Order != o || (e.Proof() != "") != (tc.state == venue.Rejected) {
			t.Fatal(tc, e, err)
		}
		if tc.state == venue.Accepted && (e.OrderID != krakenID || e.Filled.Sign() != 0) {
			t.Fatal(e)
		}
	}
	k, o := krakenStub(t, `{"error":["EOrder:Rate limit exceeded"]}`, krakenCash)
	if _, err := k.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := k.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if b, err := k.Balances(ctx); err != nil || len(b) != 2 {
		t.Fatal(b, err)
	}
	k.RetireBatch()
	if _, err := k.Balances(ctx); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	cfg := accountConfig()
	cfg.Enabled = false
	k, err := NewKrakenLoopback(cfg, NewKrakenSequence(1))
	if err != nil {
		t.Fatal(err)
	}
	k.transport = recorded(func(_ http.ResponseWriter, _ *http.Request) { t.Fatal("disabled wire call") })
	if _, err = k.SendOnce(ctx, o); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = k.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}
func TestKrakenPublicAndBalances(t *testing.T) {
	ctx := t.Context()
	k, o := krakenStub(t, krakenBook, "{}", strings.Replace(krakenBook, "1700000000", "1900000000", 1), krakenCash,
		strings.Replace(krakenCash, `"credit":"0"`, `"credit":"100"`, 1), strings.Replace(krakenCash, `"balance":"100"`, `"balance":"0"`, 1))
	if b, err := k.Depth(ctx, o.Key.Pair); err != nil || b.At != now || b.Asks[0].Price.String() != "70000" {
		t.Fatal(b, err)
	}
	for range 2 {
		if _, err := k.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnknown) {
			t.Fatal(err)
		}
	}
	balances, err := k.Balances(ctx)
	if err != nil || len(balances) != 2 || balances[0].Asset != "BTC" || balances[0].Available.String() != "1" || balances[1].Available.String() != "99" {
		t.Fatal(balances, err)
	}
	for _, want := range []error{venue.ErrUnknown, venue.ErrConflict} {
		if _, err := k.Balances(ctx); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	k.RetireBatch()
	if _, err := k.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}
func TestKrakenAuthoritativeHistory(t *testing.T) {
	ctx := t.Context()
	k, o := krakenStub(t, krakenEmpty, krakenComplete, krakenTransaction)
	fills, err := k.Fills(ctx, o.Key)
	if err != nil || len(fills) != 1 || fills[0].OrderID != krakenID || fills[0].TradeID != krakenTradeID || fills[0].At.UnixMicro() != 1700000001123456 {
		t.Fatal(fills, err)
	}
	for _, tc := range [][2]string{
		{"CLIENT", "another"}, {"XBTUSDT", "ETHUSDT"}, {`"none"`, `"3"`}, {"fciq", "fcib"}, {"1700000000.1", "0"},
		{"1700000001.123456", "1600000001.123456"}, {"1700000001.123456", "1900000001.123456"},
		{`"status":"closed"`, `"status":"open"`}, {`"vol_exec":"0.1"`, `"vol_exec":"0.02"`},
		{`"closed":{`, `"cursor":{"next":"more"},"closed":{`},
		{krakenTradeID, krakenTradeID + `","` + krakenTradeID}, {krakenTradeID, "invalid"},
		{`"cost":"7000"`, `"cost":"7001"`},
	} {
		k, o := krakenStub(t, krakenEmpty, strings.Replace(krakenComplete, tc[0], tc[1], 1), krakenTransaction)
		if f, err := k.Fills(ctx, o.Key); err == nil || len(f) != 0 {
			t.Fatal(tc, f, err)
		}
	}
	for _, bad := range []string{
		`{"error":["EAPI:Invalid nonce"]}`, `{"error":[],"result":{}}`, strings.Replace(krakenTransaction, "OABC12", "OABC11", 1),
		strings.Replace(krakenTransaction, "1700000001.123456", "1700000001.123457", 1),
		strings.Replace(krakenTransaction, "1700000001.123456", "1700000000.09", 1),
		strings.Replace(krakenTransaction, `"margin":"0"`, `"margin":"1"`, 1),
		strings.Replace(krakenTransaction, `"cost":"7000"`, `"cost":"1"`, 1),
	} {
		k, o := krakenStub(t, krakenEmpty, krakenComplete, bad)
		if f, err := k.Fills(ctx, o.Key); err == nil || len(f) != 0 {
			t.Fatal(f, err)
		}
	}
	fee := func(s string) string { return strings.Replace(s, `"fee":"0"`, `"fee":"7"`, 1) }
	k, o = krakenStub(t, krakenEmpty, fee(krakenComplete), fee(krakenTransaction), krakenEmpty, fee(krakenComplete), fee(krakenTransaction))
	if _, err = k.Fills(ctx, o.Key); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	k.cfg.FeeAsset = "USDT"
	if f, err := k.Fills(ctx, o.Key); err != nil || f[0].Fee.String() != "7" || f[0].FeeAsset != "USDT" {
		t.Fatal(f, err)
	}
	for _, replies := range [][]string{{"{}"}, {krakenEmpty, "{}"}, {krakenEmpty, `{"error":[],"result":{"closed":{}}}`}, {strings.Replace(krakenComplete, `"closed"`, `"open"`, 1), krakenComplete}} {
		k, o = krakenStub(t, replies...)
		if _, err = k.Lookup(ctx, o.Key); err == nil {
			t.Fatal(replies)
		}
	}
	if _, err = k.Lookup(ctx, venue.Key{}); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	for _, raw := range []json.Number{"1.0000001", "9999999999999999999", "-1", "1e6"} {
		if !krakenTime(raw).IsZero() {
			t.Fatal(raw)
		}
	}
}
func TestKrakenCancel(t *testing.T) {
	ctx := t.Context()
	open := strings.ReplaceAll(krakenComplete, `"closed"`, `"open"`)
	open = strings.Replace(open, `"vol_exec":"0.1"`, `"vol_exec":"0.04"`, 1)
	const closed = `{"error":[],"result":{"closed":{}}}`
	const one = `{"error":[],"result":{"count":1}}`
	end := strings.Replace(strings.Replace(open, `"open":{`, `"closed":{`, 1), `"status":"open"`, `"status":"expired"`, 1)
	for _, tc := range []struct {
		result, final string
		ok            bool
	}{
		{one, end, true}, {one, closed, false}, {`{"error":[],"result":{"count":0}}`, closed, false}, {"{}", closed, false},
	} {
		k, o := krakenStub(t, open, closed, tc.result, krakenEmpty, tc.final)
		e, err := k.Cancel(ctx, o.Key)
		if (err == nil) != tc.ok || tc.ok && (e.State != venue.Canceled || e.Filled.String() != "0.04") {
			t.Fatal(e, err)
		}
	}
	k, o := krakenStub(t, krakenEmpty, krakenComplete)
	if e, err := k.Cancel(ctx, o.Key); err != nil || e.State != venue.Filled {
		t.Fatal(e, err)
	}
}
func TestKrakenTradePages(t *testing.T) {
	k, o := krakenStub(t)
	o.Quantity = value("2.1")
	k.cfg.Original = func(context.Context, venue.Key) (venue.Order, error) { return o, nil }
	var ids []string
	for i := range 21 {
		ids = append(ids, fmt.Sprintf("TABC12-ABC12-%06d", i))
	}
	batches := 0
	k.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/0/private/OpenOrders":
			_, _ = io.WriteString(w, krakenEmpty)
		case "/0/private/ClosedOrders":
			s := strings.NewReplacer("CLIENT", k.wireID(o.Key.ClientID), krakenTradeID, strings.Join(ids, `","`), `"0.1"`, `"2.1"`, `"7000"`, `"147000"`).Replace(krakenComplete)
			_, _ = io.WriteString(w, s)
		case "/0/private/QueryTrades":
			raw, _ := io.ReadAll(r.Body)
			q, _ := url.ParseQuery(string(raw))
			batch := strings.Split(q.Get("txid"), ",")
			if len(batch) > 20 {
				t.Error("trade page exceeds endpoint limit")
			}
			batches++
			var rows []string
			for _, id := range batch {
				item := strings.TrimSuffix(strings.TrimPrefix(krakenTransaction, `{"error":[],"result":{`), "}}")
				rows = append(rows, strings.Replace(item, krakenTradeID, id, 1))
			}
			_, _ = fmt.Fprintf(w, `{"error":[],"result":{%s}}`, strings.Join(rows, ","))
		}
	})
	fills, err := k.Fills(t.Context(), o.Key)
	if err != nil || len(fills) != 21 || fills[20].TradeID != ids[20] || batches != 2 {
		t.Fatal(err, len(fills), batches)
	}
}

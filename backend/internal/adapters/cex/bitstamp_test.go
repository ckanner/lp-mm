package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func accountConfig() ReplayAccount {
	return ReplayAccount{Origin: "http://127.0.0.1:7", Batch: "A", Alias: "desk", Enabled: true, Rules: rules(), Now: func() time.Time { return now },
		Original: func(_ context.Context, k venue.Key) (venue.Order, error) {
			return venue.Order{Key: k, Side: venue.Buy, Limit: value("70000"), Quantity: value("0.1")}, nil
		}}
}

type stampReply struct {
	code int
	data string
}

func stampClient(t *testing.T, replies ...stampReply) (*Bitstamp, venue.Order) {
	t.Helper()
	b, err := NewBitstampLoopback(accountConfig())
	if err != nil {
		t.Fatal(err)
	}
	b.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		if len(replies) == 0 {
			t.Fatal("unexpected wire call")
		}
		reply := replies[0]
		replies = replies[1:]
		if reply.code != 0 {
			w.Header().Set("Content-Type", "application/json")
			m := hmac.New(sha256.New, []byte("bitstamp-loopback/"+b.account))
			m.Write([]byte(r.Header.Get("X-Auth-Nonce") + r.Header.Get("X-Auth-Timestamp") + "application/json" + reply.data))
			w.Header().Set("X-Server-Auth-Signature", hex.EncodeToString(m.Sum(nil)))
			if reply.code < 0 {
				w.Header().Set("X-Server-Auth-Signature", strings.Repeat("0", 64))
				reply.code = -reply.code
			}
			w.WriteHeader(reply.code)
		}
		_, _ = io.WriteString(w, reply.data)
	})
	o, err := b.original(t.Context(), b.Key("A"))
	if err != nil {
		t.Fatal(err)
	}
	return b, o
}
func TestOtherAccountIsolation(t *testing.T) {
	ctx := t.Context()
	for _, change := range []func(*ReplayAccount){
		func(a *ReplayAccount) { a.Origin = "https://api.invalid" },
		func(a *ReplayAccount) { a.Origin = "http://127.0.0.1:123456" },
		func(a *ReplayAccount) { a.Origin = "http://127.0.0.1:65536" },
		func(a *ReplayAccount) { a.Origin = "http://127.0.0.1:7@other" },
		func(a *ReplayAccount) { a.FeeAsset = "BNB" },
		func(a *ReplayAccount) { a.Original = nil },
	} {
		cfg := accountConfig()
		change(&cfg)
		if _, err := NewBitstampLoopback(cfg); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal(cfg, err)
		}
	}
	b, o := stampClient(t)
	b.cfg.Original = func(context.Context, venue.Key) (venue.Order, error) { return venue.Order{}, io.EOF }
	if _, err := b.Lookup(ctx, o.Key); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	b.cfg.Original = func(context.Context, venue.Key) (venue.Order, error) { return venue.Order{}, nil }
	if _, err := b.Lookup(ctx, o.Key); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := b.request(ctx, "/\n", "", nil); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := b.Balances(canceled); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	b.RetireBatch()
	if _, err := b.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := b.Cancel(ctx, o.Key); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := b.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	b, _ = stampClient(t, stampReply{200, strings.Repeat("x", maxBytes+1)})
	if _, err := b.Balances(ctx); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	b, _ = stampClient(t)
	calls := 0
	b.transport = recorded(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "4")
		w.WriteHeader(429)
	})
	if _, err := b.SendOnce(ctx, o); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := b.Lookup(ctx, o.Key); !errors.Is(err, venue.ErrUnavailable) || calls != 1 {
		t.Fatal(err, calls)
	}
	b.cfg.Now = func() time.Time { return now.Add(6 * time.Second) }
	if _, err := b.Lookup(ctx, o.Key); !errors.Is(err, venue.ErrUnavailable) || calls != 2 {
		t.Fatal(err, calls)
	}
}
func TestBitstampSnapshots(t *testing.T) {
	ctx := t.Context()
	const book = `{"microtimestamp":"1700000000123456","bids":[["69999","1"]],"asks":[["70000","2"]]}`
	const row = `{"currency":"btc","total":"12","available":"10","reserved":"2"}`
	b, o := stampClient(t, stampReply{200, book}, stampReply{200, "bad"}, stampReply{200, "{}"}, stampReply{200, strings.Replace(book, "69999", "70001", 1)},
		stampReply{200, "[" + row + "]"}, stampReply{200, "[]"}, stampReply{200, "[" + row + "," + row + "]"}, stampReply{200, strings.Replace("["+row+"]", "12", "10", 1)})
	if _, err := b.Depth(ctx, "ETH/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if v, err := b.Depth(ctx, o.Key.Pair); err != nil || v.At.UnixMicro() != 1700000000123456 || v.Session != 1 {
		t.Fatal(v, err)
	}
	for range 3 {
		if _, err := b.Depth(ctx, o.Key.Pair); !errors.Is(err, venue.ErrUnknown) {
			t.Fatal(err)
		}
	}
	if a, err := b.Balances(ctx); err != nil || len(a) != 1 || a[0].Asset != "BTC" || a[0].Frozen.String() != "2" || a[0].Available.String() != "10" {
		t.Fatal(a, err)
	}
	for _, want := range []error{venue.ErrUnknown, venue.ErrConflict, venue.ErrConflict} {
		if a, err := b.Balances(ctx); !errors.Is(err, want) || a != nil {
			t.Fatal(a, err, want)
		}
	}
}

const stampAck = `{"id":"9007199254740993","client_order_id":"A","market":"BTC/USDT","type":"0","subtype":"LIMIT","datetime":"2026-12-12 10:00:00.000012","amount":"0.1","price":"70000"}`

func TestBitstampRefusalAuthority(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		code   int
		body   string
		want   venue.State
		reason string
	}{
		{200, stampAck, venue.Accepted, ""},
		{200, strings.Replace(stampAck, `"0"`, `"1"`, 1), venue.Unknown, ""},
		{200, strings.Replace(stampAck, "70000", "70001", 1), venue.Unknown, ""},
		{200, strings.Replace(stampAck, "2026", "0000", 1), venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.009"}`, venue.Rejected, "INSUFFICIENT_FUNDS"},
		{400, `{"status":"error","response_code":"400.020"}`, venue.Rejected, "MIN_NOTIONAL"},
		{400, `{"status":"error","response_code":"400.019"}`, venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.009","client_order_id":"other"}`, venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.009","id":"12"}`, venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.009","filled":"0.1"}`, venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.002"}`, venue.Unknown, ""},
		{400, `{"status":"error","response_code":"400.009","transactions":[]}`, venue.Unknown, ""},
		{0, `{"status":"error","response_code":"400.009"}`, venue.Unknown, ""},
		{-400, `{"status":"error","response_code":"400.009"}`, venue.Unknown, ""},
		{200, `not-json`, venue.Unknown, ""},
	} {
		b, o := stampClient(t, stampReply{tc.code, tc.body})
		bad := o
		bad.Key.Account = "another"
		if _, err := b.SendOnce(ctx, bad); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal(err)
		}
		e, err := b.SendOnce(ctx, o)
		if (err != nil) != (tc.want == venue.Unknown) || e.State != tc.want || e.Reason != tc.reason || e.Order != o || (e.Proof() != "") != (tc.want == venue.Rejected) {
			t.Fatal(tc, e, err)
		}
	}
	if stampSide(venue.Sell) != "1" {
		t.Fatal("sell")
	}
}

const stampDone = `{"id":9007199254740993,"client_order_id":"A","market":"BTC/USDT","type":"0","subtype":"LIMIT","datetime":"2026-12-12 10:00:00","amount_remaining":"0","status":"Finished","transactions":[{"tid":9007199254740994,"price":"70000","type":0,"btc":"0.1","usdt":"7000","fee":"0","datetime":"2026-12-12 10:00:00.000012"}]}`

func TestBitstampRecovery(t *testing.T) {
	ctx := t.Context()
	b, o := stampClient(t, stampReply{200, stampDone}, stampReply{200, stampDone})
	e, err := b.Lookup(ctx, o.Key)
	if err != nil || e.Order != o || e.At.Nanosecond()/1000 != 12 || e.OrderID != "9007199254740993" || e.Filled != o.Quantity {
		t.Fatal(e, err)
	}
	f, err := b.Fills(ctx, o.Key)
	if err != nil || len(f) != 1 || f[0].TradeID != "9007199254740994" || f[0].Quantity != o.Quantity || f[0].Price != o.Limit {
		t.Fatal(f, err)
	}
	fee := strings.Replace(stampDone, `"fee":"0"`, `"fee":"7"`, 1)
	b, _ = stampClient(t, stampReply{200, fee}, stampReply{200, fee})
	if _, err := b.Fills(ctx, o.Key); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	b.cfg.FeeAsset = "USDT"
	if f, err = b.Fills(ctx, o.Key); err != nil || f[0].Fee.String() != "7" || f[0].FeeAsset != "USDT" {
		t.Fatal(f, err)
	}
	for _, change := range [][2]string{
		{"BTC/USDT", "ETH/USDT"}, {`"A"`, `"foreign"`}, {`"transactions"`, `"missing"`}, {`"tid"`, `"bad"`},
		{`"usdt":"7000"`, `"usdt":"9000"`}, {`"amount_remaining":"0"`, `"amount_remaining":"0.2"`},
		{`"amount_remaining":"0"`, `"amount_remaining":"0.1"`}, {"Finished", "Pending"}, {"Finished", "Open"},
	} {
		b, _ := stampClient(t, stampReply{200, strings.Replace(stampDone, change[0], change[1], 1)})
		if e, err := b.Lookup(ctx, o.Key); err == nil || e.State != venue.Unknown {
			t.Fatal(change, e, err)
		}
	}
	partial := strings.Replace(strings.Replace(strings.Replace(strings.Replace(stampDone, `"amount_remaining":"0"`, `"amount_remaining":"0.06"`, 1), `"btc":"0.1"`, `"btc":"0.04"`, 1), `"usdt":"7000"`, `"usdt":"2800"`, 1), "Finished", "Open", 1)
	cancel := stampReply{200, `{"id":9007199254740993,"market":"BTC/USDT","status":"Canceled"}`}
	end := stampReply{200, strings.Replace(partial, "Open", "Canceled", 1)}
	for _, tc := range []struct {
		cancel, after stampReply
		ok            bool
	}{
		{cancel, end, true}, {cancel, stampReply{200, partial}, false}, {stampReply{200, "{}"}, end, false}, {stampReply{0, ""}, end, false},
	} {
		b, _ := stampClient(t, stampReply{200, partial}, tc.cancel, tc.after)
		e, err := b.Cancel(ctx, o.Key)
		if (err == nil) != tc.ok || tc.ok && (e.State != venue.Canceled || e.Filled.String() != "0.04") {
			t.Fatal(e, err)
		}
	}
}

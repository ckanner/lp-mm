package httpapi

import (
	"context"
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/cloudwego/hertz/pkg/app"
	"strings"
	"testing"
	"time"
)

const orderBody = `{"clientOrderId":"c1","quoteId":"q1","quantity":"1","seenPrice":"20"}`
const manualBody = `{"targetId":"p","quoteId":"q1","quantity":"1","price":"20","reason":"round"}`
const quoteBody = `{"pair":"BTC/USDT","side":"BUY","amount":"20"}`

func TestTradingListener(t *testing.T) {
	h := Platform(inertListener{})
	b := browserFor(id.Platform)
	ticket := authn.Issue()
	if (Trading{Browser: b}).Bind(h) == nil {
		t.Fatal("empty runner")
	}
	now := time.Date(2026, 12, 12, 11, 15, 18, 234500000, time.UTC)
	q := orders.Quote{QuoteID: "q1", Revision: 1, MaxQuantity: "2", UsedQuantity: "0", RemainingQuantity: "2", Pair: "BTC/USDT", Side: "BUY", Levels: []orders.Level{{Quantity: "2", Price: "20"}}, ServerTime: now, ExpiresAt: now.Add(time.Second)}
	r := orders.Receipt{OrderID: "o1", ClientOrderID: "c1", FillID: "f1", QuoteID: "q1", Quantity: "1", Price: "20", Amount: "20", Pair: q.Pair, Side: q.Side, FilledAt: now, Revision: 2, UsedQuantity: "1", RemainingQuantity: "1", RemainingLevels: []orders.Level{{Quantity: "1", Price: "20"}}, Mismatch: true, Replay: true}
	o := desk.Output{Pairs: []desk.Pair{{Base: "BTC", Counter: "USDT", Quantity: 8, Price: 2, Amount: 2}}, Quote: q, Receipt: r, Page: orders.Page{Next: "abc", Items: []orders.Receipt{r}},
		Progress: hedge.ProgressSnapshot{Control: hedge.Control{Revision: 1, ChangedAt: now}, Required: []string{"fx"}},
		Ladder:   desk.Ladder{Pair: q.Pair, Source: "source", Serial: "id", Buy: []desk.Point{{Quantity: "1", Price: "19", Indicative: "20"}}, At: now, Until: q.ExpiresAt},
		Risk:     operations.Risk{Source: "private", Positions: []operations.Position{{ExternalOrderID: "e1"}, {Pair: q.Pair}}, Balances: []operations.Balance{{Asset: "USD"}}}}
	var input desk.Input
	var resultErr error
	a := Trading{Browser: b, Run: func(_ context.Context, req id.Request, rules id.Rules, got authn.Ticket, i desk.Input) (desk.Output, error) {
		if req.Surface != id.Platform || req.Organization != "issuer" || got.Cookie() != ticket.Cookie() || rules != b.Rules {
			t.Fatal("lost session scope")
		}
		input = i
		return o, resultErr
	}}
	a.Site = id.Operations
	if a.Bind(h) == nil {
		t.Fatal("operations listener")
	}
	a.Site = id.Platform
	if e := a.Bind(h); e != nil {
		t.Fatal(e)
	}
	for _, extra := range [][]string{nil, {"X-CSRF-Token", authn.Issue().CSRF()}} {
		headers := append([]string{"Cookie", b.cookie() + "=" + ticket.Cookie()}, extra...)
		if out := browserCall(h, b, "GET", "/v1/orders/o1/confirmation", "", headers...); out.Code != 403 || input.Task != 0 {
			t.Fatalf("read after account switch returned %d", out.Code)
		}
	}
	request := func(status int, target, uri, body, contains string, extra ...string) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		headers := []string{"Cookie", b.cookie() + "=" + ticket.Cookie(), "X-CSRF-Token", ticket.CSRF()}
		if target != "" {
			headers = append(headers, "X-Account-ID", target)
		}
		headers = append(headers, extra...)
		input = desk.Input{}
		w := browserCall(h, b, method, "/v1/"+uri, body, headers...)
		text := w.Body.String()
		if w.Code != status || !strings.Contains(text, contains) || strings.Contains(text, "private") || strings.Contains(text, "mismatch") || strings.Contains(text, "replay") || string(w.Header().Peek("Cache-Control")) != "no-store" {
			t.Fatalf("%s got %d expected %d %s", uri, w.Code, status, text[:min(len(text), 300)])
		}
		if status == 200 && input.Target != target {
			t.Fatal(uri, input)
		}
		return text
	}
	o.Depth = market.Snapshot{Origin: "kraken", Pair: "BTC/USDT", Bids: []market.Level{{}}, Asks: []market.Level{{}}, At: now, ValidUntil: now.Add(time.Second)}
	request(200, "", "trader/depth", "", "kraken")
	o.Depth.Origin = "binance"
	request(200, "", "trader/depth", "", "binance")
	request(400, "ac", "trader/depth", "", "INVALID_REQUEST")
	o.Depth.Origin = "testnet"
	request(200, "", "trader/depth", "", "testnet")
	request(400, "", "trader/depth?pair=BTCUSDT", "", "INVALID_REQUEST")
	for _, tc := range []struct {
		task                       desk.Task
		target, path, body, needle string
	}{
		{desk.Pairs, "p", "pairs", "", "precision"},
		{desk.Quote, "p", "quotes", quoteBody, "usedQuantity"},
		{desk.Revisit, "p", "quotes/q1", "", "expiresAt"},
		{desk.Place, "p", "orders", orderBody, "remainingLevels"},
		{desk.Lookup, "p", "orders/by-client-id/c1", "", "orderId"},
		{desk.Order, "p", "orders/o1", "", "filledAt"},
		{desk.History, "p", "orders?pair=BTC%2FUSDT&limit=5&cursor=u&from=2026-01-01T00%3A00%3A00.000Z&to=2026-12-13T00%3A00%3A00.000Z", "", "nextCursor"},
		{desk.Confirmation, "p", "orders/o1/confirmation", "", "o1,c1,f1,q1,BTC/USDT,BUY,1,20,20,2026-12-12T11:15:18.234Z\r\n"},
		{desk.LadderView, "p", "trader/ladder?pair=BTC%2FUSDT&quantity=1", "", "indicative"},
		{desk.Override, "p", "trader/quotes/manual", manualBody, "quoteId"},
		{desk.Positions, "", "trader/positions", "", "externalOrderId"},
		{desk.Control, "", "trader/control", "", "RUNNING"},
		{desk.Halt, "", "trader/halt", `{"commandId":"stop"}`, "scope"},
		{desk.Inspect, "", "trader/halt/stop", "", "required"},
	} {
		text := request(200, tc.target, tc.path, tc.body, tc.needle)
		if input.Task != tc.task {
			t.Fatal(tc, input)
		}
		switch tc.task {
		case desk.Quote:
			if input.Quote.Amount != "20" || input.Quote.Quantity != "" || input.Quote.Pair != q.Pair || input.Quote.Side != "BUY" {
				t.Fatal(input)
			}
		case desk.Place:
			if input.Intent != (orders.Intent{ClientOrderID: "c1", QuoteID: "q1", Quantity: "1", SeenPrice: "20"}) {
				t.Fatal(input)
			}
		case desk.Override:
			if input.Manual.QuoteID != "q1" || input.Manual.Price != "20" || input.Manual.Reason != "round" {
				t.Fatal(input)
			}
		case desk.Halt, desk.Inspect:
			if input.Reference != "stop" {
				t.Fatal(input)
			}
		case desk.Order, desk.Confirmation:
			if input.Reference != "o1" {
				t.Fatal(input)
			}
		case desk.Lookup:
			if input.Reference != "c1" {
				t.Fatal(input)
			}
		case desk.Revisit:
			if input.Reference != "q1" {
				t.Fatal(input)
			}
		case desk.History:
			if input.Filter.Pair != q.Pair || input.Filter.Cursor != "u" || input.Filter.Limit != 5 || input.Filter.From.Day() != 1 || input.Filter.Until.Day() != 13 {
				t.Fatal(input)
			}
		case desk.Positions:
			if strings.Contains(text, "unrealized") || strings.Contains(text, "margin") {
				t.Fatal("invented zero valuation")
			}
		}
		if tc.task == desk.Confirmation && text != "\ufefforderId,clientOrderId,fillId,quoteId,pair,side,quantity,price,amount,filledAt\r\n"+tc.needle {
			t.Fatal("bad export")
		}
	}
	request(403, "p", "orders", orderBody, "FORBIDDEN", "Origin", "https://other")
	request(401, "p", "pairs", "", "UNAUTHENTICATED", "Cookie", "-")
	request(403, "p", "orders", orderBody, "FORBIDDEN", "X-CSRF-Token", "-")
	for _, tc := range [][3]string{
		{"", "pairs", ""}, {"p!", "pairs", ""}, {"p", "trader/control", ""}, {"p", "pairs?limit=1", ""}, {"p", "quotes/abc!", ""},
		{"p", "orders?pair=x", ""}, {"p", "orders?limit=0", ""}, {"p", "orders?limit=26", ""}, {"p", "orders?limit=01", ""},
		{"p", "orders?limit=2&limit=3", ""}, {"p", "orders?limit=2&include=all", ""}, {"p", "orders?cursor=", ""}, {"p", "orders?from=bad", ""},
		{"p", "orders?from=2026-12-12T00:00:00.000Z&to=2026-12-12T00:00:00.000Z", ""},
		{"p", "trader/ladder?pair=BTC%2FUSDT&quantity=1e2", ""}, {"p", "trader/ladder?pair=BTC%2FUSDT&account=p", ""},
		{"p", "trader/quotes/manual", strings.Replace(manualBody, `"p"`, `"q"`, 1)},
		{"p", "orders", strings.Replace(orderBody, "seenPrice", "seen_price", 1)},
		{"p", "quotes", strings.Replace(quoteBody, `"20"`, `""`, 1)},
		{"p", "quotes", strings.Replace(quoteBody, `"20"`, `"20","quantity":"1"`, 1)},
		{"p", "orders", strings.Replace(orderBody, `"1"`, `"1","quantity":"1"`, 1)},
		{"", "trader/halt", `{"commandId":"a","nodes":[]}`},
	} {
		request(400, tc[0], tc[1], tc[2], "INVALID_REQUEST")
		if input.Task != 0 {
			t.Fatal("unexpected call", tc)
		}
	}
	for _, tc := range []struct {
		status int
		err    error
		code   string
	}{
		{400, orders.ErrInvalid, "INVALID_REQUEST"}, {403, orders.ErrForbidden, "FORBIDDEN"}, {404, orders.ErrMissing, "NOT_FOUND"},
		{409, &orders.Conflict{Code: "PRICE_CHANGED", Current: q}, "currentQuote"}, {410, orders.ErrExpired, "QUOTE_EXPIRED"},
		{422, orders.ErrClosed, "MARKET_CLOSED"}, {422, orders.ErrLimit, "LIMIT_EXCEEDED"}, {422, orders.ErrUnavailable, "NO_QUOTE"}, {422, orders.ErrInventory, "INVENTORY_UNKNOWN"}, {429, id.ErrLimited, "RATE_LIMITED"},
		{503, errors.New("private"), "RESULT_UNKNOWN"},
	} {
		resultErr = tc.err
		request(tc.status, "p", "orders", orderBody, tc.code)
	}
	resultErr = nil
	o.Receipt.ClientOrderID = "=Foo"
	request(503, "p", "orders/o1/confirmation", "", "RESULT_UNKNOWN")
	o.Page.Next = strings.Repeat("a", 65536)
	request(503, "p", "orders", "", "RESULT_UNKNOWN")
	if tradeReply(&app.RequestContext{}, 0, o) != id.ErrDenied {
		t.Fatal("unregistered output")
	}
}

func TestStopRequiresEverySender(t *testing.T) {
	now := time.Unix(20, 0)
	p := hedge.ProgressSnapshot{Control: hedge.Control{ID: "stop", Halted: true, Revision: 2, ChangedAt: now}, Required: []string{"spot", "fx"}}
	if got := controlWire(p); got.Phase != "RECEIVED" || got.Nodes[0].State != "PENDING" || got.CommandId != "stop" {
		t.Fatal(got)
	}
	p.Acks = []hedge.NodeAck{{ID: "fx", At: now.Add(time.Millisecond)}}
	if got := controlWire(p); got.Phase != "STOPPING" || got.Nodes[0].State != "PENDING" || got.Nodes[1].State != "STOPPED" {
		t.Fatal(got)
	}
	p.Acks = append(p.Acks, hedge.NodeAck{ID: "spot", At: now.Add(time.Second)})
	if got := controlWire(p); got.Phase != "STOPPED" || got.Nodes[0].At != "1970-01-01T00:00:21.000Z" {
		t.Fatal(got)
	}
	p.Acks[0].At = now.Add(-time.Millisecond)
	if got := controlWire(p); got.Phase != "STOPPING" || got.Nodes[1].State != "PENDING" {
		t.Fatal(got)
	}
}

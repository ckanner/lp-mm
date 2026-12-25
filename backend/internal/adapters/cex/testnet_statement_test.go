package cex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type wire map[string]any

// statementExchange answers like the testnet: rising numbers from the one asked
// for, at most as many as asked for, and nothing about a missing continuation.
type statementExchange struct {
	*spotFixture
	server         time.Duration // ahead of our clock
	balances       []wire
	orders, trades []wire
	replace        map[string]string
	asked          []string
}

const statementOpened = 1797094000000

func wireOrder(id int64, at int64, name, side, quantity, filled, status string) wire {
	return wire{"symbol": "BTCUSDT", "orderId": id, "orderListId": -1, "clientOrderId": name, "price": "60000.00000000", "origQty": quantity,
		"executedQty": filled, "cummulativeQuoteQty": "6.00000000", "status": status, "timeInForce": "IOC", "type": "LIMIT", "side": side,
		"time": at, "updateTime": at, "isWorking": true}
}

func wireTrade(id, order, at int64, quantity, fee, asset string, buyer bool) wire {
	return wire{"symbol": "BTCUSDT", "id": id, "orderId": order, "orderListId": -1, "price": "59999.50000000", "qty": quantity,
		"quoteQty": "6.00000000", "commission": fee, "commissionAsset": asset, "time": at, "isBuyer": buyer, "isMaker": false}
}

func newStatement(t *testing.T) *statementExchange {
	t.Helper()
	x := &statementExchange{spotFixture: testnetFixture(t), replace: map[string]string{},
		balances: []wire{{"asset": "ALT", "free": "7", "locked": "0"}, {"asset": "USDT", "free": "94.00000000", "locked": "0.00000000"}, {"asset": "BTC", "free": "1.00010000", "locked": "0.00000000"}},
		orders: []wire{
			wireOrder(40, statementOpened-7200000, "web_first", "BUY", "0.00200000", "0.00200000", "FILLED"),
			wireOrder(41, statementOpened+5000, orderIDTestnet, "BUY", "0.00010000", "0.00010000", "FILLED"),
		},
		trades: []wire{
			wireTrade(7, 40, statementOpened-7200000, "0.00200000", "0.00000000", "BTC", true),
			wireTrade(8, 41, statementOpened+5000, "0.00004000", "0.00000004", "BTC", true),
			wireTrade(9, 41, statementOpened+5001, "0.00006000", "0.00000000", "BTC", true),
		}}
	x.c.state.transport = recorded(x.serve)
	return x
}

func (x *statementExchange) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	q := r.URL.Query()
	x.asked = append(x.asked, path)
	if r.Method != http.MethodGet || r.URL.Host != "testnet.binance.vision" {
		x.t.Fatal("not a reading of the testnet")
	}
	if path != "/time" && (q.Get("signature") == "" || r.Header.Get("X-MBX-APIKEY") == "" || q.Get("timestamp") != strconv.FormatInt(x.at.Add(x.server).UnixMilli(), 10)) {
		x.t.Fatal("unsigned or wrongly dated", path)
	}
	if path != "/time" && path != "/account" {
		x.asked[len(x.asked)-1] += "?" + q.Get("orderId") + q.Get("fromId")
	}
	w.WriteHeader(x.status)
	if body, ok := x.replace[path]; ok {
		_, _ = w.Write([]byte(body))
		return
	}
	var out any
	switch path {
	case "/time":
		out = wire{"serverTime": x.at.Add(x.server).UnixMilli()}
	case "/account":
		out = wire{"uid": 7, "balances": x.balances}
	case "/allOrders":
		out = x.list(x.orders, "orderId", q.Get("orderId"), q)
	case "/myTrades":
		out = x.list(x.trades, "id", q.Get("fromId"), q)
	default:
		x.t.Fatal("unexpected question", path)
	}
	data, _ := json.Marshal(out)
	_, _ = w.Write(data)
}

func (x *statementExchange) list(rows []wire, key, from string, q url.Values) []wire {
	start, err := strconv.ParseInt(from, 10, 64)
	if err != nil || q.Get("symbol") != "BTCUSDT" || q.Get("limit") != "1000" || q.Has("startTime") || q.Has("endTime") {
		x.t.Fatal("incomplete question", q)
	}
	out := []wire{}
	for _, row := range rows {
		if row[key].(int64) >= start && len(out) < 1000 {
			out = append(out, row)
		}
	}
	return out
}

func (x *statementExchange) read() (recon.Sheet, error) {
	return x.c.Statement(x.t.Context(), time.UnixMilli(statementOpened))
}

func statementRow(kind, reference, field, value string) recon.Datum {
	asset := "BTC/USDT"
	if kind == "BALANCE" {
		asset = reference
	}
	return recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: reference, Field: field}, Value: value}
}

// The rows that the books of this batch would expect, written down by hand.
func statementBooks() []recon.Datum {
	rows := []recon.Datum{
		statementRow("BALANCE", "USDT", "AVAILABLE", "94"), statementRow("BALANCE", "USDT", "FROZEN", "0"),
		statementRow("BALANCE", "BTC", "AVAILABLE", "1.0001"), statementRow("BALANCE", "BTC", "FROZEN", "0"),
		statementRow("ORDER", orderIDTestnet, "STATE", "FILLED"), statementRow("ORDER", orderIDTestnet, "SIDE", "BUY"),
		statementRow("ORDER", orderIDTestnet, "FILLED", "0.0001"), statementRow("ORDER", orderIDTestnet, "REMOTE_ID", "41"),
		statementRow("ORDER", orderIDTestnet, "QUANTITY", "0.0001"),
	}
	for _, f := range [][5]string{{"8", "0.00004", "0.00000004", "BTC", "1797094005000000"}, {"9", "0.00006", "0", "NONE", "1797094005001000"}} {
		rows = append(rows, statementRow("FILL", f[0], "ORDER_ID", orderIDTestnet), statementRow("FILL", f[0], "QUANTITY", f[1]),
			statementRow("FILL", f[0], "PRICE", "59999.5"), statementRow("FILL", f[0], "FEE", f[2]), statementRow("FILL", f[0], "FEE_ASSET", f[3]),
			statementRow("FILL", f[0], "EXECUTED_US", f[4]))
	}
	return rows
}

func TestTestnetStatement(t *testing.T) {
	x := newStatement(t)
	// A send must never have to wait for, or give way to, this reading.
	x.c.state.mu.Lock()
	sheet, err := x.read()
	x.c.state.mu.Unlock()
	if err != nil || !slices.Equal(sheet.Rows, statementBooks()) || sheet.Source != (recon.Source{Venue: "alpha", Account: "demo"}) {
		t.Fatalf("%v %+v", err, sheet)
	}
	o := sheet.Origin
	if o.SinceUS != (statementOpened-6000)*1000 || o.ClockUS != 0 || o.Orders != (recon.Earlier{Count: 1, LastID: "40", LastUS: (statementOpened - 7200000) * 1000}) ||
		o.Fills != (recon.Earlier{Count: 1, LastID: "7", LastUS: (statementOpened - 7200000) * 1000}) {
		t.Fatalf("%+v", o)
	}
	var queries []string
	for _, q := range o.Reads {
		if len(q.SHA256) != 64 || q.SentUS != now.UnixMicro() || q.ReceivedUS != now.UnixMicro() {
			t.Fatal(q)
		}
		queries = append(queries, fmt.Sprint(q.Query, " ", q.Rows))
	}
	if !slices.Equal(queries, []string{"/api/v3/account 3", "/api/v3/allOrders?limit=1000&orderId=0&symbol=BTCUSDT 2", "/api/v3/myTrades?fromId=0&limit=1000&symbol=BTCUSDT 3"}) {
		t.Fatal(queries)
	}
	saved, _ := json.Marshal(sheet)
	for _, private := range []string{"aaaaaaaa", "bbbbbbbb", "signature", "timestamp", "uid", "listenKey", "tn-01"} {
		if strings.Contains(strings.ToLower(string(saved)), strings.ToLower(private)) {
			t.Fatal("evidence names the account or its access", private)
		}
	}
	// What lies before the opening is not read again, but still named.
	x.asked = nil
	again, err := x.read()
	if err != nil || !slices.Equal(x.asked, []string{"/time", "/account", "/allOrders?41", "/myTrades?8"}) || again.Origin.Orders != o.Orders || again.Origin.Fills != o.Fills ||
		!slices.Equal(again.Rows, sheet.Rows) || again.Cursor == sheet.Cursor || !recon.ValidRef(again.Cursor) {
		t.Fatalf("%v %v %+v", err, x.asked, again.Origin)
	}
	// The same answers have the same cursor, another answer has another.
	x.asked = nil
	third, _ := x.read()
	x.balances[0]["free"] = "8"
	fourth, _ := x.read()
	if third.Cursor != again.Cursor || fourth.Cursor == again.Cursor || !slices.Equal(fourth.Rows, again.Rows) {
		t.Fatal("cursor does not identify the answers")
	}
}

// Whatever the exchange lists differently has to show, in the one line it is in.
func TestTestnetStatementDifferences(t *testing.T) {
	at := time.UnixMilli(statementOpened + 60000)
	for name, c := range map[string]struct {
		change func(*statementExchange)
		want   []string
	}{
		"same": {func(*statementExchange) {}, nil},
		"order missing there": {func(x *statementExchange) { x.orders, x.trades = x.orders[:1], x.trades[:1] },
			append(slices.Repeat([]string{"RECON-02 ORDER MISSING_EXTERNAL"}, 5), slices.Repeat([]string{"RECON-02 FILL MISSING_EXTERNAL"}, 12)...)},
		"stranger's order and fill": {func(x *statementExchange) {
			x.orders = append(x.orders, wireOrder(42, statementOpened+9000, "web_x", "SELL", "0.1", "0.1", "FILLED"))
			x.trades = append(x.trades, wireTrade(10, 42, statementOpened+9000, "0.1", "0.00001", "BNB", false))
		}, append(slices.Repeat([]string{"RECON-02 FILL MISSING_INTERNAL"}, 6), slices.Repeat([]string{"RECON-02 ORDER MISSING_INTERNAL"}, 5)...)},
		"unfilled order of a stranger": {func(x *statementExchange) {
			x.orders = append(x.orders, wireOrder(42, statementOpened+9000, "web_x", "SELL", "0.1", "0.00", "NEW"))
		}, slices.Repeat([]string{"RECON-02 ORDER MISSING_INTERNAL"}, 5)},
		"quantity": {func(x *statementExchange) { x.orders[1]["origQty"] = "0.00010001" }, []string{"RECON-02 ORDER/QUANTITY DIFFERENCE 0.00000001"}},
		"state":    {func(x *statementExchange) { x.orders[1]["status"] = "EXPIRED" }, []string{"RECON-02 ORDER/STATE DIFFERENCE"}},
		"side": {func(x *statementExchange) {
			x.orders[1]["side"] = "SELL"
			x.trades[1]["isBuyer"] = false
			x.trades[2]["isBuyer"] = false
		}, []string{"RECON-02 ORDER/SIDE DIFFERENCE"}},
		"price":           {func(x *statementExchange) { x.trades[1]["price"] = "59999.51" }, []string{"RECON-02 FILL/PRICE DIFFERENCE 0.01"}},
		"fee":             {func(x *statementExchange) { x.trades[1]["commission"] = "0.00000005" }, []string{"RECON-02 FILL/FEE DIFFERENCE 0.00000001"}},
		"fee asset":       {func(x *statementExchange) { x.trades[1]["commissionAsset"] = "BNB" }, []string{"RECON-02 FILL/FEE_ASSET DIFFERENCE"}},
		"time":            {func(x *statementExchange) { x.trades[1]["time"] = int64(statementOpened + 5002) }, []string{"RECON-02 FILL/EXECUTED_US DIFFERENCE 2000"}},
		"balance":         {func(x *statementExchange) { x.balances[1]["free"] = "93.99999999" }, []string{"RECON-03 BALANCE/AVAILABLE DIFFERENCE -0.00000001"}},
		"frozen":          {func(x *statementExchange) { x.balances[2]["locked"] = "0.00000001" }, []string{"RECON-03 BALANCE/FROZEN DIFFERENCE 0.00000001"}},
		"quantity filled": {func(x *statementExchange) { x.orders[1]["executedQty"], x.trades[2]["qty"] = "0.00009", "0.00005" }, []string{"RECON-02 ORDER/FILLED DIFFERENCE -0.00001", "RECON-02 FILL/QUANTITY DIFFERENCE -0.00001"}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newStatement(t)
			c.change(x)
			sheet, err := x.read()
			if err != nil {
				t.Fatal(err)
			}
			sheet.Entity, sheet.CutUS = "issuer", at.UnixMicro()
			var metrics []recon.Metric
			for _, row := range statementBooks() {
				metrics = append(metrics, recon.Metric{Check: row.Check(), Trace: "T", Source: sheet.Source, Datum: row})
			}
			report, err := recon.Compare(recon.Cut{ID: 1, Entity: "issuer", At: at}, metrics, recon.Request{Entity: "issuer", Reference: "r", Actor: "a", Owner: "o", CutID: 1, Sheets: []recon.Sheet{sheet}})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range report.Findings {
				line := f.Check + " " + f.Kind
				if f.Reason == "DIFFERENCE" {
					line += "/" + f.Field
				}
				line += " " + f.Reason
				if f.Difference != "" {
					line += " " + f.Difference
				}
				got = append(got, line)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// Two clocks date the opening. What neither can place before it is stated.
func TestTestnetStatementOpening(t *testing.T) {
	const margin = 6000 // the largest offset of the clocks that is accepted, and the longest question about it
	for _, server := range []time.Duration{0, -19 * time.Millisecond, 5 * time.Second} {
		for before, compared := range map[int64]bool{margin + 1: false, margin: true, 0: true} {
			x := newStatement(t)
			x.server = server
			x.orders = append([]wire{x.orders[0], wireOrder(401, statementOpened-before, "web_edge", "SELL", "0.1", "0.1", "FILLED")}, x.orders[1:]...)
			x.orders[2]["orderId"] = int64(410)
			x.trades = []wire{x.trades[0], wireTrade(71, 401, statementOpened-before, "0.1", "0", "BTC", false), wireTrade(80, 410, statementOpened+5000, "0.0001", "0", "BTC", true)}
			sheet, err := x.read()
			if err != nil {
				t.Fatal(err)
			}
			count := 2
			if compared {
				count = 1
			}
			if got := slices.ContainsFunc(sheet.Rows, func(d recon.Datum) bool { return d.Reference == "web_edge" }); got != compared || sheet.Origin.Orders.Count != count || sheet.Origin.Fills.Count != count ||
				slices.ContainsFunc(sheet.Rows, func(d recon.Datum) bool { return d.Reference == "71" }) != compared || sheet.Origin.ClockUS != server.Microseconds() {
				t.Fatal(server, before, got, sheet.Origin)
			}
		}
	}
	// The offset moves between two readings. The line does not, neither for
	// this process nor for the next one, which counts the past from the start.
	x := newStatement(t)
	x.server = 2 * time.Second
	x.orders[0]["time"], x.orders[0]["updateTime"], x.trades[0]["time"] = int64(statementOpened-3000), int64(statementOpened-3000), int64(statementOpened-3000)
	first, err := x.read()
	if err != nil {
		t.Fatal(err)
	}
	x.server = 0
	again, e1 := x.read()
	x.c.state.opened = testnetOpened{} // a new process
	restarted, e2 := x.read()
	for _, s := range []recon.Sheet{again, restarted} {
		if e1 != nil || e2 != nil || !slices.Equal(s.Rows, first.Rows) || s.Origin.SinceUS != first.Origin.SinceUS || s.Origin.Orders != first.Origin.Orders || s.Origin.Orders.Count != 0 {
			t.Fatal("another opening", e1, e2, first.Origin, s.Origin)
		}
	}
	// A longer question about the clock is none that the margin was made for.
	for ms, want := range map[int]error{1000: nil, 1001: venue.ErrUnavailable} {
		x, step := newStatement(t), 0
		x.c.state.now = func() time.Time { step++; return x.at.Add(time.Duration(min(step-1, 3)*ms/3) * time.Millisecond) }
		x.replace["/time"] = `{"serverTime":` + strconv.FormatInt(x.at.UnixMilli(), 10) + "}"
		if _, err := x.c.state.clock(t.Context()); err != want {
			t.Fatal(ms, err)
		}
	}
}

// An earlier order that is still open can fill later. Neither it nor its fills
// may be left behind by the shorter readings.
func TestTestnetStatementOpenBefore(t *testing.T) {
	x := newStatement(t)
	early := int64(statementOpened - 3600000)
	x.orders = append([]wire{x.orders[0], wireOrder(400, early, "web_rest", "SELL", "0.2", "0.05", "PARTIALLY_FILLED"), wireOrder(401, early+1, "web_done", "BUY", "0.1", "0.1", "FILLED")}, wireOrder(410, statementOpened+5000, orderIDTestnet, "BUY", "0.0001", "0", "EXPIRED"))
	x.trades = []wire{x.trades[0], wireTrade(71, 400, early, "0.05", "0", "BTC", false), wireTrade(72, 401, early+1, "0.1", "0", "BTC", true)}
	first, err := x.read()
	if err != nil || first.Origin.Orders.Count != 3 || first.Origin.Fills.Count != 3 || len(first.Rows) != 9 {
		t.Fatal(err, first)
	}
	x.orders[1]["status"], x.orders[1]["executedQty"], x.orders[1]["updateTime"] = "FILLED", "0.2", int64(statementOpened+7000)
	x.trades = append(x.trades, wireTrade(90, 400, statementOpened+7000, "0.15", "0", "BTC", false))
	x.asked = nil
	later, err := x.read()
	if err != nil || !slices.Equal(x.asked, []string{"/time", "/account", "/allOrders?41", "/myTrades?8"}) || later.Origin.Orders.Count != 2 || later.Origin.Fills.Count != 3 || len(later.Rows) != 9+5+6 {
		t.Fatal(err, x.asked, later.Origin, len(later.Rows))
	}
	if !slices.Contains(later.Rows, statementRow("ORDER", "web_rest", "FILLED", "0.2")) || !slices.Contains(later.Rows, statementRow("FILL", "90", "ORDER_ID", "web_rest")) {
		t.Fatal(later.Rows)
	}
}

func TestTestnetStatementNames(t *testing.T) {
	x := newStatement(t)
	x.orders = append(x.orders, wireOrder(50, statementOpened+6000, orderIDTestnet, "BUY", "0.1", "0", "CANCELED"), // the same name again
		wireOrder(51, statementOpened+6000, "_web", "BUY", "0.00000000", "0", "REJECTED"), // no usable name, an order by value
		wireOrder(52, statementOpened+6000, "", "SELL", "0.1", "0", "EXPIRED_IN_MATCH"))
	sheet, err := x.read()
	if err != nil || len(sheet.Rows) != 21+5+4+5 {
		t.Fatal(err, len(sheet.Rows))
	}
	for _, want := range []recon.Datum{statementRow("ORDER", orderIDTestnet, "REMOTE_ID", "41"), statementRow("ORDER", "order/50", "STATE", "CANCELED"),
		statementRow("ORDER", "order/51", "STATE", "REJECTED"), statementRow("ORDER", "order/52", "REMOTE_ID", "52")} {
		if !slices.Contains(sheet.Rows, want) {
			t.Fatal("missing", want)
		}
	}
}

// many adds canceled orders, one a millisecond.
func (x *statementExchange) many(first, count int, at int64) {
	for i := range count {
		x.orders = append(x.orders, wireOrder(int64(first+i), at+int64(i), "web_"+strconv.Itoa(first+i), "BUY", "0.1", "0", "CANCELED"))
	}
}

func TestTestnetStatementPages(t *testing.T) {
	for _, c := range []struct {
		early, late, pages, again int
		err                       error
	}{
		{0, 997, 1, 1, nil},
		{0, 998, 2, 1, nil}, // exactly full, only the empty page after it proves the end
		{998, 998, 2, 1, nil},
		{0, 4997, 5, 5, nil},
		{0, 4998, 5, 5, ErrTestnetHistory},
		{0, 9000, 5, 5, ErrTestnetHistory},
		{19000, 4900, 24, 5, nil}, // the earlier pages have an allowance of their own
		{20000, 0, 20, 20, ErrTestnetHistory},
	} {
		x := newStatement(t)
		x.orders, x.trades = x.orders[:0], x.trades[:0]
		x.many(100, 1+c.early, statementOpened-7200000)
		x.many(60000, 1+c.late, statementOpened+6000)
		for _, pages := range []int{c.pages, c.again} {
			x.asked = nil
			sheet, err := x.read()
			got := 0
			for _, path := range x.asked {
				if strings.HasPrefix(path, "/allOrders") {
					got++
				}
			}
			if !errors.Is(err, c.err) || err == nil && (len(sheet.Rows) != 4+5*(1+c.late) || sheet.Origin.Orders.Count != 1+c.early) || got != pages || err != nil && sheet.Rows != nil {
				t.Fatal(c, pages, err, got, len(sheet.Rows), sheet.Origin)
			}
		}
	}
	// The fills have the same limit. A page cut short in the middle does not add up.
	x := newStatement(t)
	x.orders[1]["origQty"], x.orders[1]["executedQty"] = "6", "6"
	x.trades = nil
	for i := range 6000 {
		x.trades = append(x.trades, wireTrade(int64(100+i), 41, statementOpened+5000, "0.001", "0", "BTC", true))
	}
	if _, err := x.read(); err != ErrTestnetHistory {
		t.Fatal(err)
	}
	x.trades = x.trades[:999]
	if _, err := x.read(); err != venue.ErrUnknown {
		t.Fatal(err)
	}
}

func TestTestnetStatementFaults(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*statementExchange)
		err    error
	}{
		"clock":                   {func(x *statementExchange) { x.replace["/time"] = "{}" }, venue.ErrUnavailable},
		"other account":           {func(x *statementExchange) { x.replace["/account"] = `{"uid":8}` }, venue.ErrConflict},
		"account cut short":       {func(x *statementExchange) { x.replace["/account"] = `{"uid":7,"balances":[` }, venue.ErrUnknown},
		"asset missing":           {func(x *statementExchange) { x.balances = x.balances[:2] }, venue.ErrUnknown},
		"asset twice":             {func(x *statementExchange) { x.balances = append(x.balances, x.balances[2]) }, venue.ErrConflict},
		"balance no number":       {func(x *statementExchange) { x.balances[1]["free"] = "many" }, venue.ErrConflict},
		"orders not a list":       {func(x *statementExchange) { x.replace["/allOrders"] = "null" }, venue.ErrUnknown},
		"neither is a list":       {func(x *statementExchange) { x.replace["/allOrders"], x.replace["/myTrades"] = "null", "null" }, venue.ErrUnknown},
		"orders refused":          {func(x *statementExchange) { x.replace["/allOrders"] = `{"code":-1106}` }, venue.ErrUnknown},
		"order without number":    {func(x *statementExchange) { delete(x.orders[1], "orderId"); x.fixed("/allOrders", x.orders) }, venue.ErrConflict},
		"order without time":      {func(x *statementExchange) { x.orders[1]["time"] = 0 }, venue.ErrConflict},
		"orders falling":          {func(x *statementExchange) { slices.Reverse(x.orders); x.fixed("/allOrders", x.orders) }, venue.ErrConflict},
		"order twice":             {func(x *statementExchange) { x.fixed("/allOrders", append(x.orders, x.orders[1])) }, venue.ErrConflict},
		"order of another symbol": {func(x *statementExchange) { x.orders[1]["symbol"] = "ETHUSDT" }, venue.ErrConflict},
		"order without quantity":  {func(x *statementExchange) { x.orders[1]["executedQty"] = "" }, venue.ErrConflict},
		"order size no number":    {func(x *statementExchange) { x.orders[1]["origQty"] = "many" }, venue.ErrConflict},
		"order in between":        {func(x *statementExchange) { x.orders[1]["status"] = "PENDING_CANCEL" }, venue.ErrUnknown},
		"fills not a list":        {func(x *statementExchange) { x.replace["/myTrades"] = "null" }, venue.ErrUnknown},
		"fill without order":      {func(x *statementExchange) { delete(x.trades[1], "orderId") }, venue.ErrConflict},
		"fill of another symbol":  {func(x *statementExchange) { x.trades[1]["symbol"] = "ETHUSDT" }, venue.ErrConflict},
		"fill of unknown order":   {func(x *statementExchange) { x.orders = x.orders[:1] }, venue.ErrUnknown},
		"fill without side":       {func(x *statementExchange) { delete(x.trades[1], "isBuyer") }, venue.ErrConflict},
		"fill on the other side":  {func(x *statementExchange) { x.trades[1]["isBuyer"] = false }, venue.ErrConflict},
		"fill without quantity":   {func(x *statementExchange) { x.trades[1]["qty"] = "0" }, venue.ErrConflict},
		"fill without price":      {func(x *statementExchange) { x.trades[1]["price"] = "" }, venue.ErrConflict},
		"fill without fee":        {func(x *statementExchange) { x.trades[1]["commission"] = "" }, venue.ErrConflict},
		"fill missing":            {func(x *statementExchange) { x.trades = x.trades[:2] }, venue.ErrUnknown},
		"fills behind the order":  {func(x *statementExchange) { x.trades = x.trades[:1] }, venue.ErrUnknown},
		"refused":                 {func(x *statementExchange) { x.status = 500 }, venue.ErrUnknown},
		"throttled":               {func(x *statementExchange) { x.status = 429 }, venue.ErrUnavailable},
		"paused":                  {func(x *statementExchange) { x.c.PauseUntil(x.at.Add(time.Minute)) }, venue.ErrUnavailable},
	} {
		x := newStatement(t)
		c.change(x)
		if sheet, err := x.read(); !errors.Is(err, c.err) || !reflect.DeepEqual(sheet, recon.Sheet{}) || !reflect.DeepEqual(x.c.state.opened, testnetOpened{}) {
			t.Fatal(name, err, sheet)
		}
		switch name {
		case "throttled":
			if len(x.asked) != 1 || !x.c.PausedUntil().After(x.at) {
				t.Fatal("the pause was not taken over", x.asked)
			}
		case "paused":
			if len(x.asked) != 0 {
				t.Fatal("asked during the pause", x.asked)
			}
		}
	}
}

func (x *statementExchange) fixed(path string, rows []wire) {
	data, _ := json.Marshal(rows)
	x.replace[path] = string(data)
}

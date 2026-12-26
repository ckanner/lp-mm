package cex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// The answer about one symbol, with the filters the exchange sends for USDTUSD.
const dollarInfo = `{"exchangeFilters":[],"symbols":[{"symbol":"USDTUSD","status":"TRADING","baseAsset":"USDT","quoteAsset":"USD","isSpotTradingAllowed":true,"orderTypes":["LIMIT","MARKET"],"filters":[
{"filterType":"PRICE_FILTER","minPrice":"0.00001","maxPrice":"1000","tickSize":"0.00001"},{"filterType":"LOT_SIZE","minQty":"1","maxQty":"9000000","stepSize":"1"},
{"filterType":"PERCENT_PRICE_BY_SIDE"},{"filterType":"NOTIONAL","minNotional":"5","maxNotional":"9000000"}]}]}`

func dollarImage(id, levels int) string {
	var bids, asks []string
	for i := range levels {
		bids = append(bids, fmt.Sprintf(`["0.%05d","1000"]`, 99922-i))
		asks = append(asks, fmt.Sprintf(`["0.%05d","2000"]`, 99924+i))
	}
	return fmt.Sprintf(`{"lastUpdateId":%d,"bids":[%s],"asks":[%s]}`, id, strings.Join(bids, ","), strings.Join(asks, ","))
}

// dollarMarket plays the public answers about USDT/USD on the fake clock.
type dollarMarket struct {
	*testnetExchange
	info  func() *http.Response
	rules []time.Time
	dials int
}

func newDollars(t *testing.T, answer func(int) *http.Response) *dollarMarket {
	x := &dollarMarket{testnetExchange: newExchange(t, nil, answer), info: func() *http.Response { return reply(200, dollarInfo) }}
	x.client.state.transport = x
	return x
}

func (x *dollarMarket) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" || r.Header.Get("X-MBX-APIKEY") != "" {
		x.t.Error("private data", r.URL)
	}
	switch r.URL.String() {
	case "https://testnet.binance.vision/api/v3/exchangeInfo?symbol=USDTUSD":
		x.rules = append(x.rules, time.Now())
		return x.info(), nil
	case "https://testnet.binance.vision/api/v3/depth?symbol=USDTUSD&limit=20":
		x.asked = append(x.asked, time.Now())
		return x.answer(len(x.asked)), nil
	}
	x.t.Error("wrong question", r.URL)
	return nil, venue.ErrUnavailable
}

// dial serves the stream of this pair and nothing else.
func (x *dollarMarket) dial(push string) socketDial {
	return func(context.Context, string, string) (net.Conn, error) {
		x.dials++
		client, server := net.Pipe()
		x.wg.Go(func() {
			defer func() { _ = server.Close() }()
			conn, path := upgraded(x.t, server)
			if path != "/stream?streams=usdtusd@depth20" {
				x.t.Error("wrong stream", path)
			}
			x.wg.Go(func() {
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			})
			if push != "" {
				send(conn, `{"stream":"usdtusd@depth20","data":`+push+"}")
			}
			quietUntilClosed(conn)
			_ = conn.Close()
		})
		return client, nil
	}
}

func (x *dollarMarket) follow(ctx context.Context, push string, consume func(venue.Book) error) error {
	err := x.client.coins.listed(ctx, x.dial(push), x, 7, consume)
	x.ended = time.Now()
	x.wg.Wait()
	return err
}

func TestDollarDepth(t *testing.T) {
	stop := errors.New("enough")
	for _, c := range []struct {
		name, push string
		levels     int // of the answer
		want       uint64
	}{
		{"asked", "", 20, 9},
		{"pushed", dollarImage(12, 20), 20, 12},
		{"thinner", "", 1, 9},
	} {
		synctest.Test(t, func(t *testing.T) {
			x := newDollars(t, func(int) *http.Response {
				time.Sleep(100 * time.Millisecond)
				return reply(200, dollarImage(9, c.levels))
			})
			// Whatever is known of bitcoin says nothing about this pair.
			x.client.bitcoin.past.last.Version = 3000
			x.client.bitcoin.polled.Store(time.Now().UnixMicro())
			opened := time.Now()
			err := x.follow(t.Context(), c.push, func(b venue.Book) error {
				if b.Pair != "USDT/USD" || b.Session != 7 || b.Version != c.want || len(b.Bids) != c.levels || len(b.Asks) != len(b.Bids) || b.Bids[0].Price != value("0.99922") || b.Asks[0].Price != value("0.99924") {
					t.Error(c.name, b)
				}
				return stop
			})
			if err != stop || len(x.rules) != 1 || c.push == "" && (len(x.asked) != 1 || !x.asked[0].Equal(opened)) {
				t.Fatal(c.name, "waited for bitcoin", err, x.rules, x.asked)
			}
			if x.client.bitcoin.past.last.Version != 3000 || x.client.coins.past.last.Version != c.want {
				t.Fatal(c.name, "numbers mixed up")
			}
		})
	}
	// More than was asked for is no answer, neither here nor in the stream.
	synctest.Test(t, func(t *testing.T) {
		x := newDollars(t, func(int) *http.Response { return reply(200, dollarImage(9, 21)) })
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := x.follow(ctx, "", nilBook(t)); err != venue.ErrUnavailable {
			t.Fatal(err)
		}
		if err := x.follow(ctx, dollarImage(9, 21), nilBook(t)); err != venue.ErrUnknown {
			t.Fatal(err)
		}
	})
}

// Without its rules there is no market, and nothing else is asked.
func TestDollarRules(t *testing.T) {
	change := func(old, next string) func() *http.Response {
		return func() *http.Response { return reply(200, strings.Replace(dollarInfo, old, next, 1)) }
	}
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	for name, c := range map[string]struct {
		info   func() *http.Response
		want   error
		status int
	}{
		"halted":        {change("TRADING", "BREAK"), venue.ErrUnavailable, 200},
		"not listed":    {func() *http.Response { return reply(400, `{"code":-1121,"msg":"Invalid symbol."}`) }, venue.ErrUnknown, 400},
		"another pair":  {change(`"symbol":"USDTUSD"`, `"symbol":"USDCUSD"`), venue.ErrConflict, 200},
		"no step":       {change(`"stepSize":"1"`, `"stepSize":"0"`), venue.ErrInvalid, 200},
		"unknown rule":  {change("PERCENT_PRICE_BY_SIDE", "NEW_FILTER"), venue.ErrUnavailable, 200},
		"other country": {func() *http.Response { return reply(451, `{"code":0,"msg":"restricted location"}`) }, venue.ErrUnknown, 451},
		"out of limits": {func() *http.Response { return reply(429, "", "Retry-After", "30") }, venue.ErrUnavailable, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			x := newDollars(t, func(int) *http.Response { return reply(200, dollarImage(9, 20)) })
			x.info = c.info
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := x.follow(ctx, "", func(venue.Book) error { return nil })
			if !errors.Is(err, c.want) || len(x.rules) != 1 || len(x.asked)+x.dials != 0 {
				t.Fatal(name, err, x.asked, x.dials)
			}
			// The status tells a delisted pair from an outage. The words of the server stay out.
			if c.status != 0 && !strings.HasPrefix(err.Error(), fmt.Sprintf("status %d", c.status)) || strings.Contains(err.Error(), "symbol") || strings.Contains(err.Error(), "location") {
				t.Fatal(name, err)
			}
			// The pause belongs to the address, and so to orders as well.
			if x.client.OrdersEnabled() == (name == "out of limits") {
				t.Fatal(name, "pause")
			}
		})
	}
	if told := out.String(); strings.Count(told, "status=429 pause=30s\n") != 1 || strings.Count(told, "level=WARN") != 1 {
		t.Fatal(told)
	}
}

// The book of a halted market is confirmed for as long as anybody asks. Only the
// rules tell, within a minute, and the last book is not renewed after that.
func TestDollarHalt(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		x := newDollars(t, func(int) *http.Response { return reply(200, dollarImage(9, 20)) })
		opened := time.Now()
		x.info = func() *http.Response {
			switch len(x.rules) {
			case 4:
				return reply(200, strings.Replace(dollarInfo, "TRADING", "HALT", 1))
			case 3: // Rules may change while the pair goes on trading.
				return reply(200, strings.Replace(dollarInfo, `"minNotional":"5"`, `"minNotional":"10"`, 1))
			}
			return reply(200, dollarInfo)
		}
		var last time.Time
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		err := x.follow(ctx, "", func(b venue.Book) error { last = b.At; return nil })
		if !errors.Is(err, venue.ErrUnavailable) || len(x.rules) != 4 || x.ended.Sub(opened) != 3*time.Minute || x.ended.Sub(last) > 2*time.Second {
			t.Fatal(err, x.rules, x.ended.Sub(opened), x.ended.Sub(last))
		}
		if n := strings.Count(out.String(), "测试网交易规则"); n != 2 || !strings.Contains(out.String(), "pair=USDT/USD tick=0.00001 step=1 minimum=5\n") || !strings.Contains(out.String(), "minimum=10\n") {
			t.Fatal(n, out.String())
		}
	})
}

// A book of this pair that goes back is no reason to stop the institutions.
func TestDollarPast(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		x := newDollars(t, func(int) *http.Response { return reply(200, dollarImage(9, 20)) })
		x.client.coins.past.last.Version = 12
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := x.follow(ctx, "", nilBook(t)); err != venue.ErrUnavailable {
			t.Fatal(err)
		}
		if told := out.String(); !strings.Contains(told, "只影响这个币对，机构报价与对冲照常 pair=USDT/USD published=12 received=9\n") || strings.Contains(told, "停发、") {
			t.Fatal(told)
		}
	})
}

// The exported reader ends with its caller, before it reaches the network.
func TestDollarDepthCanceled(t *testing.T) {
	x := newDollars(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := x.client.DollarDepth(ctx, 1, nilBook(t)); err != venue.ErrUnavailable || len(x.rules) != 0 {
		t.Fatal(err, x.rules)
	}
}

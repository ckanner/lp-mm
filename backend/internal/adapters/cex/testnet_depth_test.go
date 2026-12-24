package cex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const testnetLevels = `"bids":[["69999.00000000","2.00000000"]],"asks":[["70000.01000000","1.50000000"]]`

func testnetImage(id int) string { return fmt.Sprintf(`{"lastUpdateId":%d,%s}`, id, testnetLevels) }
func testnetPush(id int) string {
	return `{"stream":"btcusdt@depth5","data":` + testnetImage(id) + "}"
}

// testnetExchange plays both public channels in memory, on the fake clock.
type testnetExchange struct {
	t      *testing.T
	client *SpotTestnet
	socket func(*websocket.Conn) // nil refuses the upgrade
	answer func(n int) *http.Response
	asked  []time.Time
	ended  time.Time // the client returned, before the server noticed
	pongs  int
	wg     sync.WaitGroup
}

func newExchange(t *testing.T, socket func(*websocket.Conn), answer func(int) *http.Response) *testnetExchange {
	t.Helper()
	c, err := NewSpotTestnet(grantFile(t, grantJSON))
	if err != nil {
		t.Fatal(err)
	}
	return &testnetExchange{t: t, client: c, socket: socket, answer: answer}
}

func (x *testnetExchange) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" || r.URL.String() != "https://testnet.binance.vision/api/v3/depth?symbol=BTCUSDT&limit=5" ||
		len(r.Header) != 1 || r.Header.Get("Cache-Control") != "no-cache" {
		x.t.Error("not the public snapshot", r.URL, r.Header)
	}
	x.asked = append(x.asked, time.Now())
	if res := x.answer(len(x.asked)); res != nil {
		return res, nil
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func (x *testnetExchange) dial(_ context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" || addr != "stream.testnet.binance.vision:443" {
		x.t.Error(network, addr)
	}
	client, server := net.Pipe()
	x.wg.Go(func() {
		defer func() { _ = server.Close() }()
		r, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			x.t.Error(err)
			return
		}
		if r.URL.RequestURI() != "/stream?streams=btcusdt@depth5" || r.Header.Get("X-MBX-APIKEY") != "" {
			x.t.Error("wrong stream or private data", r.URL)
		}
		if x.socket == nil {
			_, _ = io.WriteString(server, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
			return
		}
		up := websocket.Upgrader{}
		conn, err := up.Upgrade(hijacker{httptest.NewRecorder(), server}, r, nil)
		if err != nil {
			x.t.Error(err)
			return
		}
		conn.SetPongHandler(func(payload string) error {
			if payload == "idle" {
				x.pongs++
			}
			return nil
		})
		x.wg.Go(func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
		x.socket(conn)
		_ = conn.Close()
	})
	return client, nil
}

func (x *testnetExchange) follow(ctx context.Context, consume func(venue.Book) error) error {
	err := x.client.state.follow(ctx, x.dial, x, 7, consume)
	x.ended = time.Now()
	x.wg.Wait()
	return err
}

func reply(status int, body string, header ...string) *http.Response {
	h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}
	for i := 0; i < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// quiet sends no book, only the pings a server sends to an idle client.
func quiet(conn *websocket.Conn) {
	for {
		time.Sleep(20 * time.Second)
		if conn.WriteControl(websocket.PingMessage, []byte("idle"), time.Now().Add(time.Second)) != nil {
			return
		}
	}
}

func send(conn *websocket.Conn, frames ...string) {
	for _, f := range frames {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(f))
	}
}

// Nothing changes and nothing is pushed for two minutes. The book stays
// usable the whole time, on answers of the exchange and within the allowance.
func TestTestnetQuietBook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, quiet, func(int) *http.Response {
			time.Sleep(200 * time.Millisecond)
			return reply(200, testnetImage(25))
		})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		opened := time.Now()
		last := opened
		err := x.follow(ctx, func(b venue.Book) error {
			if b.Version != 25 || b.Session != 7 || b.Pair != "BTC/USDT" || b.Bids[0].Price != value("69999") || b.Asks[0].Quantity != value("1.5") {
				t.Error(b)
			}
			// The time is that of the question, never that of the reply.
			if b.At.Sub(last) > 1500*time.Millisecond || time.Since(b.At) != 200*time.Millisecond || !b.At.Equal(x.asked[len(x.asked)-1]) {
				t.Error("gap or made up time", b.At.Sub(last), time.Since(b.At))
			}
			last = b.At
			return nil
		})
		if err != venue.ErrUnavailable || x.ended.Sub(opened) < 2*time.Minute || last.Sub(opened) < 118*time.Second {
			t.Fatal(err, x.ended.Sub(opened))
		}
		if n := len(x.asked); n < 90 || n > 101 {
			t.Fatal("requests in two minutes", n)
		}
		if x.pongs < 5 {
			t.Fatal("the server would have closed the socket", x.pongs)
		}
	})
}

// Each of these is no evidence. The book ends four seconds after the last
// answer that was, although the server still answers pings.
func TestTestnetDepthOutage(t *testing.T) {
	for name, bad := range map[string]func() *http.Response{
		"no answer": func() *http.Response { return nil },
		"status":    func() *http.Response { return reply(451, testnetImage(25)) },
		"older":     func() *http.Response { return reply(200, testnetImage(24)) },
		"cached":    func() *http.Response { return reply(200, testnetImage(25), "Age", "3") },
		"undated":   func() *http.Response { return reply(200, testnetImage(25), "Date", "") },
		"late date": func() *http.Response {
			return reply(200, testnetImage(25), "Date", time.Now().Add(-5*time.Second).UTC().Format(http.TimeFormat))
		},
		"not json": func() *http.Response { return reply(200, "{") },
		"no depth": func() *http.Response { return reply(200, `{"lastUpdateId":25,"bids":[],"asks":[]}`) },
		"too long": func() *http.Response { return reply(200, testnetImage(25)+strings.Repeat(" ", maxBytes)) },
		"cut off": func() *http.Response {
			res := reply(200, "")
			res.Body = io.NopCloser(io.MultiReader(strings.NewReader(testnetImage(25)), failingReader{}))
			return res
		},
		"throttled": func() *http.Response { return reply(429, "", "Retry-After", "30") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newExchange(t, func(conn *websocket.Conn) {
					for conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) == nil {
						time.Sleep(500 * time.Millisecond)
					}
				}, func(n int) *http.Response {
					if n <= 10 {
						return reply(200, testnetImage(25))
					}
					return bad()
				})
				var last time.Time
				count := 0
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				err := x.follow(ctx, func(b venue.Book) error { last = b.At; count++; return nil })
				if err != venue.ErrUnavailable || count != 10 || x.ended.Sub(last) != 4*time.Second {
					t.Fatal(err, count, x.ended.Sub(last))
				}
			})
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestTestnetDepthOrder(t *testing.T) {
	book := func(id uint64, second int, price string) venue.Book {
		return venue.Book{Version: id, At: now.Add(time.Duration(second) * time.Second), Bids: []venue.Level{{Price: value(price), Quantity: value("1")}}, Asks: []venue.Level{{Price: value("200"), Quantity: value("1")}}}
	}
	for _, step := range []struct {
		name    string
		next    venue.Book
		pushed  bool
		publish bool
		err     error
	}{
		{"newer push", book(11, 6, "101"), true, true, nil},
		{"newer reply", book(11, 6, "101"), false, true, nil},
		{"confirmed by a reply", book(10, 6, "100"), false, true, nil},
		{"push seen before", book(10, 6, "100"), true, false, nil},
		{"push behind the reply", book(9, 6, "99"), true, false, nil},
		{"reply behind the stream", book(9, 6, "99"), false, false, nil},
		{"reply to an earlier question", book(10, 4, "100"), false, false, nil},
		{"newer number, earlier time", book(11, 4, "101"), false, false, nil},
		{"same number, other bid", book(10, 6, "101"), false, false, venue.ErrUnknown},
		{"same number, other push", book(10, 6, "101"), true, false, venue.ErrUnknown},
	} {
		h := testnetHead{book(10, 5, "100")}
		before := h.Book
		publish, err := h.accept(step.next, step.pushed)
		if publish != step.publish || err != step.err {
			t.Fatal(step.name, publish, err)
		}
		if want := map[bool]venue.Book{true: step.next, false: before}[publish]; h.Version != want.Version || !h.At.Equal(want.At) {
			t.Fatal(step.name, h)
		}
	}
	other := book(10, 6, "100")
	other.Asks = nil
	if !contradicts(book(10, 5, "100"), other) {
		t.Fatal("asks ignored")
	}
}

// The stream and the snapshots overtake each other. Numbers only rise, and
// a push that comes in time makes the question unnecessary.
func TestTestnetDepthMerge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, func(conn *websocket.Conn) {
			time.Sleep(500 * time.Millisecond)
			send(conn, testnetPush(26)) // while the first question is open
			time.Sleep(time.Second)
			send(conn, testnetPush(26), testnetPush(28))
			time.Sleep(2 * time.Second)
			send(conn, testnetPush(29)) // overtaken by the snapshot with 30
			quiet(conn)
		}, func(n int) *http.Response {
			time.Sleep(700 * time.Millisecond)
			return reply(200, testnetImage([]int{25, 30, 30}[min(n, 3)-1]))
		})
		opened := time.Now()
		stop := errors.New("enough")
		var got []string
		err := x.follow(t.Context(), func(b venue.Book) error {
			got = append(got, fmt.Sprint(b.Version, "@", b.At.Sub(opened).Milliseconds()))
			if len(got) == 4 {
				return stop
			}
			return nil
		})
		if want := "26@500 28@1500 30@2700 30@3900"; err != stop || strings.Join(got, " ") != want {
			t.Fatal(err, got)
		}
	})
}

func TestTestnetDepthFaults(t *testing.T) {
	never := func(int) *http.Response { return nil }
	for _, c := range []struct {
		name   string
		frames []string
		binary bool
		want   error
	}{
		{"back", []string{testnetPush(9), testnetPush(8)}, false, venue.ErrUnknown},
		{"changed", []string{testnetPush(9), strings.Replace(testnetPush(9), "1.5", "1.6", 1)}, false, venue.ErrUnknown},
		{"mixed", []string{testnetPush(9), `{"stream":"!serverShutdown","data":{"e":"serverShutdown"}}`}, false, venue.ErrUnknown},
		{"binary", []string{testnetPush(9)}, true, venue.ErrUnavailable},
		{"closed", []string{testnetPush(9)}, false, venue.ErrUnavailable},
	} {
		synctest.Test(t, func(t *testing.T) {
			x := newExchange(t, func(conn *websocket.Conn) {
				send(conn, c.frames...)
				if c.binary {
					_ = conn.WriteMessage(websocket.BinaryMessage, []byte(testnetPush(10)))
				}
			}, never)
			opened := time.Now()
			err := x.follow(t.Context(), func(venue.Book) error { return nil })
			if err != c.want || x.ended.Sub(opened) >= testnetFresh {
				t.Fatal(c.name, err)
			}
		})
	}
	// The levels change under one number while an earlier book is written.
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, func(conn *websocket.Conn) {
			send(conn, testnetPush(8))
			time.Sleep(time.Millisecond)
			send(conn, testnetPush(9), strings.Replace(testnetPush(9), "1.5", "1.6", 1))
		}, never)
		if err := x.follow(t.Context(), func(venue.Book) error { time.Sleep(time.Second); return nil }); err != venue.ErrUnknown {
			t.Fatal(err)
		}
	})
	// The snapshot contradicts the stream under the same number.
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, func(conn *websocket.Conn) { send(conn, testnetPush(9)); quiet(conn) }, func(int) *http.Response {
			time.Sleep(time.Millisecond)
			return reply(200, strings.Replace(testnetImage(9), "69999", "69998", 1))
		})
		books := 0
		if err := x.follow(t.Context(), func(venue.Book) error { books++; return nil }); err != venue.ErrUnknown || books != 1 {
			t.Fatal(books, err)
		}
	})
	// A socket without any sign of life ends, however good the snapshots are.
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, func(*websocket.Conn) { time.Sleep(time.Minute) }, func(int) *http.Response { return reply(200, testnetImage(9)) })
		opened := time.Now()
		if err := x.follow(t.Context(), func(venue.Book) error { return nil }); err != venue.ErrUnavailable || x.ended.Sub(opened) != testnetSilence {
			t.Fatal(err, x.ended.Sub(opened))
		}
	})
	// Neither channel delivers a first book.
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, quiet, never)
		opened := time.Now()
		if err := x.follow(t.Context(), nilBook(t)); err != venue.ErrUnavailable || x.ended.Sub(opened) != testnetFresh {
			t.Fatal(err, x.ended.Sub(opened))
		}
	})
	refused := newExchange(t, nil, never)
	if err := refused.follow(t.Context(), nilBook(t)); err != venue.ErrUnavailable {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for want, e := range map[error]error{
		venue.ErrUnavailable: refused.client.Depth(ctx, 1, nilBook(t)),
		venue.ErrInvalid:     refused.client.Depth(ctx, 0, nilBook(t)),
	} {
		if e != want {
			t.Fatal(e)
		}
	}
	if refused.client.Depth(ctx, 1<<63, nilBook(t)) != venue.ErrInvalid || refused.client.Depth(ctx, 1, nil) != venue.ErrInvalid {
		t.Fatal("bad session or consumer")
	}
}

func nilBook(t *testing.T) func(venue.Book) error {
	return func(b venue.Book) error { t.Error("unexpected book", b); return nil }
}

// Weight counts by address. The first question of a new connection waits for
// the last one of the old, and a pause holds for both kinds of request.
func TestTestnetDepthAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop := errors.New("reconnect")
		x := newExchange(t, quietUntilClosed, func(int) *http.Response { return reply(200, testnetImage(9)) })
		for range 5 {
			if err := x.follow(t.Context(), func(venue.Book) error { return stop }); err != stop {
				t.Fatal(err)
			}
		}
		for i, at := range x.asked[1:] {
			if at.Sub(x.asked[i]) != time.Second {
				t.Fatal("too close", x.asked)
			}
		}
		// The clock was an hour ahead at the last question.
		x.client.state.polled.Store(time.Now().Add(time.Hour).UnixMicro())
		at := time.Now()
		if err := x.follow(t.Context(), func(venue.Book) error { return stop }); err != stop || x.ended.Sub(at) != testnetSpacing {
			t.Fatal(err, x.ended.Sub(at))
		}

		x.answer = func(int) *http.Response { return reply(418, "", "Retry-After", "120") }
		time.Sleep(testnetSpacing)
		x.asked = nil
		if err := x.follow(t.Context(), nilBook(t)); err != venue.ErrUnavailable || len(x.asked) != 1 {
			t.Fatal("asked again during the pause", err, len(x.asked))
		}
		x.client.state.transport = x
		if _, _, _, err := x.client.Snapshot(t.Context()); err != venue.ErrUnavailable || x.client.OrdersEnabled() || len(x.asked) != 1 {
			t.Fatal("account requests ignored the pause", err)
		}
		time.Sleep(2 * time.Minute)
		if !x.client.OrdersEnabled() {
			t.Fatal("pause did not end")
		}
	})
}

// A new connection continues the last published number, whichever channel
// answers first. Smaller numbers alone, for a minute, are a reset testnet.
func TestTestnetDepthReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		image, push, fresh := testnetImage(30), "", 0
		x := newExchange(t, func(conn *websocket.Conn) {
			if push != "" {
				send(conn, push)
			}
			quietUntilClosed(conn)
		}, func(int) *http.Response {
			if image == "" {
				fresh++
				return reply(200, testnetImage(fresh))
			}
			return reply(200, image)
		})
		stop := errors.New("published")
		var got venue.Book
		publish := func(b venue.Book) error { got = b; return stop }
		if err := x.follow(t.Context(), publish); err != stop || got.Version != 30 {
			t.Fatal(err, got)
		}
		// A server that lags behind, and one that knows other levels.
		for _, image = range []string{testnetImage(25), testnetImage(29), strings.Replace(testnetImage(30), "1.5", "1.6", 1)} {
			for _, push = range []string{"", `{"stream":"btcusdt@depth5","data":` + image + "}"} {
				at := time.Now()
				if err := x.follow(t.Context(), publish); err != venue.ErrUnavailable || x.ended.Sub(at) != testnetFresh {
					t.Fatal("not refused within the usual four seconds", image, err, x.ended.Sub(at))
				}
			}
		}
		// It catches up, and the earlier doubt is forgotten.
		image, push = testnetImage(30), ""
		if err := x.follow(t.Context(), publish); err != stop || got.Version != 30 {
			t.Fatal(err, got)
		}
		time.Sleep(testnetReset)

		// Another server stands still at a smaller number, for as long as it likes.
		image = testnetImage(25)
		for range 10 {
			if err := x.follow(t.Context(), publish); err != venue.ErrUnavailable {
				t.Fatal("took a server that stands still for a reset", err, got)
			}
			time.Sleep(testnetReset / 4)
		}
		time.Sleep(testnetReset)

		image, fresh = "", 2
		var out bytes.Buffer
		before := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
		defer slog.SetDefault(before)
		opened := time.Now()
		err := venue.ErrUnavailable
		for tries := 0; err == venue.ErrUnavailable && tries < 10; tries++ {
			if err = x.follow(t.Context(), publish); err == venue.ErrUnavailable {
				time.Sleep(testnetReset / 4) // the longest pause of the worker
			}
		}
		if took := x.ended.Sub(opened); err != stop || got.Version != uint64(fresh) || fresh > 29 || took < testnetReset || took > testnetReset+20*time.Second {
			t.Fatal("reset not recognised in time", err, got.Version, took)
		}
		if n := strings.Count(out.String(), "level=WARN"); n != 2 || !strings.Contains(out.String(), "published=30 received=3") {
			t.Fatal(out.String())
		}
		// From here the new numbers count, and doubt starts over.
		last := fresh
		for _, image = range []string{testnetImage(last - 1), strings.Replace(testnetImage(last), "1.5", "1.6", 1)} {
			if err := x.follow(t.Context(), publish); err != venue.ErrUnavailable {
				t.Fatal("old doubt counted against the new numbers", image, err)
			}
		}
		image = testnetImage(last + 1)
		if err := x.follow(t.Context(), publish); err != stop || got.Version != uint64(last+1) {
			t.Fatal(err, got)
		}
	})
}

func TestTestnetPastLimits(t *testing.T) {
	type seen struct {
		after  time.Duration // the sighting before
		number uint64
	}
	// Numbers that keep growing from 5, which is what a reset looks like.
	grow := func(gap time.Duration, times int) []seen {
		out := []seen{{0, 5}}
		for i := range times {
			out = append(out, seen{gap, uint64(6 + i)})
		}
		return out
	}
	image := func(number uint64, price string) venue.Book {
		return venue.Book{Version: number, Bids: []venue.Level{{Price: value(price), Quantity: value("1")}}}
	}
	for name, c := range map[string]struct {
		steps []seen
		want  bool // of the last one
	}{
		"newer":                   {[]seen{{0, 31}}, true},
		"same":                    {[]seen{{0, 30}}, true},
		"smaller":                 {[]seen{{0, 29}}, false},
		"a minute":                {grow(20*time.Second, 3), true},
		"less than a minute":      {grow(20*time.Second-time.Millisecond, 3), false},
		"longest gap":             {grow(testnetLapse, 3), true},
		"gap too long":            {grow(testnetLapse+time.Millisecond, 5), false},
		"after one long gap":      {[]seen{{0, 2}, {20 * time.Second, 3}, {20 * time.Second, 4}, {time.Hour, 5}, {20 * time.Second, 6}, {20 * time.Second, 7}}, false},
		"grown before the gap":    {[]seen{{0, 2}, {time.Second, 3}, {time.Second, 4}, {time.Second, 5}, {time.Hour, 6}, {30 * time.Second, 6}, {30 * time.Second, 6}}, false},
		"grown early, then quiet": {[]seen{{0, 5}, {time.Second, 6}, {time.Second, 7}, {time.Second, 8}, {30 * time.Second, 8}, {30 * time.Second, 8}}, true},
		"standing still":          {slices.Repeat([]seen{{20 * time.Second, 5}}, 200), false},
		"two that stand still":    {slices.Repeat([]seen{{10 * time.Second, 5}, {10 * time.Second, 7}}, 200), false},
		"one push of another":     {append([]seen{{0, 5}, {time.Second, 7}}, slices.Repeat([]seen{{10 * time.Second, 5}}, 200)...), false},
		"one push, then growing":  {append([]seen{{0, 20}}, grow(10*time.Second, 10)...), true},
		"grown too little":        {[]seen{{0, 5}, {20 * time.Second, 6}, {20 * time.Second, 7}, {20 * time.Second, 7}, {20 * time.Second, 7}}, false},
		"falling at the end":      {[]seen{{0, 5}, {20 * time.Second, 6}, {20 * time.Second, 7}, {time.Second, 8}, {20 * time.Second, 7}}, false},
		"only behind the smaller": {[]seen{{0, 7}, {15 * time.Second, 4}, {15 * time.Second, 5}, {15 * time.Second, 6}, {15 * time.Second, 6}, {time.Second, 6}}, false},
		"caught up in between":    {[]seen{{0, 5}, {20 * time.Second, 6}, {time.Second, 30}, {20 * time.Second, 7}, {20 * time.Second, 8}}, false},
		"clock set back":          {[]seen{{0, 5}, {30 * time.Second, 6}, {-10 * time.Second, 7}, {30 * time.Second, 8}, {15 * time.Second, 9}}, false},
	} {
		p := testnetPast{last: image(30, "100")}
		at, got := now, false
		for _, s := range c.steps {
			at = at.Add(s.after)
			got = p.admits(image(s.number, "100"), at)
		}
		if got != c.want {
			t.Error(name, got)
		}
	}
	p := testnetPast{last: image(30, "100")}
	if p.admits(image(30, "101"), now) || !(&testnetPast{}).admits(image(1, "100"), now) {
		t.Fatal("same number with other levels, or the very first book")
	}
}

// The end of a pause can be handed to the next process. It never moves back.
func TestTestnetPausedUntil(t *testing.T) {
	b := testnetFixture(t)
	if b.c.PausedUntil().After(b.at) || !b.c.OrdersEnabled() {
		t.Fatal("paused without a reason")
	}
	b.status, b.retry = 429, []string{"30"}
	if _, _, _, err := b.c.Snapshot(t.Context()); err != venue.ErrUnavailable || !b.c.PausedUntil().Equal(b.at.Add(30*time.Second)) {
		t.Fatal(err, b.c.PausedUntil())
	}
	next := testnetFixture(t)
	next.c.PauseUntil(b.c.PausedUntil())
	next.c.PauseUntil(b.at)
	next.c.PauseUntil(time.Time{})
	if !next.c.PausedUntil().Equal(b.at.Add(30*time.Second)) || next.c.OrdersEnabled() {
		t.Fatal(next.c.PausedUntil())
	}
	if _, _, _, err := next.c.Snapshot(t.Context()); err != venue.ErrUnavailable || len(next.calls) != 0 {
		t.Fatal("asked during the pause of an earlier process", err, next.calls)
	}
	next.at = next.at.Add(30 * time.Second)
	if !next.c.OrdersEnabled() {
		t.Fatal("pause did not end")
	}
	// The longest documented ban counts. Without a usable time it is ten minutes.
	for _, c := range []struct {
		retry []string
		want  time.Duration
	}{
		{[]string{"259200"}, 72 * time.Hour}, {[]string{"259201"}, 10 * time.Minute}, {nil, 10 * time.Minute}, {[]string{"0"}, 10 * time.Minute},
		{[]string{"-5"}, 10 * time.Minute}, {[]string{"soon"}, 10 * time.Minute}, {[]string{"30", "30"}, 10 * time.Minute}, {[]string{"99999999999"}, 10 * time.Minute},
	} {
		b := testnetFixture(t)
		b.status, b.retry = 418, c.retry
		if _, _, _, err := b.c.Snapshot(t.Context()); err != venue.ErrUnavailable || !b.c.PausedUntil().Equal(b.at.Add(c.want)) {
			t.Fatal(c.retry, err, b.c.PausedUntil().Sub(b.at))
		}
	}
}

func quietUntilClosed(conn *websocket.Conn) {
	for conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) == nil {
		time.Sleep(100 * time.Millisecond)
	}
}

// A slow writer gets the latest image, not each one, and a clock set back
// ends the session.
func TestTestnetDepthWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, func(conn *websocket.Conn) {
			for id := 9; id < 20; id++ {
				send(conn, testnetPush(id))
				time.Sleep(100 * time.Millisecond)
			}
			quiet(conn)
		}, func(int) *http.Response { return nil })
		var versions []uint64
		err := x.follow(t.Context(), func(b venue.Book) error {
			versions = append(versions, b.Version)
			time.Sleep(2 * time.Second)
			return nil
		})
		if err != venue.ErrUnavailable || fmt.Sprint(versions) != "[9 19]" {
			t.Fatal(versions, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		x := newExchange(t, quiet, func(int) *http.Response { return reply(200, testnetImage(9)) })
		var back time.Duration
		x.client.state.now = func() time.Time { return time.Now().Add(-back) }
		if err := x.follow(t.Context(), func(venue.Book) error { back = time.Minute; return nil }); err != venue.ErrUnavailable || len(x.asked) != 1 {
			t.Fatal(err, x.asked)
		}
	})
}

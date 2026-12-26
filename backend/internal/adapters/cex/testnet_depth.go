package cex

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	testnetPair   = "BTC/USDT"
	testnetSocket = "wss://stream.testnet.binance.vision:443/stream?streams="
	testnetDepth  = testnetOrigin + "/api/v3/depth"

	// An observation counts for as long as in every other mode.
	testnetFresh = 4 * time.Second
	// The stream is silent while the book does not change. Ask the exchange
	// once the last observation is this old. A request has weight 5.
	testnetQuiet = 1200 * time.Millisecond
	// Requests keep this distance, also from those of an earlier connection.
	testnetSpacing = time.Second
	// A late reply must leave time for another request.
	testnetPoll = 2 * time.Second
	// The server pings every 20 seconds. Pings only keep the socket. They say
	// nothing about the book and never renew it.
	testnetSilence = 45 * time.Second

	// Reconnecting goes on every few seconds. Its warning does not.
	testnetRemind = 5 * time.Minute

	// A halted market still answers with its last book, so nothing in the
	// depth itself tells that nobody can trade on it. A question has weight 20.
	testnetRecheck = time.Minute
)

type socketDial func(context.Context, string, string) (net.Conn, error)

// testnetReader is the depth of one pair. Pairs share the pauses of the exchange
// but neither a connection nor the distance between requests, so that one of
// them never makes the other wait.
type testnetReader struct {
	*testnetState
	pair, symbol, stream string
	limit                int
	polled               atomic.Int64 // start of the last request, in microseconds
	past                 testnetPast  // belongs to the one connection of this pair
	terms                spot.Rules   // seen last, for the log
}

func newReader(t *testnetState, pair string, limit int) *testnetReader {
	name := strings.ReplaceAll(pair, "/", "")
	return &testnetReader{testnetState: t, pair: pair, symbol: name, limit: limit, stream: fmt.Sprintf("%s@depth%d", strings.ToLower(name), limit)}
}

// Depth serves the five best levels of the testnet book from its stream and,
// while that is quiet, from the snapshot endpoint. Both number their images
// with the same lastUpdateId. A book is only as recent as the last answer of
// the exchange that contained it, so without answers it ages out as before.
// Session is the caller's generation, Version the number the exchange gave.
func (s *SpotTestnet) Depth(ctx context.Context, session uint64, consume func(venue.Book) error) error {
	tr := depthTransport()
	defer tr.CloseIdleConnections()
	return s.DepthOver(ctx, nil, tr, session, consume)
}

// DepthOver is Depth over connections that the caller makes. The addresses stay
// those of the testnet. The worker does not know it: only a drill brings its own.
func (s *SpotTestnet) DepthOver(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), tr http.RoundTripper, session uint64, consume func(venue.Book) error) error {
	return s.bitcoin.follow(ctx, dial, tr, session, consume)
}

// DollarDepth serves the twenty best levels of USDT/USD in the same way. The
// exchange promises this pair nowhere, so its rules are read before the first
// book and again every minute. Without them there is no market.
func (s *SpotTestnet) DollarDepth(ctx context.Context, session uint64, consume func(venue.Book) error) error {
	tr := depthTransport()
	defer tr.CloseIdleConnections()
	return s.coins.listed(ctx, nil, tr, session, consume)
}

func depthTransport() *http.Transport {
	return &http.Transport{DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, IdleConnTimeout: 30 * time.Second, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
}

func (t *testnetReader) listed(ctx context.Context, dial socketDial, tr http.RoundTripper, session uint64, consume func(venue.Book) error) error {
	if err := t.trades(ctx); err != nil {
		return err
	}
	g, c := errgroup.WithContext(ctx)
	g.Go(func() error { return t.follow(c, dial, tr, session, consume) }) // never ends without an error
	g.Go(func() error {
		for {
			select {
			case <-c.Done():
				return nil
			case <-time.After(testnetRecheck):
			}
			if err := t.trades(c); err != nil {
				return err
			}
		}
	})
	return g.Wait()
}

// trades asks the exchange, without a key, whether this pair can be traded and
// by which rules. It approves no order.
func (t *testnetReader) trades(ctx context.Context) error {
	var raw json.RawMessage
	if _, err := t.fetch(ctx, 0, http.MethodGet, "/api/v3/exchangeInfo", url.Values{"symbol": {t.symbol}}, &raw); err != nil {
		return err
	}
	rules, err := symbolRules(raw, t.pair, true)
	if err != nil {
		return fmt.Errorf("status 200, not tradable by known rules: %w", err)
	}
	if rules != t.terms {
		slog.InfoContext(ctx, "测试网交易规则", "pair", t.pair, "tick", rules.Price.Step, "step", rules.Quantity.Step, "minimum", rules.MinNotional)
		t.terms = rules
	}
	return nil
}

// testnetHead orders the images of both channels.
type testnetHead struct{ venue.Book }

func contradicts(a, b venue.Book) bool {
	return a.Version == b.Version && (!slices.Equal(a.Bids, b.Bids) || !slices.Equal(a.Asks, b.Asks))
}

// accept reports whether an image is to be published. An older image of
// either channel changes nothing, and in particular renews nothing. The same
// number with other levels makes both worthless.
func (h *testnetHead) accept(b venue.Book, pushed bool) (bool, error) {
	if contradicts(h.Book, b) {
		return false, venue.ErrUnknown
	}
	if b.Version < h.Version || b.At.Before(h.At) || pushed && b.Version == h.Version {
		return false, nil
	}
	h.Book = b
	return true, nil
}

// testnetPast is the last published book, whichever connection brought it. The
// first book of a new connection has to continue it.
type testnetPast struct {
	last venue.Book
	told time.Time // when a book was last refused aloud
}

// admits reports whether a new connection may start with this image. A server
// that lags behind and a testnet that was emptied and counts from the start look
// alike, also while their numbers grow. Neither is taken. The first catches up by
// itself. The second has lost the orders and balances of this batch, so its book
// would be of no use: a person has to start a new batch. The same number with
// other levels does not tell either which book is the later.
func (p *testnetPast) admits(b venue.Book, now time.Time) bool {
	if b.Version >= p.last.Version && !contradicts(p.last, b) {
		return true
	}
	if age := now.Sub(p.told); age < 0 || age >= testnetRemind {
		p.told = now
		advice := "若持续，按重置处理：停发、换批次重建"
		if b.Pair != testnetPair {
			advice = "只影响这个币对，机构报价与对冲照常"
		}
		slog.Warn("测试网盘口编号倒退或同号不同价，可能是落后副本或测试网已重置，不发布；"+advice, "pair", b.Pair, "published", p.last.Version, "received", b.Version)
	}
	return false
}

func (t *testnetReader) follow(ctx context.Context, dial socketDial, tr http.RoundTripper, session uint64, consume func(venue.Book) error) error {
	if session == 0 || session > math.MaxInt64 || consume == nil {
		return venue.ErrInvalid
	}
	if ctx.Err() != nil {
		return venue.ErrUnavailable // The dialer would still resolve the name.
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, NetDialTLSContext: dial}
	conn, response, err := dialer.DialContext(ctx, testnetSocket+t.stream, nil)
	if err != nil {
		if response != nil {
			_ = response.Body.Close()
		}
		return venue.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() { cancel(); stop(); _ = conn.Close(); workers.Wait() }()

	pushes, polls := make(chan venue.Book, 1), make(chan venue.Book, 1)
	var readErr error
	workers.Go(func() {
		defer close(pushes)
		readErr = t.drain(conn, session, pushes)
	})
	var head testnetHead
	head.At = t.now().UTC() // no book yet, but the time for the first one runs
	polling := false
	for {
		now := t.now()
		age := now.Sub(head.At)
		if age < 0 || age >= testnetFresh {
			return venue.ErrUnavailable
		}
		var due <-chan time.Time
		if !polling {
			// A clock set back must not postpone the next request for long.
			wait := min(testnetSpacing, time.UnixMicro(t.polled.Load()).Add(testnetSpacing).Sub(now))
			if head.Version > 0 {
				wait = max(wait, testnetQuiet-age)
			}
			due = time.After(wait)
		}
		var book venue.Book
		pushed := false
		select {
		case <-ctx.Done():
			return venue.ErrUnavailable
		case <-time.After(testnetFresh - age):
			continue
		case <-due:
			polling = true
			t.polled.Store(t.now().UnixMicro())
			workers.Go(func() { polls <- t.askDepth(ctx, tr, session) })
			continue
		case book = <-polls:
			polling = false
			if book.Version == 0 {
				continue // no answer, and so no new time
			}
		case book, pushed = <-pushes:
			if !pushed {
				return readErr
			}
		}
		if head.Version == 0 && !t.past.admits(book, t.now()) {
			continue // not published, and so no new time either
		}
		publish, err := head.accept(book, pushed)
		if err != nil {
			return err
		}
		if publish {
			t.past.last = head.Book
			if err := consume(head.Book); err != nil {
				return err
			}
		}
	}
}

// drain reads the socket independently of the writer. Only the latest
// complete image waits. The numbers of one stream never go back.
func (t *testnetReader) drain(conn *websocket.Conn, session uint64, latest chan venue.Book) error {
	conn.SetReadLimit(64 << 10)
	alive := func() { _ = conn.SetReadDeadline(time.Now().Add(testnetSilence)) }
	answer := conn.PingHandler()
	conn.SetPingHandler(func(payload string) error {
		alive()
		return answer(payload)
	})
	var last venue.Book
	for {
		alive()
		kind, data, err := conn.ReadMessage()
		if err != nil || kind != websocket.TextMessage {
			return venue.ErrUnavailable
		}
		// The frame carries no exchange time. Stamp it on arrival.
		book, err := decodeDepth(data, t.pair, t.stream, t.limit, session, t.now().UTC())
		if err != nil || book.Version < last.Version || contradicts(last, book) {
			return venue.ErrUnknown
		}
		last = book
		select {
		case <-latest:
		default:
		}
		latest <- book // single producer, at most one waiting image
	}
}

// askDepth asks once, without a key. Any answer that cannot be dated or read
// is no answer: the zero book. Weight and pauses belong to the address, so a
// throttled reply also stops the account's requests, and theirs stop these.
func (t *testnetReader) askDepth(ctx context.Context, tr http.RoundTripper, session uint64) venue.Book {
	var none venue.Book
	start := t.now().UTC()
	if start.UnixMilli() < t.blockedUntil.Load() {
		return none
	}
	ctx, cancel := context.WithTimeout(ctx, testnetPoll)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s?symbol=%s&limit=%d", testnetDepth, t.symbol, t.limit), nil) // all constants
	req.Header.Set("Cache-Control", "no-cache")
	res, err := tr.RoundTrip(req)
	if err != nil {
		return none
	}
	defer func() { _ = res.Body.Close() }()
	if t.throttled(res) || res.StatusCode != http.StatusOK {
		return none
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	at := t.now().UTC()
	date, undated := http.ParseTime(res.Header.Get("Date"))
	age := res.Header.Get("Age")
	if err != nil || len(data) > maxBytes || undated != nil || !currentPublicObservation(date, at) || age != "" && age != "0" {
		return none
	}
	var raw struct {
		LastUpdateID uint64
		Bids, Asks   [][]string
	}
	if !decode(data, &raw, false) {
		return none
	}
	// The exchange answered at some moment after the request left.
	book := venue.Book{Pair: t.pair, Session: session, Version: raw.LastUpdateID, At: start, Bids: bestLevels(raw.Bids, t.limit), Asks: bestLevels(raw.Asks, t.limit)}
	if !spot.ValidBook(book) {
		return none
	}
	return book
}

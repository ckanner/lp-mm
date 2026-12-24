package cex

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	testnetPair     = "BTC/USDT"
	testnetStream   = "btcusdt@depth5"
	testnetSocket   = "wss://stream.testnet.binance.vision:443/stream?streams=" + testnetStream
	testnetDepthURL = testnetOrigin + "/api/v3/depth?symbol=" + testnetSymbol + "&limit=5"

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

	// The testnet is emptied about once a month and then counts from the start.
	// A server that lags behind looks the same, but either catches up in seconds
	// or stands still. So smaller numbers are taken only after they alone have
	// come for a minute and have kept growing. Two servers that stand still at
	// different numbers, one for each channel, look like a single step.
	// Between two connections there are up to twenty seconds without any.
	testnetReset  = time.Minute
	testnetLapse  = 30 * time.Second
	testnetGrowth = 3
)

type socketDial func(context.Context, string, string) (net.Conn, error)

// Depth serves the five best levels of the testnet book from its stream and,
// while that is quiet, from the snapshot endpoint. Both number their images
// with the same lastUpdateId. A book is only as recent as the last answer of
// the exchange that contained it, so without answers it ages out as before.
// Session is the caller's generation, Version the number the exchange gave.
func (s *SpotTestnet) Depth(ctx context.Context, session uint64, consume func(venue.Book) error) error {
	tr := &http.Transport{DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, IdleConnTimeout: 30 * time.Second, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	return s.state.follow(ctx, nil, tr, session, consume)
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
	last        venue.Book
	newest      uint64    // of the smaller numbers seen since
	steps       int       // times that newest has grown since
	since, seen time.Time // of the smaller numbers
}

// admits reports whether a new connection may start with this image. The same
// number with other levels is as doubtful as a smaller one: neither tells
// which book is the later.
func (p *testnetPast) admits(b venue.Book, now time.Time) bool {
	if b.Version >= p.last.Version && !contradicts(p.last, b) {
		p.since = time.Time{}
		return true
	}
	if p.since.IsZero() || now.Before(p.seen) || now.Sub(p.seen) > testnetLapse {
		slog.Warn("测试网盘口编号没有接上已发布的编号，暂不采用，此间没有新盘口", "published", p.last.Version, "received", b.Version)
		p.since, p.newest, p.steps = now, b.Version, 0
	}
	if b.Version < p.newest {
		return false // behind even the smaller ones
	}
	if b.Version > p.newest {
		p.steps++
	}
	p.seen, p.newest = now, b.Version
	if now.Sub(p.since) < testnetReset || p.steps < testnetGrowth {
		return false
	}
	slog.Warn("测试网盘口编号满一分钟没有接上且持续增长，按测试网已重置处理，从新编号继续", "published", p.last.Version, "received", b.Version)
	p.since = time.Time{}
	return true
}

func (t *testnetState) follow(ctx context.Context, dial socketDial, tr http.RoundTripper, session uint64, consume func(venue.Book) error) error {
	if session == 0 || session > math.MaxInt64 || consume == nil {
		return venue.ErrInvalid
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, NetDialTLSContext: dial}
	conn, response, err := dialer.DialContext(ctx, testnetSocket, nil)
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
func (t *testnetState) drain(conn *websocket.Conn, session uint64, latest chan venue.Book) error {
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
		book, err := decodeBook(data, testnetPair, testnetStream, session, t.now().UTC())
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
func (t *testnetState) askDepth(ctx context.Context, tr http.RoundTripper, session uint64) venue.Book {
	var none venue.Book
	start := t.now().UTC()
	if start.UnixMilli() < t.blockedUntil.Load() {
		return none
	}
	ctx, cancel := context.WithTimeout(ctx, testnetPoll)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, testnetDepthURL, nil) // a constant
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
	book := venue.Book{Pair: testnetPair, Session: session, Version: raw.LastUpdateID, At: start, Bids: levels(raw.Bids), Asks: levels(raw.Asks)}
	if !spot.ValidBook(book) {
		return none
	}
	return book
}

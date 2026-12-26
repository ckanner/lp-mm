package cex

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var errFirstBook = errors.New("first complete book received")

func (c *Client) Depth(ctx context.Context, pair string) (venue.Book, error) {
	var book venue.Book
	err := c.Snapshots(ctx, pair, func(b venue.Book) error { book = b; return errFirstBook })
	if errors.Is(err, errFirstBook) {
		return book, nil
	}
	return venue.Book{}, err
}

// Stream reads a finite-depth combined stream. The caller owns generation
// allocation, durable publication, invalidation and reconnect backoff.
type Stream struct {
	Port        uint16
	ReadTimeout time.Duration
	Now         func() time.Time                                        // safe for concurrent reader and consumer
	dial        func(context.Context, string, string) (net.Conn, error) // unit-test net.Pipe
}

// Read uses one reader. Gorilla's default ping handler echoes ping payloads
// in pong frames. Only complete snapshots renew the frame deadline.
func (s Stream) Read(ctx context.Context, pair string, generation uint64, consume func(venue.Book) error) error {
	base, quote, _ := strings.Cut(pair, "/")
	if !asset.MatchString(base) || !asset.MatchString(quote) || base == quote || consume == nil ||
		s.Now == nil || s.Port == 0 || s.ReadTimeout <= 0 || generation == 0 || generation > math.MaxInt64 {
		return venue.ErrInvalid
	}
	stream := strings.ToLower(base+quote) + "@depth5@100ms"
	target := fmt.Sprintf("ws://127.0.0.1:%d/stream?streams=%s", s.Port, stream)
	return s.receive(ctx, target, pair, stream, generation, consume)
}

// BinanceDepth accepts only one fixed, unauthenticated origin. Complete
// five-level images have independent sequence numbers and need no delta merge.
// The testnet has its own reader, SpotTestnet.Depth.
func BinanceDepth(ctx context.Context, mode string, session uint64, consume func(venue.Book) error) error {
	if mode != "binance" || session == 0 || consume == nil {
		return venue.ErrInvalid
	}
	const stream = "btcusdt@depth5"
	s := Stream{ReadTimeout: 4 * time.Second, Now: time.Now}
	return s.receive(ctx, "wss://data-stream.binance.vision:443/stream?streams="+stream, "BTC/USDT", stream, session, consume)
}

func (s Stream) receive(ctx context.Context, target, pair, stream string, generation uint64, consume func(venue.Book) error) error {
	if ctx.Err() != nil {
		return venue.ErrUnavailable // The dialer would still resolve the name.
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, NetDialContext: s.dial}
	conn, response, err := dialer.DialContext(ctx, target, nil)
	if err != nil {
		if response != nil {
			_ = response.Body.Close()
		}
		return venue.ErrUnavailable
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() { stop(); _ = conn.Close() }()
	conn.SetReadLimit(64 << 10)
	read := func(last uint64) (venue.Book, error) {
		idle := time.AfterFunc(s.ReadTimeout, func() { _ = conn.Close() })
		kind, data, err := conn.ReadMessage()
		if !idle.Stop() || err != nil || kind != websocket.TextMessage || ctx.Err() != nil {
			return venue.Book{}, venue.ErrUnavailable
		}
		// This partial-depth feed provides no exchange timestamp. Stamp on
		// read, before persistence, and never change a buffered frame's age.
		book, err := decodeBook(data, pair, stream, generation, s.Now().UTC())
		if err != nil || book.Version <= last {
			return venue.Book{}, venue.ErrUnknown
		}
		return book, nil
	}
	first, err := read(0)
	if err != nil {
		return err
	}
	// A single reader drains the socket independently of the storage writer.
	// Only complete snapshots may replace older undelivered snapshots.
	latest := make(chan venue.Book, 1)
	done := make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		defer close(latest)
		last := first.Version
		for {
			book, err := read(last)
			if err != nil {
				readErr = err
				return
			}
			last = book.Version
			select {
			case <-latest:
			default:
			}
			latest <- book // single producer, at most one undelivered frame
		}
	}()
	defer func() { _ = conn.Close(); <-done }()
	current := func(b venue.Book) bool {
		elapsed := s.Now().Sub(b.At)
		return ctx.Err() == nil && elapsed >= 0 && elapsed < s.ReadTimeout
	}
	for book, ok := first, true; ok; book, ok = <-latest {
		if !current(book) {
			return venue.ErrUnavailable
		}
		if err := consume(book); err != nil {
			return err
		}
		if !current(book) {
			return venue.ErrUnavailable
		}
	}
	return readErr
}

func (c *Client) Snapshots(ctx context.Context, pair string, consume func(venue.Book) error) error {
	if pair != c.rules.Pair || consume == nil || !c.active(ctx, 0) {
		return venue.ErrInvalid
	}
	generation := c.session.Add(1)
	return c.stream.Read(ctx, pair, generation, func(b venue.Book) error {
		if !c.inbound(ctx) || generation != c.session.Load() {
			return venue.ErrUnknown
		}
		return consume(b)
	})
}

func decodeBook(data []byte, pair, stream string, session uint64, at time.Time) (venue.Book, error) {
	return decodeDepth(data, pair, stream, 5, session, at)
}

func decodeDepth(data []byte, pair, stream string, limit int, session uint64, at time.Time) (venue.Book, error) {
	var raw struct {
		Stream string
		Data   struct {
			LastUpdateID uint64
			Bids, Asks   [][]string
		}
	}
	if !decode(data, &raw, true) || raw.Stream != stream {
		return venue.Book{}, venue.ErrUnknown
	}
	book := venue.Book{Pair: pair, Session: session, Version: raw.Data.LastUpdateID, At: at,
		Bids: bestLevels(raw.Data.Bids, limit), Asks: bestLevels(raw.Data.Asks, limit)}
	if !spot.ValidBook(book) {
		return venue.Book{}, venue.ErrUnknown
	}
	return book, nil
}

func levels(raw [][]string) []venue.Level { return bestLevels(raw, 5) }

func bestLevels(raw [][]string, limit int) []venue.Level {
	if len(raw) > limit {
		return nil
	}
	out := make([]venue.Level, 0, len(raw))
	for _, pair := range raw {
		if len(pair) != 2 {
			return nil
		}
		price, err1 := amount.ParsePositive(pair[0], amount.MaxScale)
		qty, err2 := amount.ParsePositive(pair[1], amount.MaxScale)
		if err1 != nil || err2 != nil {
			return nil
		}
		out = append(out, venue.Level{Price: price, Quantity: qty})
	}
	return out
}

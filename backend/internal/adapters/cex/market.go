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
	Now         func() time.Time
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
	var last uint64
	for {
		idle := time.AfterFunc(s.ReadTimeout, func() { _ = conn.Close() })
		kind, data, err := conn.ReadMessage()
		if !idle.Stop() || err != nil || kind != websocket.TextMessage || ctx.Err() != nil {
			return venue.ErrUnavailable
		}
		// Partial-depth messages contain no exchange timestamp. At is the
		// local UTC receipt time, never a fabricated exchange event time.
		book, err := decodeBook(data, pair, stream, generation, s.Now().UTC())
		if err != nil || book.Version <= last {
			return venue.ErrUnknown
		}
		last = book.Version // Full snapshots may skip update IDs.
		if err := consume(book); err != nil {
			return err
		}
		// A slow consumer can leave old frames buffered on the socket.
		// Reconnect instead of timestamping the backlog as fresh depth.
		if elapsed := s.Now().Sub(book.At); elapsed < 0 || elapsed >= s.ReadTimeout {
			return venue.ErrUnavailable
		}
	}
}

func (c *Client) Snapshots(ctx context.Context, pair string, consume func(venue.Book) error) error {
	if pair != c.rules.Pair || consume == nil {
		return venue.ErrInvalid
	}
	generation := c.session.Add(1)
	return c.stream.Read(ctx, pair, generation, func(b venue.Book) error {
		if generation != c.session.Load() {
			return venue.ErrUnknown
		}
		return consume(b)
	})
}

func decodeBook(data []byte, pair, stream string, session uint64, at time.Time) (venue.Book, error) {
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
		Bids: levels(raw.Data.Bids), Asks: levels(raw.Data.Asks)}
	if !spot.ValidBook(book) {
		return venue.Book{}, venue.ErrUnknown
	}
	return book, nil
}

func levels(raw [][]string) []venue.Level {
	if len(raw) > 5 {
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

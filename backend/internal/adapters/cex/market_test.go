package cex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const frame = `{"stream":"btcusdt@depth5@100ms","data":{"lastUpdateId":22,"bids":[["69999","2"]],"asks":[["70000.01","1.23456789"]]}}`

type hijacker struct {
	*httptest.ResponseRecorder
	socket net.Conn
}

func (h hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.socket, bufio.NewReadWriter(bufio.NewReader(h.socket), bufio.NewWriter(h.socket)), nil
}

// Test the client against in-memory duplex pipes. Real TCP is independently
// exercised in the tagged integration suite, outside unit coverage.
func websocketFeed(t *testing.T, write func(*websocket.Conn)) *Client {
	t.Helper()
	c, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Error("expected public socket only") })
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	c.stream.dial = func(_ context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "127.0.0.1:7" {
			t.Error(network, addr)
		}
		client, server := net.Pipe()
		wg.Go(func() {
			defer func() { _ = server.Close() }()
			r, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = r.Body.Close() }()
			if r.URL.Path != "/stream" || r.URL.Query().Get("streams") != "btcusdt@depth5@100ms" || r.Header.Get("X-MBX-APIKEY") != "" {
				t.Error("wrong public snapshot endpoint or private data sent")
			}
			if write == nil {
				_, _ = io.WriteString(server, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
				return
			}
			up := websocket.Upgrader{}
			conn, err := up.Upgrade(hijacker{httptest.NewRecorder(), server}, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			write(conn)
		})
		return client, nil
	}
	return c
}

func TestFullBooks(t *testing.T) {
	c := websocketFeed(t, func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(frame))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.Replace(frame, ":22", ":75", 1)))
	})
	ctx := t.Context()
	got, err := c.Depth(ctx, "BTC/USDT")
	if err != nil || got.Session != 1 || got.Version != 22 || got.At != now || got.Asks[0].Quantity != value("1.23456789") {
		t.Fatal(got, err)
	}
	stop := errors.New("storage failed")
	var versions []uint64
	err = c.Snapshots(ctx, "BTC/USDT", func(b venue.Book) error {
		if b.Session != 2 {
			t.Fatalf("unexpected session %d", b.Session)
		}
		versions = append(versions, b.Version)
		if b.Version == 75 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || !slices.Equal(versions, []uint64{22, 75}) {
		t.Fatal(err, versions)
	}
	if _, err := c.Depth(ctx, "BTC/USD"); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestBookIsolation(t *testing.T) {
	c := websocketFeed(t, nil)
	if _, err := c.Depth(t.Context(), "BTC/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	dup := websocketFeed(t, func(conn *websocket.Conn) {
		for range 2 {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(frame))
		}
	})
	count := 0
	err := dup.Snapshots(t.Context(), "BTC/USDT", func(venue.Book) error { count++; return nil })
	if !errors.Is(err, venue.ErrUnknown) || count != 1 {
		t.Fatal(count, err)
	}
	binary := websocketFeed(t, func(conn *websocket.Conn) { _ = conn.WriteMessage(websocket.BinaryMessage, []byte(frame)) })
	if _, err := binary.Depth(t.Context(), "BTC/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"{", strings.Replace(frame, `"lastUpdateId"`, `"U":21,"u":22,"lastUpdateId"`, 1), strings.Replace(frame, "btcusdt", "ethusdt", 1), strings.Replace(frame, "69999", "75000", 1),
		strings.Replace(frame, `["69999","2"]`, `["69999"]`, 1), strings.Replace(frame, "1.23456789", "1e-8", 1),
		strings.Replace(frame, `["69999","2"]`, strings.Repeat(`["69999","2"],`, 5)+`["69999","2"]`, 1),
		strings.Replace(frame, `"lastUpdateId":22`, `"lastUpdateId":2,"lastUpdateId":22`, 1),
	} {
		if _, err := decodeBook([]byte(bad), "BTC/USDT", "btcusdt@depth5@100ms", 1, now); !errors.Is(err, venue.ErrUnknown) {
			t.Fatal(bad, err)
		}
	}
}

func TestCancelBlockedSnapshot(t *testing.T) {
	connected := make(chan struct{})
	exited := make(chan struct{})
	c := websocketFeed(t, func(conn *websocket.Conn) {
		defer close(exited)
		close(connected)
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _, _ = conn.ReadMessage()
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.Depth(ctx, "BTC/USDT"); done <- err }()
	select {
	case <-connected:
		cancel()
	case <-ctx.Done():
		t.Fatal("connection not established")
	}
	select {
	case err := <-done:
		if !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stuck read after cancellation")
	}
	<-exited
}

func TestIdleAndSuperseded(t *testing.T) {
	c := websocketFeed(t, func(conn *websocket.Conn) {
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, _, _ = conn.ReadMessage()
	})
	c.stream.ReadTimeout = 25 * time.Millisecond
	if _, err := c.Depth(t.Context(), "BTC/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	if err := c.stream.Read(t.Context(), "BTC/USDT", 0, nil); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	fresh := websocketFeed(t, func(conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(frame))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.Replace(frame, ":22", ":23", 1)))
	})
	count := 0
	err := fresh.Snapshots(t.Context(), "BTC/USDT", func(venue.Book) error {
		count++
		if count > 1 {
			t.Fatal("old generation reached consumer")
		}
		_, err := fresh.Depth(t.Context(), "BTC/USDT")
		return err
	})
	if !errors.Is(err, venue.ErrUnknown) || count != 1 {
		t.Fatal(err, count)
	}
}

func FuzzDepthEnvelope(f *testing.F) {
	f.Add([]byte(frame))
	f.Add([]byte("null"))
	f.Add([]byte{255})
	f.Add([]byte(strings.Replace(frame, "70000.01", "0", 1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		book, err := decodeBook(data, "BTC/USDT", "btcusdt@depth5@100ms", 1, now)
		if err == nil && (book.Session != 1 || book.Version == 0 || book.Pair != "BTC/USDT" ||
			len(book.Bids) == 0 || len(book.Asks) == 0 || len(book.Bids) > 5 || len(book.Asks) > 5 ||
			book.Bids[0].Price.Cmp(book.Asks[0].Price) >= 0) {
			t.Fatal("invalid book survived decoding")
		}
	})
}

func TestSlowConsumerCannotRefreshBufferedFrames(t *testing.T) {
	for _, elapsed := range []time.Duration{time.Second, -time.Microsecond} {
		c := websocketFeed(t, func(conn *websocket.Conn) {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(frame))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.Replace(frame, ":22", ":75", 1)))
		})
		var delta atomic.Int64
		c.stream.Now = func() time.Time { return now.Add(time.Duration(delta.Load())) }
		c.stream.ReadTimeout = time.Second
		frames := 0
		err := c.Snapshots(t.Context(), "BTC/USDT", func(b venue.Book) error {
			delta.Add(int64(elapsed))
			frames++
			return nil
		})
		if !errors.Is(err, venue.ErrUnavailable) || frames != 1 {
			t.Fatal(err, frames)
		}
	}
}

// The peer sends a burst while persistence of the first frame is blocked.
// Its final ping can only be answered if the reader drained the whole burst.
func TestLatestOnlyWhilePersisting(t *testing.T) {
	acknowledged := make(chan struct{})
	c := websocketFeed(t, func(conn *websocket.Conn) {
		for v := 22; v <= 32; v++ {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(strings.Replace(frame, ":22", fmt.Sprintf(":%d", v), 1))); err != nil {
				return
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		conn.SetPongHandler(func(string) error { close(acknowledged); return nil })
		_ = conn.WriteControl(websocket.PingMessage, []byte("drained"), time.Now().Add(time.Second))
		_, _, _ = conn.ReadMessage()
	})
	var offset atomic.Int64
	c.stream.Now = func() time.Time { return now.Add(time.Duration(offset.Load())) }
	c.stream.ReadTimeout = time.Second
	stop := errors.New("collected")
	var versions []uint64
	err := c.Snapshots(t.Context(), "BTC/USDT", func(b venue.Book) error {
		versions = append(versions, b.Version)
		if b.Version == 22 {
			select {
			case <-acknowledged:
			case <-time.After(2 * time.Second):
				return errors.New("socket stalled behind writer")
			}
			offset.Store(int64(200 * time.Millisecond))
			return nil
		}
		if !b.At.Equal(now) {
			t.Fatal("queued frame retimestamped", b.At)
		}
		return stop
	})
	if !errors.Is(err, stop) || !slices.Equal(versions, []uint64{22, 32}) {
		t.Fatal(versions, err)
	}
}

func TestExpiredBeforeConsume(t *testing.T) {
	c := websocketFeed(t, func(conn *websocket.Conn) { _ = conn.WriteMessage(websocket.TextMessage, []byte(frame)) })
	var count atomic.Int32
	c.stream.Now = func() time.Time {
		if count.Add(1) == 1 {
			return now
		}
		return now.Add(time.Minute)
	}
	if _, err := c.Depth(t.Context(), "BTC/USDT"); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}

// A name is resolved even for a call that was canceled before it began, and the
// question outlives the call.
func TestCanceledBeforeDial(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dialed := 0
	dial := func(context.Context, string, string) (net.Conn, error) { dialed++; return nil, io.EOF }
	s := Stream{Port: 7, ReadTimeout: time.Second, Now: time.Now, dial: dial}
	if err := s.Read(ctx, "BTC/USDT", 1, nilBook(t)); err != venue.ErrUnavailable || dialed != 0 {
		t.Fatal("stream", err, dialed)
	}
	if err := newExchange(t, nil, nil).client.bitcoin.follow(ctx, dial, nil, 1, nilBook(t)); err != venue.ErrUnavailable || dialed != 0 {
		t.Fatal("testnet", err, dialed)
	}
}

func TestBinanceReadOnlyDepth(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The testnet reads its own book through SpotTestnet.Depth.
	for _, mode := range []string{"testnet", "binance", "mainnet", "http://localhost"} {
		err := BinanceDepth(ctx, mode, 1, func(venue.Book) error { t.Fatal("canceled subscription"); return nil })
		if want := map[bool]error{true: venue.ErrUnavailable, false: venue.ErrInvalid}[mode == "binance"]; !errors.Is(err, want) {
			t.Fatal(mode, err)
		}
	}
	if _, err := decodeBook([]byte(strings.ReplaceAll(frame, "@100ms", "")), "BTC/USDT", "btcusdt@depth5", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
}

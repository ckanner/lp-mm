//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/gorilla/websocket"
)

// The peer is a loopback test server. The packet format exercises only a
// dedicated full-depth stream. No customer identifiers or order frames exist.
func TestMarketLoopbackPersistence(t *testing.T) {
	d, _, _ := marketSchema(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	k := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
	apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	var attempts, pongs atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" || r.URL.RawQuery != "streams=btcusdt@depth5@100ms" || r.Header.Get("Authorization") != "" {
			t.Errorf("invalid request %q", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = ws.Close() }()
		i := attempts.Add(1)
		if i == 2 {
			// A partial update must not be interpreted as a complete replacement.
			_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"U":11,"u":14,"b":[["10","1"]],"a":[]}`))
			return
		}
		seq := 10
		if i == 3 {
			seq = 2
		}
		if i != 1 && i != 3 {
			t.Error("too many attempts")
			return
		}
		payload := fmt.Sprintf(`{"stream":"btcusdt@depth5@100ms","data":{"lastUpdateId":%d,"bids":[["69999","0.5"]],"asks":[["70000","0.25"],["70001","0.4"]]}}`, seq)
		_ = ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		_ = ws.WriteControl(websocket.PingMessage, []byte("proof"), time.Now().Add(time.Second))
		ws.SetPongHandler(func(s string) error {
			if s == "proof" {
				pongs.Add(1)
			}
			if i == 1 {
				return errors.New("scripted disconnect")
			}
			return nil
		})
		_ = ws.WriteMessage(websocket.TextMessage, []byte(payload))
		_, _, _ = ws.ReadMessage()
	}))
	defer peer.Close()
	addr := peer.Listener.Addr().(*net.TCPAddr)
	if !addr.IP.IsLoopback() {
		t.Fatal("loopback expected")
	}
	r := cex.Replay{Source: k, Stream: cex.Stream{Port: uint16(addr.Port), ReadTimeout: 3 * time.Second, Now: time.Now}, RetryFloor: time.Millisecond, RetryCap: 10 * time.Millisecond}
	var sessions []*marketdata.Session
	var failures int
	err := r.Run(ctx, postgres.New(d.a), func(u cex.Update) {
		if u.Err != nil {
			failures++
			if failures == 2 && !errors.Is(u.Err, venue.ErrUnknown) {
				t.Fatalf("delta not rejected: %v", u.Err)
			}
			expect(t, d.b, "(SELECT NOT active FROM market_heads WHERE venue='alpha')")
			return
		}
		n := int(u.Session.ID())
		sessions = append(sessions, u.Session)
		if n == 1 && u.Version == 10 {
			assertFeed(t, u.Session, 10)
			return
		}
		if n != 3 || u.Version != 2 {
			t.Fatal(n, u.Version)
		}
		assertFeed(t, sessions[0], 0)
		assertFeed(t, u.Session, 2)
		expect(t, d.b, "(SELECT generation=3 AND sequence_no=2 FROM market_books)")
		cancel()
	})
	if !errors.Is(err, context.Canceled) || len(sessions) != 2 || attempts.Load() != 3 || failures != 3 || pongs.Load() < 1 {
		t.Fatal(err, len(sessions), attempts.Load(), failures, pongs.Load())
	}
	assertFeed(t, sessions[1], 0)
	t.Logf("loopback attempts=%d pongs=%d full=1/10 delta-rejected=2 full=3/2 closed", attempts.Load(), pongs.Load())
}

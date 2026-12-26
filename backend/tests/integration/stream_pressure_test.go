//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

const streamPeers = 5
const streamFrames = 20

type streamSample struct {
	final  time.Time
	images int
}

// Multiple complete-snapshot subscriptions persist to separate generations.
// A slow consumer may skip intermediate images, but never regress or miss
// the newest one. Only this local fixture can dial the loopback test port.
func streamBurst(t *testing.T, ctx context.Context, d *database, fire <-chan struct{}, wg *sync.WaitGroup, n int) chan streamSample {
	t.Helper()
	ready := make(chan struct{}, n)
	samples := make(chan streamSample, n)
	cfg, err := pgxpool.ParseConfig(os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	cfg.ConnConfig = d.cfg.Copy()
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	requireOK(t, err)
	t.Cleanup(pool.Close)
	repo := postgres.New(pool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/stream?streams=btcusdt@depth5@100ms" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected subscription")
			return
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = c.Close() }()
		for i := 1; i <= streamFrames; i++ {
			if i == 2 {
				select {
				case <-ctx.Done():
					return
				case <-fire:
				}
			}
			body := fmt.Sprintf(`{"stream":"btcusdt@depth5@100ms","data":{"lastUpdateId":%d,"bids":[["69990","1"]],"asks":[["%d","1"]]}}`, i, 70000+i)
			if err := c.WriteMessage(websocket.TextMessage, []byte(body)); err != nil {
				t.Error(err)
				return
			}
		}
		_ = c.SetReadDeadline(time.Now().Add(8 * time.Second))
		_, _, _ = c.ReadMessage()
	}))
	t.Cleanup(server.Close)
	port := uint16(server.Listener.Addr().(*net.TCPAddr).Port)
	for i := range n {
		k := market.Source{Venue: fmt.Sprintf("socket-%d", i), Pair: btcRisk.Instrument}
		apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
		s, err := marketdata.Open(ctx, repo, k)
		requireOK(t, err)
		wg.Go(func() {
			stop := errors.New("last image")
			reader := cex.Stream{Port: port, ReadTimeout: 8 * time.Second, Now: time.Now}
			var last uint64
			count := 0
			err := reader.Read(ctx, k.Pair, s.ID(), func(b venue.Book) error {
				if b.Version <= last || len(b.Asks) != 1 || b.Asks[0].Price.String() != fmt.Sprint(70000+b.Version) {
					return venue.ErrConflict
				}
				if err := s.Receive(ctx, b); err != nil {
					return err
				}
				last = b.Version
				count++
				if last == 1 {
					ready <- struct{}{}
				}
				if last == streamFrames {
					samples <- streamSample{final: time.Now(), images: count}
					return stop
				}
				return nil
			})
			book, e := s.Current(ctx)
			if err != stop || e != nil || book.Source != k || book.Version != streamFrames || count < 2 || book.Asks[0].Price.String() != "70020" {
				t.Errorf("lost terminal image at %s count=%d err=%v/%v", k.Venue, count, err, e)
			}
			if err := s.Close(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	for range n {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("subscriptions not ready")
		}
	}
	return samples
}

func TestRoutingStreamPressure(t *testing.T) {
	x := routingFixture(t, venue.Buy, [3]string{"fee", "slippage", "winner"}, true)
	d := x.d
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	fire := make(chan struct{})
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	streamBurst(t, ctx, d.database, fire, &wg, streamPeers)
	begin := make(chan struct{})
	pids := make([]int32, streamPeers)
	results := make(chan outcome, streamPeers)
	for i := range streamPeers {
		q := orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}, nil)
		c := connect(t, d.cfg)
		pids[i] = int32(c.PgConn().PID())
		intent := orders.Intent{ClientOrderID: fmt.Sprintf("load-%d", i), QuoteID: q.QuoteID, Quantity: "0.01", SeenPrice: q.Levels[0].Price}
		wg.Go(func() {
			select {
			case <-begin:
			case <-ctx.Done():
				return
			}
			results <- apply(ctx, c, executeOrder(d.scope, intent, &orders.Receipt{}))
		})
	}
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, `SELECT entity_id FROM quote_guards WHERE entity_id='issuer' FOR UPDATE`)
	requireOK(t, err)
	close(begin)
	for {
		var n int
		requireOK(t, tx.QueryRow(ctx, `SELECT count(*) FROM unnest($1::int[]) AS t(pid) WHERE cardinality(pg_blocking_pids(pid))>0`, pids).Scan(&n))
		if n == streamPeers {
			break
		}
		select {
		case <-time.After(time.Millisecond):
		case <-ctx.Done():
			t.Fatal("no overlap")
		case r := <-results:
			t.Fatal("unfenced order", r.err)
		}
	}
	start := time.Now()
	close(fire)
	requireOK(t, tx.Commit(ctx))
	for range streamPeers {
		select {
		case r := <-results:
			r.check(t, nil, false)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	expect(t, d.a, `(SELECT count(*)=5 FROM customer_trades) AND (SELECT net=-0.05 FROM positions)`)
	wakes, err := postgres.New(d.b).DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, orderClock(t, d.database), postgres.RiskWake{}, 2)
	requireOK(t, err)
	if len(wakes) != 1 || wakes[0].Key != btcRisk {
		t.Fatal("unmerged risk wake", wakes)
	}
	requireOK(t, x.gate.Sync(ctx, postgres.New(d.b)))
	r := x.start(t)
	out, err := r.Run(ctx, x.gate, x.req, x.revs)
	const winner = "kraken-fixture"
	if !errors.Is(err, venue.ErrUnknown) || out.Plan.Order.Key.Venue != winner || out.Plan.Order.Quantity.String() != "0.05" {
		t.Fatal("incorrect net routing", out, err)
	}
	lost := time.Since(start)
	x.sims[winner].Reconnect()
	if p := routedProbe(t, r, "probe1"); p.Reason != hedge.Empty {
		t.Fatal(p)
	}
	assertPending(t, d.b, btcRisk, "0.05", "0")
	for i := range x.sources {
		x.sources[i].Route.Enabled = false
	}
	fresh := x.start(t)
	if p := routedProbe(t, fresh, "probe2"); p.Reason != hedge.Received || p.Assessment.State != venue.Filled || p.Order != out.Plan.Order {
		t.Fatal(p)
	}
	x.reconcile(t, fresh, winner, "0.35", streamPeers)
	wg.Wait()
	expect(t, d.a, `(SELECT count(*)=5 FROM market_heads WHERE venue LIKE 'socket-%' AND NOT active AND sequence_no=20)`)
	t.Logf("WS clients=%d images=%d final=%d blocked=%d orders=5 hedge=1 lost_reply_after=%s reconciled_after=%s", streamPeers, streamPeers*streamFrames, streamFrames, len(pids), lost, time.Since(start))
}

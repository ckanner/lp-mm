package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"golang.org/x/sync/errgroup"
)

type depthReader func(context.Context, string, uint64, func(venue.Book) error) error

var errDepthDisconnected = errors.New("行情连接已断开")

// A transport failure ends the generation and its lease. Reopen only the
// market connection; database, inventory and order errors are not retries.
func reconnectMarket(ctx context.Context, pause time.Duration, run func() error) error {
	for {
		err := run()
		if !errors.Is(err, errDepthDisconnected) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		pause = min(2*pause, 15*time.Second)
	}
}

// The testnet is one source, and its streams end more often than those of the
// exchange itself. The first attempt follows almost at once. Attempts that
// keep failing wait longer, up to fifteen seconds. A run that held for a
// while was no failure, so it starts over. That is at most one connection
// every ten seconds in the long run, against 300 per five minutes allowed.
const (
	testnetFirstPause = 500 * time.Millisecond
	testnetLastPause  = 15 * time.Second
	testnetHeld       = 10 * time.Second
)

// jitter takes away up to half of a pause.
func jitter(pause time.Duration) time.Duration { return pause - rand.N(pause/2) }

func reconnectTestnet(ctx context.Context, run func() error) error {
	pause := testnetFirstPause
	for {
		opened := time.Now()
		err := run()
		if !errors.Is(err, errDepthDisconnected) {
			return err
		}
		if time.Since(opened) >= testnetHeld {
			pause = testnetFirstPause
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(jitter(pause)):
		}
		pause = min(2*pause, testnetLastPause)
	}
}

func (r Runtime) reconnect(ctx context.Context, run func() error) error {
	if r.Market == "testnet" {
		return reconnectTestnet(ctx, run)
	}
	return reconnectMarket(ctx, time.Second, run)
}

func (r persistentService) streamBooks(ctx context.Context, generation int64, start func(context.Context) error, read depthReader, readers *sync.WaitGroup) error {
	g, c := errgroup.WithContext(ctx)
	first := make(chan struct{})
	var once sync.Once
	g.Go(func() error {
		publish := func(b market.Snapshot) error {
			if r.sandbox != nil {
				b.SandboxUntil = r.sandbox.OrderExpiryUS()
			}
			// Without a usable range the book still shows, but nothing trades.
			b.Peg = r.pegs.current(time.Now())
			if err := r.source.PublishBook(c, b); errors.Is(err, postgres.ErrBusy) {
				// Whoever needs a price stops by its age. One book is no reason
				// to end the worker, and with it the hedges.
				slog.WarnContext(c, "行情写入等锁超时，跳过这一批", "version", b.Version, "error", err)
				return nil
			} else if err != nil {
				return err
			}
			once.Do(func() { close(first) })
			return nil
		}
		var err error
		if r.mode == "multi" {
			err = multiplex(c, generation, read, publish, readers)
		} else {
			var version uint64
			err = read(c, r.mode, uint64(generation), func(v venue.Book) error {
				if v.Pair != symbol || v.Session != uint64(generation) {
					return venue.ErrUnknown
				}
				// A confirmed book keeps the exchange's number but has a new
				// time. Every stored row needs a number of its own.
				if version++; r.mode == "testnet" {
					v.Version = version
				}
				return publish(snapshotOf(r.mode, generation, v))
			})
		}
		if errors.Is(err, venue.ErrUnknown) || errors.Is(err, venue.ErrUnavailable) {
			return errDepthDisconnected
		}
		return err
	})
	g.Go(func() error {
		select {
		case <-c.Done():
			return nil
		case <-first:
			return start(c)
		}
	})
	return g.Wait()
}

package bootstrap

import (
	"context"
	"errors"
	"sync"
	"time"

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
			if err := r.source.PublishBook(c, b); err != nil {
				return err
			}
			once.Do(func() { close(first) })
			return nil
		}
		var err error
		if r.mode == "multi" {
			err = multiplex(c, generation, read, publish, readers)
		} else {
			err = read(c, r.mode, uint64(generation), func(v venue.Book) error {
				if v.Pair != symbol || v.Session != uint64(generation) {
					return venue.ErrUnknown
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

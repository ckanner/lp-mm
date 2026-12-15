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

var errDepthDisconnected = errors.New("币安盘口已断开")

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

func (r persistentService) streamBooks(ctx context.Context, generation int64, start func(context.Context) error, read depthReader) error {
	g, c := errgroup.WithContext(ctx)
	first := make(chan struct{})
	var once sync.Once
	g.Go(func() error {
		err := read(c, r.mode, uint64(generation), func(v venue.Book) error {
			b := market.Snapshot{Source: feed(), Origin: r.mode, Session: generation, Version: int64(v.Version), At: v.At}
			if r.sandbox != nil {
				b.SandboxUntil = r.sandbox.OrderExpiryUS()
			}
			for _, l := range v.Bids {
				b.Bids = append(b.Bids, market.Level(l))
			}
			for _, l := range v.Asks {
				b.Asks = append(b.Asks, market.Level(l))
			}
			if err := r.source.PublishBook(c, b); err != nil {
				return err
			}
			once.Do(func() { close(first) })
			return nil
		})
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

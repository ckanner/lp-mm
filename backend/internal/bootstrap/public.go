package bootstrap

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func liveDepth(ctx context.Context, mode string, generation uint64, consume func(venue.Book) error) error {
	if mode == "bitstamp" || mode == "kraken" || slices.Contains(pegSources, mode) {
		return cex.PublicDepth(ctx, mode, generation, consume)
	}
	return cex.BinanceDepth(ctx, mode, generation, consume)
}

func snapshotOf(origin string, generation int64, v venue.Book) market.Snapshot {
	b := market.Snapshot{Source: feed(), Origin: origin, Session: generation, Version: int64(v.Version), At: v.At}
	for _, l := range v.Bids {
		b.Bids = append(b.Bids, market.Level(l))
	}
	for _, l := range v.Asks {
		b.Asks = append(b.Asks, market.Level(l))
	}
	return b
}

type publicSelection struct {
	latest [3]market.Snapshot
	head   market.Snapshot
}

// The source sequence numbers have incompatible units. Allocate one local
// sequence for this lease without changing the winning capture time.
func (s *publicSelection) update(index int, b market.Snapshot, now time.Time, publish func(market.Snapshot) error) error {
	previous := s.latest[index]
	if b.Origin == "" {
		s.latest[index].Origin = ""
		if previous.Origin == "" || previous.Origin != s.head.Origin {
			return nil
		}
	} else {
		if b.Version <= previous.Version || b.At.Before(previous.At) || !b.Complete(5) || b.At.After(now) || now.Sub(b.At) >= 4*time.Second {
			return s.update(index, market.Snapshot{}, now, publish)
		}
		s.latest[index] = b
	}
	// A better but older book cannot be committed after the head. Exclude
	// it before ranking so a healthy new frame can still be published.
	eligible := s.latest
	for i, v := range eligible {
		if v.At.Before(s.head.At) {
			eligible[i].Origin = ""
		}
	}
	for _, q := range []string{"0.05", "0.001"} {
		best, ok := pricing.BestReference(eligible[:], feed(), fixed(q), now, 4*time.Second)
		if !ok {
			continue
		}
		if best.Origin == s.head.Origin && best.Origin != b.Origin {
			return nil
		}
		best.Version = s.head.Version + 1
		best.OriginSince = s.head.OriginSince
		if best.Origin != s.head.Origin {
			best.OriginSince = best.Version
		}
		if err := publish(best); err != nil {
			return err
		}
		s.head = best
		return nil
	}
	// Never retain a formerly selected book after its depth disappears.
	if s.head.Origin != "" {
		return venue.ErrUnavailable
	}
	return nil
}

type publicEvent struct {
	index int
	book  market.Snapshot
}

func pushPublic(ctx context.Context, events chan<- publicEvent, e publicEvent) error {
	select {
	case events <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func multiplex(ctx context.Context, generation int64, read depthReader, publish func(market.Snapshot) error, workers *sync.WaitGroup) error {
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan publicEvent)
	for i, mode := range [...]string{"binance", "bitstamp", "kraken"} {
		workers.Go(func() {
			_ = reconnectMarket(c, time.Second, func() error {
				_ = read(c, mode, uint64(generation), func(v venue.Book) error {
					if v.Pair != symbol || v.Session != uint64(generation) {
						return venue.ErrUnknown
					}
					return pushPublic(c, events, publicEvent{i, snapshotOf(mode, generation, v)})
				})
				if err := pushPublic(c, events, publicEvent{index: i}); err != nil {
					return err
				}
				return errDepthDisconnected
			})
		})
	}
	var s publicSelection
	for {
		select {
		case <-c.Done():
			return c.Err()
		case e := <-events:
			if err := s.update(e.index, e.book, time.Now(), publish); err != nil {
				return err
			}
		}
	}
}

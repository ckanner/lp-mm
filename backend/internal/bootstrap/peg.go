package bootstrap

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const pegSymbol = market.StableDollar

const pegRecent = 3 * time.Second

// Three independent public books. One usable source is enough. Two that
// disagree are worse than none.
var pegSources = []string{"bitstamp-usdt", "coinbase-usdt", "kraken-usdt"}

// pegBoard keeps the latest image of each source. An outage needs no callback:
// the image keeps its own time and stops counting after four seconds.
type pegBoard struct {
	mu     sync.Mutex
	latest map[string]venue.Book
	last   market.Peg
}

func (p *pegBoard) put(source string, b venue.Book) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b.At.After(p.latest[source].At) {
		p.latest[source] = b
	}
}

// current is the lowest bid and the highest ask of every source seen within
// four seconds, dated by the oldest of them. An image older than three seconds
// sets the rate only when no source is more recent, so that one slow source does
// not shorten its life. Such an image still takes part in the comparison. The caller compares both ends with the
// approved band. The zero value stops quoting and trading. It never turns
// into one dollar.
func (p *pegBoard) current(now time.Time) market.Peg {
	if p == nil {
		return market.Peg{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// Twice the approved fifty basis points, because the sums of bid and ask
	// stand for twice the middle price.
	spread := fixed("0.01")
	var next market.Peg
	var names []string
	var failed error
	low, high := fixed("0"), fixed("0")
	limit := marketSignalTTL
	for _, b := range p.latest {
		if age := now.Sub(b.At); age >= 0 && age < pegRecent {
			limit = pegRecent
		}
	}
	for _, source := range pegSources {
		b := p.latest[source]
		age := now.Sub(b.At)
		if b.At.IsZero() || age < 0 || age >= marketSignalTTL {
			continue
		}
		bid, ask := b.Bids[0].Price, b.Asks[0].Price
		sum, err := bid.Add(ask)
		failed = errors.Join(failed, err)
		if low.Sign() == 0 {
			low, high = sum, sum
		}
		low, high = low.Min(sum), high.Max(sum)
		if age >= limit {
			continue
		}
		if len(names) == 0 {
			next.Bid, next.Ask, next.At = bid, ask, b.At
		}
		next.Bid, next.Ask = next.Bid.Min(bid), next.Ask.Max(ask)
		if b.At.Before(next.At) {
			next.At = b.At
		}
		names = append(names, strings.TrimSuffix(source, "-usdt"))
	}
	gap, err := high.Sub(low)
	if len(names) == 0 || errors.Join(failed, err) != nil || gap.Cmp(spread) > 0 {
		return market.Peg{}
	}
	next.At = next.At.UTC().Truncate(time.Microsecond)
	next.Until, next.Sources, next.Version = next.At.Add(market.PegTTL), strings.Join(names, ","), p.last.Version
	if next != p.last {
		next.Version++
	}
	p.last = next
	return next
}

// watchPeg polls independently of the BTC route. Each feed enforces its own
// request budget and HTTP 429 pause, so a fixed retry interval is enough.
func watchPeg(ctx context.Context, read depthReader, workers *sync.WaitGroup) *pegBoard {
	p := &pegBoard{latest: map[string]venue.Book{}}
	for _, source := range pegSources {
		workers.Go(func() {
			for ctx.Err() == nil {
				_ = read(ctx, source, 1, func(b venue.Book) error {
					if b.Pair != pegSymbol || len(b.Bids) == 0 || len(b.Asks) == 0 {
						return venue.ErrUnknown
					}
					p.put(source, b)
					return nil
				})
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
		})
	}
	return p
}

package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// dollarFeed is the market on which conversions could be hedged. It lies at the
// same exchange as the feed of the institutions and shares nothing else with it.
func dollarFeed() market.Source {
	return market.Source{Venue: feed().Venue, Pair: market.StableDollar}
}

func dollarPolicy() market.Policy {
	return market.Policy{Enabled: true, TTL: market.BookTTL, MaxLevels: 20, Hours: catalog.Calendar{Always: true}}
}

// The market can be missing for days. A line every five minutes says so.
const dollarRemind = 5 * time.Minute

// followDollars keeps that book in a row, a generation and numbers of its own.
// The institutions need none of it, so whatever goes wrong here closes the row,
// is told and tried again. It never ends the worker.
func (r persistentService) followDollars(ctx context.Context) {
	var told time.Time
	_ = reconnectTestnet(ctx, func() error {
		err := r.dollarSession(ctx)
		if ctx.Err() == nil && time.Since(told) >= dollarRemind {
			told = time.Now()
			slog.WarnContext(ctx, "测试网 USDT/USD 行情不可用，持续重试，不影响机构报价与对冲", "error", err)
		}
		return errDepthDisconnected
	})
}

func (r persistentService) dollarSession(ctx context.Context) error {
	generation, err := r.source.OpenFeed(ctx, dollarFeed())
	if err != nil {
		return err
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		closeFeed(clean, func() error { return r.trading.CloseFeed(clean, dollarFeed(), generation) })
	}()
	var version uint64
	return r.sandbox.DollarDepth(ctx, uint64(generation), func(v venue.Book) error {
		version++
		v.Version = version
		b := snapshotOf("testnet", generation, v)
		b.Source = dollarFeed()
		// SandboxUntil stays empty: the grant was given for bitcoin, and nobody
		// may trade on this row. The real range stands beside the testnet's own
		// price, which is never used to value anything.
		b.Peg = r.pegs.current(time.Now())
		err := r.source.PublishBook(ctx, b)
		if errors.Is(err, postgres.ErrBusy) {
			slog.WarnContext(ctx, "测试网 USDT/USD 行情写入等锁超时，跳过这一批", "version", b.Version, "error", err)
			return nil
		}
		return err
	})
}

package bootstrap

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Only the explicitly configured testnet worker is given this capability.
// The seed path reads its wallet, no API process receives a sender.
type testnetVenue interface {
	venue.Sender
	venue.OrderLookup
	UID() int64
	OrdersEnabled() bool
	OrderExpiryUS() int64
	ExpiresUS() int64
	PreflightOnly() bool
	// The exchange may refuse all requests until this time.
	PausedUntil() time.Time
	PauseUntil(time.Time)
	Batch() string
	// Snapshot also reports the taker rate the account really pays.
	Snapshot(context.Context) (spot.Rules, []venue.Balance, amount.Decimal, error)
	Validate(context.Context, venue.Order) error
	// Statement is the account as the exchange itself lists it, without
	// what happened before the given time.
	Statement(context.Context, time.Time) (recon.Sheet, error)
	// Depth is the public book of the same exchange. It needs no key, but
	// shares the request allowance of this address.
	Depth(context.Context, uint64, func(venue.Book) error) error
	// DollarDepth is that of USDT/USD, as long as the exchange lists the pair.
	DollarDepth(context.Context, uint64, func(venue.Book) error) error
}

// tradeWatch remembers when a signed call last got a usable answer. It is the
// only evidence for the trading interface on the health page. A failure is
// not recorded: the last success simply ages out.
type tradeWatch struct {
	testnetVenue
	answered atomic.Int64
}

// The worker reads the account every five seconds and saves at that pace.
const tradeSignalTTL = 15 * time.Second

func (w *tradeWatch) note(err error) {
	if err == nil {
		w.answered.Store(time.Now().UnixMicro())
	}
}

func (w *tradeWatch) Snapshot(ctx context.Context) (spot.Rules, []venue.Balance, amount.Decimal, error) {
	rules, wallet, rate, err := w.testnetVenue.Snapshot(ctx)
	w.note(err)
	return rules, wallet, rate, err
}

func (w *tradeWatch) Validate(ctx context.Context, o venue.Order) error {
	err := w.testnetVenue.Validate(ctx, o)
	w.note(err)
	return err
}

func (w *tradeWatch) Lookup(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	e, err := w.testnetVenue.Lookup(ctx, k)
	w.note(err)
	return e, err
}

func (w *tradeWatch) Fills(ctx context.Context, k venue.Key) ([]venue.Fill, error) {
	fills, err := w.testnetVenue.Fills(ctx, k)
	w.note(err)
	return fills, err
}

func (w *tradeWatch) save(ctx context.Context, store publishSignal) error {
	us := w.answered.Load()
	if us == 0 {
		return nil
	}
	at := time.UnixMicro(us).UTC()
	return store(ctx, "binance-trade", ops.Signal{State: "ONLINE", At: at, Until: at.Add(tradeSignalTTL)})
}

func sandboxID(s testnetVenue) string {
	if s == nil {
		return ""
	}
	return keyDigest([]byte(fmt.Sprintf("binance-spot-testnet/%d/%s", s.UID(), s.Batch())))
}

package bootstrap

import (
	"context"
	"fmt"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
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
	Batch() string
	// Snapshot also reports the taker rate the account really pays.
	Snapshot(context.Context) (spot.Rules, []venue.Balance, amount.Decimal, error)
	Validate(context.Context, venue.Order) error
}

func sandboxID(s testnetVenue) string {
	if s == nil {
		return ""
	}
	return keyDigest([]byte(fmt.Sprintf("binance-spot-testnet/%d/%s", s.UID(), s.Batch())))
}

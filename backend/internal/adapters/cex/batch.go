package cex

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// RetireBatch permanently fences this client's synthetic account. After
// maintenance or a reset, even an empty result from a fresh batch says
// nothing about an earlier submission. Retain the old reservation for review.
func (c *Client) RetireBatch(ctx context.Context) error {
	c.retired.Store(true)
	c.session.Add(1)
	if w := c.window; w != nil {
		return w.Store.RetireVenueBatch(ctx, w.Scope)
	}
	return nil
}

type AccountSnapshot struct {
	Venue, Account     string
	Started, Completed time.Time
	Balances           []venue.Balance
}

// ObserveAccount uses query START as the conservative stock waterline.
// Completion is a latency diagnostic, never evidence of freshness.
func (c *Client) ObserveAccount(ctx context.Context) (AccountSnapshot, error) {
	started := c.now().UTC().Truncate(time.Microsecond)
	rows, err := c.Balances(ctx)
	if err != nil {
		return AccountSnapshot{}, err
	}
	end := c.now().UTC().Truncate(time.Microsecond)
	if started.UnixMicro() <= 0 || end.Before(started) || c.retired.Load() {
		return AccountSnapshot{}, venue.ErrUnavailable
	}
	return AccountSnapshot{Venue: localVenue, Account: c.account, Started: started, Completed: end, Balances: rows}, nil
}

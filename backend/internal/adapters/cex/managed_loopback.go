package cex

import (
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// NewManagedLoopback keeps the numeric loopback transport and synthetic
// signing convention. The registry accepts colons but not slashes. The two
// account namespaces are deliberately distinct, even for the same batch.
// Continue to recover old orders with their original NewLoopback instance.
func NewManagedLoopback(origin, batch, alias string, rules spot.Rules, now func() time.Time) (*Client, error) {
	c, err := NewLoopback(origin, batch, alias, rules, now)
	if err != nil {
		return nil, err
	}
	// NewLoopback forbids colons in either component. Never truncate, fold
	// case or reuse a legacy identity to make a name fit.
	account := "loopback:" + batch + ":" + alias
	if !catalog.ValidSubject(account) {
		return nil, venue.ErrInvalid
	}
	c.account = account
	return c, nil
}

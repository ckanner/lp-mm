//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

// Whatever the market waits for, on the way to its commit or in it, it waits for no
// longer than a second. Nothing is stored then, and the caller hears that it may
// try again.
func TestMarketWaits(t *testing.T) {
	m := openCoinMarket(t)
	publish := func(ctx context.Context) error { return m.store.PublishBook(ctx, m.book(t, "0.9995", "1.0005")) }
	for _, c := range []struct {
		name, lock string
		write      func(context.Context) error
	}{
		{"book behind its row", "SELECT FROM market_heads FOR UPDATE", publish},
		{"commit behind the conversions", "SELECT FROM wallet_convert_states FOR UPDATE", publish},
		{"session that begins", "SELECT FROM market_heads FOR UPDATE", func(ctx context.Context) error {
			_, err := m.store.OpenFeed(ctx, m.key)
			return err
		}},
		{"session that ends", "SELECT FROM market_heads FOR UPDATE", func(ctx context.Context) error {
			return m.store.CloseFeed(ctx, m.key, m.session)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := m.b.Begin(t.Context())
			requireOK(t, err)
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			_, err = tx.Exec(t.Context(), c.lock)
			requireOK(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			began := time.Now()
			err = c.write(ctx)
			if waited := time.Since(began); !errors.Is(err, postgres.ErrBusy) || waited < time.Second || waited > 2*time.Second {
				t.Fatal(waited, err)
			}
			requireOK(t, tx.Rollback(t.Context()))
			m.publish(t, "0.9995", "1.0005")
		})
	}
}

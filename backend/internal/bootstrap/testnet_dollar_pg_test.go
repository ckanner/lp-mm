//go:build integration && pgrestart

package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// The seed sets the row up, the login of the worker writes it, and nobody can
// trade on it, not even while the same process holds a lease with its number.
func testDollarMarket(t *testing.T, base string) {
	root := trialCluster(t, base)
	ctx := t.Context()
	pool := func(action string) *pgxpool.Pool {
		cfg, err := Runtime{Root: root, Action: action}.connection()
		checkLocal(t, err)
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		checkLocal(t, err)
		t.Cleanup(p.Close)
		return p
	}
	owner := pool("migrate")
	_, err := Runtime{Root: root, Action: "migrate"}.prepare(ctx, owner, runtimeDeps{})
	checkLocal(t, err)
	v := newFixture()
	cfg := persistentExample(t)
	cfg.Market, cfg.Sandbox = "testnet", v
	checkLocal(t, persistentSeed(ctx, cfg, owner))
	db := postgres.New(pool("worker"))
	r := persistentService{mode: "testnet", sandbox: v, localSites: &localSites{trading: db, source: localStore{db}}, pegs: &pegBoard{latest: map[string]venue.Book{}}}
	row := func() string {
		t.Helper()
		var s string
		checkLocal(t, owner.QueryRow(ctx, `SELECT concat_ws(' ',h.generation,h.sequence_no,h.active,b.generation,b.sequence_no,b.levels->>'Origin',b.levels ? 'SandboxUntil',
 b.levels#>>'{Peg,Sources}',jsonb_array_length(b.levels->'Bids'),jsonb_array_length(b.levels->'Asks'))
 FROM market_heads h LEFT JOIN market_books b USING(venue,pair) WHERE h.pair='USDT/USD'`).Scan(&s))
		return s
	}
	if s := row(); s != "0 0 f" {
		t.Fatal("not set up by the seed", s)
	}
	admitted := func() error {
		var generation int64
		skip := new(any)
		return owner.QueryRow(ctx, persistentMarket(), dollarFeed().Venue, market.StableDollar, "USDT", issuer).Scan(&generation, skip, skip, skip, skip, skip, skip, skip, skip, skip, skip, skip, skip, skip, skip)
	}
	checkLocal(t, singleton(ctx, pool("worker"), func(ctx context.Context, pin pinGeneration) error {
		for generation := int64(1); generation <= 2; generation++ {
			v.dollars = func(ctx context.Context, session uint64, send func(venue.Book) error) error {
				for range 2 {
					r.pegs.put("kraken-usdt", pegBook(time.Now().UTC(), "0.9988", "0.9989"))
					b := dollarBook(session, 9650223)
					for i := range int64(19) {
						b.Bids = append(b.Bids, venue.Level{Price: fixed(fmt.Sprintf("0.%05d", 99921-i)), Quantity: fixed("1")})
						b.Asks = append(b.Asks, venue.Level{Price: fixed(fmt.Sprintf("0.%05d", 99925+i)), Quantity: fixed("1")})
					}
					if err := send(b); err != nil {
						return err
					}
				}
				if s := row(); s != fmt.Sprintf("%d 2 t %d 2 testnet f kraken 20 20", generation, generation) {
					t.Error(s)
				}
				if err := pin(ctx, int64(session)); err != nil {
					return err
				}
				if err := admitted(); !errors.Is(err, pgx.ErrNoRows) {
					t.Error("trading on a market without a grant", err)
				}
				// The grant is all that is missing, or the refusal would prove nothing.
				if _, err := owner.Exec(ctx, "UPDATE market_books SET levels=levels||jsonb_build_object('SandboxUntil',9000000000000000) WHERE pair='USDT/USD'"); err != nil {
					return err
				}
				checkLocal(t, admitted())
				return venue.ErrUnavailable
			}
			if err := r.dollarSession(ctx); err != venue.ErrUnavailable {
				return err
			}
			if s := row(); s[:5] != fmt.Sprintf("%d 2 f", generation) {
				t.Error("left open", s)
			}
		}
		return nil
	}))
}

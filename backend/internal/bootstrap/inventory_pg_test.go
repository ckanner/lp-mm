//go:build integration && pgrestart

package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Only a current balance of both assets permits a quote or an order. A price
// alone, an expired balance and one asset of the pair never do.
func testUnknownInventory(t *testing.T) {
	root := trialCluster(t)
	ctx := t.Context()
	rt := Runtime{Root: root, Action: "migrate"}
	config, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(ctx, config)
	checkLocal(t, err)
	defer owner.Close()
	_, err = rt.prepare(ctx, owner, runtimeDeps{})
	checkLocal(t, err)
	v := newFixture()
	cfg := persistentExample(t)
	cfg.Market, cfg.Sandbox = "testnet", v
	checkLocal(t, persistentSeed(ctx, cfg, owner))
	x, err := persistentScenario(cfg)
	checkLocal(t, err)
	db := postgres.New(owner)
	r := persistentService{mode: "testnet", sandbox: v, localSites: &localSites{localScenario: x, trading: db, control: db, source: localStore{db}}, db: localCluster{control: owner, trading: owner, ops: owner}}
	set := func(sql string) {
		t.Helper()
		_, err := owner.Exec(ctx, sql)
		checkLocal(t, err)
	}
	checkLocal(t, singleton(ctx, owner, func(ctx context.Context, pin pinGeneration) error {
		generation, err := db.OpenFeed(ctx, feed())
		if err != nil {
			return err
		}
		b := localBook(generation, 1, time.Now().UTC().Truncate(time.Microsecond))
		b.Origin, b.Peg.Until, b.SandboxUntil = "testnet", b.At.Add(market.PegTTL), v.OrderExpiryUS()
		if err = errors.Join(db.PublishBook(ctx, b), pin(ctx, generation)); err != nil {
			return err
		}
		place, err := trialCustomer(ctx, r, venue.Buy)
		if err != nil {
			return err
		}
		for _, state := range []struct{ name, spoil, restore string }{
			{"refresh required", "UPDATE hedge_inventory SET refresh_required=true", "UPDATE hedge_inventory SET refresh_required=false"},
			{"one asset", "UPDATE hedge_inventory SET refresh_required=(asset='BTC')", "UPDATE hedge_inventory SET refresh_required=false"},
			{"expired", "UPDATE hedge_inventory SET observed_us=observed_us-120000000,expires_us=expires_us-120000000", "UPDATE hedge_inventory SET (observed_us,changed_us,expires_us)=(SELECT at,at,at+60000000 FROM (SELECT (extract(epoch FROM now())*1000000)::bigint AS at))"},
		} {
			set(state.spoil)
			in := r.marketInputs(ctx)(issuer)
			if !in.InventoryUnknown || in.Live[feed()] != generation || len(in.Observations) != 0 {
				t.Fatal(state.name, in)
			}
			scope := orders.Scope{Entity: issuer, Institution: "client", Actor: "buyer", Subject: "client", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true, CanTrade: true, CanQuote: true}
			err := db.WithinFacts(ctx, func(f *postgres.Facts) error {
				_, err := f.RequestQuote(ctx, in.WithMarket(scope), orders.Request{Pair: symbol, Side: "BUY", Quantity: "0.001"})
				return err
			})
			if !errors.Is(err, orders.ErrInventory) {
				t.Fatal(state.name, "quoted", err)
			}
			set(state.restore)
			if r.marketInputs(ctx)(issuer).InventoryUnknown {
				t.Fatal(state.name, "did not recover")
			}
		}
		return db.WithinFacts(ctx, place)
	}))
}

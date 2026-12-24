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

// Public prices come without a venue account. The books open empty, nothing is
// attributed to anybody, and no quote is possible until an account reports.
func testPublicSeed(t *testing.T, base string) {
	root := trialCluster(t, base)
	ctx := t.Context()
	rt := Runtime{Root: root, Action: "migrate"}
	config, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(ctx, config)
	checkLocal(t, err)
	defer owner.Close()
	_, err = rt.prepare(ctx, owner, runtimeDeps{})
	checkLocal(t, err)
	// Only the prices of the book are the harness's own here.
	harness := func(session int64, at time.Time) market.Snapshot {
		syntheticBook = testBook
		defer func() { syntheticBook = "" }()
		b := localBook(session, 1, at)
		b.Origin, b.Peg.Until = "kraken", at.Add(market.PegTTL)
		return b
	}
	t.Cleanup(func() { syntheticBook = testBook })
	syntheticBook = ""
	cfg := persistentExample(t)
	checkLocal(t, persistentSeed(ctx, cfg, owner))
	var journals, recipients, inventory, accounts int
	checkLocal(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM journals), (SELECT count(*) FROM registry_recipients),
		(SELECT count(*) FROM hedge_inventory), (SELECT count(*) FROM ledger_accounts)`).Scan(&journals, &recipients, &inventory, &accounts))
	if journals != 0 || recipients != 0 || inventory != 0 || accounts == 0 {
		t.Fatal("made up a record", journals, recipients, inventory, accounts)
	}
	x, err := persistentScenario(cfg)
	checkLocal(t, err)
	db := postgres.New(owner)
	r := persistentService{localSites: &localSites{localScenario: x, trading: db, control: db, source: localStore{db}}, db: localCluster{control: owner, trading: owner, ops: owner}}
	checkLocal(t, singleton(ctx, owner, func(ctx context.Context, pin pinGeneration) error {
		generation, err := db.OpenFeed(ctx, feed())
		if err != nil {
			return err
		}
		at := time.Now().UTC().Truncate(time.Microsecond)
		b := harness(generation, at)
		if err = errors.Join(db.PublishBook(ctx, b), pin(ctx, generation)); err != nil {
			return err
		}
		in := r.marketInputs(ctx)(issuer)
		if !in.InventoryUnknown || in.Live[feed()] != generation {
			t.Fatal("inventory without an account", in)
		}
		scope := orders.Scope{Entity: issuer, Institution: "client", Actor: "buyer", Subject: "client", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true, CanTrade: true, CanQuote: true}
		err = db.WithinFacts(ctx, func(f *postgres.Facts) error {
			_, err := f.RequestQuote(ctx, in.WithMarket(scope), orders.Request{Pair: symbol, Side: "BUY", Quantity: "0.001"})
			return err
		})
		if !errors.Is(err, orders.ErrInventory) {
			t.Fatal("quoted without an account", err)
		}
		return nil
	}))
}

// Only a current balance of both assets permits a quote or an order. A price
// alone, an expired balance and one asset of the pair never do.
func testUnknownInventory(t *testing.T, base string) {
	root := trialCluster(t, base)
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
	// What the testnet account of the first installation reported.
	v.wallets[0].Available, v.wallets[1].Available = fixed("1.001"), fixed("9955.82")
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
		if err = errors.Join(err, trialLadder(ctx, r, venue.Buy), trialLadder(ctx, r, venue.Sell)); err != nil {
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

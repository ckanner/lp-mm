//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

func extendSchema(t *testing.T, d *database, name string) (string, string) {
	t.Helper()
	raw, err := os.ReadFile("../../db/migrations/" + name + ".sql")
	requireOK(t, err)
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok || !strings.Contains(up, "-- +goose Up") {
		t.Fatal("malformed migration", name)
	}
	requireOK(t, d.migrate(t.Context(), up))
	return up, down
}

// explainTrades applies the one part of 00037 that adds the stored credit of a
// trade to the material. Cases that stop at an earlier migration need it to
// reconcile any trade at all.
func explainTrades(t *testing.T, d *database) {
	t.Helper()
	raw, err := os.ReadFile("../../db/migrations/00037_wallet_ledger.sql")
	requireOK(t, err)
	_, rest, a := strings.Cut(string(raw), "-- Trade material:")
	patch, _, b := strings.Cut(rest, "-- End of trade material.")
	if !a || !b {
		t.Fatal("trade material not found in 00037")
	}
	requireOK(t, d.migrate(t.Context(), "--"+patch))
}
func catalogSchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d, _, _ := executionSchema(t)
	up, down := extendSchema(t, d, "00003_catalog")
	return d, up, down
}
func catalogFixture(t *testing.T) (catalog.Key, catalog.Product, catalog.Observation) {
	t.Helper()
	k := catalog.Key{Entity: "issuer", Institution: "client", Pair: "BTC/EUR"}
	now := time.Now().UTC()
	from, until := now.Add(-time.Minute), now.Add(time.Minute)
	p := catalog.Product{Enabled: true, PrecisionSet: true, QuantityScale: 8, AmountScale: 2, PriceScale: 2, Spot: "BTC/USDT", FX: "EUR/USD",
		Hours:      catalog.Calendar{Sessions: []catalog.Window{{Start: from.UnixMicro(), End: until.UnixMicro()}}},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "approved", HoldingLimit: "7009", PermitAnchor: true, Rate: "1", Lower: "0.99", Upper: "1.01"}}
	m := catalog.Observation{Entity: "issuer", Asset: "USDT", Source: "approved", InventoryKnown: true, Price: units(t, "1"), High: units(t, "1"), Origin: "fixture", Version: 1, Inventory: units(t, "30"), At: from, Until: until}
	return k, p, m
}
func instrumentWrite(k catalog.Key, p catalog.Product, rev int64, actor string) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutInstrument(ctx, k, p, rev, actor)
	}
}
func fiatWrite(entity string, enabled bool, rev int64, actor string) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, entity, "EUR", enabled, rev, actor)
	}
}
func TestCatalogMigrationAndEntitlements(t *testing.T) {
	d, up, down := catalogSchema(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('instrument_versions') IS NULL AND to_regclass('fiat_versions') IS NULL AND to_regclass('customer_trades') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	k, p, m := catalogFixture(t)
	reader := postgres.New(d.b)
	assertDenied := func(k catalog.Key) {
		t.Helper()
		plan, err := reader.ResolveProduct(ctx, k, m)
		if !errors.Is(err, catalog.ErrDisabled) || plan != (catalog.Plan{}) {
			t.Fatal(k, plan, err)
		}
	}
	assertDenied(k)
	apply(ctx, d.a, instrumentWrite(k, p, 0, "first")).check(t, nil, false)
	assertDenied(k)
	apply(ctx, d.a, fiatWrite("other", true, 0, "first")).check(t, nil, false)
	assertDenied(k)
	apply(ctx, d.a, fiatWrite(k.Entity, true, 0, "treasury")).check(t, nil, false)
	route, err := reader.ResolveProduct(ctx, k, m)
	requireOK(t, err)
	if route.Revision != 1 || route.FiatRevision != 1 || route.FXOp != catalog.Divide || route.Spot != "BTC/USDT" || route.AnchorRate.String() != "1" {
		t.Fatal(route)
	}
	other := k
	other.Institution = "neighbor"
	assertDenied(other)
	apply(ctx, d.a, instrumentWrite(other, p, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, instrumentWrite(k, catalog.Product{}, 1, "withdraw")).check(t, nil, false)
	assertDenied(k)
	if _, err = reader.ResolveProduct(ctx, other, m); err != nil {
		t.Fatal(err)
	}
	apply(ctx, d.a, fiatWrite(k.Entity, false, 1, "treasury")).check(t, nil, false)
	assertDenied(other)
	apply(ctx, d.a, fiatWrite(k.Entity, true, 2, "treasury")).check(t, nil, false)
	assertDenied(k)
	route, err = reader.ResolveProduct(ctx, other, m)
	if err != nil || route.FiatRevision != 3 {
		t.Fatal(route, err)
	}
	apply(ctx, d.a, instrumentWrite(k, p, 1, "obsolete")).check(t, postgres.ErrConflict, false)
	expect(t, d.b, "(SELECT count(*) FROM instrument_versions)=3 AND (SELECT count(*) FROM fiat_versions)=4")
	for _, q := range []string{"DELETE FROM instrument_versions", "UPDATE fiat_versions SET enabled=true"} {
		_, err = d.b.Exec(ctx, q)
		code(t, err, "LP003")
	}
	code(t, d.migrate(ctx, down), "LP007")
	expect(t, d.b, "(SELECT definition->>'FX' FROM instrument_versions WHERE institution_id='client' AND revision=1)='EUR/USD'")
}

func TestCatalogEditorsSerialize(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		d, _, _ := catalogSchema(t)
		k, p, m := catalogFixture(t)
		revised := p
		revised.PriceScale = 4
		_, b := d.contend(t, instrumentWrite(k, p, 0, "holder"), instrumentWrite(k, revised, 0, "waiter"), rollback)
		want, scale, actor := postgres.ErrConflict, 2, "holder"
		if rollback {
			want, scale, actor = nil, 4, "waiter"
		}
		b.check(t, want, false)
		_, b = d.contend(t, fiatWrite(k.Entity, true, 0, "holder"), fiatWrite(k.Entity, true, 0, "waiter"), rollback)
		b.check(t, want, false)
		expect(t, d.a, "(SELECT count(*) FROM instrument_versions)=1 AND (SELECT actor FROM instrument_versions)=$1 AND (SELECT actor FROM fiat_versions)=$1", actor)
		got, err := postgres.New(d.b).ResolveProduct(t.Context(), k, m)
		if err != nil || got.PriceScale != scale || got.Revision != 1 || got.FiatRevision != 1 {
			t.Fatal(got, err)
		}
	}
}

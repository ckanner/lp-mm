package catalog_test

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

func TestResolvedRouteCannotChangeLegs(t *testing.T) {
	v, m := sample(t, "USDT")
	p, err := v.Resolve(asOf, m)
	if err != nil || !p.Valid() {
		t.Fatal(p, err)
	}
	for _, change := range []func(*catalog.Plan){
		func(x *catalog.Plan) { x.FX = "USD/EUR"; x.FXOp = catalog.Multiply },
		func(x *catalog.Plan) { x.Spot = "BTC/USDC" },
		func(x *catalog.Plan) { x.PriceScale = 19 },
		func(x *catalog.Plan) { x.Revision = 0 },
		func(x *catalog.Plan) { x.AnchorAsset = "USD" },
		func(x *catalog.Plan) { x.FiatRevision = 0 },
	} {
		x := p
		change(&x)
		if x.Valid() {
			t.Fatal(x)
		}
	}
	spot := catalog.Plan{Key: p.Key, Revision: 1, Spot: "BTC/EUR"}
	if spot.Valid() {
		t.Fatal("direct fiat spot was inferred")
	}
	spot.Pair = "BTC/USDT"
	spot.Spot = spot.Pair
	if !spot.Valid() {
		t.Fatal(spot)
	}
}

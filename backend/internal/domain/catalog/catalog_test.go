package catalog_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

// Our simulation windows and anchor band are fixture values, never defaults.
var asOf = time.Date(2026, 7, 6, 9, 0, 0, 0, time.UTC)

func decimal(t *testing.T, x string) amount.Decimal {
	t.Helper()
	d, e := amount.Parse(x, 18)
	if e != nil {
		t.Fatal(e)
	}
	return d
}
func sample(t *testing.T, asset string) (catalog.Version, catalog.Observation) {
	one := decimal(t, "1")
	return catalog.Version{Key: catalog.Key{Entity: "desk", Institution: "client", Pair: "BTC/EUR"}, Revision: 3, FiatRevision: 9, FiatEnabled: true,
			Product: catalog.Product{Enabled: true, PrecisionSet: true, Spot: "BTC/" + asset, FX: "EUR/USD", QuantityScale: 8, PriceScale: 2, AmountScale: 2,
				Hours:      catalog.Calendar{Sessions: []catalog.Window{{Start: asOf.UnixMicro(), End: asOf.Add(time.Hour).UnixMicro()}}},
				Settlement: catalog.Stable{Asset: asset, Source: "risk-" + asset, HoldingLimit: "1000", Approved: true, SettlementApproved: true, PermitAnchor: true, Rate: "1", Lower: "0.99", Upper: "1.01"}}},
		catalog.Observation{Entity: "desk", Asset: asset, Source: "risk-" + asset, Price: one, High: one, Origin: "kraken", Version: 1, At: asOf, Until: asOf.Add(time.Hour), InventoryKnown: true, Inventory: one}
}
func denied(t *testing.T, v catalog.Version, m catalog.Observation, at time.Time, want error) {
	t.Helper()
	if got, err := v.Resolve(at, m); !errors.Is(err, want) || got != (catalog.Plan{}) {
		t.Fatalf("unexpected route %+v, err=%v want %v", got, err, want)
	}
}

func TestFiatMatrix(t *testing.T) {
	for _, c := range []struct {
		currency, fx string
		op           catalog.Conversion
		places       int
	}{
		{"USD", "", catalog.NoFX, 2}, {"EUR", "EUR/USD", catalog.Divide, 2}, {"GBP", "GBP/USD", catalog.Divide, 2}, {"AUD", "AUD/USD", catalog.Divide, 2},
		{"JPY", "USD/JPY", catalog.Multiply, 0}, {"CAD", "USD/CAD", catalog.Multiply, 2}, {"CHF", "USD/CHF", catalog.Multiply, 2},
		{"HKD", "USD/HKD", catalog.Multiply, 2}, {"SGD", "USD/SGD", catalog.Multiply, 2},
	} {
		v, m := sample(t, "USDT")
		v.Pair, v.Product.FX, v.Product.AmountScale = "BTC/"+c.currency, c.fx, c.places
		if c.currency == "USD" {
			v.Product.Hours = catalog.Calendar{Always: true}
		}
		if err := v.Product.Validate(v.Key); err != nil {
			t.Fatal(c, err)
		}
		got, err := v.Resolve(asOf, m)
		if err != nil || got.Key != v.Key || got.Revision != 3 || got.FiatRevision != 9 || got.FX != c.fx || got.FXOp != c.op || got.AnchorRate != m.Price || got.AnchorAsset != "USDT" || got.Spot != "BTC/USDT" || got.AmountScale != c.places || got.PriceScale != 2 || got.QuantityScale != 8 {
			t.Fatal(c, got, err)
		}
		next := asOf.Add(time.Hour)
		m.Until = next.Add(time.Hour)
		if c.currency != "USD" {
			denied(t, v, m, next, catalog.ErrClosed)
		} else if _, err = v.Resolve(next, m); err != nil {
			t.Fatal(err)
		}
		v.Product.AmountScale++
		denied(t, v, m, asOf, catalog.ErrInvalid)
		v.Product.AmountScale--
		v.FiatEnabled = false
		denied(t, v, m, asOf, catalog.ErrDisabled)
		v.FiatEnabled = true
		v.Product.FX = "GBP/JPY"
		denied(t, v, m, asOf, catalog.ErrInvalid)
	}
}
func TestSpotAndStableRoutes(t *testing.T) {
	v, m := sample(t, "USDT")
	v.Pair = "BTC/USDT"
	v.Product.FX = ""
	v.Product.AmountScale = 8
	v.FiatEnabled = false
	v.Product.Hours = catalog.Calendar{Always: true}
	denied(t, v, m, asOf, catalog.ErrInvalid)
	a := &v.Product.Settlement
	a.PermitAnchor = false
	a.Rate, a.Lower, a.Upper = "", "", ""
	got, err := v.Resolve(asOf, m)
	if err != nil || got.FX != "" || got.Spot != v.Pair || got.AnchorAsset != "" || got.FiatRevision != 0 || got.AnchorRate.Sign() != 0 || got.AmountScale != 8 {
		t.Fatal(got, err)
	}
	directBand(t, v, m)
	for _, stable := range []string{"USDT", "USDC", "RLUSD"} {
		v, m := sample(t, stable)
		v.Pair = stable + "/EUR"
		v.Product.Spot = ""
		got, err := v.Resolve(asOf, m)
		if err != nil || got.Spot != "" || got.FX != "EUR/USD" || got.AnchorAsset != stable {
			t.Fatal(got, err)
		}
		v.Pair = stable + "/USD"
		v.Product.FX = ""
		got, err = v.Resolve(asOf, m)
		if err != nil || got.Spot != "" || got.FX != "" || got.FXOp != catalog.NoFX || got.AnchorAsset != stable {
			t.Fatal(got, err)
		}
		v.Product.Spot = stable + "/USDT"
		denied(t, v, m, asOf, catalog.ErrInvalid)
	}
}
func TestNewAssetRequiresApproval(t *testing.T) {
	for _, coin := range []string{"RLUSD", "USDC"} {
		v, m := sample(t, coin)
		for _, change := range []func(*catalog.Product){
			func(p *catalog.Product) { p.Settlement.Approved = false }, func(p *catalog.Product) { p.Settlement.PermitAnchor = false },
			func(p *catalog.Product) { p.Settlement.SettlementApproved = false }, func(p *catalog.Product) { p.Settlement.Source = "" },
			func(p *catalog.Product) { p.Settlement.HoldingLimit = "" }, func(p *catalog.Product) { p.Settlement.Asset = "USD" },
			func(p *catalog.Product) { p.Settlement.Rate = "" }, func(p *catalog.Product) { p.Settlement.Upper = "0.999" },
			func(p *catalog.Product) { p.Settlement.Lower = "1.1" }, func(p *catalog.Product) { p.Settlement.Rate = "NaN" },
			func(p *catalog.Product) { p.Spot = "BTC/USDT" }, func(p *catalog.Product) { p.Spot = "" },
			func(p *catalog.Product) { p.FX = "" }, func(p *catalog.Product) { p.FX = "USD/EUR" },
			func(p *catalog.Product) { p.Hours = catalog.Calendar{Always: true} }, func(p *catalog.Product) { p.PrecisionSet = false },
			func(p *catalog.Product) { p.PriceScale = 19 }, func(p *catalog.Product) { p.QuantityScale = -1 },
		} {
			x := v
			change(&x.Product)
			denied(t, x, m, asOf, catalog.ErrInvalid)
		}
		for _, change := range []func(*catalog.Observation){
			func(m *catalog.Observation) { m.Asset = "USDT" }, func(m *catalog.Observation) { m.Source = "risk-USDT" },
			func(m *catalog.Observation) { m.At = asOf.Add(time.Microsecond) }, func(m *catalog.Observation) { m.Until = asOf },
			func(m *catalog.Observation) { m.Entity = "another" }, func(m *catalog.Observation) { m.InventoryKnown = false },
			func(m *catalog.Observation) { m.Inventory = m.Inventory.Neg() }, func(m *catalog.Observation) { m.Price = amount.Decimal{} },
			func(m *catalog.Observation) { m.High = amount.Decimal{} }, func(m *catalog.Observation) { m.High = decimal(t, "0.9999") },
			func(m *catalog.Observation) { m.Origin = "" }, func(m *catalog.Observation) { m.Version = 0 },
		} {
			x := m
			change(&x)
			denied(t, v, x, asOf, catalog.ErrEvidence)
		}
		m.Inventory = decimal(t, "1000.0000001")
		denied(t, v, m, asOf, catalog.ErrLimit)
		m.Inventory = decimal(t, "1000")
		for _, price := range []string{"0.98999999", "1.01000001"} {
			m.Price, m.High = decimal(t, price), decimal(t, price)
			denied(t, v, m, asOf, catalog.ErrDepegged)
		}
		for _, price := range []string{"0.99", "1.01", "1"} {
			m.Price, m.High = decimal(t, price), decimal(t, price)
			got, err := v.Resolve(asOf, m)
			if err != nil || got.AnchorRate.String() != "1" {
				t.Fatal(got, err)
			}
		}
	}
}

func TestDisabledAndCalendar(t *testing.T) {
	v, m := sample(t, "USDT")
	for _, bad := range []string{"", "BTC/EUR/USD", "USD/EUR", "x/Y", "BTC/BTC", "BTC/CNY", "BTC/" + strings.Repeat("Z", 13)} {
		invalid := v
		invalid.Pair = bad
		denied(t, invalid, m, asOf, catalog.ErrInvalid)
	}
	v.Revision = 0
	denied(t, v, m, asOf, catalog.ErrDisabled)
	v.Product = catalog.Product{}
	if v.Product.Validate(v.Key) != nil {
		t.Fatal("withdrawal must stay possible")
	}
	denied(t, v, m, asOf, catalog.ErrDisabled)
	v.Product.PriceScale = 1
	if v.Product.Validate(v.Key) == nil {
		t.Fatal("disabled revision retained partial economics")
	}
	for _, c := range []catalog.Calendar{{}, {Always: true, Sessions: []catalog.Window{{Start: 1, End: 4}}},
		{Sessions: []catalog.Window{{Start: 2, End: 7}, {Start: 6, End: 9}}}, {Sessions: []catalog.Window{{Start: 1, End: 1}}}} {
		if c.Valid() || c.Open(asOf) {
			t.Fatal(c)
		}
	}
	w := catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 4}, {Start: 6, End: 9}}}
	for _, i := range []int64{0, 1, 3, 4, 5, 6, 8, 9} {
		if w.Open(time.UnixMicro(i)) != (i == 1 || i == 3 || i == 6 || i == 8) {
			t.Fatal(i)
		}
	}
}

// A pair priced and settled in USDT has no anchor, yet a depegged USDT stops it
// just the same. Both ends of the observed range count.
func directBand(t *testing.T, v catalog.Version, m catalog.Observation) {
	t.Helper()
	for _, tc := range []struct {
		lower, upper, bid, ask string
		want                   error
	}{
		{"", "", "0.995", "1.005", nil}, {"", "", "0.99499999", "1", catalog.ErrDepegged}, {"", "", "1", "1.00500001", catalog.ErrDepegged},
		{"", "", "1.006", "1.006", catalog.ErrDepegged}, {"", "", "0.994", "0.994", catalog.ErrDepegged}, {"", "", "0.9989", "0.9989", nil},
		{"", "", "0.9989", "0.9988", catalog.ErrEvidence}, {"", "", "0", "1", catalog.ErrEvidence}, {"", "", "1", "0", catalog.ErrEvidence},
		{"0.998", "", "0.9979", "0.998", catalog.ErrDepegged}, {"0.99", "", "0.9901", "1", nil}, {"", "1.001", "1", "1.0011", catalog.ErrDepegged},
		{"1.001", "1.001", "1.001", "1.001", nil}, {"1.002", "1.001", "1.001", "1.001", catalog.ErrInvalid}, {"0", "", "1", "1", catalog.ErrInvalid},
		{"", "-1", "1", "1", catalog.ErrInvalid}, {"x", "", "1", "1", catalog.ErrInvalid},
	} {
		v.Product.Settlement.Lower, v.Product.Settlement.Upper = tc.lower, tc.upper
		m.Price, m.High = decimal(t, tc.bid), decimal(t, tc.ask)
		if tc.want != nil {
			denied(t, v, m, asOf, tc.want)
			continue
		}
		got, err := v.Resolve(asOf, m)
		if err != nil || got.AnchorAsset != "" || got.PegLower.Cmp(m.Price) > 0 || got.PegUpper.Sign() <= 0 || tc.lower == "" && got.PegLower.String() != catalog.DefaultLower {
			t.Fatal(tc, got, err)
		}
	}
	v.Product.Settlement.Lower, v.Product.Settlement.Upper = "", ""
	v.Product.Settlement.Rate = "1"
	denied(t, v, m, asOf, catalog.ErrInvalid)
}

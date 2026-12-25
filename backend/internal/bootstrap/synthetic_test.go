//go:build simulation

package bootstrap

import (
	"bytes"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// The harness links the same two values into its own binary.
const testBook = `{"SyntheticBids":["69990:1"],"SyntheticAsks":["70000:0.05","70039.96:0.05","70079.96:1"],"SyntheticPeg":"0.9999:1.0001",` +
	`"SyntheticStock":["2","200000"],"SyntheticVenue":"合成盘口","SyntheticWallet":"bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3",` +
	`"SyntheticDeal":{"Lot":"0.05","Spot":"70000","Price":"70070","Cost":"3500","Amount":"3503.5","Delivered":"-0.05","Filled":"0.02","Open":"0.03","Spent":"1400","Held":"2100","Free":["2.02","196500"],"Stated":"2.03"}}`

// withoutBook leaves the program as an ordinary build of it would be.
func withoutBook(t *testing.T) {
	t.Helper()
	syntheticBook = ""
	t.Cleanup(func() { syntheticBook = testBook })
}

func TestMain(m *testing.M) {
	syntheticBook, market.SyntheticOrigin = testBook, "fixture"
	os.Exit(m.Run())
}

func TestSyntheticBook(t *testing.T) {
	at := time.Unix(1000, 0)
	b := localBook(3, 9, at)
	if !b.Complete(5) || b.Origin != "fixture" || b.Session != 3 || b.Version != 9 || !b.At.Equal(at) || len(b.Asks) != 3 || b.Asks[1].Price.String() != "70039.96" ||
		!b.Peg.Valid() || b.Peg.Bid.String() != "0.9999" || b.Peg.Ask.String() != "1.0001" || b.Peg.Until.Sub(at) != time.Minute {
		t.Fatal(b)
	}
	previous := slog.Default()
	t.Cleanup(func() {
		syntheticBook, market.SyntheticOrigin = testBook, "fixture"
		slog.SetDefault(previous)
	})
	syntheticBook = "{"
	if b := localBook(1, 1, at); b.Complete(5) || b.Peg.Valid() {
		t.Fatal("a malformed book has prices", b)
	}
	// A release carries neither value, and one alone is not enough.
	r := runtimeFixture(t)
	for _, v := range [][2]string{{"", ""}, {testBook, ""}, {"", "fixture"}} {
		syntheticBook, market.SyntheticOrigin = v[0], v[1]
		for _, action := range []string{"worker", "serve"} {
			r.Action, r.Market = action, synthetic
			if r.valid(nil) {
				t.Fatal("a release accepted the synthetic market", v, action)
			}
		}
		// Refused before the demo announces itself.
		var out bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
		if err := Run(t.Context(), Config{LocalDemo: true}); err != errSimulation || out.Len() != 0 {
			t.Fatal("a release started the demo", v, out.String())
		}
	}
	if localBook(1, 1, at).Complete(5) {
		t.Fatal("a price is compiled into the program")
	}
}

// Neither a missing source nor a platform or operations process may publish.
func TestExplicitMarketSource(t *testing.T) {
	r := runtimeFixture(t)
	for _, tc := range []struct {
		action string
		modes  []string
	}{
		{"worker", []string{"binance", "bitstamp", "kraken", "multi", synthetic}}, {"serve", []string{"binance", "bitstamp", "kraken", "multi", synthetic}},
		{"platform", []string{""}}, {"ops", []string{""}}, {"migrate", []string{""}}, {"seed", []string{""}},
	} {
		r.Action = tc.action
		for _, mode := range []string{"", "binance", "bitstamp", "kraken", "multi", synthetic, "local", "production"} {
			r.Market = mode
			want := false
			for _, ok := range tc.modes {
				want = want || ok == mode
			}
			if r.valid(nil) != want {
				t.Errorf("%s with market %q: accepted %t", tc.action, mode, !want)
			}
		}
	}
}

func TestSyntheticPegOrigin(t *testing.T) {
	if p := localBook(1, 4, time.Unix(9, 0)).Peg; p.Sources != market.SyntheticOrigin || p == (market.Peg{}) {
		t.Fatal(p)
	}
}

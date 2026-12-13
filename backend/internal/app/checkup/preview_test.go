package checkup

import (
	"slices"
	"testing"
)

func TestPreviewFiat(t *testing.T) {
	in := data()
	live := evaluate(t, in)
	if live.Candidates == nil || len(live.Candidates) != 0 || live.SimulatedCurrency != "" || live.Revision != in.revision() {
		t.Fatal("ordinary inspections must retain their version and expose an empty choice list")
	}
	in.Fiats = []Fiat{{"JPY", 3, false}, {"EUR", 1, false}, {"USDT", 2, false}, {"CAD", 0, false}}
	current := evaluate(t, in)
	if current.Red != 1 || current.Items[0].Code != "ANCHOR_RATE" || !slices.Equal(current.Candidates, []string{"EUR", "JPY"}) {
		t.Fatal(current)
	}
	for _, bad := range []string{"eur", " EUR", "USDT", "CAD", "USD"} {
		in.SimulatedCurrency = bad
		if _, err := Evaluate(in); err != ErrNotCandidate {
			t.Fatalf("unexpected selection %q: %v", bad, err)
		}
	}
	in.SimulatedCurrency = "EUR"
	preview := evaluate(t, in)
	if !preview.Complete || len(preview.Items) != 0 || preview.SimulatedCurrency != "EUR" || !slices.Equal(preview.Candidates, current.Candidates) ||
		preview.Revision == current.Revision || preview.SettingsRevision != current.SettingsRevision || in.revision() != current.Revision {
		t.Fatal("preview leaked into the current snapshot or affected another switch", preview)
	}
	in.SimulatedCurrency = ""
	in.Fiats[1].Enabled = true
	if actual := evaluate(t, in); !actual.Complete || actual.Revision == preview.Revision {
		t.Fatal("real and simulated versions must differ even with identical effective settings")
	}
	in.SimulatedCurrency = "EUR"
	if _, err := Evaluate(in); err != ErrNotCandidate {
		t.Fatal("enabled currency offered")
	}
}

func TestPreviewFiatScope(t *testing.T) {
	in := data()
	in.Fiats[0].Enabled = false
	in.SimulatedCurrency = "EUR"
	in.Profile.Limits[1].ShortBand = ""
	in.Customers[0].Limit = ""
	r := evaluate(t, in)
	if !r.Complete || r.Yellow != 2 || r.Items[0].Code != "CUSTOMER_LIMIT" || r.Items[1].Code != "POSITION_BAND" {
		t.Fatal("a missing band or customer ceiling is a warning", r.Items)
	}
	in.Profile.Limits[1].ShortLimit = ""
	r = evaluate(t, in)
	if r.Complete || r.Yellow != 2 || r.Red != 1 || r.Items[0].Code != "POSITION_LIMIT" || r.Items[0].Instrument != "EUR/USD" {
		t.Fatal("a missing position limit must block", r.Items)
	}
	in.Products[0].Enabled = false
	in.Products = append(in.Products, Product{Party: "client", Pair: "BTC/USDT", Spot: "BTC/USDT", Settlement: "USDT", Enabled: true})
	in.Policies[0].Pair = "BTC/USDT"
	r = evaluate(t, in)
	if r.Red != 2 || r.Yellow != 2 || r.Items[0].Code != "NO_ROUTE" || r.Items[0].Location != (Location{Section: "pairs", Currency: "EUR"}) || r.Items[1].Code != "POSITION_LIMIT" {
		t.Fatal("an unrelated product cannot stand in for a disabled pair", r.Items)
	}
}

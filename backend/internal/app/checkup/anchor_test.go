package checkup

import (
	"slices"
	"testing"
)

func anchorFinding(t *testing.T, in Input, code string, location Location) Finding {
	t.Helper()
	r := evaluate(t, in)
	if r.Complete || r.Red != 1 || r.Yellow != 0 || len(r.Items) != 1 {
		t.Fatal("expected one blocking diagnosis", r.Items)
	}
	f := r.Items[0]
	if f.Location != location || f.Code != code || f.Severity != "RED" || f.Revision != r.Revision || f.AsOf != r.AsOf {
		t.Fatal("wrong finding scope or snapshot", f)
	}
	return f
}

func TestInspectionAnchorTerms(t *testing.T) {
	want := Location{Section: "pairs", Party: "client", Pair: "BTC/EUR"}
	original := evaluate(t, data())
	var id string
	for name, change := range map[string]func(*Input){
		"permit":         func(in *Input) { in.Products[0].PermitAnchor = false },
		"scale":          func(in *Input) { in.Products[0].Rate = "1.0" },
		"lower":          func(in *Input) { in.Products[0].Lower = "0.98" },
		"upper":          func(in *Input) { in.Products[0].Upper = "1.02" },
		"approved rate":  func(in *Input) { in.ApprovedAnchor.Rate = "0.999" },
		"approved lower": func(in *Input) { in.ApprovedAnchor.Lower = "0.98" },
		"approved upper": func(in *Input) { in.ApprovedAnchor.Upper = "1.02" },
		"invalid rate":   func(in *Input) { in.Products[0].Rate = "0"; in.ApprovedAnchor.Rate = "0" },
		"missing lower":  func(in *Input) { in.Products[0].Lower = ""; in.ApprovedAnchor.Lower = "" },
		"missing upper":  func(in *Input) { in.Products[0].Upper = ""; in.ApprovedAnchor.Upper = "" },
		"both bounds and two subjects": func(in *Input) {
			in.Products[0].Lower, in.Products[0].Upper = "0.98", "1.02"
			other := in.Policies[0]
			other.Subject = "second"
			in.Policies = append(in.Policies, other)
		},
	} {
		in := data()
		change(&in)
		f := anchorFinding(t, in, "ANCHOR_RATE", want)
		if f.Revision == original.Revision || id != "" && f.ID != id {
			t.Fatal("unstable identity or stale fingerprint", name)
		}
		id = f.ID
	}
	in := data()
	in.Products[0].PermitAnchor = false
	in.Fiats = nil
	anchorFinding(t, in, "ANCHOR_RATE", want)
	in = data()
	in.SettingsRevision = ""
	in.ApprovedAnchor = AnchorTerms{}
	anchorFinding(t, in, "ANCHOR_RATE", Location{Section: "settings", Currency: "USDT"})
	// A legacy diagnostic projection that omitted a threshold is still a
	// warning when the signed terms really used by the quote are identical.
	in = data()
	in.Profile.DepegUpper = ""
	if r := evaluate(t, in); !r.Complete || r.Yellow != 1 || r.Items[0].Code != "DEPEG_THRESHOLD" {
		t.Fatal("projection changed the authorization", r.Items)
	}
}

func TestInspectionAnchorFiat(t *testing.T) {
	want := Location{Section: "pairs", Party: "client", Pair: "BTC/EUR", Currency: "EUR"}
	for _, fiats := range [][]Fiat{nil, {{"EUR", 0, true}}, {{"EUR", 1, false}}, {{"EUR", 2, false}, {"USD", 1, false}}} {
		in := data()
		in.Fiats = fiats
		anchorFinding(t, in, "ANCHOR_RATE", want)
	}
	// An enabled unrelated fiat with a live bank cannot authorize EUR.
	in := data()
	in.Fiats = []Fiat{{"USD", 1, true}}
	in.Externals[0].Accounts[0].Currency = "USD"
	in.ApprovedAnchor.BankCurrencies = []string{"USD"}
	anchorFinding(t, in, "ANCHOR_RATE", want)
	// Distinct fixes can coexist. Red terms and a disabled fiat have
	// separate identities and retain the exact product context.
	in = data()
	in.ApprovedAnchor.Upper = "1.02"
	in.Fiats[0].Enabled = false
	r := evaluate(t, in)
	if r.Red != 2 || r.Items[0].ID == r.Items[1].ID || !slices.ContainsFunc(r.Items, func(x Finding) bool { return x.Location == want }) {
		t.Fatal("independent hidden conditions collapsed", r.Items)
	}
	// A direct stable/fiat product can have no spot leg at all.
	in = data()
	in.Policies[0].Pair = "USDT/EUR"
	in.Products[0].Pair, in.Products[0].Spot = "USDT/EUR", ""
	in.Fiats[0].Enabled = false
	want.Pair = "USDT/EUR"
	anchorFinding(t, in, "ANCHOR_RATE", want)
}

func TestInspectionAnchorBanks(t *testing.T) {
	bank := Location{Section: "externals", Currency: "EUR"}
	in := data()
	// Two different enabled products share one currency-level bank issue.
	stable, price := in.Products[0], in.Policies[0]
	stable.Pair, stable.Spot, price.Pair = "USDT/EUR", "", "USDT/EUR"
	in.Products = append(in.Products, stable)
	in.Policies = append(in.Policies, price)
	in.ApprovedAnchor.BankCurrencies = []string{"USD"}
	late := anchorFinding(t, in, "FIAT_BANK", bank)
	in.ApprovedAnchor.BankCurrencies = nil
	missing := anchorFinding(t, in, "FIAT_BANK", bank)
	if late.ID != missing.ID || late.Revision == missing.Revision {
		t.Fatal("approved bank currencies not in snapshot")
	}
	in.Externals = in.Externals[1:]
	absent := anchorFinding(t, in, "FIAT_BANK", bank)
	if absent.Description == late.Description || absent.ID != late.ID {
		t.Fatal("current binding conflated with prior approval")
	}
	in = data()
	in.ApprovedAnchor.BankCurrencies = nil
	in.Fiats[0].Enabled = false
	anchorFinding(t, in, "ANCHOR_RATE", Location{Section: "pairs", Party: "client", Pair: "BTC/EUR", Currency: "EUR"})
	// Checking a disabled product or a direct stable quote must not impose
	// depeg or fiat requirements on the other active route.
	in.Products[0].Enabled = false
	in.Products = append(in.Products, Product{Party: "client", Pair: "BTC/USDT", Spot: "BTC/USDT", Settlement: "USDT", Enabled: true})
	in.Policies[0].Pair = "BTC/USDT"
	if r := evaluate(t, in); !r.Complete || len(r.Items) != 0 {
		t.Fatal("unexpected anchor requirement", r.Items)
	}
}

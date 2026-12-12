package movements

import (
	"slices"
	"strings"
	"testing"
)

func TestPlanCash(t *testing.T) {
	for _, tc := range []struct {
		kind, before, after, first, second string
		warnings                           []string
	}{
		{"RECEIPT", "20", "0", "20", "-20", nil},
		{"RECEIPT", "-5", "-25", "20", "-20", []string{"OPPOSITE", "EXCESS"}},
		{"DELIVERY", "-8", "12", "-20", "20", []string{"EXCESS"}},
		{"DELIVERY", "40", "60", "-20", "20", []string{"OPPOSITE"}},
		{"DEPOSIT", "40", "", "20", "-20", nil},
		{"CAPITAL_IN", "", "", "20", "-20", nil},
		{"CAPITAL_OUT", "", "", "-20", "20", nil},
	} {
		c, v, a := fixture(tc.kind)
		p, x := prepared(t, c), sealed(t, v)
		if !slices.Contains(x.Accounts(), "clearing") {
			t.Fatal("missing counter dimension")
		}
		pr, e := p.Plan(operator(), x, a, tc.before, at)
		if e != nil || !pr.CanSubmit || !hex64.MatchString(pr.Snapshot) || len(pr.Entries) != 2 || pr.NetAfter != tc.after || !slices.Equal(pr.Warnings, tc.warnings) || pr.Entries[0].Amount != tc.first || pr.Entries[1].Amount != tc.second {
			t.Fatalf("bad %s", tc.kind)
		}
		for _, item := range pr.Entries {
			if strings.HasPrefix(item.Amount, "-") != (item.Side == "C") {
				t.Fatal("wrong posting sign")
			}
		}
		if len(pr.Legs) != 1 || pr.Legs[0] != v.Legs[0].View() || pr.AsOf != at {
			t.Fatal("wrong principal")
		}
		next, e := p.Plan(operator(), x, a, tc.before, later)
		if e != nil || next.Snapshot != pr.Snapshot || next.AsOf != later {
			t.Fatal("clock changed preview")
		}
		if tc.kind == "RECEIPT" && x.Cash().Direction != "IN" {
			t.Fatal("lost receipt")
		}
	}
}
func TestPlanTransferSnapshot(t *testing.T) {
	c, v, a := fixture("TRANSFER")
	p, x, s := prepared(t, c), sealed(t, v), operator()
	makePreview := func(p Prepared) Preview {
		t.Helper()
		pr, e := p.Plan(s, x, a, "", at)
		if e != nil {
			t.Fatal(e)
		}
		return pr
	}
	r := makePreview(p)
	if len(r.Entries) != 4 || r.Entries[2].Amount != "-1" || r.Entries[3].Amount != "1" || r.Entries[2].LedgerKey != "bank" || r.Entries[3].Category != "FEE" || !slices.Equal(r.Warnings, []string{"INSUFFICIENT_BALANCE"}) {
		t.Fatal("incorrect fee")
	}
	c.Snapshot = r.Snapshot
	if makePreview(prepared(t, c)).Snapshot != r.Snapshot {
		t.Fatal("snapshot included in its own source")
	}
	c.Memo = "different"
	if makePreview(prepared(t, c)).Snapshot == r.Snapshot {
		t.Fatal("memo not bound")
	}
	different, _ := Prepare("issuer", "other", c)
	if makePreview(different).Snapshot == makePreview(prepared(t, c)).Snapshot {
		t.Fatal("session not bound")
	}
	s.Revision++
	if makePreview(p).Snapshot == r.Snapshot {
		t.Fatal("authority revision not bound")
	}
	s.Revision--
	a[0].Balance = "21"
	fresh := makePreview(p)
	if fresh.Snapshot == r.Snapshot || len(fresh.Warnings) > 0 {
		t.Fatal("stale balance")
	}
	a[0].Balance = "0"
	if len(makePreview(p).Warnings) != 1 {
		t.Fatal("warning duplicated")
	}
}
func TestPlanRates(t *testing.T) {
	for _, tc := range []struct{ rate, bps, from, until, warning string }{
		{"1", "1000", at, later, ""},
		{"1", "999.999999999999999999", at, later, "RATE_DEVIATION"},
		{"1", "1000.000000000000000001", at, later, ""},
		{"0.9", "0", at, later, ""},
		{"", "", "", "", "RATE_UNCONFIRMED"},
		{"1", "", at, later, "RATE_UNCONFIRMED"},
		{"1", "50", "2026-09-01T00:00:00.000Z", at, "RATE_UNCONFIRMED"},
	} {
		c, v, a := fixture("EXCHANGE")
		v.MarketRate, v.ThresholdBPS, v.From, v.Until = tc.rate, tc.bps, tc.from, tc.until
		a[0].Balance = "100"
		pr, e := prepared(t, c).Plan(operator(), sealed(t, v), a, "", later)
		var warnings []string
		if tc.warning != "" {
			warnings = append(warnings, tc.warning)
		}
		if e != nil || !pr.CanSubmit || pr.Rate != "0.9" || len(pr.Entries) != 6 || !slices.Equal(pr.Warnings, warnings) {
			t.Fatalf("bad market comparison: %v", tc)
		}
		if tc.warning == "RATE_UNCONFIRMED" && (pr.MarketRate != "" || pr.ThresholdBPS != "") {
			t.Fatal("unknown data treated as market-confirmed")
		}
		for i, n := range []string{"-20", "20", "18", "-18", "-1", "1"} {
			if pr.Entries[i].Amount != n {
				t.Fatal("non-balancing exchange")
			}
		}
	}
}
func TestPlanDenials(t *testing.T) {
	c, v, a := fixture("RECEIPT")
	p, x, s := prepared(t, c), sealed(t, v), operator()
	bad := func(net string) {
		t.Helper()
		if pr, e := p.Plan(s, x, a, net, at); e != ErrInvalid || pr.CanSubmit || pr.Snapshot != "" {
			t.Fatal("untrusted preview")
		}
	}
	s.Actor = v.Verifier
	bad("0")
	s = operator()
	x.Legs[0].Leg.Amount = "999"
	bad("0")
	x = sealed(t, v)
	bad("bogus")
	a[2].Subaccount = "MAIN"
	bad("0")
	a[2].Subaccount = "UNALLOCATED"
	a[1].Balance = strings.Repeat("9", 38)
	bad("0")
	a[1].Balance = "0"
	a[2].Balance = "invalid"
	bad("0")
	c, v, a = fixture("TOP_UP")
	p, x = prepared(t, c), sealed(t, v)
	bad("")
	c, v, a = fixture("TRANSFER")
	p, x = prepared(t, c), sealed(t, v)
	a[3].Category = "CLIENT"
	bad("")
	a[3].Category = "FEE"
	a[0].Balance = "-" + strings.Repeat("9", 36) + "79"
	bad("")
	c, v, a = fixture("EXCHANGE")
	huge := "-" + strings.Repeat("9", 36)
	c.Legs[0].Amount, v.Legs[0].Leg.Amount = huge, huge
	v.Fee, c.Fee, v.Expense = nil, nil, ""
	p, x = prepared(t, c), sealed(t, v)
	bad("")
}
func FuzzPaymentPrecision(f *testing.F) {
	for _, s := range []string{"0", "1", "1.50", "0.01", "1e6", "-2", "00001", "🗓", "1234567891234567891234567891234567.12"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, n string) {
		c, v, a := fixture("RECEIPT")
		c.Legs[0].Amount, v.Legs[0].Leg.Amount = n, n
		p, e := Prepare("issuer", "session", c)
		x, err := v.Seal()
		if (e == nil) != (err == nil) {
			t.Fatal("precision rules diverged")
		}
		if e != nil {
			return
		}
		if pr, e := p.Plan(operator(), x, a, "0", at); e == nil && (pr.Entries[0].Amount != n || pr.Entries[1].Amount != "-"+n || pr.NetAfter != "-"+n) {
			t.Fatal("rounded amount")
		}
	})
}

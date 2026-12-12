package recon

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

func TestReconInput(t *testing.T) {
	c := Capture{Entity: "org", Reference: "day-1", Actor: "actor", Owner: "reviewer", Zone: "UTC", Brokers: []Mapping{{"fx", "broker", "desk", "POSITION", 1}}}
	if !c.Valid() {
		t.Fatal(c)
	}
	c.Brokers = append(c.Brokers, c.Brokers[0])
	if c.Valid() {
		t.Fatal("duplicate mapping")
	}
	c.Zone = "invalid-zone"
	if c.Valid() {
		t.Fatal("unknown time zone")
	}
	c.Zone = "Local"
	if c.Valid() {
		t.Fatal("host-dependent clock")
	}
	n := Note{Entity: "org", OperationID: "op", Actor: "operator", Proof: "verified", Reason: "fees", ReportID: 1, FindingID: 1, Expected: 1}
	if !n.Valid() {
		t.Fatal(n)
	}
	n.Expected = 0
	if n.Valid() {
		t.Fatal("missing version")
	}
	n.Expected = 1
	n.Reason = "\x00"
	if n.Valid() {
		t.Fatal("invalid note")
	}
}
func TestNormalize(t *testing.T) {
	for _, row := range [][5]string{
		{"ORDER", "BTC/USDT", "STATE", "PARTIAL", "PARTIAL"}, {"ORDER", "BTC/USDT", "FILLED", "0.10", "0.1"},
		{"FILL", "BTC/USDT", "FEE_ASSET", "USDT", "USDT"}, {"FILL", "BTC/USDT", "FEE", "0.0001", "0.0001"},
		{"BROKER", "USD", "POSITION", "-150.0", "-150"}, {"BALANCE", "ETH", "FROZEN", "0", "0"},
		{"UNKNOWN", "USD", "BALANCE", "20", ""}, {"BROKER", "USD", "MARGIN", "-1", ""},
		{"BALANCE", "ETH", "AVAILABLE", "1e1", ""}, {"FILL", "BTC/USDT", "EXECUTED_US", "1.2", ""},
		{"ORDER", "BTC/USDT", "STATE", "open", ""}, {"FILL", "BTC/USDT", "PRICE", "0", ""},
	} {
		v, e := (Datum{Key{row[0], row[1], "key", row[2]}, row[3]}).Normalize()
		if (e != nil) != (row[4] == "") || v.Value != row[4] {
			t.Fatal(row, v, e)
		}
	}
}
func TestMatching(t *testing.T) {
	c := Cut{ID: 1, Entity: "org", At: time.Unix(100, 0)}
	a := Datum{Key{"BALANCE", "USD", "USD", "AVAILABLE"}, "25"}
	s := Sheet{Entity: c.Entity, Source: Source{"alpha", "cash"}, Cursor: "end", CutUS: c.At.UnixMicro(), Rows: []Datum{a}}
	x := Request{Entity: c.Entity, Reference: "cmp", Actor: "read", Owner: "finance", CutID: c.ID, Sheets: []Sheet{s}}
	local := Metric{Check: Stock, Trace: "journal-1", Source: s.Source, Datum: a}
	r, e := Compare(c, []Metric{local}, x)
	if e != nil || len(r.Findings) != 0 || len(r.Checks) != 12 || r.Checks[0].State != "EMPTY" || r.Checks[2].State != "MATCH" {
		t.Fatal(r, e)
	}
	for _, check := range checks {
		m := Metric{Check: check, Trace: "receipt-1", Datum: Datum{Value: "0.08"}, Compare: "0.079"}
		r, e = Compare(c, []Metric{local, m}, x)
		if e != nil || len(r.Findings) != 1 || r.Findings[0].Check != check || r.Findings[0].Difference != "-0.001" {
			t.Fatal(check, r, e)
		}
	}
	bad := local
	bad.Check = "unknown"
	if _, e = Compare(c, []Metric{bad}, x); e != ErrInvalid {
		t.Fatal(e)
	}
	x.Sheets[0].Venue = "different"
	x.Sheets[0].Rows = append(x.Sheets[0].Rows, Datum{Key{"BALANCE", "BTC", "BTC", "AVAILABLE"}, "5"})
	r, e = Compare(c, []Metric{local}, x)
	if e != nil || len(r.Findings) != 3 || r.Findings[0].Reason != "MISSING_EXTERNAL" || r.Findings[1].Reason != "MISSING_INTERNAL" || r.Findings[1].Asset != "BTC" {
		t.Fatal(e, r)
	}
	x.Sheets[0].Rows = append(x.Sheets[0].Rows, a)
	if _, e = Compare(c, nil, x); e != ErrDuplicate {
		t.Fatal(e)
	}
	x.Sheets[0].Rows[0].Value = "1e2"
	if _, e = Compare(c, nil, x); e != ErrInvalid {
		t.Fatal(e)
	}
	x.Sheets[0].Rows = nil
	if _, e = Compare(c, nil, x); e != ErrInvalid {
		t.Fatal(e)
	}
	x.Sheets[0].CutUS++
	if _, e = Compare(c, nil, x); e != ErrCut {
		t.Fatal(e)
	}
	x.Entity = "other"
	if _, e = Compare(c, nil, x); e != ErrCut {
		t.Fatal(e)
	}
}
func TestRebuildSpread(t *testing.T) {
	n := func(raw string) amount.Decimal {
		a, e := amount.Parse(raw, 18)
		if e != nil {
			t.Fatal(e)
		}
		return a
	}
	p := catalog.Plan{Key: catalog.Key{Entity: "issuer", Institution: "client", Pair: "BTC/EUR"}, Revision: 1, FiatRevision: 1, Spot: "BTC/USDT",
		FX: "EUR/USD", FXOp: catalog.Divide, AnchorAsset: "USDT", AnchorRate: n("1"), PriceScale: 2, QuantityScale: 8, AmountScale: 2}
	l := pricing.Level{Spot: pricing.Reference{Source: market.Source{Venue: "a", Pair: p.Spot}, Rate: "70000"},
		FX: pricing.Reference{Source: market.Source{Venue: "fx", Pair: p.FX}, Rate: "28/25"}, Price: n("62562.5"), BaseBPS: n("10"), UnitCost: "62500"}
	if !Rate(p, "BUY", l, false) {
		t.Fatal(p, l)
	}
	l.Price = n("62562.51")
	if Rate(p, "BUY", l, false) || !Rate(p, "BUY", l, true) {
		t.Fatal("incorrect rounding or manual direction")
	}
	l.Price = n("62437.5")
	if !Rate(p, "SELL", l, false) || Rate(p, "BUY", l, true) {
		t.Fatal("bid rounding")
	}
	l.FX.Rate = "1/0"
	if Rate(p, "SELL", l, false) {
		t.Fatal("denominator")
	}
	p.Pair, p.AnchorAsset, p.FX, p.FXOp, p.FiatRevision, p.AnchorRate = p.Spot, "", "", "", 0, n("0")
	l.Price = n("70070")
	if Rate(p, "BUY", l, false) {
		t.Fatal("unit cost mismatch")
	}
	l.UnitCost = "70000"
	if !Rate(p, "BUY", l, false) || Rate(p, "?", l, false) {
		t.Fatal(p, l)
	}
}

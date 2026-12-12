package recon

import "testing"

func TestSampleChain(t *testing.T) {
	line := Item{Datum{Key{"FILL", "BTC/USDT", "trade1", "FEE"}, "0.100"}, 21}
	p := Page{Entity: "org", Actor: "collector", Source: Source{"spot", "desk"}, Profile: SpotA, Sequence: 1, Cursor: "a", Proof: "sample", CutID: 1, CutUS: 23, ObservedUS: 25, Items: []Item{line, line}}
	got, e := p.Normalize()
	if e != nil || len(got.Items) != 1 || got.Items[0].Value != "0.1" || p.Items[0].Value != "0.100" {
		t.Fatal(got, e)
	}
	p.Items[1].Value = "0.11"
	if _, e = p.Normalize(); e != ErrDuplicate {
		t.Fatal(e)
	}
	p.Items = p.Items[:1]
	for _, edit := range []func(*Page){
		func(x *Page) { x.Sequence = 2 }, func(x *Page) { x.Amends = "older" }, func(x *Page) { x.Profile = "LIVE" },
		func(x *Page) { x.ObservedUS = 20 }, func(x *Page) { x.CutUS = 20 }, func(x *Page) { x.Items[0].Field = "EXECUTED_US" },
		func(x *Page) { x.Items[0].Kind = "BROKER" }, func(x *Page) { x.Items[0].Value = "1e3" },
	} {
		x := p
		x.Items = []Item{line}
		edit(&x)
		if _, e = x.Normalize(); e != ErrInvalid {
			t.Fatal(x, e)
		}
	}
	if (Statement{}).Valid() || !(Statement{p.Source, p.Entity, p.Cursor, p.CutID}).Valid() {
		t.Fatal("source key")
	}
}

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

func TestStatementPointInTime(t *testing.T) {
	p := Page{Entity: "org", Actor: "collector", Source: Source{"spot", "desk"}, Sequence: 1, Cursor: "today", Proof: "verified", CutID: 1, CutUS: 100, ObservedUS: 103}
	for _, data := range []struct {
		profile string
		row     Datum
	}{
		{SpotA, Datum{Key{"BALANCE", "BTC", "BTC", "AVAILABLE"}, "2"}},
		{SpotB, Datum{Key{"BALANCE", "BTC", "BTC", "FROZEN"}, "0"}},
		{SpotC, Datum{Key{"BALANCE", "USDT", "USDT", "FROZEN"}, "3"}},
		{FX, Datum{Key{"BROKER", "USD", "USD", "POSITION"}, "-2"}},
		{FX, Datum{Key{"BROKER", "USD", "USD", "MARGIN"}, "7"}},
	} {
		p.Profile = data.profile
		for _, at := range []int64{-1, 0, 1, 99, 100, 101, 103} {
			p.Items = []Item{{data.row, at}}
			got, e := p.Normalize()
			if at == p.CutUS {
				if e != nil || len(got.Items) != 1 || got.Items[0] != p.Items[0] {
					t.Fatal(data, at, got, e)
				}
			} else if e != ErrInvalid || len(got.Items) != 0 {
				t.Fatal(data, at, got, e)
			}
		}
	}
	p.Profile = SpotA
	p.Items = []Item{
		{Datum{Key{"ORDER", "BTC/USDT", "order", "STATE"}, "PARTIAL"}, 80},
		{Datum{Key{"FILL", "BTC/USDT", "trade", "EXECUTED_US"}, "81"}, 81},
		{Datum{Key{"FILL", "BTC/USDT", "trade", "FEE"}, "0.001"}, 82},
		{Datum{Key{"BALANCE", "BTC", "BTC", "AVAILABLE"}, "10"}, 100},
	}
	if out, e := p.Normalize(); e != nil || len(out.Items) != 4 {
		t.Fatal(out, e)
	}
	p.Items[1].Value = "80"
	if _, e := p.Normalize(); e != ErrInvalid {
		t.Fatal("executed timestamp differs from valid row time", e)
	}
	p.Items[1].Value = "81"
	p.Items[2].EffectiveUS = 0
	if _, e := p.Normalize(); e != ErrInvalid {
		t.Fatal("missing event time", e)
	}
}

package statement

import (
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"testing"
)

func TestRedactedProfiles(t *testing.T) {
	p := recon.Page{Entity: "issuer", Actor: "collector", Proof: "sample", Cursor: "p", Sequence: 1, Source: recon.Source{Venue: "alpha", Account: "test"}, CutID: 1, CutUS: 100, ObservedUS: 105}
	const a = "record,symbol,id,field,value,time_us\n"
	for _, tc := range []struct{ profile, raw, value string }{
		{recon.SpotA, a + "FILL,BTC/USDT,x,FEE,0.000002,99", "0.000002"},
		{recon.SpotB, "time_us,id,type,pair,attribute,value\n98,y,FILL,BTC/USDT,PRICE,123.40", "123.4"},
		{recon.SpotC, "kind,asset,reference,field,value,effective_us\nFILL,BTC/USDT,kt,FEE,0.002,88", "0.002"}, {recon.SpotC, a, ""},
		{recon.FX, "asof_us,kind,reference,currency,field,amount\n100,BROKER,USD,USD,POSITION,-123.45", "-123.45"},
		{recon.FX, "asof_us,kind,reference,currency,field,amount\n90,BROKER,USD,USD,POSITION,-123.45", ""},
		{recon.SpotA, a + "BALANCE,USDT,USDT,FROZEN,1,99", ""},
		{recon.SpotB, "time_us,id,type,pair,attribute,value\n99,BTC,BALANCE,BTC,AVAILABLE,2", ""},
		{recon.SpotC, "kind,asset,reference,field,value,effective_us\nBALANCE,ETH,ETH,AVAILABLE,2,99", ""},
		{recon.SpotA, a + "FILL,BTC/USDT,x,FEE,0.000002,101", ""},
		{recon.SpotA, a + "FILL,BTC/USDT,x,FEE,0.000002,+1", ""},
		{recon.SpotA, a + "FILL,BTC/USDT,x,FEE,0.000002,99,unexpected", ""},
		{recon.SpotA, "symbol,extra\n", ""}, {recon.SpotB, a, ""}, {recon.FX, "\xff", ""},
	} {
		p.Profile = tc.profile
		x, e := Read([]byte(tc.raw), p)
		if (e == nil) != (tc.value != "") || e == nil && (x.Items[0].Value != tc.value || x.Source != p.Source || x.Cursor != "p") {
			t.Fatal(tc, x, e)
		}
	}
}

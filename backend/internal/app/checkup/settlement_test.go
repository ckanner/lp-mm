package checkup

import (
	"strings"
	"testing"
)

func TestCheckupSettlement(t *testing.T) {
	x := data()
	p := &x.Products[0]
	p.Pair, p.Spot, p.Settlement = "RLUSD/EUR", "", "RLUSD"
	x.Policies[0].Pair = p.Pair
	x.Policies[0].Routes = x.Policies[0].Routes[1:]
	r := evaluate(t, x)
	if r.Red != 1 || len(r.Items) != 1 || r.Items[0].Code != "NO_ROUTE" || r.Items[0].Pair != p.Pair || r.Items[0].Party != p.Party || r.Items[0].Section != "pairs" || !strings.Contains(r.Items[0].Description, "收付") {
		t.Fatal("unsupported currency must be visible in readiness checks", r.Items)
	}
	p.Pair, p.Settlement = "USDT/EUR", "USDT"
	x.Policies[0].Pair = p.Pair
	if r = evaluate(t, x); !r.Complete || len(r.Items) != 0 {
		t.Fatal("unsupported asset affected a supported route", r.Items)
	}
	x.Policies[0].MissingAccounts = true
	if r = evaluate(t, x); r.Red != 1 || len(r.Items) != 1 || r.Items[0].Code != "NO_ROUTE" || r.Items[0].Subject != x.Policies[0].Subject || !strings.Contains(r.Items[0].Description, "待分配") {
		t.Fatal("clearing setup must be independently visible", r.Items)
	}
}

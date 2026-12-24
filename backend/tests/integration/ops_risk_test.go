//go:build integration

package integration

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestTraderRiskFrame(t *testing.T) {
	d, _ := reconSchema(t)
	ctx := t.Context()
	trader := ops.Operator{Entity: "issuer", Actor: "trader", Role: "dealer", Grants: []string{"RISK_READ"}, Revision: 1}
	read := func() ops.Risk {
		var r ops.Risk
		requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error { var e error; r, e = f.TraderRisk(ctx, trader); return e }))
		return r
	}
	empty := read()
	if empty.Positions == nil || len(empty.Positions) != 0 || empty.Aggregate.Limit != nil || empty.Aggregate.Exposure != nil || !empty.Halted {
		t.Fatal(empty)
	}
	reconcileFixture(t, d)
	frame := read()
	if len(frame.Positions) != 1 || len(frame.Balances) != 5 || frame.Aggregate.Exposure == nil || *frame.Aggregate.Exposure != "22" || frame.Halted || frame.Revision == empty.Revision || len(frame.Alerts) > 0 {
		t.Fatal(frame)
	}
	got := riskCurrencies(t, d, "issuer")
	got.check(t, "EUR", "0", "", "", "", "")
	got.check(t, "USD", "19", "50", "", "19", "50")
	p := frame.Positions[0]
	if p.Pending != "0.22" || p.Side != "BUY" || p.Net != "-0.22" || p.Sendable == nil || *p.Sendable != "0" || p.Since == nil || p.ExternalOrderID != "H-1" || p.Reason != "UNVERIFIED" {
		t.Fatal(p)
	}
	if frame.ExpiresAt != frame.AsOf {
		t.Fatal("stale action reauthorized", frame)
	}
	if p.Unrealized == nil {
		t.Fatal("a live book gave no mark", p)
	}
	// The last evaluation still holds a price. A closed feed must not show it.
	execute(t, d.a, "UPDATE market_heads SET active=false WHERE pair='"+p.Pair+"'")
	if f := read(); f.Positions[0].Unrealized != nil || f.Aggregate.Exposure != nil || f.Positions[0].Net != p.Net {
		t.Fatal("old price shown after the feed closed", f)
	}
	trader.Entity = "other"
	if f := read(); len(f.Positions) != 0 || len(f.Balances) != 0 {
		t.Fatal("scope", f)
	}
}

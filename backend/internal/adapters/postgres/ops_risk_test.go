package postgres

import (
	"io"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestRiskFramePolicy(t *testing.T) {
	s := ops.Operator{Entity: "desk", Actor: "trader", Role: "dealer", Revision: 1}
	var v ops.Risk
	read := func(f *Facts) error { var e error; v, e = f.TraderRisk(t.Context(), s); return e }
	if e := read(&Facts{}); e == nil || e.Error() != "FORBIDDEN" {
		t.Fatal(e)
	}
	s.Grants = []string{"RISK_READ"}
	runSQL(t, []sqlStep{sqlError("RiskFrame", io.EOF)}, read, io.EOF)
	step := func(rows []byte) []sqlStep {
		return []sqlStep{rowOf("RiskFrame", orderUS, orderUS+1000, false, asJSON(ops.Aggregate{Asset: "USD"}), rows, []byte("[]"))}
	}
	runSQL(t, step([]byte("null")), read, ErrInvalid)
	qty := "1"
	x := framePosition{Position: ops.Position{Pair: "BTC/USDT", Unrealized: &qty, Sendable: &qty}, ControlID: 2, MarkUS: orderUS - 1000000, SinceUS: orderUS - 2000000, Warning: "NO_MARKET"}
	runSQL(t, step(asJSON([]framePosition{x})), read, nil)
	if v.ExpiresAt != opStamp(orderUS+2000000) || v.Positions[0].Since == nil || v.Positions[0].DueAt != nil || v.Alerts != nil || v.Source != "" {
		t.Fatal(v)
	}
	x.Sendable = nil
	x.ExternalOrderID = "H-1"
	runSQL(t, step(asJSON([]framePosition{x})), read, nil)
	if v.ExpiresAt != v.AsOf {
		t.Fatal(v)
	}
}

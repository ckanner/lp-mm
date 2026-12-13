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
	x.FXAlertUS = orderUS - 1000
	inspect := func(f *Facts) error { var e error; v, e = f.readRiskFrame(t.Context(), "desk"); return e }
	runSQL(t, step(asJSON([]framePosition{x})), inspect, nil)
	if len(v.Alerts) != 2 || v.Alerts[0].ID == v.Alerts[1].ID || v.Alerts[0].Text != x.Warning ||
		v.Alerts[0].Since != opStamp(x.MarkUS) || v.Alerts[1].Since != opStamp(x.FXAlertUS) || v.Alerts[1].Reference != "H-1" || v.Alerts[1].Text != "外汇回报待核实，保留在途" || *v.Positions[0].Since != opStamp(x.SinceUS) {
		t.Fatal("missing independent exposure and execution warnings", v.Alerts)
	}
	runSQL(t, step(asJSON([]framePosition{x})), read, nil)
	if v.ExpiresAt != v.AsOf || v.Alerts != nil {
		t.Fatal(v)
	}
}

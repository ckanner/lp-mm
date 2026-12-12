package risk_test

import "testing"

func TestExplicitRiskApproval(t *testing.T) {
	in := fixture(open(t, "1", "-100"))
	if !in.Config.Approved(in.USDPerBase) {
		t.Fatal("missing valid approval")
	}
	in.Config.BandsSet = false
	if in.Config.Approved(in.USDPerBase) {
		t.Fatal("fallback accepted")
	}
}

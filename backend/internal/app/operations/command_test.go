package operations

import "testing"

func TestOperationsAccess(t *testing.T) {
	s := Operator{Entity: "org", Actor: "reader", Role: "ops-reader", Revision: 1, Parties: []string{"one"}, Accounts: []string{"bank"}, Grants: []string{"CASH_REGISTER"}}
	if !s.Valid() || s.CanWrite("CASH_REGISTER") || s.Within("other", "bank") || s.Within("one", "other") || !s.Within("one", "bank") || s.EntityWide() {
		t.Fatal(s)
	}
	s.Role = "operator"
	if !s.CanWrite("CASH_REGISTER") || s.CanWrite("USER_ADMIN") {
		t.Fatal(s)
	}
	for _, c := range []Command{Change{OperationID: "op"}, CashEvent{OperationID: "op"}, Reversal{OperationID: "op"}, Followup{OperationID: "op"}, Review{OperationID: "op"}, Allocation{OperationID: "op"}, HedgeResume{OperationID: "op"}} {
		if c.CommandID() != "op" {
			t.Fatal(c)
		}
	}
	if !(CashEvent{Direction: "IN", Purpose: "DEPOSIT"}).DirectionValid() || (CashEvent{Direction: "IN", Purpose: "DELIVERY"}).DirectionValid() {
		t.Fatal("cash direction")
	}
	if (Query{Section: "freeform"}).Category() || !(Query{Section: "risk"}).Category() {
		t.Fatal("category")
	}
	if _, e := (Query{Limit: -1}).PageSize(); e == nil || e.Error() != "INVALID_CONFIG" {
		t.Fatal(e)
	}
	if n, e := (Query{}).PageSize(); e != nil || n != 50 {
		t.Fatal(n, e)
	}
	if n, e := (Query{Limit: 100}).PageSize(); e != nil || n != 100 {
		t.Fatal(n, e)
	}
	f := Finding{State: "OPEN", Expected: "1", Observed: "2"}
	f.AddNote(Note{Proof: "p"})
	if f.Proof != "p" || f.State != "RECHECK" || f.Expected != "1" || len(f.Notes) != 1 {
		t.Fatal(f)
	}
	r := Risk{Source: "secret", Alerts: []Alert{{Text: "finance"}}, Differences: []Difference{{Source: "bank"}}}
	if p := r.Platform(); p.Alerts != nil || p.Differences != nil || p.Source != "" || r.Alerts == nil {
		t.Fatal(p)
	}
}
func TestResourceKeys(t *testing.T) {
	if x := ResourceID("issuer", "CREDIT_LIMIT", "client", "", ""); x != "CREDIT_LIMIT-c3dd566cbea7c745b290d3ac" {
		t.Fatal(x)
	}
}

func TestRiskParametersRequireBothLeadAndObject(t *testing.T) {
	for _, kind := range []string{"CREDIT_LIMIT", "DEPOSIT_LIMIT", "NEAR_LIMIT", "SINGLE_LIMIT", "DAILY_LIMIT", "LONG_LIMIT", "SHORT_LIMIT", "QUANTITY_THRESHOLD", "RATING", "PAIR_BPS", "QUOTE_TEMPLATE", "PAIR_ENABLED", "VENUE_ENABLED", "PAIR_SETUP"} {
		field := ResourceID("issuer", kind, "client", "", "")
		s := Operator{Entity: "issuer", Actor: "u", Role: "operator", Revision: 1, Grants: []string{field}}
		if s.CanWrite(field) {
			t.Fatal(kind, "grant without trading lead")
		}
		s.TradingLead = true
		if !s.CanWrite(field) || s.CanWrite(field+"2") {
			t.Fatal(kind, "wrong scope")
		}
	}
}

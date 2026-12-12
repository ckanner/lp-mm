package operations

import (
	"sync"
	"testing"
	"time"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestStaffScope(t *testing.T) {
	s := Operator{Actor: "lead", Role: "operator", Revision: 1, Entity: "desk", Grants: []string{"STAFF_ADMIN", "STAFF_READ", "OPS_CONTEXT"}, AllAccounts: true, AllParties: true}
	p := id.Profile{Organization: "desk", Principal: "clerk", Role: id.Operator, Grants: []string{"RISK_READ"}}
	if !s.ManagesStaff(p) {
		t.Fatal("clerk unavailable")
	}
	for _, g := range []string{"USER_ADMIN", "STAFF_ADMIN", "APPROVAL_GRANT"} {
		x := p
		x.Grants = []string{g}
		if s.ManagesStaff(x) {
			t.Fatal(g)
		}
	}
	for _, mut := range []func(*id.Profile){func(x *id.Profile) { x.TradingLead = true }, func(x *id.Profile) { x.Organization = "other" }, func(x *id.Profile) { x.Principal = "lead" }, func(x *id.Profile) { x.Role = id.Customer }} {
		x := p
		mut(&x)
		if s.ManagesStaff(x) {
			t.Fatal(x)
		}
	}
	a, e := (Request{Command: StaffChange{OperationID: "edit"}}).Access()
	if e != nil || a.Resource != "STAFF_ADMIN" || a.Action != id.Configure || (StaffChange{OperationID: "edit"}).CommandID() != "edit" {
		t.Fatal(a, e)
	}
	s.AllAccounts = false
	if s.ManagesStaff(p) {
		t.Fatal("grant escaped scope")
	}
}

func TestServiceSignals(t *testing.T) {
	var source Signals
	at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	online := Signal{At: at, Until: at.Add(time.Minute), State: "ONLINE"}
	if source.Observe("bad|desk", "broker", online) || source.Observe("desk", "system", online) || source.Observe("desk", "unknown", online) {
		t.Fatal("untrusted signal")
	}
	for _, bad := range []Signal{{at, at, "ONLINE"}, {at, at.Add(time.Second), "ERR:secret"}, {at, at.Add(25 * time.Hour), "OFFLINE"}, {}} {
		if source.Observe("desk", "broker", bad) {
			t.Fatal(bad)
		}
	}
	before := (*Signals)(nil).Snapshot("desk", at, "1", false)
	if len(before.Items) != 12 || before.Items[1].State != "ONLINE" || before.Items[2].State != "UNKNOWN" || before.Items[2].Diagnostics == nil {
		t.Fatal(before)
	}
	if !source.Observe("desk", "binance-market", online) {
		t.Fatal("ignored")
	}
	down := Signal{At: at.Add(time.Second), Until: at.Add(time.Minute), State: "DISCONNECTED"}
	if !source.Observe("desk", "binance-market", down) || source.Observe("desk", "binance-market", online) || source.Observe("desk", "binance-market", down) {
		t.Fatal("stale")
	}
	read := func(entity string, at time.Time, detail bool) HealthCard {
		return source.Snapshot(entity, at, "2", detail).Items[2]
	}
	if x := read("desk", down.At, true); x.State != "DISCONNECTED" || x.LastHealthyAt != before.AsOf || len(x.Diagnostics) != 1 || x.Diagnostics[0].Value != x.State {
		t.Fatal(x)
	}
	if read("desk", at.Add(-time.Second), false).LastHealthyAt != "" || read("other", down.At, true).State != "UNKNOWN" || read("desk", down.Until, false).State != "TIMEOUT" {
		t.Fatal("clock or scope escaped")
	}
	var wg sync.WaitGroup
	for i := 2; i <= 24; i++ {
		wg.Go(func() {
			sample := online
			sample.At = at.Add(time.Duration(i) * time.Second)
			source.Observe("desk", "binance-market", sample)
			read("desk", sample.At, false)
		})
	}
	wg.Wait()
	if got := read("desk", at.Add(25*time.Second), false); got.State != "ONLINE" || got.LastHealthyAt != "2026-12-12T00:00:24.000Z" || len(got.Diagnostics) != 0 {
		t.Fatal(got)
	}
}

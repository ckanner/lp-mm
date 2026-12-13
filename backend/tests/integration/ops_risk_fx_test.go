//go:build integration

package integration

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func fxPosition(t *testing.T, view ops.Risk) ops.Position {
	t.Helper()
	for _, p := range view.Positions {
		if p.Pair == "EUR/USD" {
			return p
		}
	}
	t.Fatal("missing EUR/USD position")
	return ops.Position{}
}

// Read the same live reservation from the operations listener and dealer
// service. No history table is edited to manufacture prices or fills.
func fxViews(t *testing.T, x fxTraceCase) (ops.Position, []ops.Alert) {
	t.Helper()
	b := x.brokers[0]
	raw, _ := x.client.call(t, "GET", "/ops/v1/risk", nil, 200)
	var r, dealer ops.Risk
	requireOK(t, json.Unmarshal(raw, &r))
	scope := ops.Operator{Entity: b.a.Entity, Actor: "dealer", Role: "dealer", Revision: 1, Grants: []string{"RISK_READ"}}
	requireOK(t, b.db.WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var e error
		dealer, e = f.TraderRisk(t.Context(), scope)
		return e
	}))
	p := fxPosition(t, r)
	if r.Source != "LEDGER" || dealer.Source != "" || len(dealer.Alerts)+len(dealer.Differences) != 0 || !reflect.DeepEqual(fxPosition(t, dealer), p) {
		t.Fatal("dealer and operator do not share the same FX hold, or dealer received an ops alert")
	}
	return p, r.Alerts
}

func TestOpsRiskFX(t *testing.T) {
	x := newFXTrace(t, "fx")
	b := x.brokers[0]
	prior := x.place("first", "0.02", "1000")
	b.submit()
	b.apply(b.exec(2, "settled", "F", "2", "0", "1000", "1000", "0.10", brokerNow(), false))
	old := x.trace(prior.OrderID).Legs[1].External[0]
	b.x.Base, b.x.Quote = riskUnits(t, "-1000"), units(t, "1118.9")
	b.observe("after-fill", true)
	current := x.place("next", "0.02", "1000")
	initial, _ := fxViews(t, x)
	if initial.Pending != "0" || initial.ExternalOrderID != "" || initial.DueAt == nil {
		t.Fatal("old order retained after fill", initial)
	}
	b.r.Intent.Trigger = "second"
	b.submit()
	var id, since string
	requireOK(t, b.d.b.QueryRow(t.Context(), `SELECT 'H-'||id,to_char(sending_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
   FROM venue_orders WHERE entity_id='issuer' AND pair='EUR/USD' AND in_flight>0`).Scan(&id, &since))
	if id == old.ID {
		t.Fatal("fixture reused a closed order")
	}
	check := func(stage, qty, state, warningAt string) {
		t.Helper()
		p, alerts := fxViews(t, x)
		if p.ExternalOrderID != id || p.Since == nil || *p.Since != since || p.Side != "SELL" || p.Pending != qty || p.Net != qty ||
			p.Sendable == nil || *p.Sendable != "0" || p.Reason != "UNVERIFIED" || !reflect.DeepEqual(p.DueAt, initial.DueAt) {
			t.Fatalf("%s: expected %s %s since %s, got %s %s", stage, id, qty, since, p.ExternalOrderID, p.Pending)
		}
		tr := x.trace(p.ExternalOrderID)
		ext := tr.Legs[1].External[0]
		if tr.OrderID != current.OrderID || ext.ID != id || ext.State != state || ext.Held != qty {
			t.Fatal("wrong FX order linked from risk", stage)
		}
		found := false
		for _, a := range alerts {
			if a.Source == "EUR/USD" && strings.Contains(a.Text, "外汇回报待核实") {
				if found || a.Reference != id || a.Since != warningAt {
					t.Fatal("wrong reference or reservation time", stage)
				}
				found = true
			}
		}
		if found != (warningAt != "") {
			t.Fatal("unexpected FX verification alert", stage, alerts)
		}
	}
	check("before acknowledgement", "1000", "UNVERIFIED", since)
	b.apply(b.exec(3, "ack", "0", "0", "1000", "0", "", "", brokerNow(), false))
	check("acknowledged", "1000", "OPEN", "")
	at := brokerNow()
	b.apply(b.exec(4, "partial", "F", "1", "600", "400", "400", "0.04", at, false))
	check("partially filled", "600", "OPEN", "")
	requireOK(t, b.peer.Close())
	if b.link.Read(t.Context()) == nil {
		t.Fatal("expected disconnect")
	}
	hello, e := b.db.OpenBroker(t.Context(), b.a)
	requireOK(t, e)
	if hello.Kind != broker.Admin || hello.Sequence != int64(b.out+1) {
		t.Fatal("wrong outbound Logon")
	}
	b.out = int(hello.Sequence)
	var sent int64
	requireOK(t, b.d.b.QueryRow(t.Context(), `SELECT sent_us FROM fx_trade_sent WHERE kind='A' AND seq=$1`, hello.Sequence).Scan(&sent))
	check("login in progress", "600", "UNVERIFIED", time.UnixMicro(sent).UTC().Format("2006-01-02T15:04:05.000Z"))
	b.connect(6)
	b.expect("2", map[string]string{"7": "5", "16": "5"})
	gap := fxRiskStamp(t, b, "LOGON")
	if gap == since {
		t.Fatal("fixture needs distinct send and gap clocks")
	}
	check("sequence gap", "600", "UNVERIFIED", gap)
	b.apply(b.exec(5, "partial", "F", "1", "600", "400", "400", "0.04", at, true))
	check("recovered", "600", "OPEN", "")
	b.apply(b.exec(7, "cancel", "C", "C", "0", "400", "", "", brokerNow(), false))
	end, alerts := fxViews(t, x)
	if end.Pending != "0" || end.ExternalOrderID != "" || end.Net != "600" {
		t.Fatal("cancel released the wrong amount")
	}
	for _, a := range alerts {
		if a.Reference == id || a.Reference == old.ID {
			t.Fatal("stale alert after cancellation")
		}
	}
	if tr := x.trace(id); tr.Legs[1].External[0].Confirmed != "400" || tr.Legs[1].External[0].State != "CANCELLED" {
		t.Fatal("history lost after cancel")
	}
	expect(t, b.d.b, `(SELECT count(*)=2 FROM venue_fills) AND (SELECT count(*)=2 FROM fx_dispatches)`)
	scope := netReader("neighbor")
	if f := opsGet(t, b.d, scope, ops.Query{Resource: "risk"}, "").(ops.Risk); len(f.Positions)+len(f.Alerts) != 0 {
		t.Fatal("foreign risk exposed")
	}
}

func TestOpsRiskFXReview(t *testing.T) {
	x := newFXTrace(t, "fx")
	b := x.brokers[0]
	order := x.place("held", "0.02", "1000")
	b.submit()
	b.apply(b.exec(2, "one", "F", "1", "600", "400", "400", "0.04", brokerNow(), false))
	before, _ := fxViews(t, x)
	// A second legal entity has a real position in the same instrument,
	// but none of issuer's external orders or warnings.
	key := risk.Key{Entity: "neighbor", Instrument: b.a.Pair}
	apply(t.Context(), b.d.b, riskPost(riskFill(t, key, 900, "4", "1.12", 0))).check(t, nil, false)
	unmatchedFIX(t, b, 3)
	current, alerts := fxViews(t, x)
	if !reflect.DeepEqual(current, before) || current.Pending != "600" || current.Net != "600" || current.ExternalOrderID == "" || current.Since == nil {
		t.Fatal("an unassigned conflict changed the reservation")
	}
	firstConflict := fxRiskStamp(t, b, "CONFLICT")
	check := false
	for _, a := range alerts {
		if a.Reference == current.ExternalOrderID && a.Since == firstConflict && strings.Contains(a.Text, "外汇回报待核实") {
			check = true
		}
	}
	if !check {
		t.Fatal("missing FX conflict alert")
	}
	b.connect(4)
	unmatchedFIX(t, b, 5)
	_, repeated := fxViews(t, x)
	if !reflect.DeepEqual(repeated, alerts) || fxRiskStamp(t, b, "CONFLICT") == firstConflict {
		t.Fatal("a later unassigned conflict changed the original alert time")
	}
	tr := x.trace(current.ExternalOrderID)
	if tr.OrderID != order.OrderID || tr.Legs[1].External[0].State != "UNVERIFIED" {
		t.Fatal("unverified trace not reachable")
	}
	other := opsGet(t, b.d, netReader("neighbor"), ops.Query{Resource: "risk"}, "").(ops.Risk)
	p := fxPosition(t, other)
	if p.Pending != "0" || p.Net != "4" || p.ExternalOrderID != "" || len(other.Alerts) != 0 {
		t.Fatal("matched a reservation by currency pair across entities")
	}
}

func fxRiskStamp(t *testing.T, b *brokerTrial, outcome string) string {
	t.Helper()
	var stamp string
	requireOK(t, b.d.b.QueryRow(t.Context(), `SELECT to_char(recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') FROM fx_trade_received WHERE outcome=$1 ORDER BY id DESC LIMIT 1`, outcome).Scan(&stamp))
	return stamp
}

func TestOpsRiskFXWarnings(t *testing.T) {
	x := newFXTrace(t, "fx")
	b := x.brokers[0]
	x.place("waiting", "0.02", "1000")
	b.submit()
	p, _ := fxViews(t, x)
	var d risk.Decision
	requireOK(t, b.db.WithinFacts(t.Context(), func(f *postgres.Facts) error {
		in := b.r.Risk
		var e error
		in.Position, e = f.LockPosition(t.Context(), b.r.Intent.Key)
		if e != nil {
			return e
		}
		in.Pending, e = f.PendingHedges(t.Context(), b.r.Intent.Key)
		if e != nil {
			return e
		}
		in.At, in.Halted = brokerNow(), true
		in.Bid, in.Ask = units(t, "1.119"), units(t, "1.121")
		in.Config.Revision = in.Position.ConfigRevision
		d, e = f.EvaluateRisk(t.Context(), in, b.r.Marks)
		return e
	}))
	if d.Reason != "HALTED" || !d.Alarm {
		t.Fatal("expected an independent risk warning", d.Reason)
	}
	after, alerts := fxViews(t, x)
	if after.ExternalOrderID != p.ExternalOrderID || after.Pending != "1000" || after.Since == nil || p.Since == nil || *p.Since != *after.Since {
		t.Fatal("risk re-evaluation changed the held order")
	}
	seen := make(map[string]bool)
	for _, a := range alerts {
		if a.Source != "EUR/USD" {
			continue
		}
		if a.Reference != p.ExternalOrderID || seen[a.ID] {
			t.Fatal("alert collision", a)
		}
		seen[a.ID] = true
		switch {
		case a.Text == "HALTED":
			if a.Since != d.At.UTC().Format("2006-01-02T15:04:05.000Z") {
				t.Fatal("wrong risk warning clock")
			}
		case strings.Contains(a.Text, "外汇回报待核实"):
			if a.Since != *p.Since {
				t.Fatal("wrong unacknowledged order clock")
			}
		default:
			t.Fatal("unexpected warning", a)
		}
	}
	if len(seen) != 2 {
		t.Fatal("lost one of the two alerts", alerts)
	}
}

// A portfolio decision after a broker fill belongs to that revision,
// even when the remaining exposure matches another customer's quantity.
func TestOpsRiskFXPortfolio(t *testing.T) {
	x := newFXTrace(t, "fx")
	b := x.brokers[0]
	first := x.place("first", "0.02", "1000")
	b.submit()
	next := x.place("second", "0.02", "1000")
	b.apply(b.exec(2, "settled", "F", "2", "0", "1000", "1000", "0.10", brokerNow(), false))
	original := x.trace(first.OrderID).Legs[1].External[0]
	b.x.Base, b.x.Quote = riskUnits(t, "-1000"), units(t, "1118.9")
	b.observe("after-fill", true)
	b.r.Intent.Trigger = "remaining"
	b.submit()
	p, _ := fxViews(t, x)
	if p.Net != "1000" || p.Pending != "1000" || p.ExternalOrderID == "" || p.ExternalOrderID == original.ID || p.Sendable == nil || *p.Sendable != "0" {
		t.Fatal("portfolio reservation was lost or linked to the closed order")
	}
	expect(t, b.d.b, `(SELECT a.revision=3 FROM risk_actions a JOIN fx_dispatches d ON d.action_id=a.id
    WHERE 'H-'||d.order_id=$1)`, p.ExternalOrderID)
	x.client.call(t, "GET", "/ops/v1/traces/"+p.ExternalOrderID, nil, 404)
	if tr := x.trace(next.OrderID); len(tr.Legs[1].External) != 0 || len(tr.Evidence) != 0 {
		t.Fatal("unrelated portfolio order assigned to the second customer")
	}
	if tr := x.trace(first.OrderID); len(tr.Legs[1].External) != 1 || !reflect.DeepEqual(tr.Legs[1].External[0], original) {
		t.Fatal("original customer link changed")
	}
}

//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func opsSchema(t *testing.T) (*database, []string) {
	t.Helper()
	d, _ := statementSchema(t)
	var downs []string
	for _, name := range []string{"00019_external_proofs", "00021_operations", "00022_operations_cash", "00023_operations_views", "00024_policy_choices", "00026_ops_system"} {
		up, down := extendSchema(t, d, name)
		requireOK(t, d.migrate(t.Context(), down))
		requireOK(t, d.migrate(t.Context(), up))
		downs = append(downs, down)
	}
	// It needs the receipts of 00021. Nothing later is involved.
	up, down := extendSchema(t, d, "00044_hedge_endings")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	return d, downs
}
func opsAdmin() ops.Operator {
	return ops.Operator{TradingLead: true, Entity: "issuer", Actor: "operator", Role: "operator", Revision: 1, AllParties: true, AllAccounts: true, Customers: []string{"client"},
		Grants: []string{"CONFIG_READ", "RISK_READ", "CASH_READ", "CASH_REGISTER", "CASH_REVERSE", "RECON_READ", "RECON_FOLLOWUP", "EXTERNAL_READ", "EXTERNAL_REVIEW", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE", "USER_ADMIN"}}
}
func opsWrite(s ops.Operator, c ops.Command, out *ops.Receipt) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		r, e := f.WriteOperations(ctx, s, c)
		if out != nil {
			*out = r
		}
		return postgres.Result{ID: 1}, e
	}
}
func opsWant(t *testing.T, e error, want string) {
	t.Helper()
	if want == "" {
		requireOK(t, e)
		return
	}
	var failure *ops.Failure
	if !errors.As(e, &failure) || failure.Code != want {
		t.Fatalf("expected %s, got %v", want, e)
	}
}
func opsDo(t *testing.T, d *database, s ops.Operator, c ops.Command, want string) ops.Receipt {
	t.Helper()
	var x ops.Receipt
	opsWant(t, apply(t.Context(), d.a, opsWrite(s, c, &x)).err, want)
	if want == "" && (x.OperationID != c.CommandID() || x.Audit == nil || x.Audit.Actor != s.Actor || x.Revision == "") {
		t.Fatal(x)
	}
	return x
}
func opsGet(t *testing.T, d *database, s ops.Operator, q ops.Query, want string) any {
	t.Helper()
	var v any
	e := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { var e error; v, e = f.ReadOperations(t.Context(), s, q); return e })
	opsWant(t, e, want)
	return v
}
func sameReceipt(t *testing.T, a, b ops.Receipt) {
	t.Helper()
	var x, y map[string]any
	one, e := json.Marshal(a)
	requireOK(t, e)
	requireOK(t, json.Unmarshal(one, &x))
	two, e := json.Marshal(b)
	requireOK(t, e)
	requireOK(t, json.Unmarshal(two, &y))
	one, e = json.Marshal(x)
	requireOK(t, e)
	two, e = json.Marshal(y)
	requireOK(t, e)
	if string(one) != string(two) {
		t.Fatal(string(one), string(two))
	}
}
func TestOpsCatalogue(t *testing.T) {
	d, downs := opsSchema(t)
	configureOrders(t, d)
	s := opsAdmin()
	q := ops.Query{Resource: "catalogue", Section: "parties"}
	id := ops.ResourceID("issuer", "CREDIT_LIMIT", "client", "", "")
	page := opsGet(t, d, s, q, "").(ops.Catalogue)
	if len(page.Items) != 2 || page.Items[0].Value != "200000" || page.Items[0].Editable || page.Items[0].ResourceID != id {
		t.Fatal(page)
	}
	c := ops.Change{OperationID: "limits", ResourceID: id, ExpectedVersion: "1", Value: "1234.50", Reason: "line change"}
	opsDo(t, d, s, c, "FORBIDDEN")
	s.Grants = append(s.Grants, id, "OPS_CONTEXT", "RULE_MANAGE")
	misgranted := s
	misgranted.TradingLead = false
	opsDo(t, d, misgranted, c, "FORBIDDEN")
	if opsGet(t, d, misgranted, q, "").(ops.Catalogue).Items[0].Editable {
		t.Fatal("a resource grant alone enabled a limit change")
	}
	bad := c
	bad.Value = "0.001"
	opsDo(t, d, s, bad, "INVALID_CONFIG")
	var a, b ops.Receipt
	_, r := d.contend(t, opsWrite(s, c, &a), opsWrite(s, c, &b), false)
	r.check(t, nil, false)
	sameReceipt(t, a, b)
	if a.Audit.OldValue != "200000" || a.Audit.NewValue != "1234.5" || a.Audit.Version != "2" {
		t.Fatal(a.Audit)
	}
	if fresh := opsGet(t, d, s, q, "").(ops.Catalogue); len(fresh.Audit) != 1 || fresh.Audit[0] != *a.Audit {
		t.Fatal(fresh)
	}
	back := ops.Query{Resource: "operations", ID: "limits"}
	opsGet(t, d, misgranted, back, "FORBIDDEN")
	sameReceipt(t, a, opsGet(t, d, s, back, "").(ops.Receipt))
	audit := opsGet(t, d, s, ops.Query{Resource: "audit", ID: "limits"}, "").(*ops.Audit)
	if *audit != *a.Audit {
		t.Fatal(audit)
	}
	c.Value = "2000"
	opsDo(t, d, s, c, "OPERATION_MISMATCH")
	c.OperationID = "stale"
	opsDo(t, d, s, c, "VERSION_CONFLICT")
	blocked := s
	blocked.AllParties = false
	blocked.Parties = []string{"foreign"}
	opsGet(t, d, blocked, back, "FORBIDDEN")
	if p := opsGet(t, d, blocked, q, "").(ops.Catalogue); len(p.Items) > 0 {
		t.Fatal(p)
	}
	for _, target := range []string{"actor", "entity"} {
		other := s
		if target == "actor" {
			other.Actor = "another"
		} else {
			other.Entity = "foreign"
		}
		opsGet(t, d, other, back, "NOT_FOUND")
	}
	for _, step := range [][3]string{{"prices", "PAIR_BPS", "12"}, {"pairs", "PAIR_ENABLED", "false"}, {"pairs", "PAIR_ENABLED", "true"}, {"settings", "SINGLE_LIMIT", "10000"}, {"settings", "DAILY_LIMIT", "100000"}, {"risk", "LONG_LIMIT", "2.5"}, {"risk", "SHORT_LIMIT", "2.1"}, {"risk", "QUANTITY_THRESHOLD", "0.1"}} {
		q.Section = step[0]
		p := opsGet(t, d, s, q, "").(ops.Catalogue)
		var current ops.Resource
		for _, v := range p.Items {
			if v.Kind == step[1] {
				current = v
			}
		}
		if current.Kind == "" {
			t.Fatal(step, p)
		}
		s.Grants = append(s.Grants, current.ResourceID)
		cmd := ops.Change{OperationID: step[1] + current.Version, ResourceID: current.ResourceID, ExpectedVersion: current.Version, Value: step[2], Reason: "change"}
		out := opsDo(t, d, s, cmd, "")
		if out.Audit.NewValue != step[2] || out.Audit.Version == current.Version {
			t.Fatal(step, out.Audit)
		}
	}
	q.Section, q.Limit = "risk", 1
	check := q
	for _, kind := range []string{"QUANTITY_THRESHOLD", "SHORT_LIMIT", "LONG_LIMIT"} {
		part := opsGet(t, d, s, check, "").(ops.Catalogue)
		if len(part.Items) != 1 || part.Items[0].Kind != kind || len(part.Audit) != 1 || part.Audit[0].ResourceID != part.Items[0].ResourceID {
			t.Fatalf("latest changes first: want %s, got %+v", kind, part.Items)
		}
		check.Cursor = part.NextCursor
	}
	p := opsGet(t, d, s, q, "").(ops.Catalogue)
	q.Cursor = p.NextCursor
	if q.Cursor == "" || opsGet(t, d, s, q, "").(ops.Catalogue).Items[0].ResourceID == p.Items[0].ResourceID {
		t.Fatal(p)
	}
	q.Section = "settings"
	opsGet(t, d, s, q, "INVALID_CONFIG")
	code(t, d.migrate(t.Context(), downs[1]), "LP007")
}

func TestOpsTrace(t *testing.T) {
	d, _ := opsSchema(t)
	x := reconcileFixture(t, d)
	compare(t, d, x, nil)
	s := opsAdmin()
	x.Reference = "bad"
	x.Sheets[0].Rows[8].Value = "0.018"
	bad := compare(t, d, x, nil)
	if len(bad.Findings) == 0 {
		t.Fatal("no difference")
	}
	batches := ops.Query{Resource: "reconciliations", Limit: 1}
	first := opsGet(t, d, s, batches, "").(ops.BatchPage)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatal(first)
	}
	batches.Cursor = first.NextCursor
	if p := opsGet(t, d, s, batches, "").(ops.BatchPage); p.Items[0].ID == first.Items[0].ID || p.NextCursor != "" {
		t.Fatal(p)
	}
	q := ops.Query{Resource: "reconciliations", ID: first.Items[0].ID}
	report := opsGet(t, d, s, q, "").(ops.Batch)
	line := report.Findings[0]
	cmd := ops.Followup{OperationID: "note", Batch: q.ID, FindingID: line.ID, Proof: "verified-adjusted", ExpectedVersion: line.Version, Reason: "new source"}
	receipt := opsDo(t, d, s, cmd, "")
	sameReceipt(t, receipt, opsDo(t, d, s, cmd, ""))
	if receipt.Finding.State != "RECHECK" || receipt.Finding.Observed != line.Observed || receipt.Finding.Notes[0].OperationID != cmd.OperationID {
		t.Fatal(receipt.Finding)
	}
	changed := s
	changed.Actor = "second"
	cmd.ExpectedVersion = receipt.Finding.Version
	// A second principal cannot take the same entity-wide intention ID,
	// even with a newer version and authorization to make a new note.
	opsDo(t, d, changed, cmd, "OPERATION_MISMATCH")
	cmd.OperationID = "second-followup"
	if got := opsDo(t, d, changed, cmd, ""); len(got.Finding.Notes) != 2 {
		t.Fatal(got.Finding)
	}
	frame := opsGet(t, d, s, ops.Query{Resource: "risk"}, "").(ops.Risk)
	if len(frame.Differences) == 0 || len(frame.Positions) != 1 || *frame.Positions[0].Sendable != "0" {
		t.Fatal(frame)
	}
	trace := func(id string) ops.Trace {
		return opsGet(t, d, s, ops.Query{Resource: "traces", ID: id}, "").(ops.Trace)
	}
	order := trace("O1")
	if order.Party != "client" || order.Amount != "30" || len(order.Legs) != 1 || len(order.Legs[0].External) != 1 || len(order.Entries) != 5 || len(order.Evidence) != 1 || order.Batch == nil || order.Batch.ID != q.ID {
		t.Fatalf("%+v", order)
	}
	h := order.Legs[0].External[0]
	if h.Held != "0.22" || h.Confirmed != "0.08" || len(h.Fills) != 1 || h.Fills[0].Proof == "" {
		t.Fatal(h)
	}
	for _, id := range []string{order.QuoteID, order.ObligationID, order.Legs[0].ID, order.Entries[0].ID, order.Evidence[0].ID, h.ID, h.Fills[0].FillID, order.Batch.ID} {
		if got := trace(id); got.OrderID != "O1" {
			t.Fatal(got)
		}
	}
	scoped := s
	scoped.Grants = []string{"RISK_READ"}
	basic := opsGet(t, d, scoped, ops.Query{Resource: "traces", ID: "O1"}, "").(ops.Trace)
	if len(basic.Entries)+len(basic.Evidence)+len(basic.Legs[0].External) != 0 || basic.Batch != nil {
		t.Fatal(basic)
	}
	opsGet(t, d, scoped, ops.Query{Resource: "traces", ID: h.ID}, "NOT_FOUND")
}

func opsTrade(t *testing.T, d *database) {
	s, _ := configureOrders(t, d)
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	apply(t.Context(), d.a, executeOrder(s, orders.Intent{ClientOrderID: "test", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}, &orders.Receipt{})).check(t, nil, false)
}

func TestOpsIntentKey(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		d, _ := opsSchema(t)
		configureOrders(t, d)
		s := opsAdmin()
		limit := ops.ResourceID("issuer", "CREDIT_LIMIT", "client", "", "")
		pricing := ops.ResourceID("issuer", "PAIR_BPS", "client", "client", "BTC/USDT")
		s.Grants = append(s.Grants, limit, pricing, "OPS_CONTEXT", "RULE_MANAGE")
		other := s
		other.Actor = "other"
		a := ops.Change{OperationID: "org-key", ResourceID: limit, ExpectedVersion: "1", Value: "1234.50", Reason: "update"}
		b := ops.Change{OperationID: "org-key", ResourceID: pricing, ExpectedVersion: "1", Value: "9", Reason: "price"}
		var first, second ops.Receipt
		_, out := d.contend(t, opsWrite(s, a, &first), opsWrite(other, b, &second), rollback)
		if rollback {
			out.check(t, nil, false)
			sameReceipt(t, second, opsDo(t, d, other, b, ""))
			opsGet(t, d, s, ops.Query{Resource: "operations", ID: "org-key"}, "NOT_FOUND")
			expect(t, d.a, "(SELECT revision=1 FROM budget_heads WHERE institution_id='client' AND asset='')")
		} else {
			opsWant(t, out.err, "OPERATION_MISMATCH")
			if second.OperationID != "" || second.Audit != nil {
				t.Fatal("foreign receipt leaked")
			}
			sameReceipt(t, first, opsDo(t, d, s, a, ""))
			opsGet(t, d, other, ops.Query{Resource: "operations", ID: "org-key"}, "NOT_FOUND")
			expect(t, d.a, "(SELECT max(revision)=1 FROM trading_policies)")
		}
		expect(t, d.a, "(SELECT count(*)=1 FROM ops_commands) AND (SELECT count(*)=1 FROM ops_receipts)")
	}
}

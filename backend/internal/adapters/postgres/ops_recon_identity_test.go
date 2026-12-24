package postgres

import (
	"reflect"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func identityFinding() recon.Finding {
	return recon.Finding{ID: 1, Version: 1, Trace: "H2", Check: recon.Order,
		Source:   recon.Source{Venue: "alpha", Account: "account"},
		Key:      recon.Key{Kind: "ORDER", Asset: "EUR/USD", Field: "REMOTE_ID", Reference: "client-id"},
		Expected: "123", Observed: "123.0", Difference: "0", Reason: "DIFFERENCE"}
}

func TestOpsOrderIdentityViews(t *testing.T) {
	s := opAdmin()
	order := identityFinding()
	fill := order
	fill.ID, fill.Trace, fill.Kind, fill.Field = 2, "H2/F8", "FILL", "ORDER_ID"
	fill.Expected, fill.Observed = "0.000000000000000001", strings.Repeat("9", 38)
	fill.Difference = strings.Repeat("9", 37) + "8." + strings.Repeat("9", 18)
	fee := fill
	fee.ID, fee.Field, fee.Expected, fee.Observed, fee.Difference = 3, "FEE", "1", "3", "2"
	for _, mutate := range []func(*recon.Finding){
		func(x *recon.Finding) { x.Check = recon.Stock },
		func(x *recon.Finding) { x.Kind = "FILL" },
		func(x *recon.Finding) { x.Field = "ORDER_ID" },
		func(x *recon.Finding) { x.Kind = "LOCAL" },
	} {
		x := order
		mutate(&x)
		if y := opFinding(1, "manager", x); y.Difference == nil || *y.Difference != "0" {
			t.Fatal("hid a delta without a matching identity field", x)
		}
	}
	report := recon.Report{Cut: recon.Cut{Entity: s.Entity, At: sampleTime}, Owner: "finance", Findings: []recon.Finding{order, fill, fee}}
	read := rowOf("ReadReconRun", asJSON(report), asJSON([]recon.Note{}))
	trace := rowOf("OpsTrace", int64(1), orderUS, orderUS, asJSON(orders.Receipt{OrderID: "O1", FilledAt: sampleTime}), "client", int64(12),
		asJSON([]ops.Leg{{ID: "L-1-FX"}}), []byte("[]"), []byte("[]"), int64(1))
	risk := rowOf("RiskFrame", orderUS, orderUS, false, asJSON(ops.Aggregate{Asset: "USD"}), []byte("[]"), []byte("[]"), []byte("[]"))
	latest := rowOf("LatestReconProblems", asJSON(map[string]any{"ID": 1, "Count": 3, "Items": report.Findings}))
	check := func(b ops.Batch) {
		t.Helper()
		if len(b.Findings) != 3 || b.Findings[0].Difference != nil || b.Findings[1].Difference != nil ||
			b.Findings[2].Difference == nil || *b.Findings[2].Difference != "2" {
			t.Errorf("misclassified order delta: %+v", b.Findings)
		}
		for i, f := range b.Findings {
			if f.Expected != report.Findings[i].Expected || f.Observed != report.Findings[i].Observed || f.Reason != "DIFFERENCE" {
				t.Fatal("lost the original values")
			}
		}
	}
	orderRun(t, []sqlStep{read, trace, read, risk, latest}, func(f *Facts) error {
		read := func(resource, id string) any {
			out, err := f.ReadOperations(t.Context(), s, ops.Query{Resource: resource, ID: id})
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		check(read("reconciliations", "B-1").(ops.Batch))
		check(*read("traces", "O1").(ops.Trace).Batch)
		d := read("risk", "").(ops.Risk).Differences
		if len(d) != 3 || d[0].Difference != nil || d[1].Difference != nil || d[2].Difference == nil || *d[2].Difference != "2" {
			t.Errorf("risk projection changed the wrong fields: %+v", d)
		}
		return nil
	}, nil)
}

func TestOpsOriginalFollowupIdentity(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "operations", ID: "note"}
	archive := func(x recon.Finding) ops.Receipt {
		// Old receipt DTOs do not carry the field or kind. This exact
		// arithmetic result must survive in storage, never in the ID view.
		line := opFinding(7, "finance", x)
		line.Version, line.Difference = "3", &x.Difference
		line.AddNote(ops.Note{OperationID: "first", Actor: "someone", Proof: "previous"})
		line.AddNote(ops.Note{OperationID: q.ID, Actor: s.Actor, Proof: "original", Reason: "then"})
		return ops.Receipt{OperationID: q.ID, Revision: "92", Status: "APPLIED", Finding: &line,
			Audit: &ops.Audit{Actor: s.Actor, OperationID: q.ID, ResourceID: line.ID, Version: "3", Kind: "RECON_FOLLOWUP"}}
	}
	prior := func(r ops.Receipt) sqlStep {
		return rowOf("ReadOperation", "RECON_FOLLOWUP", "sig", int64(9), "", "", "", true, asJSON(r), false)
	}
	original := func(x recon.Finding) sqlStep {
		return rowOf("OriginalFollowupFinding", int64(7), int64(1), int64(3), "original", "finance", asJSON(x))
	}
	one := identityFinding()
	for _, x := range []recon.Finding{one, {
		ID: 1, Check: recon.Order, Trace: "H2/F1", Source: one.Source,
		Key: recon.Key{Kind: "FILL", Asset: "EUR/USD", Field: "FEE"}, Expected: "1", Observed: "2", Difference: "1", Reason: "DIFFERENCE",
	}} {
		want := archive(x)
		steps := []sqlStep{prior(want), original(x)}
		if x.Field == "REMOTE_ID" {
			want.Finding.Difference = nil
		}
		opSuccess(t, steps, func(f *Facts) error {
			out, err := f.ReadOperations(t.Context(), s, q)
			if err == nil && !reflect.DeepEqual(out, want) {
				t.Fatal("replayed receipt changed its original note, version, or field", out)
			}
			return err
		})
	}
	for _, mutate := range []func(*ops.Receipt){
		func(r *ops.Receipt) { r.Finding.Batch = "B-8" },
		func(r *ops.Receipt) { r.Finding.ID = "D-7-2" },
		func(r *ops.Receipt) { r.Finding.Version = "4" },
		func(r *ops.Receipt) { r.Finding.Proof = "latest" },
		func(r *ops.Receipt) { r.Finding.Source = "another" },
		func(r *ops.Receipt) { r.Finding.Asset = "GBP/USD" },
		func(r *ops.Receipt) { r.Finding.Reference = "H3" },
		func(r *ops.Receipt) { r.Finding.Expected = "122" },
		func(r *ops.Receipt) { r.Finding.Observed = "123" },
		func(r *ops.Receipt) { *r.Finding.Difference = "9" },
		func(r *ops.Receipt) { r.Finding.Reason = "MISSING_EXTERNAL" },
		func(r *ops.Receipt) { r.Finding.Owner = "elsewhere" },
		func(r *ops.Receipt) { r.Audit.ResourceID = "D-7-2" },
		func(r *ops.Receipt) { r.Audit.Actor = "other" },
		func(r *ops.Receipt) { r.Audit.Version = "4" },
		func(r *ops.Receipt) { r.Audit.OperationID = "another" },
		func(r *ops.Receipt) { r.Audit.Kind = "RECON_VERIFY" },
	} {
		bad := archive(one)
		mutate(&bad)
		orderRun(t, []sqlStep{prior(bad), original(one)}, opRead(t, s, q), ErrInvalid)
	}
	wrong := one
	wrong.Check = recon.Stock
	orderRun(t, []sqlStep{prior(archive(one)), original(wrong)}, opRead(t, s, q), ErrInvalid)
	for _, idx := range []int{1, 5} {
		bad := original(one)
		if idx == 1 {
			bad.values[idx] = int64(2)
		} else {
			bad.values[idx] = []byte("{")
		}
		orderRun(t, []sqlStep{prior(archive(one)), bad}, opRead(t, s, q), ErrInvalid)
	}
	s.AllParties = false
	opFail(t, []sqlStep{prior(archive(one))}, opRead(t, s, q), "FORBIDDEN")
}

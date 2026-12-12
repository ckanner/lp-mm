package postgres

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// Include highest-cost JSON escapes, even when the character count itself
// would easily fit. Each visible source has an original and a correction.
func TestFundsPageEnvelope(t *testing.T) {
	s := opAdmin()
	rows := make([]opCashState, 100)
	for i := range rows {
		x := opSourceSample()
		x.Observed = orderUS - int64(i)
		x.Source.EventID = "source-" + opNumber(int64(i))
		x.Source.Statement = strings.Repeat("S", 128)
		x.Source.Line = strings.Repeat("L", 128)
		x.Source.Proof = strings.Repeat("P", 128)
		x.Booked = &ops.Journal{ID: "J-CASH-1", Source: x.Source.EventID, Reason: strings.Repeat("<", 120), Proof: x.Source.Proof}
		x.Corrected = &ops.Journal{ID: "J-CASH-2", Source: x.Source.EventID, Reason: strings.Repeat("汉\"\\>", 30), Proof: x.Source.Proof, Reverses: x.Booked.ID}
		rows[i] = x
	}
	q := ops.Query{Resource: "cash-events", Limit: 100}
	step := func(xs []opCashState) []sqlStep {
		return []sqlStep{rowOf("ListOpsCash", orderUS, int64(20), asJSON(xs))}
	}
	var page ops.CashPage
	read := func(f *Facts) error {
		v, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			page = v.(ops.CashPage)
		}
		return e
	}
	opSuccess(t, step(rows), read)
	n := len(page.Sources)
	if n < 1 || n >= len(rows) || len(page.Journal) != 2*n || len(page.NextCursor) > 512 || page.NextCursor == "" || len(asJSON(page)) > 64<<10 {
		t.Fatal("page split or overflow", n)
	}
	q.Cursor = page.NextCursor
	c, size, err := pageFor(s, q)
	if err != nil || c.At != rows[n-1].Observed || c.Last != rows[n-1].Source.EventID || c.Cut != orderUS {
		t.Fatal("wrong boundary", c, err)
	}
	opSuccess(t, step(rows[n:]), read)
	c.At++
	q.Cursor = c.encode()
	opFail(t, step(rows[n:]), read, "VERSION_CONFLICT")
	c.At--
	c.Cut = orderUS + 1
	c.Mark = c.fundsMark(size, "20")
	q.Cursor = c.encode()
	opFail(t, step(rows[n:]), read, "VERSION_CONFLICT")
	q.Cursor = ""
	rows[0].Booked.Reason = strings.Repeat("a", 64<<10)
	opFail(t, step(rows[:1]), read, "REPORT_TOO_LARGE")
}

func TestFundsHistoryBoundary(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "obligations", ID: "S-1", Limit: 1}
	event := opSourceSample()
	var result ops.Obligation
	read := func(f *Facts) error {
		v, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			result = v.(ops.Obligation)
		}
		return e
	}
	step := func(xs ...opCashState) []sqlStep { return []sqlStep{opDueStep("50", xs)} }
	opSuccess(t, step(event, event), read)
	q.Cursor = result.NextCursor
	c, _, err := pageFor(s, q)
	if err != nil || c.Last != "event" || c.ActionAt != 100 || c.ActionID != 7 || len(result.Sources) != 1 || len(result.Allocations) != 1 || result.AllocationOnly {
		t.Fatal("incorrect split", c, result)
	}
	opSuccess(t, step(event), read)
	if result.NextCursor != "" {
		t.Fatal("did not finish")
	}
	c.ActionID--
	q.Cursor = c.encode()
	opFail(t, step(event), read, "VERSION_CONFLICT")
	q.Cursor = ""
	event.Source.Proof = strings.Repeat("a", 64<<10)
	opFail(t, step(event), read, "REPORT_TOO_LARGE")
}

// The old receipt did not always save the source used in this assignment.
// The only safe balance to return is a source present in that receipt.
func TestFundsArchivedReceipt(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "operations", ID: "paid"}
	assigned := ops.Assigned{OperationID: "paid", Source: "event", Journal: "J-89", Amount: "1"}
	history := slices.Repeat([]ops.Assigned{{OperationID: "unrelated", Source: "unrelated", Journal: "J-70", Amount: "2"}}, 1000)
	history[999] = assigned
	o := ops.Obligation{ID: "S-1", Party: "client", Version: "3", AsOf: opStamp(orderUS), Sources: []ops.Source{{ID: "event", Remaining: "3"}, {ID: "unrelated"}}, Allocations: history, NextCursor: "old"}
	r := ops.Receipt{OperationID: "paid", Audit: &ops.Audit{Actor: s.Actor, Kind: "SETTLEMENT_ALLOCATE", ResourceID: "S-1", Version: "3", OperationID: "paid"}, Current: o}
	step := func() sqlStep {
		return rowOf("ReadOperation", "SETTLEMENT_ALLOCATE", "digest", int64(9), "client", "", "bank", false, asJSON(r), true)
	}
	read := func(f *Facts) error {
		v, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			body := asJSON(v)
			var parsed struct{ Current ops.Obligation }
			if len(body) > 64<<10 || json.Unmarshal(body, &parsed) != nil {
				t.Fatal("oversized archive")
			}
			result := parsed.Current
			if !result.AllocationOnly || result.NextCursor != "" || result.AsOf != o.AsOf || !slices.Equal(result.Allocations, []ops.Assigned{assigned}) || len(result.Sources) > 1 || len(result.Sources) == 1 && result.Sources[0].Remaining != "3" {
				t.Fatal(result)
			}
			if (o.Sources[0].ID == "event") != (len(result.Sources) == 1) {
				t.Fatal("invented or missing source")
			}
		}
		return e
	}
	lookup := rowOf("ArchivedAllocation", "event", "J-89", "1")
	for _, source := range []string{"event", "not-saved"} {
		o.Sources[0].ID = source
		o.Allocations, o.NextCursor = history, ""
		r.Current = o
		opSuccess(t, []sqlStep{step(), lookup}, read)
		// Two old actor-scoped actions can have the same display ID.
		// Resolve the archived assignment using its actor and revision.
		o.Allocations = []ops.Assigned{assigned, {OperationID: "paid", Journal: "J-88", Source: "unrelated", Amount: "2"}}
		r.Current = o
		opSuccess(t, []sqlStep{step(), lookup}, read)
		// A small first page may lack either or both sides of this link.
		o.Allocations = []ops.Assigned{{OperationID: "unrelated", Source: "unrelated"}}
		r.Current = o
		opSuccess(t, []sqlStep{step(), lookup}, read)
		o.Allocations = []ops.Assigned{assigned}
		o.NextCursor = "old"
		r.Current = o
		opSuccess(t, []sqlStep{step(), lookup}, read)
		o.NextCursor = ""
		r.Current = o
		if source == "event" {
			opSuccess(t, []sqlStep{step()}, opRead(t, s, q))
		} else {
			opSuccess(t, []sqlStep{step(), lookup}, read)
			interruptSQL(t, []sqlStep{step(), lookup}, read)
		}
	}
	s.Revision++
	opFail(t, []sqlStep{step()}, read, "FORBIDDEN")
	s.Revision--
	for _, change := range []func(*ops.Receipt){
		func(v *ops.Receipt) { v.Audit.ResourceID = "S-2" },
		func(v *ops.Receipt) { v.Audit.Actor = "other" },
		func(v *ops.Receipt) { v.Audit.Version = "4" },
		func(v *ops.Receipt) { v.Audit.OperationID = "other" },
		func(v *ops.Receipt) { v.Audit.Kind = "other" },
		func(v *ops.Receipt) { v.Current = "invalid" },
		func(v *ops.Receipt) { v.Current = ops.Obligation{ID: "S-1", Version: "3", Party: "other"} },
		func(v *ops.Receipt) {
			v.Current = ops.Obligation{ID: "S-1", Version: "1", Party: "client"}
			v.Audit.Version = "1"
		},
	} {
		old := r
		audit := *r.Audit
		r.Audit = &audit
		change(&r)
		orderRun(t, []sqlStep{step()}, read, ErrInvalid)
		r = old
	}
}

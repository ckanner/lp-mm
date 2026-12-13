package postgres

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func TestOpsCapacity(t *testing.T) {
	s := opAdmin()
	var v ops.PartyCapacity
	q := ops.Query{Resource: "capacity", ID: "client"}
	read := func(f *Facts) error {
		x, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			v = x.(ops.PartyCapacity)
		}
		return e
	}
	s.AllParties = false
	opFail(t, nil, read, "FORBIDDEN")
	s.AllParties = true
	lots := asJSON([]capacity.Lot{{Currency: "USD", Principal: "30", Frozen: "3", Paid: "2", Verified: true, Reference: "12"}})
	step := func(used string, p []byte, blocked bool) []sqlStep {
		return []sqlStep{rowOf("OpsCapacity", p, int64(3), int64(4), used, int64(100), "100", blocked, lots)}
	}
	p := asJSON(policySample())
	opSuccess(t, step("79", p, false), read)
	if d := v.Capacity.Deposit; d.Principal != "25" || d.Verified == nil || *d.Verified != "30" || d.Withdrawal == nil || *d.Withdrawal != "3" || d.Offset == nil || *d.Offset != "2" || v.Capacity.Status != "READY" {
		t.Fatal(v, d)
	}
	for _, test := range [][2]string{{"80", "NEAR"}, {"100", "LIMIT"}, {"101", "GAP"}, {"1", "FROZEN"}, {"bad", "MISSING"}} {
		orderRun(t, step(test[0], p, test[1] == "FROZEN"), read, nil)
		if v.Capacity.Status != test[1] || v.Capacity.Available != "0" {
			t.Fatal(v)
		}
	}
	orderRun(t, step("0", []byte("bad"), false), read, ErrInvalid)
}
func opDueStep(owed string, sources []opCashState) sqlStep {
	history := make([]opAllocationRow, 0, len(sources))
	for i, src := range sources {
		src.Observed = 100
		history = append(history, opAllocationRow{Cash: src, Action: &opAssignment{Actor: "operator", ID: int64(7 - i), At: 100, Assigned: ops.Assigned{OperationID: opRef("operator", "paid"), Source: "event", Amount: "10", Journal: "J-3"}}})
	}
	return rowOf("OpsObligation", "client", int64(2), int64(0), int64(3), int64(2), "50", int64(100), "USD", owed, "1", "BTC", "1", "0", int64(500), false, "", asJSON(history))
}
func TestOpsSettlement(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "obligations", ID: "S-1", Limit: 1}
	src := opSourceSample()
	src.Source.Direction, src.Source.Asset = "OUT", "BTC"
	src.Source.Account = "bank-ledger"
	projected := opAvailable(s, src, ops.Obligation{})
	if projected.Account != src.Source.Account || projected.Account == src.Counter {
		t.Fatal("missing or incorrect settlement source alias")
	}
	read := opRead(t, s, q)
	opSuccess(t, []sqlStep{opDueStep("50", []opCashState{src, src})}, read)
	for _, x := range []string{"bad", "0"} {
		orderRun(t, []sqlStep{opDueStep(x, nil)}, read, ErrInvalid)
	}
}
func TestOpsApply(t *testing.T) {
	s := opAdmin()
	x := ops.Allocation{OperationID: "paid", Reason: "confirmed", Source: "event", Journal: "J-CASH-12", ObligationID: "S-1", Amount: "10", ExpectedVersion: "1", CashVersion: "3", PolicyVersion: "2"}
	write := func(f *Facts) error {
		r, err := f.WriteOperations(t.Context(), s, x)
		if err == nil {
			item := r.Current.(ops.Obligation)
			if !item.AllocationOnly || len(item.Allocations) != 1 || item.Allocations[0].OperationID != x.OperationID || item.NextCursor != "" {
				t.Fatal("wrong receipt")
			}
		}
		return err
	}
	v := opSourceSample()
	v.Reversal = ""
	start := slices.Concat(opSourceSteps(v), []sqlStep{opPayLock()}, budgets()[:2])
	locked := append(slices.Clone(start), opDueStep("50", []opCashState{v}))
	full := slices.Concat(locked, settledSteps(opPayLock(), "0", "0"), []sqlStep{
		rowOf("AvailablePayment", "10"), rowOf("ClaimJournal", int64(3)), countOf("WriteEntry", 1), countOf("WriteEntry", 1), countOf("AuditJournal", 1), rowOf("RecordAllocation", int64(7)), opDueStep("50", []opCashState{v}), opSave()})
	opSuccess(t, full, write)
	unexpected := append(slices.Clone(full[:len(full)-2]), opDueStep("50", nil))
	orderRun(t, unexpected, write, ErrInvalid)

	opFail(t, append(start, opDueStep("50", nil)), write, "EVIDENCE_MISMATCH")
	x.Amount = "10.01"
	opFail(t, locked, write, "ALLOCATION_EXCEEDED")
	x.PolicyVersion = "3"
	opFail(t, locked, write, "VERSION_CONFLICT")
	v.Source.Purpose = "DEPOSIT"
	s.Grants = s.Grants[:len(s.Grants)-1]
	opFail(t, opSourceSteps(v), write, "FORBIDDEN")
	v.Evidence = 0
	opFail(t, opSourceSteps(v), write, "EVIDENCE_MISMATCH")
}

func TestOpsExactRemainder(t *testing.T) {
	s := opAdmin()
	x := ops.Allocation{OperationID: "claim", Reason: "confirmed", Source: "event", Journal: "J-CASH-12", ObligationID: "S-1", Amount: "0.0000001", ExpectedVersion: "1", CashVersion: "3", PolicyVersion: "2"}
	src := opSourceSample()
	src.Reversal, src.Source.Asset, src.Remaining = "", "USDT", "0.0000001"
	due := rowOf("OpsObligation", "client", int64(2), int64(0), int64(3), int64(2), "50", int64(100), "USDT", "50", "0", "BTC", "1", "0", int64(500), false, "", asJSON([]opAllocationRow{{Cash: src}}))
	lock := rowOf("LockCashEvidence", int64(12), "RECEIPT", "USDT", "suspense", "10")
	steps := slices.Concat(opSourceSteps(src), []sqlStep{lock}, budgets()[:2], []sqlStep{due})
	write := func(f *Facts) error { _, err := f.WriteOperations(t.Context(), s, x); return err }
	// Only the exact amount may reach the locked settlement recheck.
	opFail(t, append(slices.Clone(steps), sqlError("LockCashEvidence", ErrConflict)), write, "VERSION_CONFLICT")
	for _, raw := range []string{"0.00000010", "0.00000001", "0.0000002", "1e-7"} {
		x.Amount = raw
		opFail(t, steps, write, "ALLOCATION_EXCEEDED")
	}
}

func TestOpsDepositPages(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "capacity", ID: "client", Limit: 1}
	lots := []capacity.Lot{
		{Currency: "USD", Reference: "12", Principal: "30", Frozen: "3", Paid: "2", Verified: true},
		{Currency: "USD", Reference: "13", Principal: "9", Frozen: "1", Paid: "0", Verified: true},
	}
	steps := func(at int64) []sqlStep {
		return []sqlStep{rowOf("OpsCapacity", asJSON(policySample()), int64(3), int64(4), "8", at, "7", false, asJSON(lots))}
	}
	var v ops.PartyCapacity
	read := func(f *Facts) error {
		x, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			v = x.(ops.PartyCapacity)
		}
		return e
	}
	opSuccess(t, steps(60), read)
	d := v.Capacity.Deposit
	if d.Count != "2" || d.Proof != "" || d.Verified == nil || *d.Verified != "39" || d.Offset == nil || *d.Offset != "2" || d.Withdrawal == nil || *d.Withdrawal != "4" || d.Principal != "33" || len(d.Items) != 1 || d.Items[0] != (ops.DepositLot{Journal: "J-12", Asset: "USD", Amount: "30", Paid: "2", Frozen: "3"}) || d.NextCursor == "" {
		t.Fatal(d)
	}
	first := v.AsOf
	q.Cursor = d.NextCursor
	opSuccess(t, steps(80), read)
	if next := v.Capacity.Deposit; v.AsOf != first || next.Count != "2" || next.Proof != "" || len(next.Items) != 1 || next.Items[0].Journal != "J-13" || next.NextCursor != "" {
		t.Fatal(next)
	}
	// A same-principal redistribution must still invalidate the page.
	lots[0].Frozen, lots[1].Frozen = "2", "2"
	opFail(t, steps(80), read, "VERSION_CONFLICT")
	lots[0].Frozen, lots[1].Frozen = "3", "1"
	s.AllAccounts = false
	opFail(t, steps(80), read, "VERSION_CONFLICT")
	q.Cursor = ""
	lots = lots[:1]
	for _, cfg := range []struct {
		accounts bool
		grants   []string
	}{{false, s.Grants}, {true, []string{"SETTLEMENT_READ"}}} {
		s.AllAccounts, s.Grants = cfg.accounts, cfg.grants
		opSuccess(t, steps(100), read)
		if x := v.Capacity.Deposit; x.Count != "1" || x.Proof != "" || x.NextCursor != "" || x.Items != nil || x.Principal != "25" {
			t.Fatal("account details escaped the normal cash scope")
		}
	}
	s = opAdmin()
	opSuccess(t, steps(100), read)
	if x := v.Capacity.Deposit; x.Proof != "J-12" || x.Count != "1" || len(x.Items) != 1 {
		t.Fatal(x)
	}
}

func TestOpsDepositProjection(t *testing.T) {
	s := opAdmin()
	var report ops.PartyCapacity
	read := func(f *Facts) error {
		x, e := f.ReadOperations(t.Context(), s, ops.Query{Resource: "capacity", ID: "client"})
		if e == nil {
			report = x.(ops.PartyCapacity)
		}
		return e
	}
	p := policySample()
	p.Conversions["USDT"] = capacity.Discount{Rate: "1" + strings.Repeat("0", 35) + ".01", Factor: "1"}
	step := func(l capacity.Lot) []sqlStep {
		return []sqlStep{rowOf("OpsCapacity", asJSON(p), int64(3), int64(4), "1", int64(100), "7", false, asJSON([]capacity.Lot{l}))}
	}
	// The net is one unit in both cases and fits into 38 digits. At the
	// specified FX rate 99 units need 37 whole and 2 fractional digits,
	// while 100 units give an exact, representable 38-digit integer.
	// A 38 digit net can be valid even when a restored projection or
	// difference no longer fits. The core decision must remain available.
	for _, tc := range []struct{ name, original, frozen, paid string }{
		{"unlocked", "100", "98", "1"},
		{"gross", "99", "0", "98"},
		{"withdrawal", "100", "99", "0"},
		{"offset", "100", "0", "99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := capacity.Lot{Currency: "USDT", Reference: "12", Principal: tc.original, Frozen: tc.frozen, Paid: tc.paid, Verified: true}
			opSuccess(t, step(l), read)
			d := report.Capacity.Deposit
			if d == nil || d.Principal != p.Conversions["USDT"].Rate || d.Count != "1" || len(d.Items) != 1 ||
				d.Items[0].Amount != tc.original || d.Items[0].Paid != tc.paid || d.Items[0].Frozen != tc.frozen ||
				report.Capacity.Status != "READY" || report.Capacity.Limit != "100" || report.Capacity.Available != "79" ||
				report.PolicyVersion != "3" || report.CashVersion != "4" {
				t.Fatal("lost independently verified net, authority or source amounts", report)
			}
			raw := string(asJSON(d))
			for _, name := range []string{"verified", "withdrawal", "offset"} {
				if !strings.Contains(raw, "\""+name+"\":null") {
					t.Fatalf("unrepresentable breakdown must be explicitly unavailable: %s", raw)
				}
			}
		})
	}
	p.Frozen = true
	opSuccess(t, step(capacity.Lot{Currency: "USD", Reference: "12", Principal: "30", Frozen: "3", Paid: "2", Verified: true}), read)
	d := report.Capacity.Deposit
	if report.Capacity.Status != "FROZEN" || d == nil || d.Principal != "25" || d.Verified == nil || *d.Verified != "30" || d.Withdrawal == nil || *d.Withdrawal != "3" || d.Offset == nil || *d.Offset != "2" {
		t.Fatal("a frozen policy still has a valid valuation", report)
	}
}

// A review may first appear at read time, even though no allocation has
// happened since the last snapshot. Do not truncate the immutable deadline.
func TestOpsObligationTerms(t *testing.T) {
	due := time.Date(2026, 12, 12, 10, 11, 12, 123456000, time.UTC).UnixMicro()
	for _, c := range []struct {
		offset        int64
		review        string
		released      bool
		state, reason string
	}{
		{-1, "", false, "RECEIVABLE", ""},
		{0, "", false, "REVIEW", "OVERDUE"},
		{1, "", true, "CLOSED", ""},
		{-1, "EARLY_DELIVERY", false, "REVIEW", "EARLY_DELIVERY"},
		{1, "REVERSED", false, "REVIEW", "REVERSED"},
		{1, "DISPUTED", false, "REVIEW", "DISPUTED"},
	} {
		r := db.OpsObligationRow{DueUs: due, AtUs: due + c.offset, Review: c.review, Released: c.released, Receivable: "10", Received: "0", Payable: "1", Delivered: "0"}
		if c.released {
			r.Received, r.Delivered = r.Receivable, r.Payable
		}
		o, err := opTerms(r)
		if err != nil || o.State != c.state || o.ReviewReason != c.reason || o.DueAt != "2026-12-12T10:11:12.123456Z" {
			t.Fatalf("wrong deadline or review: got %q %q %q, want %q %q, err=%v", o.DueAt, o.State, o.ReviewReason, c.state, c.reason, err)
		}
		body, err := json.Marshal(o)
		if err != nil || !strings.Contains(string(body), `"dueAt":"2026-12-12T10:11:12.123456Z"`) || strings.Contains(string(body), `"reviewReason":`) != (c.reason != "") {
			t.Fatal("wire review metadata missing or spurious")
		}
	}
	for _, c := range []struct {
		due    int64
		review string
	}{
		{0, ""}, {-1, ""}, {time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro(), ""}, {due, "an unrestricted note"},
	} {
		o, err := opTerms(db.OpsObligationRow{DueUs: c.due, AtUs: due, Review: c.review, Receivable: "10", Received: "0", Payable: "1", Delivered: "0"})
		if err != ErrInvalid || o.ReviewReason != "" || o.DueAt != "" {
			t.Fatal("invalid terms projected")
		}
	}
}

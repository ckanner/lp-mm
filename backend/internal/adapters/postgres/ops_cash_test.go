package postgres

import (
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/jackc/pgx/v5"
)

func sampleCash() VerifiedCash {
	return VerifiedCash{Entity: "desk", Verifier: "source", Counter: "suspense", AssetClass: "BANK", Event: ops.CashEvent{
		EventID: "event", Party: "client", Account: "bank", Statement: "ref", Line: "1", Asset: "USD", Amount: "10.00", Direction: "IN", Purpose: "RECEIPT", At: opTime(sampleTime), Proof: "proof"}}
}
func opSourceSteps(x opCashState) []sqlStep {
	return []sqlStep{opClaim(), rowOf("LockOpsCash", x.Source.EventID), rowOf("OpsCash", asJSON(x))}
}
func opSourceSample() opCashState {
	v := sampleCash()
	return opCashState{Verifier: v.Verifier, Source: v.Event, Counter: v.Counter, AssetClass: v.AssetClass, Evidence: 2, Original: 12, Remaining: "10", Reversal: "c", Reviewer: "reviewer"}
}
func TestOpsCashProofs(t *testing.T) {
	x := sampleCash()
	x.AssetClass = ""
	verify := func(f *Facts) error { _, e := f.VerifyCash(t.Context(), x); return e }
	opSuccess(t, []sqlStep{rowOf("TrustCash", int64(8))}, verify)
	opSuccess(t, []sqlStep{sqlError("TrustCash", pgx.ErrNoRows), rowOf("SameTrustCash", int64(8))}, verify)
	x.Event.At = "2026-12-12T19:22:01Z"
	orderRun(t, nil, verify, ErrInvalid)
	x = sampleCash()
	x.Counter = x.Event.Account
	orderRun(t, nil, verify, ErrInvalid)
	ref := "J-CASH-12"
	correct := func(f *Facts) error {
		_, e := f.VerifyCorrection(t.Context(), "desk", "verifier", ref, "reason")
		return e
	}
	opSuccess(t, []sqlStep{rowOf("LockOpsCash", "event"), rowOf("TrustCorrection", int64(2))}, correct)
	opSuccess(t, []sqlStep{rowOf("LockOpsCash", "event"), sqlError("TrustCorrection", pgx.ErrNoRows), rowOf("SameTrustCorrection", int64(2))}, correct)
	ref = "J-CASH-0"
	orderRun(t, nil, correct, ErrInvalid)
	s := opAdmin()
	q := ops.Query{Resource: "cash-events", Limit: 1}
	source := opSourceSample()
	source.Booked = &ops.Journal{ID: "J-CASH-12"}
	source.Source.Asset = "BTC"
	opSuccess(t, []sqlStep{rowOf("ListOpsCash", orderUS, int64(2), asJSON([]opCashState{source, source}))}, opRead(t, s, q))
	orderRun(t, []sqlStep{rowOf("ListOpsCash", orderUS, int64(2), []byte("bad"))}, opRead(t, s, q), ErrInvalid)
}
func TestOpsCashJournal(t *testing.T) {
	s := opAdmin()
	v := opSourceSample()
	v.Evidence, v.Original = 0, 0
	v.Source.Purpose, v.Source.Direction = "DELIVERY", "OUT"
	x := v.Source
	x.OperationID, x.Reason = "cash", "matched"
	write := func(f *Facts) error { _, e := f.WriteOperations(t.Context(), s, x); return e }
	check := []sqlStep{rowOf("CheckCashAccount", int64(1)), rowOf("CheckCashAccount", int64(2))}
	steps := slices.Concat(opSourceSteps(v), check, []sqlStep{
		rowOf("ClaimJournal", int64(12)), countOf("WriteEntry", 1), countOf("WriteEntry", 1), countOf("AuditJournal", 1), rowOf("AddCashEvidence", int64(2)),
		rowOf("OpsJournal", int64(12), int64(0), orderUS), opSave()})
	opSuccess(t, steps, write)
	opFail(t, slices.Concat(opSourceSteps(v), check, []sqlStep{sqlError("ClaimJournal", pgx.ErrNoRows), rowOf("MatchJournal", int64(12)), rowOf("ReplayCashEvidence", int64(2))}), write, "DUPLICATE_CASH_EVENT")
	s.AllAccounts = false
	opFail(t, opSourceSteps(v), write, "FORBIDDEN")
	s.AllAccounts = true
	orderRun(t, []sqlStep{opClaim(), rowOf("LockOpsCash", "bad"), rowOf("OpsCash", asJSON(v))}, write, ErrInvalid)
	v.Verifier = s.Actor
	opFail(t, opSourceSteps(v), write, "FORBIDDEN")
	v.Verifier = "source"
	v.Evidence = 2
	opFail(t, opSourceSteps(v), write, "DUPLICATE_CASH_EVENT")
	x.Amount = "9"
	opFail(t, opSourceSteps(v), write, "EVIDENCE_MISMATCH")
}
func opPayLock() sqlStep {
	return rowOf("LockCashEvidence", int64(12), "RECEIPT", "USD", "suspense", "10")
}
func TestOpsCashChargeback(t *testing.T) {
	s := opAdmin()
	v := opSourceSample()
	x := ops.Reversal{OperationID: "correction", JournalID: "J-CASH-12", Proof: "c", Reason: "reversed", ExpectedVersion: "1"}
	write := func(f *Facts) error { _, err := f.WriteOperations(t.Context(), s, x); return err }
	steps := slices.Concat(opSourceSteps(v), []sqlStep{opPayLock()}, budgets()[:2], []sqlStep{
		rowOf("ActiveAllocations", [][]any{}), opPayLock(), rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), rowOf("AddCashCorrection", int64(7)), rowOf("OpsJournal", int64(12), int64(13), orderUS), opSave()})
	opSuccess(t, steps, write)
	v.Reviewer = s.Actor
	opFail(t, opSourceSteps(v), write, "FORBIDDEN")
	x.Proof = "unknown"
	opFail(t, opSourceSteps(v), write, "EVIDENCE_MISMATCH")
	x.ExpectedVersion = "2"
	opFail(t, opSourceSteps(v), write, "VERSION_CONFLICT")
	v.Correction = 13
	opFail(t, opSourceSteps(v), write, "ALREADY_REVERSED")
	x.JournalID = "J-12"
	opFail(t, []sqlStep{opClaim()}, write, "INVALID_CONFIG")
}

func TestOpsCashInputAndHistory(t *testing.T) {
	s := opAdmin()
	for _, row := range []struct {
		unit, good, bad string
		scale           int
	}{
		{"USDT", "3.000001", "3.0000010", 6}, {"BTC", "0.00000001", "0.000000001", 8}, {"JPY", "5", "5.0", 0},
	} {
		x := sampleCash()
		x.Event.Asset, x.Event.Amount = row.unit, row.good
		if _, e := x.proof("operator", "op"); e != nil {
			t.Fatal(row, e)
		}
		read := opCashState{Source: x.Event}
		if read.evidence().Scale != row.scale {
			t.Fatal("wrong cash scale", row)
		}
		x.Event.Amount = row.bad
		if _, e := x.proof("operator", "op"); e != ErrInvalid {
			t.Fatal("trusted import accepted excessive precision", row, e)
		}
		read.Source = x.Event
		if old := read.evidence(); old.Amount != row.bad || old.Scale != 18 {
			t.Fatal("lost original amount", old)
		}
	}
	x := opSourceSample()
	x.Source.Asset, x.Source.Amount, x.Remaining = "USDT", "1", "1"
	if v := opAvailable(s, x, ops.Obligation{}); v.Scale != 18 {
		t.Fatal("cannot display two historic 7-place allocations adding up to a whole unit")
	}
	if opReadScale("USDT", "", "2.0000001") != 18 {
		t.Fatal("remaining value truncated")
	}
	x.Source.Asset = "UNSET"
	if x.evidence().Scale != 18 {
		t.Fatal("unknown legacy asset lost")
	}
	v := sampleCash()
	v.Event.Asset = x.Source.Asset
	if _, e := v.proof("operator", "op"); e != ErrInvalid {
		t.Fatal("unknown currency accepted for new import", e)
	}
}

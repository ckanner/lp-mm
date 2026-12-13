package postgres

import (
	"slices"
	"testing"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/jackc/pgx/v5"
)

func sampleBoard(t *testing.T) (ops.Operator, board.Frame) {
	t.Helper()
	s := opAdmin()
	s.Grants = append(s.Grants, board.EnterBank, board.Verify)
	cut := recon.Cut{ID: 4, Entity: s.Entity, Zone: "UTC", At: time.Date(2026, 2, 1, 5, 1, 0, 0, time.UTC)}
	ms := []recon.Metric{{Check: recon.Trial, Trace: "usd", Datum: recon.Datum{Key: recon.Key{Kind: "LOCAL", Asset: "USD", Field: "NET"}, Value: "0"}, Compare: "2"}}
	r, e := recon.Compare(cut, ms, recon.Request{Entity: s.Entity, Actor: s.Actor, Owner: "finance", Reference: "today", CutID: 4})
	if e != nil {
		t.Fatal(e)
	}
	f := board.Frame{RunID: 3, Report: r, Metrics: ms, BankSnapshot: &board.Snapshot{Accounts: []board.Account{{ID: 17, Account: "main", Venue: "wire", Asset: "USD", Reference: "bank-a", Balance: "10", Bound: true}}},
		Observations: []board.Observation{{Account: "main", Asset: "USD", Revision: 1, Amount: "15", Proof: "wire-1"}}}
	return s, f
}
func TestReconBoardReadOnly(t *testing.T) {
	s, f := sampleBoard(t)
	read := func(s ops.Operator, q board.Query) transactionCase {
		return func(tx *Facts) error {
			v, e := tx.ReadReconBoard(t.Context(), s, q)
			if e == nil && (v.State != board.Difference || v.Batch != "B-3" || len(v.Items) != 2) {
				t.Fatal(v)
			}
			return e
		}
	}
	q := board.Query{Batch: "B-3"}
	steps := []sqlStep{rowOf("ReadReconBoard", asJSON(f))}
	opSuccess(t, steps, read(s, q))
	s.Role = "ops-reader"
	opSuccess(t, steps, read(s, q))
	opFail(t, nil, read(s, board.Query{Batch: "other"}), "INVALID_CONFIG")
	opFail(t, steps, read(s, board.Query{Batch: q.Batch, Limit: 101}), "INVALID_CONFIG")
	opFail(t, []sqlStep{sqlError("ReadReconBoard", pgx.ErrNoRows)}, read(s, q), "NOT_FOUND")
	for _, bad := range [][]byte{[]byte("{"), []byte("{}")} {
		runSQL(t, []sqlStep{rowOf("ReadReconBoard", bad)}, read(s, q), ErrInvalid)
	}
	s.AllParties = false
	opFail(t, nil, read(s, q), "FORBIDDEN")
	s.AllParties = true
	s.Grants = nil
	opFail(t, nil, read(s, q), "FORBIDDEN")
}
func TestReconBoardWrites(t *testing.T) {
	s, f := sampleBoard(t)
	write := func(s ops.Operator, cmd board.Command) transactionCase {
		p, e := board.Prepare("desk", cmd)
		if e != nil {
			t.Fatal(e)
		}
		return func(tx *Facts) error {
			result, e := tx.ApplyReconBoard(t.Context(), s, p)
			if e == nil && (!result.Global || result.Section != "reconciliations" || result.ResourceID != "K-3-17" || result.Currency != "USD" ||
				(p.Action() == board.EnterBank && (result.Version != "2" || result.NewValue != "0" || result.OldValue != "15")) ||
				(p.Action() == board.Verify && (result.NewValue != "VERIFIED" || result.Version != "1"))) {
				t.Fatal(result)
			}
			if e != nil && result != (board.Result{}) {
				t.Fatal("returned uncommitted result")
			}
			return e
		}
	}
	steps := []sqlStep{rowOf("LockReconBoard", int64(4)), rowOf("ReadReconBoard", asJSON(f))}
	x := board.BankEntry{OperationID: "op", Batch: "B-3", Account: "main", Asset: "USD", Day: "2026-02-01", AsOf: "2026-02-01T05:01:00.000000Z", ExpectedVersion: "1", Amount: "0.00", Proof: "snapshot-2", Reason: "corrected"}
	opSuccess(t, append(slices.Clone(steps), rowOf("SaveBankObservation", int64(2))), write(s, x))
	opFail(t, append(slices.Clone(steps), sqlError("SaveBankObservation", pgx.ErrNoRows)), write(s, x), "EVIDENCE_MISMATCH")
	wrong := s
	wrong.Role = "ops-reader"
	opFail(t, nil, write(wrong, x), "FORBIDDEN")
	wrong = s
	wrong.Entity = "other"
	opFail(t, nil, write(wrong, x), "FORBIDDEN")
	wrong = s
	wrong.Grants = []string{board.Read}
	opFail(t, nil, write(wrong, x), "FORBIDDEN")
	x.ExpectedVersion = "2"
	opFail(t, steps, write(s, x), "VERSION_CONFLICT")
	x.ExpectedVersion = "1"
	x.AsOf = "2026-02-01T05:01:00.000001Z"
	opFail(t, steps, write(s, x), "EVIDENCE_MISMATCH")
	v := board.Verification{OperationID: "verify", Batch: "B-3", FindingID: "K-3-17", ExpectedVersion: "1", Proof: "controller-1", Reason: "accepted"}
	verify := append(slices.Clone(steps), rowOf("SaveReconExplanation", int64(5)))
	opSuccess(t, verify, write(s, v))
	v.JournalID = "J-CASH-15"
	opFail(t, []sqlStep{sqlError("LockBoardJournal", pgx.ErrNoRows)}, write(s, v), "EVIDENCE_MISMATCH")
	steps = append([]sqlStep{rowOf("LockBoardJournal", int64(15))}, steps...)
	verify = append([]sqlStep{rowOf("LockBoardJournal", int64(15))}, verify...)
	opSuccess(t, verify, write(s, v))
	opFail(t, append(slices.Clone(steps), sqlError("SaveReconExplanation", pgx.ErrNoRows)), write(s, v), "EVIDENCE_MISMATCH")
	v.ExpectedVersion = "3"
	opFail(t, steps, write(s, v), "VERSION_CONFLICT")
	v.ExpectedVersion = "1"
	v.FindingID = "K-3-18"
	opFail(t, steps, write(s, v), "EVIDENCE_MISMATCH")
	v.FindingID = "D-3-1"
	opFail(t, steps, write(s, v), "EVIDENCE_MISMATCH")
}
func TestReconBoardAuthoritativeImports(t *testing.T) {
	s, f := sampleBoard(t)
	scope := board.SignedScope{Entity: s.Entity, Verifier: "signature", Zone: "UTC", Day: "2026-02-01", NoBanks: true, Proof: "no-banks"}
	importScope := func(tx *Facts) error { _, e := tx.TrustReconScope(t.Context(), scope); return e }
	opSuccess(t, []sqlStep{rowOf("SaveBoardScope", int64(3))}, importScope)
	opSuccess(t, []sqlStep{sqlError("SaveBoardScope", pgx.ErrNoRows), rowOf("MatchBoardScope", int64(3))}, importScope)
	scope.NoBanks = false
	runSQL(t, nil, importScope, ErrInvalid)
	correction := board.Correction{Entity: s.Entity, Verifier: "signature", Proof: "replacement", Batch: "B-3", FindingID: "K-3-17", ExpectedVersion: "1", Venue: "wire", Account: "main", Asset: "USD", Reference: "bank-a", Field: "BALANCE", Observed: "15", Corrected: "10"}
	trusted := func(tx *Facts) error { _, e := tx.TrustReconCorrection(t.Context(), correction); return e }
	steps := []sqlStep{rowOf("LockReconBoard", int64(4)), rowOf("ReadReconBoard", asJSON(f))}
	opSuccess(t, append(slices.Clone(steps), rowOf("SaveReconCorrection", int64(7))), trusted)
	opSuccess(t, append(slices.Clone(steps), sqlError("SaveReconCorrection", pgx.ErrNoRows), rowOf("MatchReconCorrection", int64(7))), trusted)
	correction.Observed = "20"
	runSQL(t, steps, trusted, ErrInvalid)
}

func TestReconBoardOrderAccess(t *testing.T) {
	s, frame := sampleBoard(t)
	cut := frame.Report.Cut
	src := recon.Source{Venue: "local", Account: "broker"}
	frame.Metrics = []recon.Metric{
		{Check: recon.Order, Trace: "H4/F7", Source: src, Datum: recon.Datum{Key: recon.Key{Kind: "FILL", Reference: "trade", Asset: "EUR/USD", Field: "FEE"}, Value: "0.1"}},
		{Check: recon.Order, Trace: "H4", Source: src, Datum: recon.Datum{Key: recon.Key{Kind: "ORDER", Reference: "order", Asset: "EUR/USD", Field: "STATE"}, Value: "FILLED"}},
	}
	report, err := recon.Compare(cut, frame.Metrics, recon.Request{Entity: s.Entity, Reference: "today", Actor: s.Actor, Owner: "finance", CutID: cut.ID})
	if err != nil {
		t.Fatal(err)
	}
	frame.Report = report
	read := func(s ops.Operator, want string) transactionCase {
		return func(tx *Facts) error {
			p, e := tx.ReadReconBoard(t.Context(), s, board.Query{Batch: "B-3"})
			if e != nil {
				return e
			}
			n := 0
			for _, line := range p.Items {
				if line.Code == recon.Order {
					n++
					if line.OrderKind != want || line.Reason != "MISSING_EXTERNAL" {
						t.Fatal(line)
					}
				}
			}
			if n != 2 {
				t.Fatal(n)
			}
			return nil
		}
	}
	base := rowOf("ReadReconBoard", asJSON(frame))
	batch := func(raw []byte) []sqlStep {
		return []sqlStep{base, rowOf("ReconOrderSources", raw)}
	}
	facts := map[string]board.OrderSource{
		"H4":    {OrderKind: "FX", Kind: "ORDER", Pair: "EUR/USD", Venue: src.Venue, Account: src.Account, Reference: "order"},
		"H4/F7": {OrderKind: "FX", Kind: "FILL", Pair: "EUR/USD", Venue: src.Venue, Account: src.Account, Reference: "trade"},
	}
	opSuccess(t, batch(asJSON(facts)), read(s, "FX"))
	opSuccess(t, batch([]byte("{}")), read(s, ""))
	for _, bad := range []string{"null", "{"} {
		runSQL(t, batch([]byte(bad)), read(s, ""), ErrInvalid)
	}
	s.Grants = slices.DeleteFunc(s.Grants, func(g string) bool { return g == "EXTERNAL_READ" })
	opSuccess(t, []sqlStep{base}, read(s, ""))
	s.AllAccounts = false
	opFail(t, nil, read(s, ""), "FORBIDDEN")
}

//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func boardSchema(t *testing.T) (*database, string) {
	t.Helper()
	d, _ := opsSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	extendSchema(t, d, "00027_registry")
	up, down := extendSchema(t, d, "00031_ops_recon")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	return d, down
}
func boardOperator() ops.Operator {
	s := opsAdmin()
	s.Grants = append(s.Grants, board.EnterBank, board.Verify)
	return s
}
func boardCapture(t *testing.T, d *database, ref string) recon.Report {
	t.Helper()
	c := capture(t, d, reconCapture(ref))
	return compare(t, d, recon.Request{Entity: c.Entity, Reference: ref, Actor: "task", Owner: "finance", CutID: c.ID}, nil)
}
func boardGet(t *testing.T, d *database, s ops.Operator, r recon.Report, want string) board.Page {
	t.Helper()
	var p board.Page
	e := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var e error
		p, e = f.ReadReconBoard(t.Context(), s, board.Query{Batch: "B-" + strconv.FormatInt(r.ID, 10), Limit: 100})
		return e
	})
	opsWant(t, e, want)
	return p
}
func boardWrite(t *testing.T, s ops.Operator, c board.Command) operation {
	t.Helper()
	cmd, e := board.Prepare(s.Entity, c)
	requireOK(t, e)
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		r, e := f.ApplyReconBoard(ctx, s, cmd)
		if e == nil && (!r.Global || r.Version == "" || r.Section != "reconciliations") {
			return postgres.Result{}, errors.New("missing receipt")
		}
		return postgres.Result{ID: 1}, e
	}
}
func boardEntry(p board.Page, line board.Line, id, amount string) board.BankEntry {
	return board.BankEntry{OperationID: id, Batch: p.Batch, Account: line.Account, Asset: line.Asset, Day: p.Day, AsOf: p.AsOf, ExpectedVersion: line.Version, Amount: amount, Proof: "evidence-" + id, Reason: "signed bank close"}
}
func boardBind(t *testing.T, d *database) {
	t.Helper()
	for _, spec := range [][4]string{{"cash", "BANK", "bank", "main"}, {"suspense", "CLIENT", "client", "UNALLOCATED"}} {
		account := postgres.Account{Entity: "issuer", Key: spec[0], Category: spec[1], Owner: spec[2], Subaccount: spec[3], Currency: "USD"}
		apply(t.Context(), d.a, openAccount(account)).check(t, nil, false)
	}
	execute(t, d.a, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES ('issuer','ext-bank','BANK','bank','main','synthetic','hidden-owner','hidden-provider','US','9123',repeat('1',64),'secret-fixture',decode(repeat('0',72),'hex'))`)
	execute(t, d.a, `INSERT INTO registry_bindings VALUES ('issuer','ext-bank','cash','USD','BANK')`)
}
func boardScope(t *testing.T, d *database, noBanks bool) {
	t.Helper()
	zone := "Asia/Hong_Kong"
	loc, e := time.LoadLocation(zone)
	requireOK(t, e)
	x := board.SignedScope{Entity: "issuer", Verifier: "control", Proof: "signed-register", Zone: zone, Day: time.Now().In(loc).Format(time.DateOnly), NoBanks: noBanks}
	if !noBanks {
		x.Limits = []board.Tolerance{{Code: board.Bank, Venue: "bank", Account: "cash", Asset: "USD", Amount: "0.01"}}
	}
	save := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconScope(ctx, x)
	}
	apply(t.Context(), d.a, save).check(t, nil, false)
	apply(t.Context(), d.a, save).check(t, nil, true)
	x.Proof = "different"
	apply(t.Context(), d.a, save).check(t, postgres.ErrConflict, false)
}
func TestReconBoardOriginalChecksAndBlankScope(t *testing.T) {
	d, _ := opsSchema(t)
	s := boardOperator()
	old := boardCapture(t, d, "legacy")
	extendSchema(t, d, "00025_fix_execution")
	extendSchema(t, d, "00027_registry")
	extendSchema(t, d, "00031_ops_recon")
	if p := boardGet(t, d, s, old, ""); p.BankScope != "NO_SNAPSHOT" || p.State != board.Unknown {
		t.Fatal(p)
	}
	blank := boardCapture(t, d, "unknown")
	if p := boardGet(t, d, s, blank, ""); p.BankScope != "UNCONFIRMED" || p.Checks[8].Missing != "1" {
		t.Fatal(p)
	}
	boardScope(t, d, true)
	if p := boardGet(t, d, s, blank, ""); p.BankScope != "UNCONFIRMED" {
		t.Fatal("rewrote earlier scope")
	}
	cleared := boardCapture(t, d, "empty")
	if p := boardGet(t, d, s, cleared, ""); p.BankScope != "NO_ENABLED_BANKS" || p.Checks[8].State != board.Empty {
		t.Fatal(p)
	}
	x := reconcileFixture(t, d)
	original := compare(t, d, x, nil)
	p := boardGet(t, d, s, original, "")
	if len(p.Layers) != 5 || len(p.Checks) != 13 || len(p.Items) == 0 || p.Checks[8].Missing == "0" {
		t.Fatal(p)
	}
	for _, c := range p.Checks {
		if c.Code != board.Bank && (c.State != board.Match || c.Count == "0") {
			t.Fatal(c)
		}
	}
	x.Reference = "wrong-fill"
	x.Sheets[0].Rows[8].Value = "0.018"
	next := compare(t, d, x, nil)
	p = boardGet(t, d, s, next, "")
	if p.Checks[1].Differences != "1" {
		t.Fatal(p)
	}
	issue, ok := p.Issue("D-" + strconv.FormatInt(next.ID, 10) + "-1")
	if !ok || issue.Difference == nil || *issue.Difference != "0.01" {
		t.Fatal(issue)
	}
	opsDo(t, d, s, ops.Followup{Batch: p.Batch, FindingID: issue.ID, OperationID: "note", ExpectedVersion: "1", Reason: "investigate", Proof: "note-1"}, "")
	p = boardGet(t, d, s, next, "")
	issue, ok = p.Issue(issue.ID)
	if !ok || issue.Version != "2" || p.Checks[1].Unexplained != "1" {
		t.Fatal(issue, p.Checks)
	}
}
func TestReconBoardBankContentionAndEvidence(t *testing.T) {
	d, down := boardSchema(t)
	boardBind(t, d)
	boardScope(t, d, false)
	s := boardOperator()
	ctx := t.Context()
	r := boardCapture(t, d, "bank")
	p := boardGet(t, d, s, r, "")
	l, ok := p.Bank("cash", "USD")
	if !ok || l.Expected != "0" || l.Observed != "" || l.Severity != board.Yellow || l.Version != "0" {
		t.Fatal(p)
	}
	for _, forbidden := range []string{"hidden-owner", "hidden-provider", "secret-fixture", "protected_number", "bank_last4"} {
		raw, _ := json.Marshal(p)
		if strings.Contains(string(raw), forbidden) {
			t.Fatal("protected data reached board")
		}
		expect(t, d.a, "NOT EXISTS (SELECT FROM recon_cuts WHERE material::text LIKE '%'||$1::text||'%')", forbidden)
	}
	reader := s
	reader.Role = "ops-reader"
	boardGet(t, d, reader, r, "")
	entry := boardEntry(p, l, "entry-zero", "0.00")
	opsWant(t, apply(ctx, d.a, boardWrite(t, reader, entry)).err, "FORBIDDEN")
	revoked := s
	revoked.AllAccounts = false
	boardGet(t, d, revoked, r, "FORBIDDEN")
	other := s
	other.Entity = "other"
	boardGet(t, d, other, r, "NOT_FOUND")
	changed := entry
	changed.Day = "2000-01-01"
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, changed)).err, "EVIDENCE_MISMATCH")
	_, b := d.contend(t, boardWrite(t, s, entry), boardWrite(t, s, boardEntry(p, l, "would-repeat", "5")), false)
	opsWant(t, b.err, "VERSION_CONFLICT")
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Observed != "0" || l.State != board.Match || l.Version != "1" || l.Difference == nil || *l.Difference != "0" {
		t.Fatal(l)
	}
	_, b = d.contend(t, boardWrite(t, s, boardEntry(p, l, "rolled-back", "9")), boardWrite(t, s, boardEntry(p, l, "one-cent", "0.01")), true)
	b.check(t, nil, false)
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Observed != "0.01" || l.Reason != "TOLERATED" || l.Severity != board.None || l.Version != "2" {
		t.Fatal(l)
	}
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "unexplained", "20"))).check(t, nil, false)
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Severity != board.Red || l.Version != "3" || p.Checks[8].Unexplained != "1" {
		t.Fatal(l)
	}
	correction := board.Correction{Entity: s.Entity, Verifier: "control", Proof: "corrected-source", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version,
		Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
	proof := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, correction)
	}
	v := board.Verification{OperationID: "verify", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Proof: correction.Proof, Reason: "bank corrected report"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	correction.Asset = "EUR"
	apply(ctx, d.a, proof).check(t, postgres.ErrInvalid, false)
	correction.Asset = "USD"
	apply(ctx, d.a, proof).check(t, nil, false)
	apply(ctx, d.a, proof).check(t, nil, true)
	same := s
	same.Actor = correction.Verifier
	opsWant(t, apply(ctx, d.a, boardWrite(t, same, v)).err, "EVIDENCE_MISMATCH")
	again := v
	again.OperationID = "again"
	_, b = d.contend(t, boardWrite(t, s, v), boardWrite(t, s, again), false)
	opsWant(t, b.err, "EVIDENCE_MISMATCH")
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Severity != board.Red || l.Verification == nil || p.Checks[8].Unexplained != "0" || p.Checks[8].Differences != "1" {
		t.Fatal(p)
	}
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "later", "7.50"))).check(t, nil, false)
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Version != "4" || l.Verification != nil || p.Checks[8].Unexplained != "1" {
		t.Fatal(l)
	}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, again)).err, "VERSION_CONFLICT")
	again.ExpectedVersion = l.Version
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, again)).err, "EVIDENCE_MISMATCH")
	expect(t, d.a, "(SELECT count(*) FROM ops_recon_banks)=4 AND NOT EXISTS (SELECT FROM journals) AND NOT EXISTS (SELECT FROM entries)")
	j := opsRegister(t, d, s, opsVerified("regular", "USD", "7.50", "RECEIPT"))
	again.JournalID = j.ID
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, again)).err, "EVIDENCE_MISMATCH")
	again.Proof = j.Proof
	apply(ctx, d.a, boardWrite(t, s, again)).check(t, nil, false)
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if l.Expected != "0" || l.Verification == nil || l.Verification.JournalID != j.ID || l.Observed != "7.5" {
		t.Fatal(l)
	}
	later := boardCapture(t, d, "next")
	p = boardGet(t, d, s, later, "")
	l, _ = p.Bank("cash", "USD")
	if l.Expected != "7.5" || l.Observed != "" || l.Verification != nil || l.Severity != board.Yellow {
		t.Fatal(l)
	}
	expect(t, d.a, `(SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM ops_recon_explanations)=2
  AND (SELECT count(*) FROM ops_recon_corrections)=1 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash')=7.5`)
	for _, table := range []string{"ops_recon_explanations", "ops_recon_banks", "ops_recon_scopes", "ops_recon_corrections"} {
		if _, e := d.a.Exec(ctx, "DELETE FROM "+table); e == nil {
			t.Fatalf("deleted %s", table)
		}
	}
	if e := d.migrate(ctx, down); e == nil || !strings.Contains(e.Error(), "LP007") {
		t.Fatal(e)
	}
}

func TestReconBoardSnapshotsAndStaleCorrection(t *testing.T) {
	d, _ := boardSchema(t)
	boardBind(t, d)
	s := boardOperator()
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	v := opsVerified("pending", "USD", "2", "RECEIPT")
	apply(ctx, d.a, opsTrust(v)).check(t, nil, false)
	x := v.Event
	x.OperationID, x.Reason = x.EventID, "verified"
	var earlier recon.Cut
	var receipt ops.Receipt
	// Second physical connection observes a concurrent posting only after
	// commit. The account and the ledger trial use the very same statement.
	e := postgres.New(d.a).WithinFacts(ctx, func(tx *postgres.Facts) error {
		var err error
		receipt, err = tx.WriteOperations(ctx, s, x)
		if err != nil {
			return err
		}
		return postgres.New(d.b).WithinFacts(ctx, func(other *postgres.Facts) error {
			earlier, err = other.CaptureRecon(ctx, reconCapture("precommit"))
			return err
		})
	})
	requireOK(t, e)
	old := compare(t, d, recon.Request{Entity: s.Entity, Reference: "old", Actor: "scheduled", Owner: "finance", CutID: earlier.ID}, nil)
	p := boardGet(t, d, s, old, "")
	l, ok := p.Bank("cash", "USD")
	if !ok || l.Expected != "0" || p.Checks[3].State != board.Match {
		t.Fatal(p)
	}
	now := boardCapture(t, d, "postcommit")
	after := boardGet(t, d, s, now, "")
	fresh, _ := after.Bank("cash", "USD")
	if fresh.Expected != "2" || after.Checks[3].State != board.Match {
		t.Fatal(after)
	}
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "first", "2"))).check(t, nil, false)
	verify := board.Verification{OperationID: "explain", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: receipt.Journal.Proof, JournalID: receipt.Journal.ID, Reason: "posted after cut"}
	apply(ctx, d.a, opsCorrection(verify.JournalID, "reversal-proof")).check(t, nil, false)
	rev := ops.Reversal{OperationID: "undo", JournalID: verify.JournalID, Proof: "reversal-proof", Reason: "source reversed", ExpectedVersion: "1"}
	_, waiting := d.contend(t, opsWrite(s, rev, nil), boardWrite(t, s, verify), false)
	opsWant(t, waiting.err, "EVIDENCE_MISMATCH")
	expect(t, d.a, `NOT EXISTS(SELECT FROM ops_recon_explanations) AND (SELECT count(*) FROM journals)=2`)
	// No historical slot is silently mapped to the current batch or account.
	execute(t, d.a, `UPDATE registry_externals SET active=false,revision=2,disabled_at=clock_timestamp() WHERE id='ext-bank'`)
	execute(t, d.a, `UPDATE ledger_accounts SET registry_active=false,registry_revision=2 WHERE account_key='cash'`)
	apply(ctx, d.a, boardWrite(t, s, boardEntry(after, fresh, "historical", "2"))).check(t, nil, false)
	p = boardGet(t, d, s, now, "")
	fresh, _ = p.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, fresh, "overdraft", "-1.00"))).check(t, nil, false)
	p = boardGet(t, d, s, now, "")
	fresh, _ = p.Bank("cash", "USD")
	if fresh.Observed != "-1" || fresh.Difference == nil || *fresh.Difference != "-3" {
		t.Fatal("overdraft must not become zero", fresh)
	}
	later := boardCapture(t, d, "disabled")
	inactive := boardGet(t, d, s, later, "")
	if inactive.BankScope != "UNCONFIRMED" || inactive.Checks[8].Missing != "1" {
		t.Fatal(inactive)
	}
	if _, ok := inactive.Bank("cash", "USD"); ok {
		t.Fatal("inactive account in new cut")
	}
}

func TestReconBoardConcurrentRegistration(t *testing.T) {
	d, _ := boardSchema(t)
	boardBind(t, d)
	s := boardOperator()
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	v := opsVerified("pending", "USD", "2", "RECEIPT")
	apply(ctx, d.a, opsTrust(v)).check(t, nil, false)
	x := v.Event
	x.OperationID, x.Reason = x.EventID, "verified"
	var cut recon.Cut
	var receipt ops.Receipt
	e := postgres.New(d.a).WithinFacts(ctx, func(tx *postgres.Facts) error {
		var err error
		receipt, err = tx.WriteOperations(ctx, s, x)
		if err != nil {
			return err
		}
		return postgres.New(d.b).WithinFacts(ctx, func(other *postgres.Facts) error {
			cut, err = other.CaptureRecon(ctx, reconCapture("precommit"))
			return err
		})
	})
	requireOK(t, e)
	var vis bool
	requireOK(t, d.a.QueryRow(ctx, "SELECT pg_visible_in_snapshot(p.recon_xid,c.snapshot::pg_snapshot) FROM recon_cuts c CROSS JOIN ops_receipts p LIMIT 1").Scan(&vis))
	if vis {
		t.Fatal("uncommitted receipt visible at cut")
	}
	r := compare(t, d, recon.Request{Entity: s.Entity, Reference: "old", Actor: "scheduled", Owner: "finance", CutID: cut.ID}, nil)
	p := boardGet(t, d, s, r, "")
	l, ok := p.Bank("cash", "USD")
	if !ok || l.Expected != "0" {
		t.Fatal("bad cut", l)
	}
	expect(t, d.a, "(SELECT balance=2 FROM ledger_accounts WHERE account_key='cash')")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "first", "2"))).check(t, nil, false)
	verify := board.Verification{OperationID: "explain", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: receipt.Journal.Proof, JournalID: receipt.Journal.ID, Reason: "posted after cut"}
	if e := apply(ctx, d.a, boardWrite(t, s, verify)).err; e != nil {
		t.Fatalf("independently verified receipt committed after the cut should be accepted, got %v", e)
	}
}
func TestReconBoardReversedExplanation(t *testing.T) {
	d, _ := boardSchema(t)
	boardBind(t, d)
	s := boardOperator()
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	r := boardCapture(t, d, "bank")
	p := boardGet(t, d, s, r, "")
	l, _ := p.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "first", "2"))).check(t, nil, false)
	j := opsRegister(t, d, s, opsVerified("regular", "USD", "2", "RECEIPT"))
	v := board.Verification{OperationID: "explain", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: j.Proof, JournalID: j.ID, Reason: "bank matched"}
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	apply(ctx, d.a, opsCorrection(j.ID, "reversal-proof")).check(t, nil, false)
	rev := ops.Reversal{OperationID: "undo", JournalID: j.ID, Proof: "reversal-proof", Reason: "source reversed", ExpectedVersion: "1"}
	opsDo(t, d, s, rev, "")
	expect(t, d.a, "(SELECT balance=0 FROM ledger_accounts WHERE account_key='cash')")
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if p.Checks[8].Unexplained != "1" || l.Verification != nil || l.Severity != board.Red || l.Observed != "2" {
		t.Fatalf("reversed journal %s still suppresses %s; %s unresolved", j.ID, l.ID, p.Checks[8].Unexplained)
	}

	// The same version can be explained again using independent replacement
	// evidence only. The prior explanation remains in the audit history.
	v.OperationID = "stale"
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	replacement := opsRegister(t, d, s, opsVerified("fresh", "USD", "2", "RECEIPT"))
	v.OperationID, v.Proof, v.JournalID = "new-explanation", replacement.Proof, replacement.ID
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	p = boardGet(t, d, s, r, "")
	l, _ = p.Bank("cash", "USD")
	if p.Checks[8].Unexplained != "0" || l.Verification == nil || l.Verification.JournalID != replacement.ID {
		t.Fatal(l)
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM ops_recon_explanations) AND (SELECT count(*)=1 FROM ops_live_recon_explanations)")
	// A later discrepancy already includes this payment, even if its
	// amount happens to match exactly. It cannot use the receipt again.
	later := boardCapture(t, d, "later")
	p = boardGet(t, d, s, later, "")
	l, _ = p.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "another", "4"))).check(t, nil, false)
	v.OperationID, v.Batch, v.FindingID = "reuse", p.Batch, l.ID
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
}

func TestReconBoardInternalCorrection(t *testing.T) {
	d, _ := boardSchema(t)
	s := boardOperator()
	ctx := t.Context()
	x := riskFill(t, btcRisk, 1001, "0.5", "70000", 0)
	x.At = orderClock(t, d)
	apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	r := boardCapture(t, d, "internal")
	p := boardGet(t, d, s, r, "")
	for _, l := range p.Items {
		if l.Layer != board.Trading || l.Severity != board.Red {
			continue
		}
		proof := board.Correction{Entity: p.Entity, Verifier: "independent", Proof: "review", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
		action := board.Verification{OperationID: "explain", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Proof: proof.Proof, Reason: "independent correction"}
		opsWant(t, apply(ctx, d.a, boardWrite(t, s, action)).err, "EVIDENCE_MISMATCH")
		apply(ctx, d.a, func(ctx context.Context, tx *postgres.Facts) (postgres.Result, error) {
			return tx.TrustReconCorrection(ctx, proof)
		}).check(t, nil, false)
		apply(ctx, d.a, boardWrite(t, s, action)).check(t, nil, false)
		after := boardGet(t, d, s, r, "")
		for _, item := range after.Items {
			if item.ID == l.ID && item.State == board.Difference && item.Verification != nil && item.Verification.Proof == proof.Proof {
				expect(t, d.a, "(SELECT net=0.5 FROM positions WHERE instrument='BTC/USDT') AND NOT EXISTS(SELECT FROM journals)")
				return
			}
		}
	}
	t.Fatal("no verified red internal issue")
}

func TestReconBoardLegacyReceiptUpgrade(t *testing.T) {
	d, _ := opsSchema(t)
	ctx := t.Context()
	s := boardOperator()
	extendSchema(t, d, "00025_fix_execution")
	extendSchema(t, d, "00027_registry")
	boardBind(t, d)
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	old := opsRegister(t, d, s, opsVerified("legacy", "USD", "2", "RECEIPT"))
	up, down := extendSchema(t, d, "00031_ops_recon")
	expect(t, d.a, "(SELECT count(*)=1 AND count(recon_xid)=0 FROM ops_receipts)")
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	expect(t, d.a, "(SELECT count(*)=1 AND count(recon_xid)=0 FROM ops_receipts)")
	r := boardCapture(t, d, "pre-upgrade-cash")
	p := boardGet(t, d, s, r, "")
	l, _ := p.Bank("cash", "USD")
	if l.Expected != "2" {
		t.Fatal(l)
	}
	// There is no bank observation or explanation yet. A downgrade must
	// nevertheless retain the transaction identity of the newly posted receipt.
	fresh := opsRegister(t, d, s, opsVerified("later", "USD", "2", "RECEIPT"))
	expect(t, d.a, "(SELECT count(*)=2 AND count(recon_xid)=1 FROM ops_receipts)")
	code(t, d.migrate(ctx, down), "LP007")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "bank", "4"))).check(t, nil, false)
	v := board.Verification{OperationID: "old-proof", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: old.Proof, JournalID: old.ID, Reason: "posted after cut"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	v.OperationID, v.Proof, v.JournalID = "fresh-proof", fresh.Proof, fresh.ID
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
}

func TestReconBoardCashCutoff(t *testing.T) {
	d, _ := boardSchema(t)
	ctx := t.Context()
	s := boardOperator()
	boardBind(t, d)
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	r := boardCapture(t, d, "before-payment")
	p := boardGet(t, d, s, r, "")
	l, _ := p.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "bank-observation", "9"))).check(t, nil, false)
	var us int64
	requireOK(t, d.a.QueryRow(ctx, "SELECT captured_us FROM recon_cuts").Scan(&us))
	// The legacy importer stores millisecond precision. Pick the first whole
	// millisecond strictly after the cut. Use database time for both sides.
	at := time.UnixMicro(us).UTC().Truncate(time.Millisecond).Add(time.Millisecond)
	execute(t, d.a, "SELECT pg_sleep(0.002)")
	event := opsVerified("later", "USD", "9", "RECEIPT")
	event.Event.At = at.Format("2006-01-02T15:04:05.000Z")
	wrong := opsRegister(t, d, s, event)
	v := board.Verification{OperationID: "verify-later", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: wrong.Proof, JournalID: wrong.ID, Reason: "same amount but after cutoff"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	if boardGet(t, d, s, r, "").Checks[8].Unexplained != "1" {
		t.Fatal("later payment suppressed an earlier discrepancy")
	}
	event = opsVerified("early", "USD", "9", "RECEIPT")
	event.Event.At = at.Add(-time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	correct := opsRegister(t, d, s, event)
	v.OperationID, v.Proof, v.JournalID = "late-entry", correct.Proof, correct.ID
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	if boardGet(t, d, s, r, "").Checks[8].Unexplained != "0" {
		t.Fatal("missing receipt should be explainable after posting")
	}
}

func TestReconBoardCorrectionCutoff(t *testing.T) {
	d, _ := boardSchema(t)
	ctx := t.Context()
	s := boardOperator()
	boardBind(t, d)
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	// A cash movement and its reversal together add zero net value. The reversal
	// can explain only a snapshot that actually included the original posting.
	opsRegister(t, d, s, opsVerified("initial", "USD", "3", "RECEIPT"))
	before := boardCapture(t, d, "early")
	j := opsRegister(t, d, s, opsVerified("wrong", "USD", "2", "RECEIPT"))
	after := boardCapture(t, d, "with-original")
	apply(ctx, d.a, opsCorrection(j.ID, "undo-proof")).check(t, nil, false)
	rev := opsDo(t, d, s, ops.Reversal{OperationID: "undo", JournalID: j.ID, Proof: "undo-proof", Reason: "incorrect payment", ExpectedVersion: "1"}, "")
	for i, cut := range []recon.Report{before, after} {
		p := boardGet(t, d, s, cut, "")
		l, ok := p.Bank("cash", "USD")
		if !ok || l.Expected != []string{"3", "5"}[i] {
			t.Fatal(l)
		}
		n := strconv.Itoa(i)
		apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "observed-"+n, []string{"1", "3"}[i]))).check(t, nil, false)
		v := board.Verification{OperationID: "check-" + n, Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: rev.Journal.Proof, JournalID: rev.Journal.ID, Reason: "verified correction"}
		out := apply(ctx, d.a, boardWrite(t, s, v))
		if i == 0 {
			opsWant(t, out.err, "EVIDENCE_MISMATCH")
		} else {
			out.check(t, nil, false)
		}
	}
}

func TestReconBoardUnmapped(t *testing.T) {
	d, _ := boardSchema(t)
	// An active external bank without a corresponding ledger is an unknown,
	// not a zero balance. No observation or verification should be inferred.
	execute(t, d.a, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES ('issuer','ext-unbound','BANK','bank','unbound','synthetic','redacted','synthetic','US','9123',repeat('3',64),'fixture',decode(repeat('0',72),'hex'))`)
	p := boardGet(t, d, boardOperator(), boardCapture(t, d, "unbound"), "")
	b, err := os.ReadFile("../../../web/test/fixtures/reconboard.json")
	requireOK(t, err)
	var samples map[string]board.Page
	requireOK(t, json.Unmarshal(b, &samples))
	bank := func(items []board.Line) board.Line {
		for _, l := range items {
			if l.Code == board.Bank {
				return l
			}
		}
		t.Fatal("missing unmapped bank")
		return board.Line{}
	}
	got := bank(p.Items)
	if p.BankScope != "CAPTURED" || p.Checks[8].Missing != "1" || !reflect.DeepEqual(got, bank(samples["unmapped"].Items)) {
		t.Fatalf("unmapped bank row does not match browser fixture: %+v", got)
	}
}

func TestReconBoardSeparateFrozen(t *testing.T) {
	d, _ := boardSchema(t)
	ctx, s := t.Context(), boardOperator()
	boardScope(t, d, true)
	x := reconcileFixture(t, d)
	for i, row := range x.Sheets[0].Rows {
		if row.Kind == "BALANCE" && row.Asset == "BTC" {
			x.Sheets[0].Rows[i].Value = map[string]string{"AVAILABLE": "2.09", "FROZEN": "0.01"}[row.Field]
		}
	}
	r := compare(t, d, x, nil)
	p := boardGet(t, d, s, r, "")
	if p.Checks[2].Unexplained != "2" {
		t.Fatal(p.Checks[2])
	}
	lines := map[string]board.Line{}
	for _, l := range p.Items {
		if l.Code == recon.Stock && l.Severity == board.Red {
			if l.Difference == nil || *l.Difference != "0.01" || l.Reference != "inventory" {
				t.Fatal(l)
			}
			lines[l.Field] = l
		}
	}
	apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "BTC"})).check(t, nil, false)
	v := opsVerified("late", "BTC", "0.01", "RECEIPT")
	v.Event.Account, v.AssetClass = "inventory", "VENUE"
	j := opsRegister(t, d, s, v)
	verify := func(field string) board.Verification {
		l := lines[field]
		return board.Verification{OperationID: "verify-" + field, Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Proof: j.Proof, JournalID: j.ID, Reason: "match statement"}
	}
	apply(ctx, d.a, boardWrite(t, s, verify("AVAILABLE"))).check(t, nil, false)
	frozen := verify("FROZEN")
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, frozen)).err, "EVIDENCE_MISMATCH")
	if boardGet(t, d, s, r, "").Checks[2].Unexplained != "1" {
		t.Fatal("cash cannot clear frozen quantity")
	}
	// Simulate a previously accepted explanation. Preserve the audit row
	// but reopen this difference until a field-specific correction arrives.
	l := lines["FROZEN"]
	_, err := d.a.Exec(ctx, `INSERT INTO ops_recon_explanations
		(entity_id,run_id,finding_key,revision,proof,actor,reason,operation_id,journal_id)
		SELECT entity_id,run_id,$1,revision,proof,actor,reason,'prior-frozen',journal_id
		FROM ops_recon_explanations WHERE operation_id='verify-AVAILABLE'`, l.ID)
	requireOK(t, err)
	expect(t, d.a, "(SELECT count(*)=2 FROM ops_recon_explanations)")
	if boardGet(t, d, s, r, "").Checks[2].Unexplained != "1" {
		t.Fatal("obsolete frozen explanation retained")
	}
	proof := board.Correction{Entity: p.Entity, Verifier: "independent", Proof: "frozen-update", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
	trust := func(ctx context.Context, tx *postgres.Facts) (postgres.Result, error) {
		return tx.TrustReconCorrection(ctx, proof)
	}
	proof.Field = "AVAILABLE"
	if err = apply(ctx, d.a, trust).err; err == nil {
		t.Fatal("observed the wrong field")
	}
	proof.Field = l.Field
	apply(ctx, d.a, trust).check(t, nil, false)
	frozen.Proof, frozen.JournalID, frozen.OperationID = proof.Proof, "", "independent-frozen"
	apply(ctx, d.a, boardWrite(t, s, frozen)).check(t, nil, false)
	after := boardGet(t, d, s, r, "")
	if after.Checks[2].Unexplained != "0" || after.Checks[2].Differences != "2" {
		t.Fatal(after.Checks[2])
	}
	for _, item := range after.Items {
		if item.ID == l.ID && (item.Verification == nil || item.Verification.JournalID != "" || item.Verification.Proof != proof.Proof) {
			t.Fatal("independent explanation not preserved", item)
		}
	}
	expect(t, d.a, "(SELECT count(*)=3 FROM ops_recon_explanations)")
}

func TestReconBoardMissingObligation(t *testing.T) {
	d, _ := boardSchema(t)
	opsTrade(t, d)
	// Keep the actual trade and credit hold, but hide its obligation
	// from this isolated session's cutoff only.
	execute(t, d.a, `CREATE TEMP TABLE settlement_status AS SELECT * FROM settlement_status WHERE false;
	SELECT set_config('search_path','pg_temp,'||current_setting('search_path'),false);`)
	r := boardCapture(t, d, "orphan-hold")
	p := boardGet(t, d, boardOperator(), r, "")
	var expected string
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT 'B'||id||'/H'||hold_id||'/S?' FROM budget_decisions WHERE entity_id='issuer'").Scan(&expected))
	for _, line := range p.Items {
		if line.Observed != "NO_OBLIGATION" {
			continue
		}
		if line.Reference != expected || line.Code != "SETTLE-04" || line.Field != "HOLD" || line.Layer != board.Settlement || line.Reason != board.Difference || line.State != board.Difference || line.Severity != board.Red || line.Difference != nil || line.Verification != nil {
			t.Fatal(line)
		}
		return
	}
	t.Fatal("orphan hold disappeared from the board", p.Checks)
}

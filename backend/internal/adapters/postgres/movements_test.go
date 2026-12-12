package postgres

import (
	"slices"
	"strings"
	"testing"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/jackc/pgx/v5"
)

func movementActor() ops.Operator {
	s := opAdmin()
	s.Grants = []string{"CASH_READ", "CASH_REGISTER", "CASH_REVERSE", "REGISTRY_READ", "BENEFICIARY_READ", "BANK_REVEAL", "JOURNAL_READ"}
	return s
}
func paymentSample(kind string) (mv.Command, mv.Verification, []mv.Account) {
	i := mv.Leg{LegID: "in", ExternalID: "vault", ExternalVersion: "1", LedgerKey: "bank", Channel: "wire", Currency: "USD", Amount: "10", Reference: "bank-ref", Proof: "p1", Source: "inbound"}
	c := mv.Command{OperationID: "payment", Kind: kind, Legs: []mv.Leg{i}, Reason: "verified"}
	v := mv.Verification{Entity: "desk", Kind: kind, Verifier: "source", Legs: []mv.Evidence{{Leg: i, OccurredAt: opTime(sampleTime)}}}
	a := []mv.Account{{LedgerKey: "bank", Category: "BANK", Currency: "USD", Balance: "5", ExternalID: "vault", ExternalVersion: "1", Kind: "BANK"}, {LedgerKey: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "USD", Balance: "0"}, {LedgerKey: "other", Category: "BANK", Currency: "USD", Balance: "20", Kind: "BANK", ExternalID: "source", ExternalVersion: "1"}, {LedgerKey: "fees", Category: "FEE", Owner: "desk", Currency: "EUR", Balance: "2"}, {LedgerKey: "bank", Category: "BANK", Currency: "EUR", Balance: "2", ExternalID: "vault", ExternalVersion: "1", Kind: "BANK"}}
	if kind == "TRANSFER" {
		send := mv.Leg{LegID: "out", ExternalID: "source", ExternalVersion: "1", LedgerKey: "other", Channel: "wire", Currency: "USD", Amount: "-10", Reference: "second-ref", Proof: "p2", RecipientID: "payer", RecipientVersion: "1"}
		v.Legs = append([]mv.Evidence{{Leg: send, TargetRef: strings.Repeat("b", 64), OccurredAt: opTime(sampleTime)}}, v.Legs...)
		send.RevealID = "shown"
		c.Legs = append([]mv.Leg{send}, c.Legs...)
		c.Fee = &mv.Fee{LedgerKey: "bank", ExternalID: "vault", ExternalVersion: "1", Currency: "EUR", Amount: "1"}
		v.Fee, v.Expense = c.Fee, "fees"
	} else {
		c.Party, v.Party = "client", "client"
		v.Legs[0].Counter = "suspense"
	}
	return c, v, a
}
func paymentPrepared(t *testing.T, c mv.Command) mv.Prepared {
	t.Helper()
	p, e := mv.Prepare("desk", "session", c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func paymentEvidence(t *testing.T, v mv.Verification) mv.Verification {
	t.Helper()
	x, e := v.Seal()
	if e != nil {
		t.Fatal(e)
	}
	return x
}
func TestMovementImporter(t *testing.T) {
	_, v, _ := paymentSample("TRANSFER")
	importFn := func(f *Facts) error { _, e := f.VerifyMovement(t.Context(), v); return e }
	a := rowOf("ImportMovement", orderUS)
	conflict, same := sqlError("ImportMovement", pgx.ErrNoRows), rowOf("SameMovementImport", orderUS)
	opSuccess(t, []sqlStep{a, a}, importFn)
	opSuccess(t, []sqlStep{conflict, same, conflict, same}, importFn)
	orderRun(t, []sqlStep{a, conflict, same}, importFn, ErrConflict)
	orderRun(t, []sqlStep{conflict, sqlError("SameMovementImport", pgx.ErrNoRows)}, importFn, ErrConflict)
	_, v, _ = paymentSample("RECEIPT")
	opSuccess(t, []sqlStep{a, rowOf("TrustCash", int64(1))}, importFn)
	v.Legs[0].Leg.Network, v.Legs[0].Leg.Channel, v.Legs[0].Leg.Currency, v.Legs[0].Leg.Reference = "BITCOIN", "BITCOIN", "BTC", strings.Repeat("1", 64)
	opSuccess(t, []sqlStep{a, rowOf("TrustCash", int64(2))}, importFn)
	v.Verifier = ""
	orderRun(t, nil, importFn, ErrInvalid)
}
func TestMovementPreview(t *testing.T) {
	c, v, acc := paymentSample("TRANSFER")
	s, x := movementActor(), paymentEvidence(t, v)
	p := paymentPrepared(t, c)
	var pr mv.Preview
	preview := func(f *Facts) (e error) { pr, e = f.PreviewMovement(t.Context(), s, p); return e }
	proof, recipient := rowOf("MovementProofs", asJSON(x), false), rowOf("PreviewRegistryLeg", true)
	target := rowOf("MovementBankTarget", true)
	assets := rowOf("MovementAccounts", orderUS, "0", asJSON(acc))
	steps := []sqlStep{proof, recipient, recipient, target, assets}
	opSuccess(t, steps, preview)
	opFail(t, []sqlStep{sqlError("MovementProofs", pgx.ErrNoRows)}, preview, "NOT_FOUND")
	opFail(t, []sqlStep{rowOf("MovementProofs", asJSON(x), true)}, preview, "DUPLICATE_CASH_EVENT")
	opFail(t, []sqlStep{rowOf("MovementProofs", []byte("bogus"), false)}, preview, "FORBIDDEN")
	s.Actor = x.Verifier
	opFail(t, []sqlStep{proof}, preview, "FORBIDDEN")
	s = movementActor()
	opFail(t, []sqlStep{proof, rowOf("PreviewRegistryLeg", false)}, preview, "EVIDENCE_MISMATCH")
	opFail(t, []sqlStep{proof, recipient, recipient, rowOf("MovementBankTarget", false)}, preview, "EVIDENCE_MISMATCH")
	opFail(t, []sqlStep{proof, recipient, recipient, target, rowOf("MovementAccounts", orderUS, "0", []byte("[]"))}, preview, "EVIDENCE_MISMATCH")
	orderRun(t, []sqlStep{proof, recipient, recipient, target, rowOf("MovementAccounts", orderUS, "0", []byte("bad"))}, preview, ErrInvalid)
	c.Legs[1].Proof = "other-proof"
	p = paymentPrepared(t, c)
	opFail(t, []sqlStep{proof}, preview, "EVIDENCE_MISMATCH")
	c.Snapshot = strings.Repeat("a", 64)
	p = paymentPrepared(t, c)
	opFail(t, nil, preview, "INVALID_CONFIG")
	p = paymentPrepared(t, mv.Command{OperationID: "b", Reason: "preview", Kind: "BROKER_CLOSE", Legs: []mv.Leg{}, Broker: &mv.Broker{ExternalID: "fx", ExternalVersion: "1", Pair: "EUR/USD", Quantity: "1", Price: "1.02", Fee: "0", Currency: "USD", PnL: "-1", Reference: "statement"}})
	orderRun(t, []sqlStep{rowOf("MovementBroker", orderUS)}, preview, nil)
	if pr.CanSubmit || pr.Snapshot != "" || len(pr.Entries) > 0 {
		t.Fatal("B6 gate bypass")
	}
	opFail(t, []sqlStep{sqlError("MovementBroker", pgx.ErrNoRows)}, preview, "NOT_FOUND")
	s.Role = "ops-reader"
	opFail(t, nil, preview, "FORBIDDEN")
}

func paymentSteps(t *testing.T, kind string) (mv.Prepared, []sqlStep) {
	t.Helper()
	c, v, acc := paymentSample(kind)
	x := paymentEvidence(t, v)
	preview, e := paymentPrepared(t, c).Plan(movementActor(), x, acc, "0", opTime(sampleTime))
	if e != nil {
		t.Fatal(e)
	}
	c.Snapshot = preview.Snapshot
	steps := []sqlStep{rowOf("LockMovementProofs", int64(len(c.Legs))), rowOf("MovementProofs", asJSON(x), false)}
	src := opSourceSteps(opCashState{Source: x.Cash(), Verifier: x.Verifier, Counter: "suspense", AssetClass: "BANK"})[1:]
	if c.Party != "" {
		steps = append(steps, src...)
	}
	steps = append(steps, rowOf("ShareRegistry", "desk"))
	for range c.Legs {
		steps = append(steps, rowOf("RegisterMovement", "BANK", "wire", "local"))
	}
	if c.Party != "" {
		steps = append(steps, budgets()[:2]...)
	}
	steps = append(steps, rowOf("LockMovementAccounts", int64(2)))
	if c.Kind == "TRANSFER" {
		steps = append(steps, rowOf("MovementBankTarget", true))
	}
	steps = append(steps, rowOf("MovementAccounts", orderUS, "0", asJSON(acc)))
	if c.Party != "" {
		steps = append(steps, src...)
		steps = append(steps, src...)
		steps = append(steps, rowOf("CheckCashAccount", int64(1)), rowOf("CheckCashAccount", int64(2)))
	}
	steps = append(steps, rowOf("ClaimJournal", int64(12)))
	for range preview.Entries {
		steps = append(steps, countOf("WriteEntry", 1))
	}
	steps = append(steps, countOf("AuditJournal", 1))
	if c.Party != "" {
		steps = append(steps, rowOf("AddCashEvidence", int64(2)), rowOf("OpsJournal", int64(12), int64(0), orderUS))
	}
	steps = append(steps, countOf("SaveMovement", 1))
	for range c.Legs {
		steps = append(steps, countOf("SaveMovementLeg", 1))
	}
	return paymentPrepared(t, c), steps
}
func TestMovementPost(t *testing.T) {
	s := movementActor()
	p, steps := paymentSteps(t, "TRANSFER")
	var out mv.Result
	apply := func(f *Facts) (e error) { out, e = f.ApplyMovement(t.Context(), s, p); return e }
	orderRun(t, steps, apply, nil)
	if out.Journal != nil || out.Audit.Currency != "" || !out.Global || out.Current.JournalID != "J-CASH-12" || out.Current.Status != "POSTED" {
		t.Fatal("wrong transfer")
	}
	orderInterrupt(t, steps, apply)
	opFail(t, append(untilStep(steps, "ClaimJournal"), sqlError("ClaimJournal", pgx.ErrNoRows), rowOf("MatchJournal", int64(12))), apply, "DUPLICATE_CASH_EVENT")
	c := p.Request()
	c.Snapshot = strings.Repeat("f", 64)
	p = paymentPrepared(t, c)
	opFail(t, untilStep(steps, "ClaimJournal"), apply, "VERSION_CONFLICT")
	p, steps = paymentSteps(t, "RECEIPT")
	orderRun(t, steps, apply, nil)
	if out.Journal == nil || out.Current.JournalID != out.Journal.ID || out.Audit.Currency != "USD" || out.AccountKey != "bank" || out.Global || out.Party != "client" {
		t.Fatal("wrong receipt")
	}
	orderInterrupt(t, steps, apply)
	opFail(t, append(untilStep(steps, "OpsCash"), rowOf("OpsCash", asJSON(opCashState{Source: ops.CashEvent{EventID: "p1"}}))), apply, "EVIDENCE_MISMATCH")
}

func TestMovementRead(t *testing.T) {
	s := movementActor()
	q := ops.Query{Limit: 1}
	var page mv.Page
	read := func(f *Facts) (e error) { page, e = f.ReadMovements(t.Context(), s, q); return e }
	_, v, _ := paymentSample("RECEIPT")
	a := paymentRow{Operation: "move", Micros: orderUS, Journal: 12, Reversed: true, Body: paymentEvidence(t, v)}
	rows := func(data []byte) []sqlStep { return []sqlStep{rowOf("MovementPage", orderUS, int64(2), data)} }
	set := rows(asJSON([]paymentRow{a, a}))
	orderRun(t, set, read, nil)
	if len(page.Items) != 1 || page.Items[0].Status != "REVERSED" || page.NextCursor == "" {
		t.Fatal("lost page")
	}
	q.Cursor = page.NextCursor
	opFail(t, []sqlStep{rowOf("MovementPage", orderUS, int64(3), []byte("[]"))}, read, "VERSION_CONFLICT")
	orderRun(t, rows([]byte("[]")), read, nil)
	q.Cursor = "bad"
	opFail(t, nil, read, "INVALID_CONFIG")
	q = ops.Query{Kind: "CLIENT_TRADE"}
	opFail(t, nil, read, "INVALID_CONFIG")
	q = ops.Query{}
	orderRun(t, rows([]byte("null")), read, ErrInvalid)
	orderRun(t, rows(asJSON([]paymentRow{{}})), read, ErrInvalid)
	orderInterrupt(t, set, read)
	s.AllAccounts = false
	opFail(t, set, read, "FORBIDDEN")
	s = movementActor()
	a.Body.Legs[0].Leg.Source = strings.Repeat("s", 53<<10)
	orderRun(t, rows(asJSON([]paymentRow{a})), read, ErrInvalid)
	a.Body.Legs[0].Leg.Source = strings.Repeat("s", 500)
	q.Limit = 200
	many := slices.Repeat([]paymentRow{a}, 200)
	orderRun(t, rows(asJSON(many)), read, nil)
	if len(asJSON(page)) > 64<<10 || page.NextCursor == "" || len(page.Items) == 0 || len(page.Items) >= 200 {
		t.Fatal("byte cap ignored")
	}
	s.Grants = nil
	opFail(t, nil, read, "FORBIDDEN")
}

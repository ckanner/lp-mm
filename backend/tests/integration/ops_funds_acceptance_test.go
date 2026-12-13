//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Only the independent fixture importer supplies facts. Every preview,
// disclosure, registration, reversal and receipt read uses a real session.
func obPost(t *testing.T, d *paymentBench, run financeConsole, c mv.Command, v mv.Verification) (mv.Command, ops.Receipt) {
	t.Helper()
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	p := run.write(t, c).(mv.Preview)
	if !p.CanSubmit || p.Snapshot == "" || p.OperationID != c.OperationID || p.Kind != c.Kind || len(p.Warnings) != 0 {
		t.Fatal("unexpected preview for a funded and verified payment")
	}
	c.Snapshot = p.Snapshot
	result := run.write(t, c).(ops.Receipt)
	current := result.Current.(mv.Current)
	if result.Status != "APPLIED" || result.OperationID != c.OperationID || current.Kind != c.Kind || current.Status != "POSTED" ||
		current.JournalID == "" || result.Audit == nil || result.Audit.Kind != "CASH_REGISTER" {
		t.Fatal("incomplete registration receipt")
	}
	return c, result
}

func obCashDenied(t *testing.T, run financeConsole, c ops.Command, want string) {
	t.Helper()
	got, err := run(ops.Request{Command: c})
	if got != nil {
		t.Fatal("rejection returned an operational result")
	}
	opsWant(t, err, want)
}

// A single confirmed capital contribution covers either outgoing action.
// The session that views the bank destination must also submit the payment.
func obWire(t *testing.T, d *paymentBench, run financeConsole, op, kind string) (mv.Command, mv.Verification, registry.Reveal, string, string) {
	t.Helper()
	fund, proof := d.inbound(t, "CAPITAL_IN", "initial-funds", "21")
	obPost(t, d, run, fund, proof)
	target, dest := d.secondBank(t)
	ref, err := registry.TargetProof("issuer", d.key, target)
	requireOK(t, err)
	out := mv.Leg{LegID: "out", ExternalID: "b", ExternalVersion: "1", LedgerKey: d.bank,
		Channel: "wire", Currency: "USD", Amount: "-20", Reference: "statement-out", Proof: "proof-out",
		RecipientID: target.ID, RecipientVersion: "1"}
	fact := mv.Evidence{Leg: out, Counter: "equity", TargetRef: ref, OccurredAt: d.paymentAt(t)}
	out.RevealID = "display-" + op
	show := registry.Reveal{Edit: regClose(out.RevealID), Target: "RECIPIENT", ID: target.ID, MovementID: op,
		LegID: out.LegID, Currency: out.Currency, Amount: "20", LedgerKey: d.bank, ExternalID: out.ExternalID, ExternalRevision: "1"}
	show.Action = "REVEAL"
	if detail := run.write(t, show).(ops.RevealReceipt).Disclosure; detail == nil || detail.Number != target.Bank.Number || detail.RevealID != show.OperationID {
		t.Fatal("missing authorized one-time bank display")
	}
	c := mv.Command{OperationID: op, Kind: kind, Legs: []mv.Leg{out}, Reason: "independently confirmed"}
	v := mv.Verification{Entity: "issuer", Kind: kind, Verifier: "auditor", Legs: []mv.Evidence{fact}}
	if kind == "TRANSFER" {
		in := mv.Leg{LegID: "in", ExternalID: "dest", ExternalVersion: "1", LedgerKey: dest, Channel: "wire",
			Currency: "USD", Amount: "20", Reference: "statement-in", Proof: "proof-in", Source: "treasury"}
		c.Legs = append(c.Legs, in)
		v.Legs[0].Counter = ""
		v.Legs = append(v.Legs, mv.Evidence{Leg: in, OccurredAt: d.paymentAt(t)})
		c.Fee = &mv.Fee{ExternalID: "b", ExternalVersion: "1", LedgerKey: d.bank, Currency: "USD", Amount: "1"}
		v.Fee, v.Expense = c.Fee, "expense"
	}
	return c, v, show, dest, target.Bank.Number
}

// OB01. Exercise a payment leaving the entity with its one-time reveal consumed.
func TestOpsAcceptanceCapitalOutReplay(t *testing.T) {
	t.Run("ConcurrentSameID", obConcurrentCapitalOut)
	d := payments(t)
	run := paymentConsole(t, d)
	limited := financeLogin(t, d.database, id.OpsReader)
	c, v, show, _, payee := obWire(t, d, run, "capital-out", "CAPITAL_OUT")
	c, posted := obPost(t, d, run, c, v)
	if run.write(t, show).(ops.RevealReceipt).Disclosure != nil {
		t.Fatal("a replay returned bank data")
	}
	samePayment(t, posted, run.write(t, c).(ops.Receipt))
	query := ops.Query{Resource: "operations", ID: c.OperationID}
	samePayment(t, posted, run.get(t, query).(ops.Receipt))
	limited.reject(t, c)
	if data, err := limited(ops.Request{Query: query}); err == nil || data != nil {
		t.Fatal("another subject could read the original receipt")
	}
	raw, err := json.Marshal(posted)
	requireOK(t, err)
	if strings.Contains(string(raw), c.Legs[0].Reference) || strings.Contains(string(raw), payee) || strings.Contains(string(raw), regBank().Bank.Number) {
		t.Fatal("unmasked payment in receipt")
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_commands WHERE action='CASH_REGISTER' AND operation_id=$1)
 AND (SELECT count(*)=1 FROM registry_reveals WHERE operation_id=$1 AND reveal_id=$2)
 AND (SELECT count(*)=1 FROM registry_movements WHERE direction='OUTBOUND' AND operation_id=$1 AND reveal_id=$2)
 AND (SELECT count(*)=1 FROM ops_movements WHERE operation_id=$1 AND kind='CAPITAL_OUT')
 AND (SELECT count(*)=2 FROM journals) AND (SELECT count(*)=4 FROM entries)
 AND (SELECT balance=1 FROM ledger_accounts WHERE account_key=$3 AND currency='USD')
 AND NOT EXISTS(SELECT FROM ops_pending_payments)`, c.OperationID, show.OperationID, d.bank)
}

func obBitcoin(t *testing.T, d *paymentBench) mv.Leg {
	t.Helper()
	spot := regSpot()
	d.save(t, spot)
	accounts, err := spot.Accounts("issuer")
	requireOK(t, err)
	return mv.Leg{LegID: "in", ExternalID: spot.ID, ExternalVersion: "1", LedgerKey: accounts[0].LedgerKey,
		Channel: "BITCOIN", Network: "BITCOIN", Currency: "BTC", Amount: "0.01", Source: "treasury",
		Proof: "proof-btc", Reference: strings.Repeat("abcdef01", 8)}
}

// OB03. A trusted transaction reference alone cannot authorize the payee.
func TestOpsAcceptanceMissingPayee(t *testing.T) {
	t.Run("OwnerAndSettlement", obUnsafeSettlement)
	t.Run("NetworkAndDisabledDraft", obStaleAddress)
	d := payments(t)
	run := paymentConsole(t, d)
	leg := obBitcoin(t, d)
	target := registry.RecipientChange{Edit: regEdit("add-own-address"), OwnerKind: "OWN", ID: "missing",
		Channel: leg.Channel, Network: leg.Network, Currency: leg.Currency, Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	ref, err := registry.TargetProof("issuer", nil, target)
	requireOK(t, err)
	leg.LegID, leg.Amount, leg.Source, leg.RecipientID, leg.RecipientVersion = "out", "-0.01", "", target.ID, "1"
	c := mv.Command{OperationID: "without-payee", Kind: "CAPITAL_OUT", Legs: []mv.Leg{leg}, Reason: "confirmed transfer"}
	v := mv.Verification{Entity: "issuer", Verifier: "auditor", Kind: c.Kind,
		Legs: []mv.Evidence{{Leg: leg, TargetRef: ref, Counter: "equity", OccurredAt: d.paymentAt(t)}}}
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	obCashDenied(t, run, c, "EVIDENCE_MISMATCH")
	// Submit directly without trusting any client-side visibility check.
	c.Snapshot = strings.Repeat("a", 64)
	obCashDenied(t, run, c, "NOT_FOUND")
	expect(t, d.b, `NOT EXISTS(SELECT FROM registry_recipients WHERE id=$1)
 AND NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$2) AND NOT EXISTS(SELECT FROM journals)
 AND NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM ops_movement_legs)
 AND (SELECT count(*)=1 FROM ops_pending_payments)`, target.ID, c.OperationID)
}

// OB04. A different operation number, proof alias, case or hexadecimal
// prefix cannot turn one blockchain transaction into another deposit.
func TestOpsAcceptanceChainHash(t *testing.T) {
	t.Run("BankAndSettlement", obReusedBank)
	d := payments(t)
	run := paymentConsole(t, d)
	leg := obBitcoin(t, d)
	c := mv.Command{OperationID: "btc-first", Kind: "CAPITAL_IN", Legs: []mv.Leg{leg}, Reason: "confirmed on chain"}
	v := mv.Verification{Entity: "issuer", Kind: c.Kind, Verifier: "auditor",
		Legs: []mv.Evidence{{Leg: leg, Counter: "equity", OccurredAt: d.paymentAt(t)}}}
	c, posted := obPost(t, d, run, c, v)
	samePayment(t, posted, run.write(t, c).(ops.Receipt))
	c.OperationID = "btc-second"
	obCashDenied(t, run, c, "DUPLICATE_CASH_EVENT")
	c.Legs[0].Reference = "0X" + strings.ToUpper(leg.Reference)
	obCashDenied(t, run, c, "DUPLICATE_CASH_EVENT")
	v.Legs[0].Leg.Reference, v.Legs[0].Leg.Proof = c.Legs[0].Reference, "another-alias"
	apply(t.Context(), d.a, paymentTrust(v)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$1)
 AND (SELECT count(*)=1 FROM ops_movement_proofs) AND (SELECT count(*)=1 FROM ops_movement_legs)
 AND (SELECT count(*)=1 FROM registry_movements WHERE network='BITCOIN')
 AND (SELECT count(*)=1 FROM journals) AND (SELECT count(*)=2 FROM entries)
 AND (SELECT balance=0.01 FROM ledger_accounts WHERE account_key=$2 AND currency='BTC')
 AND NOT EXISTS(SELECT FROM ops_pending_payments)`, c.OperationID, leg.LedgerKey)
}

// OB05. Compare each principal and fee entry, even when two credits use
// the same bank ledger. Net-zero alone would not prove a full correction.
func TestOpsAcceptanceTransferReversal(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	c, v, _, dest, _ := obWire(t, d, run, "transfer", "TRANSFER")
	c, posted := obPost(t, d, run, c, v)
	get := func(key string) bk.Journal {
		t.Helper()
		return run.get(t, ops.Query{Resource: "journal", ID: key}).(bk.Journal)
	}
	first := get(posted.Current.(mv.Current).JournalID)
	legs := []bk.Entry{
		{LedgerKey: d.bank, Category: "BANK", Currency: "USD", Side: "C", Amount: "-20"},
		{LedgerKey: dest, Category: "BANK", Currency: "USD", Side: "D", Amount: "20"},
		{LedgerKey: d.bank, Category: "BANK", Currency: "USD", Side: "C", Amount: "-1"},
		{LedgerKey: "expense", Category: "FEE", Currency: "USD", Side: "D", Amount: "1"},
	}
	if !first.Reversible || first.Kind != "TRANSFER" || first.Status != "POSTED" || !slices.Equal(first.Entries, legs) {
		t.Fatal("posted transfer did not preserve principal and fee entries")
	}
	undo := ops.Reversal{OperationID: "undo-transfer", JournalID: first.ID, ExpectedVersion: "1", Proof: "verified-reversal", Reason: "wrong transfer"}
	apply(t.Context(), d.a, paymentApproval(first.ID, undo.Proof)).check(t, nil, false)
	reversed := run.write(t, undo).(ops.Receipt)
	samePayment(t, reversed, run.write(t, undo).(ops.Receipt))
	samePayment(t, posted, run.get(t, ops.Query{Resource: "operations", ID: c.OperationID}).(ops.Receipt))
	undo.OperationID = "another-reversal"
	obCashDenied(t, run, undo, "ALREADY_REVERSED")
	original, correction := get(first.ID), get(reversed.Current.(mv.Current).JournalID)
	checkPaymentReversal(t, first, original, correction, legs)
	expect(t, d.b, `(SELECT count(*)=3 FROM journals) AND (SELECT count(*)=10 FROM entries)
 AND (SELECT count(*)=1 FROM ops_movement_reversals) AND (SELECT count(*)=1 FROM ops_commands WHERE action='CASH_REVERSE')
 AND NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$1)
 AND (SELECT count(*)=2 FROM ops_movement_legs WHERE operation_id=$2)
 AND (SELECT balance=21 FROM ledger_accounts WHERE currency='USD' AND account_key=$3)
 AND (SELECT balance=0 FROM ledger_accounts WHERE currency='USD' AND account_key=$4)
 AND (SELECT balance=0 FROM ledger_accounts WHERE currency='USD' AND account_key='expense')`,
		undo.OperationID, c.OperationID, d.bank, dest)
}

func checkPaymentReversal(t *testing.T, first, original, correction bk.Journal, legs []bk.Entry) {
	t.Helper()
	if original.Reversible || original.Status != "REVERSED" || original.ReversedBy != correction.ID ||
		correction.Kind != "REVERSAL" || correction.Reversible || correction.Reverses != first.ID || !slices.Equal(original.Entries, legs) {
		t.Fatal("original transfer or reversal link changed")
	}
	legs = slices.Clone(legs)
	for i := range legs {
		if legs[i].Side == "C" {
			legs[i].Amount, legs[i].Side = strings.TrimPrefix(legs[i].Amount, "-"), "D"
		} else {
			legs[i].Amount, legs[i].Side = "-"+legs[i].Amount, "C"
		}
	}
	if !slices.Equal(correction.Entries, legs) {
		t.Fatal("reversal omitted or changed a principal or fee entry")
	}
}

// Bind local scenario logs to the same backend revision as OB08 plus every
// integration test and shared fixture helper compiled into the test suite.
func TestOpsAcceptanceRevision(t *testing.T) {
	h := sha256.New()
	_, err := fmt.Fprintln(h, obSource(t))
	requireOK(t, err)
	names, err := filepath.Glob("*.go")
	requireOK(t, err)
	for _, name := range names {
		raw, err := os.ReadFile(name)
		requireOK(t, err)
		_, err = fmt.Fprintf(h, "%x  %s\n", sha256.Sum256(raw), name)
		requireOK(t, err)
	}
	t.Logf("BG15_SCENARIOS %x", h.Sum(nil))
}

// Run the same authorized intent on two physical connections. A third
// connection holds the command table until PostgreSQL confirms both callers
// are waiting. A session row may serialize the second caller behind the first.
func obConcurrentCapitalOut(t *testing.T) {
	d := payments(t)
	p := consoleAdmin()
	for _, grant := range append(slices.Clone(d.op.Grants), "OPS_CONTEXT") {
		if !slices.Contains(p.Grants, grant) {
			p.Grants = append(p.Grants, grant)
		}
	}
	actor := consoleSubject(t, d.database, p, true)
	ticket := actor.login(t)
	makeClient := func(store *postgres.Store) financeConsole {
		return func(input ops.Request) (any, error) {
			req := actor.request
			req.RequestID = rand.Text()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			return store.RunOperations(ctx, req, actor.Rules, ticket, input)
		}
	}
	first, second := makeClient(postgres.NewProtected(d.a, d.key)), makeClient(postgres.NewProtected(d.b, d.key))
	c, v, show, _, _ := obWire(t, d, first, "parallel-out", "CAPITAL_OUT")
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	preview := first.write(t, c).(mv.Preview)
	if !preview.CanSubmit || preview.Snapshot == "" {
		t.Fatal("missing capital-out snapshot")
	}
	c.Snapshot = preview.Snapshot
	monitor := connect(t, d.cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type reply struct {
		data any
		err  error
	}
	done := make(chan reply, 2)
	a, b := int32(d.a.PgConn().PID()), int32(d.b.PgConn().PID())
	tx, err := monitor.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	_, err = tx.Exec(ctx, "LOCK TABLE ops_commands IN SHARE MODE")
	requireOK(t, err)
	for _, run := range []financeConsole{first, second} {
		go func() {
			data, e := run(ops.Request{Command: c})
			done <- reply{data, e}
		}()
	}
	var blocked bool
	for !blocked && err == nil {
		err = tx.QueryRow(ctx, `SELECT
           (pg_backend_pid()=ANY(pg_blocking_pids($1)) OR $2=ANY(pg_blocking_pids($1)))
       AND (pg_backend_pid()=ANY(pg_blocking_pids($2)) OR $1=ANY(pg_blocking_pids($2)))`, a, b).Scan(&blocked)
	}
	released := tx.Rollback(t.Context())
	x, y := <-done, <-done
	requireOK(t, err)
	requireOK(t, released)
	requireOK(t, x.err)
	requireOK(t, y.err)
	posted := x.data.(ops.Receipt)
	samePayment(t, posted, y.data.(ops.Receipt))
	if posted.Status != "APPLIED" || posted.OperationID != c.OperationID || posted.Audit == nil || posted.Audit.Kind != "CASH_REGISTER" {
		t.Fatal("incomplete concurrent payment receipt")
	}
	if second.write(t, show).(ops.RevealReceipt).Disclosure != nil {
		t.Fatal("replay disclosed the bank account")
	}
	samePayment(t, posted, first.write(t, c).(ops.Receipt))
	replacement := regTarget()
	replacement.OwnerKind, replacement.Party = "OWN", ""
	d.save(t, replacement)
	altered := c
	altered.Legs = slices.Clone(c.Legs)
	altered.Legs[0].RecipientID = replacement.ID
	obCashDenied(t, second, altered, "OPERATION_MISMATCH")
	samePayment(t, posted, second.get(t, ops.Query{Resource: "operations", ID: c.OperationID}).(ops.Receipt))
	expect(t, monitor, `(SELECT count(*)=1 FROM ops_commands WHERE operation_id=$1 AND action='CASH_REGISTER')
 AND (SELECT count(*)=1 FROM ops_receipts WHERE receipt->>'operationId'=$1)
 AND (SELECT count(*)=1 FROM registry_movements WHERE operation_id=$1 AND reveal_id=$2 AND recipient_id=$3)
 AND (SELECT count(*)=1 FROM ops_movements WHERE operation_id=$1 AND kind='CAPITAL_OUT')
 AND (SELECT count(*)=2 FROM journals) AND (SELECT count(*)=4 FROM entries)
 AND (SELECT balance=1 FROM ledger_accounts WHERE account_key=$4 AND currency='USD')
 AND NOT EXISTS(SELECT FROM ops_pending_payments)`, c.OperationID, show.OperationID, c.Legs[0].RecipientID, d.bank)
}

// A negative settlement must be treated as a payment to the customer. An
// approved treasury address on the right chain is still the wrong owner.
func obUnsafeSettlement(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	leg := obBitcoin(t, d)
	target := registry.RecipientChange{Edit: regEdit("approved-own"), OwnerKind: "OWN", ID: "treasury",
		Channel: leg.Channel, Network: leg.Network, Currency: leg.Currency, Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	d.save(t, target)
	ref, e := registry.TargetProof("issuer", nil, target)
	requireOK(t, e)
	leg.LegID, leg.Amount, leg.Source, leg.RecipientID, leg.RecipientVersion = "out", "-0.01", "", target.ID, "1"
	c := mv.Command{OperationID: "wrong-owner", Party: "client", Kind: "DELIVERY", Reason: "customer payment", Legs: []mv.Leg{leg}}
	v := mv.Verification{Entity: "issuer", Verifier: "auditor", Party: c.Party, Kind: c.Kind,
		Legs: []mv.Evidence{{Leg: leg, Counter: "suspense", TargetRef: ref, OccurredAt: d.paymentAt(t)}}}
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	obCashDenied(t, run, c, "EVIDENCE_MISMATCH")
	c.Snapshot = strings.Repeat("b", 64)
	obCashDenied(t, run, c, "NOT_FOUND")
	c.Kind = "RECEIPT"
	obCashDenied(t, run, c, "INVALID_CONFIG")
	legacy := v.Cash()
	legacy.OperationID, legacy.Reason = "legacy-out", "customer payment"
	obCashDenied(t, run, legacy, "MOVEMENT_REQUIRED")
	expect(t, d.b, `NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM entries)
 AND NOT EXISTS(SELECT FROM ops_movements) AND NOT EXISTS(SELECT FROM registry_movements)
 AND NOT EXISTS(SELECT FROM ops_commands WHERE operation_id IN ($1,$2))`, c.OperationID, legacy.OperationID)
}

// Start with a valid on-chain draft, then change the network or suspend the
// approved address after the preview. Neither action may post the old draft.
func obStaleAddress(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	leg := obBitcoin(t, d)
	c := mv.Command{OperationID: "fund-btc", Kind: "CAPITAL_IN", Reason: "funded treasury", Legs: []mv.Leg{leg}}
	v := mv.Verification{Entity: "issuer", Verifier: "auditor", Kind: c.Kind,
		Legs: []mv.Evidence{{Leg: leg, Counter: "equity", OccurredAt: d.paymentAt(t)}}}
	obPost(t, d, run, c, v)
	target := registry.RecipientChange{Edit: regEdit("approved-own"), OwnerKind: "OWN", ID: "treasury",
		Channel: leg.Channel, Network: leg.Network, Currency: leg.Currency, Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	d.save(t, target)
	ref, e := registry.TargetProof("issuer", nil, target)
	requireOK(t, e)
	leg.LegID, leg.Amount, leg.Source, leg.RecipientID, leg.RecipientVersion = "out", "-0.01", "", target.ID, "1"
	leg.Reference, leg.Proof = strings.Repeat("deafbeef", 8), "btc-out"
	c = mv.Command{OperationID: "out-btc", Kind: "CAPITAL_OUT", Reason: "treasury payment", Legs: []mv.Leg{leg}}
	v = mv.Verification{Entity: "issuer", Verifier: "auditor", Kind: c.Kind,
		Legs: []mv.Evidence{{Leg: leg, Counter: "equity", TargetRef: ref, OccurredAt: d.paymentAt(t)}}}
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	preview := run.write(t, c).(mv.Preview)
	if !preview.CanSubmit || preview.Snapshot == "" {
		t.Fatal("original draft was not eligible")
	}
	c.Snapshot = preview.Snapshot
	c.Legs[0].Network = "ETHEREUM"
	obCashDenied(t, run, c, "INVALID_CONFIG")
	c.Legs[0].Network = leg.Network
	d.save(t, registry.RecipientChange{Edit: regClose("disable-target"), ID: target.ID})
	obCashDenied(t, run, c, "NOT_FOUND")
	c.Snapshot = ""
	obCashDenied(t, run, c, "EVIDENCE_MISMATCH")
	expect(t, d.b, `NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$1)
 AND (SELECT count(*)=1 FROM journals) AND (SELECT count(*)=2 FROM entries)
 AND (SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM registry_movements)
 AND (SELECT balance=0.01 FROM ledger_accounts WHERE account_key=$2 AND currency='BTC')`, c.OperationID, leg.LedgerKey)
}

// One incoming bank statement cannot be applied again as a settlement, even
// if a new proof alias or the historical cash route is used.
func obReusedBank(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	first, v := d.inbound(t, "CAPITAL_IN", "bank-capital", "21")
	first, receipt := obPost(t, d, run, first, v)
	next, duplicate := d.inbound(t, "RECEIPT", "bank-customer", "21")
	next.Legs[0].Reference = first.Legs[0].Reference
	duplicate.Legs[0].Leg = next.Legs[0]
	duplicate.Legs[0].OccurredAt = v.Legs[0].OccurredAt
	apply(t.Context(), d.a, paymentTrust(duplicate)).check(t, postgres.ErrConflict, false)
	next.Legs[0].Proof = first.Legs[0].Proof
	obCashDenied(t, run, next, "EVIDENCE_MISMATCH")
	next.Snapshot = first.Snapshot
	obCashDenied(t, run, next, "EVIDENCE_MISMATCH")
	legacy := duplicate.Cash()
	legacy.OperationID, legacy.Reason = next.OperationID, next.Reason
	obCashDenied(t, run, legacy, "MOVEMENT_REQUIRED")
	samePayment(t, receipt, run.get(t, ops.Query{Resource: "operations", ID: first.OperationID}).(ops.Receipt))
	expect(t, d.b, `NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$1)
 AND (SELECT count(*)=1 FROM ops_movement_proofs) AND (SELECT count(*)=1 FROM registry_movements)
 AND (SELECT count(*)=1 FROM journals) AND (SELECT count(*)=2 FROM entries)
 AND (SELECT balance=21 FROM ledger_accounts WHERE account_key=$2 AND currency='USD')`, next.OperationID, d.bank)
}

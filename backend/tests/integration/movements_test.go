//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

type paymentBench struct {
	*registryBench
	bank string
	down string
}

func payments(t *testing.T) *paymentBench {
	t.Helper()
	d := regBench(t)
	d.op.Grants = append(d.op.Grants, "CASH_REVERSE", "JOURNAL_READ", "BALANCE_READ")
	for _, n := range []string{"00029_ops_movements", "00030_policy_board", "00031_ops_recon", "00032_ops_ledger"} {
		extendSchema(t, d.database, n)
	}
	up, down := extendSchema(t, d.database, "00033_ops_payments")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("200000"))).check(t, nil, false)
	apply(t.Context(), d.a, limitsFor("client", 0, credit("20"))).check(t, nil, false)
	opsCashAccounts(t, d.database)
	d.save(t, regBank())
	a, err := regBank().Accounts("issuer")
	requireOK(t, err)
	for _, asset := range []string{"USD", "EUR", "BTC"} {
		for _, entry := range [][2]string{{"equity", "EQUITY"}, {"expense", "FEE"}, {"exchange", "TRADING"}} {
			apply(t.Context(), d.a, openAccount(postgres.Account{Entity: "issuer", Key: entry[0], Category: entry[1], Owner: "issuer", Subaccount: "main", Currency: asset})).check(t, nil, false)
		}
	}
	return &paymentBench{d, a[0].LedgerKey, down}
}

// Use the same claim + business + receipt transaction boundary as the HTTP
// adapter. This fixture has no privileges beyond its synthetic Operator.
type paymentTx struct{ pgx.Tx }

func (p paymentTx) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return p.Tx, nil }
func paymentRun(ctx context.Context, conn *pgx.Conn, s ops.Operator, c ops.Command, barrier func(pgx.Tx) error) (mv.Result, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return mv.Result{}, err
	}
	var res mv.Result
	err = postgres.New(paymentTx{tx}).WithinFacts(ctx, func(f *postgres.Facts) error {
		q := db.New(tx)
		action, fp := "CASH_REVERSE", strings.Repeat("a", 64)
		if p, ok := c.(mv.Prepared); ok {
			action, fp = p.Action(), p.Fingerprint()
		}
		claim, e := q.ClaimOperation(ctx, db.ClaimOperationParams{EntityID: s.Entity, Actor: s.Actor, OperationID: c.CommandID(), AuthRevision: s.Revision, Action: action, Fingerprint: fp, RequestID: "local-case", Peer: "127.0.0.1"})
		if e != nil {
			return e
		}
		switch x := c.(type) {
		case mv.Prepared:
			res, e = f.ApplyMovement(ctx, s, x)
		case ops.Reversal:
			res, e = f.ReverseMovement(ctx, s, x)
		default:
			return fmt.Errorf("unexpected test command %T", c)
		}
		if e != nil {
			return e
		}
		res.Audit.OperationID, res.Audit.Actor, res.Audit.EffectiveAt, res.Audit.Reason = c.CommandID(), s.Actor, time.UnixMicro(claim.StartedUs).UTC().Format(mv.Stamp), "verified locally"
		payload, _ := json.Marshal(ops.Receipt{OperationID: c.CommandID(), Revision: strconv.FormatInt(claim.ID, 10), Status: "APPLIED", Audit: &res.Audit, Current: res.Current, Journal: res.Journal})
		if e = q.SaveOperation(ctx, db.SaveOperationParams{EntityID: s.Entity, CommandID: claim.ID, Party: res.Party, AccountKey: res.AccountKey, GlobalAccess: res.Global, Receipt: payload}); e != nil {
			return e
		}
		if barrier != nil {
			return barrier(tx)
		}
		return nil
	})
	return res, err
}
func (d *paymentBench) submit(t *testing.T, c ops.Command, want string) mv.Result {
	t.Helper()
	res, e := paymentRun(t.Context(), d.a, d.op, c, nil)
	opsWant(t, e, want)
	return res
}
func paymentTrust(v mv.Verification) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.VerifyMovement(ctx, v) }
}
func paymentApproval(id, proof string) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.VerifyMovementCorrection(ctx, "issuer", "reviewer", id, proof)
	}
}
func (d *paymentBench) paymentAt(t *testing.T) string {
	t.Helper()
	// Make the synthetic payment strictly newer than account activation, even
	// when the millisecond clock rounds down the immediately preceding write.
	var ts time.Time
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT clock_timestamp() FROM pg_sleep(0.002)").Scan(&ts))
	return ts.UTC().Format(mv.Stamp)
}
func (d *paymentBench) inbound(t *testing.T, kind, id, value string) (mv.Command, mv.Verification) {
	t.Helper()
	party, counter := "client", "suspense"
	switch kind {
	case "DEPOSIT":
		counter = "margin"
	case "CAPITAL_IN":
		party, counter = "", "equity"
	}
	leg := mv.Leg{LegID: "in", Proof: "proof-" + id, ExternalID: "b", ExternalVersion: "1", LedgerKey: d.bank, Channel: "wire", Currency: "USD", Amount: value, Reference: "statement-" + id, Source: "customer-alias"}
	c := mv.Command{OperationID: id, Kind: kind, Party: party, Reason: "verified locally", Memo: "private transaction note", Legs: []mv.Leg{leg}}
	v := mv.Verification{Entity: "issuer", Verifier: "auditor", Kind: kind, Party: party, Legs: []mv.Evidence{{Leg: leg, Counter: counter, OccurredAt: d.paymentAt(t)}}}
	return c, v
}
func (d *paymentBench) prepare(t *testing.T, c mv.Command) mv.Prepared {
	t.Helper()
	p, e := mv.Prepare(d.op.Entity, "session-A", c)
	requireOK(t, e)
	return p
}
func (d *paymentBench) preview(t *testing.T, c mv.Command, want string) mv.Preview {
	t.Helper()
	p := d.prepare(t, c)
	var preview mv.Preview
	err := postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) (err error) {
		preview, err = f.PreviewMovement(t.Context(), d.op, p)
		return err
	})
	opsWant(t, err, want)
	return preview
}
func (d *paymentBench) confirmed(t *testing.T, c mv.Command) mv.Prepared {
	t.Helper()
	preview := d.preview(t, c, "")
	if !preview.CanSubmit || preview.Snapshot == "" {
		t.Fatal("missing confirmation snapshot")
	}
	c.Snapshot = preview.Snapshot
	return d.prepare(t, c)
}
func (d *paymentBench) list(t *testing.T, s ops.Operator, q ops.Query, want string) mv.Page {
	t.Helper()
	var items mv.Page
	err := postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) (err error) {
		items, err = f.ReadMovements(t.Context(), s, q)
		return err
	})
	opsWant(t, err, want)
	return items
}
func TestPaymentCashAndCorrection(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	c, v := d.inbound(t, "RECEIPT", "reg-a", "9")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, true)
	code(t, d.migrate(ctx, d.down), "LP007")
	expect(t, d.a, "(SELECT count(*) FROM ops_pending_payments)=1 AND NOT EXISTS(SELECT FROM journals)")
	preview := d.preview(t, c, "")
	if preview.NetBefore != "0" || preview.NetAfter != "-9" || !slices.Equal(preview.Warnings, []string{"EXCESS"}) || len(preview.Entries) != 2 {
		t.Fatal("unexpected receipt projection")
	}
	c.Snapshot = preview.Snapshot
	out := d.submit(t, d.prepare(t, c), "")
	if out.Journal == nil || out.Journal.ID != out.Current.JournalID || out.Current.Status != "POSTED" || out.AccountKey != d.bank || out.Party != "client" {
		t.Fatal("receipt lost customer link")
	}
	expect(t, d.a, "(SELECT count(*) FROM cash_evidence)=1 AND (SELECT count(*) FROM journals)=1 AND NOT EXISTS(SELECT FROM deposit_lots) AND NOT EXISTS(SELECT FROM ops_pending_payments)")
	page := d.list(t, d.op, ops.Query{}, "")
	if len(page.Items) != 1 || page.Items[0].JournalID != out.Journal.ID {
		t.Fatal("wrong journal")
	}
	public, _ := json.Marshal([]any{page, preview})
	if strings.Contains(string(public), c.Legs[0].Proof) || out.Journal.Proof != c.Legs[0].Proof {
		t.Fatal("proof alias projected beyond receipt")
	}
	data, _ := json.Marshal([]any{page, preview, out})
	for _, s := range []string{c.Memo, c.Legs[0].Reference, regBank().Bank.Number} {
		if strings.Contains(string(data), s) {
			t.Fatal("sensitive input leaked")
		}
	}
	c.OperationID = "reg-b"
	d.submit(t, d.prepare(t, c), "DUPLICATE_CASH_EVENT")
	x := ops.Reversal{OperationID: "void-a", JournalID: out.Journal.ID, ExpectedVersion: "1", Proof: "correction-a", Reason: "wrong entry"}
	d.submit(t, x, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, paymentApproval(x.JournalID, x.Proof)).check(t, nil, false)
	apply(ctx, d.a, paymentApproval(x.JournalID, x.Proof)).check(t, nil, true)
	reversed := d.submit(t, x, "")
	if reversed.Journal == nil || reversed.Current.Reverses != x.JournalID || reversed.Current.Status != "REVERSED" {
		t.Fatal("missing reversal linkage")
	}
	x.OperationID = "void-b"
	d.submit(t, x, "ALREADY_REVERSED")
	expect(t, d.b, "(SELECT count(*) FROM journals)=2 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE balance<>0)")
	v.Replaces = x.JournalID
	v.Legs[0].Leg.Proof = "proof-fixed"
	v.Legs[0].Leg.Amount = "8"
	c.OperationID, c.Snapshot, c.Legs[0] = "reg-fixed", "", v.Legs[0].Leg
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, c), "")
	expect(t, d.b, "(SELECT balance FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')=-8")
}

func (d *paymentBench) secondBank(t *testing.T) (registry.RecipientChange, string) {
	t.Helper()
	b := regBank()
	b.ID, b.AccountAlias, b.Edit, b.Bank.Number = "dest", "second", regEdit("add-second"), "192837465002"
	d.save(t, b)
	records, e := b.Accounts("issuer")
	requireOK(t, e)
	target := registry.RecipientChange{Edit: regEdit("add-own"), ID: "own", OwnerKind: "OWN", Channel: "wire", Currency: "USD", Bank: b.Bank}
	d.save(t, target)
	return target, records[0].LedgerKey
}
func (d *paymentBench) outbound(t *testing.T, target registry.RecipientChange, kind, id, qty string) (mv.Command, mv.Verification) {
	t.Helper()
	leg := mv.Leg{LegID: "out", Proof: "proof-" + id, ExternalID: "b", ExternalVersion: "1", LedgerKey: d.bank, Channel: "wire", Currency: target.Currency, Amount: "-" + qty, Reference: "statement-" + id, RecipientID: target.ID, RecipientVersion: "1"}
	proof, e := registry.TargetProof("issuer", d.key, target)
	requireOK(t, e)
	v := mv.Verification{Kind: kind, Party: target.Party, Entity: "issuer", Verifier: "auditor", Legs: []mv.Evidence{{Leg: leg, TargetRef: proof, OccurredAt: d.paymentAt(t)}}}
	switch kind {
	case "DELIVERY":
		v.Legs[0].Counter = "suspense"
	case "CAPITAL_OUT":
		v.Legs[0].Counter = "equity"
	case "EXCHANGE":
		v.Legs[0].Counter = "exchange"
	}
	leg.RevealID = "shown-" + id
	show := registry.Reveal{Edit: regClose(leg.RevealID), Target: "RECIPIENT", ID: target.ID, MovementID: id, LegID: "out", Currency: target.Currency, Amount: qty, LedgerKey: d.bank, ExternalID: "b", ExternalRevision: "1"}
	show.Action = "REVEAL"
	if d.save(t, show).Disclosure == nil {
		t.Fatal("missing one-time disclosure")
	}
	return mv.Command{OperationID: id, Kind: kind, Party: target.Party, Legs: []mv.Leg{leg}, Reason: "verified locally"}, v
}
func (d *paymentBench) transfer(t *testing.T, target registry.RecipientChange, to, kind, id string) (mv.Command, mv.Verification) {
	t.Helper()
	c, v := d.outbound(t, target, kind, id, "20")
	in := mv.Leg{LegID: "in", Proof: "arrival-" + id, ExternalID: "dest", ExternalVersion: "1", LedgerKey: to, Channel: "wire", Currency: "USD", Amount: "20", Source: "treasury", Reference: "arrival-statement-" + id}
	counter := ""
	if kind == "EXCHANGE" {
		in.Amount, in.Currency, counter = "18", "EUR", "exchange"
	}
	c.Legs = append(c.Legs, in)
	v.Legs = append(v.Legs, mv.Evidence{Leg: in, Counter: counter, OccurredAt: d.paymentAt(t)})
	fee := mv.Fee{LedgerKey: d.bank, ExternalID: "b", ExternalVersion: "1", Currency: "USD", Amount: "1"}
	c.Fee = &fee
	v.Fee, v.Expense = &fee, "expense"
	return c, v
}
func TestPaymentOwnTransferAndExchange(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	target, to := d.secondBank(t)
	c, v := d.transfer(t, target, to, "TRANSFER", "move")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	pr := d.preview(t, c, "")
	if !slices.Equal(pr.Warnings, []string{"INSUFFICIENT_BALANCE"}) || len(pr.Entries) != 4 || pr.Entries[2].Amount != "-1" {
		t.Fatal("missing fee or balance warning")
	}
	// Change a balance after preview. Registration must roll back all principal,
	// disclosure, audit and fee rows. The operator must confirm the new snapshot.
	before := c
	before.Snapshot = pr.Snapshot
	capCmd, capProof := d.inbound(t, "CAPITAL_IN", "fund", "21")
	apply(ctx, d.b, paymentTrust(capProof)).check(t, nil, false)
	d.submit(t, d.confirmed(t, capCmd), "")
	d.submit(t, d.prepare(t, before), "VERSION_CONFLICT")
	expect(t, d.b, "(SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM registry_movements)=1 AND (SELECT count(*) FROM ops_pending_payments)=2")
	fresh := d.preview(t, c, "")
	if fresh.Snapshot == pr.Snapshot || len(fresh.Warnings) != 0 {
		t.Fatal("stale balance preview")
	}
	c.Snapshot = fresh.Snapshot
	reg := d.submit(t, d.prepare(t, c), "")
	if reg.Journal != nil || !reg.Global || reg.Audit.Currency != "USD" {
		t.Fatal("wrong transfer receipt scope")
	}
	expect(t, d.a, "(SELECT balance FROM ledger_accounts WHERE account_key='expense' AND currency='USD')=1 AND (SELECT count(*) FROM registry_movements)=3")
	q := bk.JournalQuery{ReferenceType: "OPERATION", Reference: "move"}
	entries := bookList(t, d.database, d.op, q, "")
	if len(entries.Items) != 1 || !entries.Items[0].Reversible || entries.Items[0].ID != reg.Current.JournalID {
		t.Fatal("transfer missing in ledger")
	}
	x := ops.Reversal{OperationID: "undo-transfer", JournalID: reg.Current.JournalID, ExpectedVersion: "1", Proof: "correction-transfer", Reason: "registered in error"}
	apply(ctx, d.a, paymentApproval(x.JournalID, x.Proof)).check(t, nil, false)
	admin := d.op
	admin.Actor = "reviewer"
	_, err := paymentRun(ctx, d.a, admin, x, nil)
	opsWant(t, err, "FORBIDDEN")
	out := d.submit(t, x, "")
	q.Reference = x.OperationID
	undo := bookList(t, d.database, d.op, q, "")
	if len(undo.Items) != 2 || undo.Items[1].ID != reg.Current.JournalID || undo.Items[0].ID != out.Current.JournalID || undo.Items[0].Reversible {
		t.Fatal("reverse link missing")
	}
	expect(t, d.a, "(SELECT balance FROM ledger_accounts WHERE account_key='expense' AND currency='USD')=0 AND (SELECT count(*) FROM journals)=3")
	fx, rate := d.transfer(t, target, to, "EXCHANGE", "fx-one")
	apply(ctx, d.a, paymentTrust(rate)).check(t, nil, false)
	fxPreview := d.preview(t, fx, "")
	if fxPreview.Rate != "0.9" || !slices.Equal(fxPreview.Warnings, []string{"RATE_UNCONFIRMED"}) || len(fxPreview.Entries) != 6 || !fxPreview.CanSubmit {
		t.Fatal("missing explicit exchange warning")
	}
	fx.Snapshot = fxPreview.Snapshot
	posted := d.submit(t, d.prepare(t, fx), "")
	if posted.Audit.Currency != "" {
		t.Fatal("fake single currency")
	}
	expect(t, d.a, "NOT EXISTS(SELECT 1 FROM entries GROUP BY journal_id,currency HAVING sum(CASE WHEN side='D' THEN amount ELSE -amount END)<>0) AND (SELECT count(*) FROM entries)=16")
	fx, rate = d.transfer(t, target, to, "EXCHANGE", "fx-two")
	rate.MarketRate, rate.ThresholdBPS, rate.From, rate.Until = "0.95", "50", "2020-01-01T00:00:00.000Z", "2090-01-01T00:00:00.000Z"
	apply(ctx, d.a, paymentTrust(rate)).check(t, nil, false)
	fxPreview = d.preview(t, fx, "")
	if !slices.Equal(fxPreview.Warnings, []string{"INSUFFICIENT_BALANCE", "RATE_DEVIATION"}) || fxPreview.MarketRate != "0.95" {
		t.Fatal("threshold warning lost")
	}
	view := d.list(t, d.op, ops.Query{Limit: 1}, "")
	if len(view.Items) != 1 || view.NextCursor == "" || view.Items[0].Kind != "EXCHANGE" {
		t.Fatal("movement page 1")
	}
	second := d.list(t, d.op, ops.Query{Limit: 1, Cursor: view.NextCursor}, "")
	if len(second.Items) != 1 || second.Items[0].Status != "REVERSED" {
		t.Fatal("movement page 2")
	}
	d.list(t, d.op, ops.Query{Cursor: view.NextCursor, Currency: "EUR"}, "INVALID_CONFIG")
	d.submit(t, d.confirmed(t, fx), "")
	d.list(t, d.op, ops.Query{Cursor: view.NextCursor}, "VERSION_CONFLICT")
	if len(d.list(t, d.op, ops.Query{Currency: "EUR"}, "").Items) != 2 {
		t.Fatal("currency filter")
	}
}
func TestPaymentDeliveryAndDeposit(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	target := regTarget()
	d.save(t, target)
	c, v := d.outbound(t, target, "DELIVERY", "pay-user", "8")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	wrong := c
	wrong.Legs = slices.Clone(c.Legs)
	wrong.Legs[0].Amount = "-7"
	d.preview(t, wrong, "EVIDENCE_MISMATCH")
	wrong.Legs[0] = c.Legs[0]
	wrong.Legs[0].RevealID = "other"
	d.preview(t, wrong, "EVIDENCE_MISMATCH")
	pr := d.preview(t, c, "")
	if pr.NetAfter != "8" || !slices.Equal(pr.Warnings, []string{"INSUFFICIENT_BALANCE", "EXCESS"}) {
		t.Fatal("unconfirmed delivery")
	}
	c.Snapshot = pr.Snapshot
	p, e := mv.Prepare("issuer", "changed-session", c)
	requireOK(t, e)
	d.submit(t, p, "NOT_FOUND")
	d.submit(t, d.prepare(t, c), "")
	expect(t, d.a, "(SELECT count(*) FROM registry_movements WHERE reveal_id IS NOT NULL)=1 AND NOT EXISTS(SELECT FROM settlement_actions) AND (SELECT balance FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')=8")
	dep, proof := d.inbound(t, "DEPOSIT", "client-deposit", "3")
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	if p := d.preview(t, dep, ""); p.NetBefore != "" || p.NetAfter != "" || len(p.Warnings) != 0 {
		t.Fatal("deposit used as settlement")
	}
	d.submit(t, d.confirmed(t, dep), "")
	expect(t, d.a, "(SELECT count(*) FROM deposit_lots)=1 AND NOT EXISTS(SELECT FROM settlement_actions) AND (SELECT balance FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')=8")
	limited := d.op
	limited.AllAccounts, limited.AllParties = false, false
	limited.Parties = []string{"client"}
	if len(d.list(t, limited, ops.Query{}, "").Items) != 0 {
		t.Fatal("account scope crossed")
	}
	limited.Accounts = []string{d.bank}
	if len(d.list(t, limited, ops.Query{}, "").Items) != 2 {
		t.Fatal("authorized account not visible")
	}
	limited.Parties = []string{"other"}
	if len(d.list(t, limited, ops.Query{}, "").Items) != 0 {
		t.Fatal("party scope crossed")
	}
}
func TestPaymentProofRaceAndRollback(t *testing.T) {
	d := payments(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, v := d.inbound(t, "RECEIPT", "first", "8")
	d.preview(t, c, "NOT_FOUND")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	alias := v
	alias.Legs = slices.Clone(v.Legs)
	alias.Legs[0].Leg.Proof = "duplicate"
	alias.Legs[0].Leg.Reference = strings.ToUpper(c.Legs[0].Reference)
	apply(ctx, d.a, paymentTrust(alias)).check(t, postgres.ErrConflict, false)
	old := opsVerified("older", "USD", "8", "RECEIPT")
	old.Event.Statement = "0X" + strings.ToUpper(c.Legs[0].Reference)
	apply(ctx, d.a, opsTrust(old)).check(t, postgres.ErrConflict, false)
	old.Event.Statement = "legacy"
	apply(ctx, d.a, opsTrust(old)).check(t, nil, false)
	alias.Legs[0].Leg.Reference = "LEGACY"
	apply(ctx, d.a, paymentTrust(alias)).check(t, postgres.ErrConflict, false)
	one := d.confirmed(t, c)
	c.OperationID = "second"
	two := d.confirmed(t, c)
	// Late failure after appending all facts must retain the original only in
	// the independent import queue, without any operation or settlement traces.
	_, err := paymentRun(ctx, d.a, d.op, one, func(tx pgx.Tx) error {
		_, e := tx.Exec(ctx, "SELECT 1/0")
		return e
	})
	code(t, err, "22012")
	expect(t, d.b, "(SELECT count(*) FROM ops_pending_payments)=1 AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM cash_evidence) AND NOT EXISTS(SELECT FROM journals)")
	done := make(chan error, 1)
	pid := int32(d.b.PgConn().PID())
	res, err := paymentRun(ctx, d.a, d.op, one, func(tx pgx.Tx) error {
		go func() { _, e := paymentRun(ctx, d.b, d.op, two, nil); done <- e }()
		for {
			var locked bool
			if e := tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))", pid).Scan(&locked); e != nil {
				return e
			}
			if locked {
				return nil
			}
			select {
			case e := <-done:
				return fmt.Errorf("contender did not wait: %v", e)
			default:
			}
		}
	})
	requireOK(t, err)
	opsWant(t, <-done, "DUPLICATE_CASH_EVENT")
	if res.Current.JournalID == "" {
		t.Fatal("missing posted journal")
	}
	expect(t, d.b, "(SELECT count(*) FROM ops_commands)=1 AND (SELECT count(*) FROM registry_movements)=1 AND (SELECT count(*) FROM cash_evidence)=1 AND (SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM entries)=2")
	requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		ok, err := f.IsMovementJournal(ctx, "issuer", res.Current.JournalID)
		if !ok && err == nil {
			return fmt.Errorf("movement was incorrectly routed to legacy")
		}
		return err
	}))
}
func TestPaymentUntrustedTransferAndClose(t *testing.T) {
	d := payments(t)
	target, to := d.secondBank(t)
	c, v := d.transfer(t, target, to, "TRANSFER", "mismatch")
	other := target
	other.ID, other.Edit, other.Bank = "other", regEdit("add-other"), regTarget().Bank
	d.save(t, other)
	wrong, wrongProof := d.transfer(t, other, to, "TRANSFER", "wrong-bank")
	apply(t.Context(), d.a, paymentTrust(wrongProof)).check(t, nil, false)
	d.preview(t, wrong, "EVIDENCE_MISMATCH")
	v.Legs[0].TargetRef = strings.Repeat("a", 64)
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	d.preview(t, c, "EVIDENCE_MISMATCH")
	c, v = d.transfer(t, target, to, "TRANSFER", "late")
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	p := d.confirmed(t, c)
	d.save(t, registry.RecipientChange{Edit: regClose("disable-payee"), ID: target.ID})
	d.submit(t, p, "NOT_FOUND")
	d.preview(t, c, "EVIDENCE_MISMATCH")
	d.save(t, registry.ExternalChange{Edit: regEdit("add-fx"), ID: "fx", Kind: "BROKER", Name: "FX", Provider: "fx", AccountAlias: "paper1", Assets: []string{"EUR", "USD"}})
	b := mv.Command{OperationID: "broker", Kind: "BROKER_CLOSE", Legs: []mv.Leg{}, Reason: "preview only", Broker: &mv.Broker{ExternalID: "fx", ExternalVersion: "1", Pair: "EUR/USD", Quantity: "1", Price: "1.2", PnL: "-0.2", Fee: "0.01", Currency: "USD", Reference: "close-proof"}}
	before := d.preview(t, b, "")
	if before.CanSubmit || before.Snapshot != "" || len(before.Entries) != 0 || !slices.Equal(before.Warnings, []string{"BROKER_UNCONFIRMED"}) {
		t.Fatal("unconfirmed B6 close considered deliverable")
	}
	d.submit(t, d.prepare(t, b), "INVALID_CONFIG")
	b.Broker.Pair = "JPY/USD"
	d.preview(t, b, "NOT_FOUND")
	expect(t, d.b, "(SELECT count(*) FROM ops_pending_payments)=6 AND NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM registry_movements)")
}
func TestPaymentChainTopUp(t *testing.T) {
	d := payments(t)
	d.save(t, regSpot())
	d.save(t, registry.DictionaryChange{Edit: regEdit("new-venue"), Kind: "VENUE", Code: "alt", Name: "Other"})
	alt := regSpot()
	alt.Provider, alt.ID, alt.Edit = "alt", "alt1", regEdit("add-alt")
	d.save(t, alt)
	payee := registry.RecipientChange{Edit: regEdit("own-address"), ID: "self", OwnerKind: "OWN", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN", Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	d.save(t, payee)
	proof, e := registry.TargetProof("issuer", nil, payee)
	requireOK(t, e)
	src, _ := regSpot().Accounts("issuer")
	dst, _ := alt.Accounts("issuer")
	at := d.paymentAt(t)
	send := mv.Leg{LegID: "out", ExternalID: "v", ExternalVersion: "1", LedgerKey: src[0].LedgerKey, Channel: "BITCOIN", Network: "BITCOIN", Currency: "BTC", Amount: "-0.01", Reference: strings.Repeat("1", 64), Proof: "outbound", RecipientID: "self", RecipientVersion: "1"}
	receive := mv.Leg{LegID: "in", ExternalID: "alt1", ExternalVersion: "1", LedgerKey: dst[0].LedgerKey, Channel: "BITCOIN", Network: "BITCOIN", Currency: "BTC", Amount: "0.01", Reference: strings.Repeat("2", 64), Proof: "inbound", Source: "primary"}
	c := mv.Command{OperationID: "top-up", Kind: "TOP_UP", Reason: "verified locally", Legs: []mv.Leg{send, receive}}
	v := mv.Verification{Entity: "issuer", Kind: c.Kind, Verifier: "auditor", Legs: []mv.Evidence{{Leg: send, OccurredAt: at, TargetRef: proof}, {Leg: receive, OccurredAt: at}}}
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, c), "")
	expect(t, d.b, "(SELECT count(*) FROM registry_movements WHERE reveal_id IS NULL)=2 AND (SELECT max(balance) FROM ledger_accounts WHERE currency='BTC')=0.01 AND NOT EXISTS(SELECT FROM deposit_lots)")
}
func TestPaymentStorageGuards(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	c, v := d.inbound(t, "DEPOSIT", "deposit", "8")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	x, e := v.Seal()
	requireOK(t, e)
	alias := x.Cash()
	bypass := receiptProof(t, "bypass", "USD", "8")
	bypass.Statement, bypass.Detail, bypass.Account, bypass.At, bypass.Kind, bypass.Counter = alias.Statement, alias.Line, alias.Account, x.Legs[0].At(), funding.Deposit, "margin"
	apply(ctx, d.a, registerCash(bypass)).check(t, postgres.ErrConflict, false)
	posted := d.submit(t, d.confirmed(t, c), "")
	var id int64
	requireOK(t, d.a.QueryRow(ctx, "SELECT id FROM cash_evidence").Scan(&id))
	release := funding.Freeze{Entity: "issuer", Institution: "client", Operation: "reserve", Actor: "operator", EvidenceID: id, Delta: units(t, "2")}
	apply(ctx, d.a, collateralLock(release)).check(t, nil, false)
	undo := ops.Reversal{OperationID: "return", Proof: "return-authority", JournalID: posted.Current.JournalID, Reason: "external correction", ExpectedVersion: "1"}
	apply(ctx, d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	d.submit(t, undo, "VERSION_CONFLICT")
	release.Delta, release.Operation = release.Delta.Neg(), "released"
	apply(ctx, d.a, collateralLock(release)).check(t, nil, false)
	apply(ctx, d.a, cashCorrection(funding.Correction{Entity: "issuer", Institution: "client", Operation: "direct", Actor: "operator", Reason: "direct", EvidenceID: id})).check(t, postgres.ErrConflict, false)
	d.submit(t, undo, "")
	target, to := d.secondBank(t)
	move, proof := d.transfer(t, target, to, "TRANSFER", "fee-source")
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	p := d.confirmed(t, move)
	execute(t, d.a, `CREATE FUNCTION alter_fee_in_test() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.line_no>2 THEN NEW.amount:=NEW.amount+1; END IF; RETURN NEW; END $$;
 CREATE TRIGGER wrong_fee BEFORE INSERT ON entries FOR EACH ROW EXECUTE FUNCTION alter_fee_in_test()`)
	_, e = paymentRun(ctx, d.a, d.op, p, nil)
	code(t, e, "LP005")
	expect(t, d.a, "(SELECT count(*) FROM journals)=2 AND (SELECT count(*) FROM ops_pending_payments)=2 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE balance<>0)")
	execute(t, d.a, "DROP TRIGGER wrong_fee ON entries; DROP FUNCTION alter_fee_in_test()")
	booked := d.submit(t, p, "")
	journalID, e := strconv.ParseInt(strings.TrimPrefix(booked.Current.JournalID, "J-CASH-"), 10, 64)
	requireOK(t, e)
	apply(ctx, d.a, reverse("issuer", "bypass", journalID)).check(t, postgres.ErrConflict, false)
	expect(t, d.a, "(SELECT count(*) FROM journals)=3 AND (SELECT count(*) FROM ops_movement_reversals)=1")
}
func TestPaymentBothSidesRequired(t *testing.T) {
	board := boardSetup(t)
	paymentBothSides(t, board, "suspense")
}

func paymentBothSides(t *testing.T, board *boardBench, unallocated string) {
	t.Helper()
	ctx := t.Context()
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, board.database, name)
	}
	requireOK(t, board.importPolicy(t, board.approval))
	d := paymentBench{registryBench: board.registryBench}
	d.op.Grants = append(d.op.Grants, "CASH_READ", "CASH_REGISTER", "CASH_REVERSE", "JOURNAL_READ")
	for _, chain := range []string{"BITCOIN", "ETHEREUM"} {
		d.save(t, registry.DictionaryChange{Edit: regEdit("add-chain-" + chain), Kind: "CHANNEL", Code: chain, Name: chain, ChannelType: "CHAIN"})
	}
	target := registry.RecipientChange{Edit: regEdit("destination"), ID: "wallet", OwnerKind: "CUSTOMER", Party: "client", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN", Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	d.save(t, target)
	fingerprint, e := registry.TargetProof("issuer", nil, target)
	requireOK(t, e)
	quote := orderQuote(t, d.database, board.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	order := orders.Intent{ClientOrderID: "both-sides", QuoteID: quote.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	apply(ctx, d.a, executeOrder(board.scope, order, &orders.Receipt{})).check(t, nil, false)
	checkSettlementNet(t, d.database, "2", "200000")
	// A zero clearing balance is expected until the first payment. Closing
	// it here would strand the already committed trade and its entire hold.
	d.op.Grants = append(d.op.Grants, "ACCOUNT_MANAGE")
	for _, asset := range []string{"USDT", "BTC"} {
		attempt := closeClientLedger("stop-live-"+asset, "client", "UNALLOCATED", asset)
		opsWant(t, apply(ctx, d.b, d.write(t, attempt)).err, "VERSION_CONFLICT")
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM registry_events WHERE operation_id LIKE 'stop-live-%')
 AND (SELECT count(*)=2 AND bool_and(registry_active AND registry_revision=1 AND balance=0)
      FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$1 AND currency IN ('USDT','BTC'))`, unallocated)
	finance := opsAdmin()
	postLeg := func(kind, legID, asset, chain, qty, ref string) ops.Journal {
		t.Helper()
		var key string
		requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='alpha-demo' AND currency=$1", asset).Scan(&key))
		l := mv.Leg{LegID: legID, Proof: "evidence-" + legID, ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: key, Channel: chain, Network: chain, Currency: asset, Amount: qty, Reference: strings.Repeat(ref, 64)}
		var targetRef string
		if legID == "in" {
			l.Source = "user-credit"
		} else {
			l.RecipientID, l.RecipientVersion, targetRef = target.ID, "1", fingerprint
		}
		c := mv.Command{OperationID: "book-" + legID, Kind: kind, Party: "client", Reason: "verified locally", Legs: []mv.Leg{l}}
		v := mv.Verification{Entity: "issuer", Kind: kind, Party: "client", Verifier: "auditor", Legs: []mv.Evidence{{Leg: l, Counter: unallocated, TargetRef: targetRef, OccurredAt: d.paymentAt(t)}}}
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
		preview := d.preview(t, c, "")
		if preview.NetBefore != qty || preview.NetAfter != "0" {
			t.Fatal("trade and cash not valued on one net ledger")
		}
		c.Snapshot = preview.Snapshot
		return *d.submit(t, d.prepare(t, c), "").Journal
	}
	recv := postLeg("RECEIPT", "in", "USDT", "ETHEREUM", "3503.5", "a")
	checkSettlementNet(t, d.database, "2", "203503.5")
	paid := postLeg("DELIVERY", "out", "BTC", "BITCOIN", "-0.05", "b")
	checkSettlementNet(t, d.database, "1.95", "203503.5")
	if x := opsLine(t, d.database, finance); x.Capacity.Used != "3503.5" {
		t.Fatal("registration released trade limit")
	}
	o := opsDue(t, d.database, finance)
	opsDo(t, d.database, finance, opsClaim(o, recv, "settle-receipt", "3503.5"), "")
	o = opsDue(t, d.database, finance)
	if o.State != "DELIVERY" || opsLine(t, d.database, finance).Capacity.Used != "3503.5" {
		t.Fatal("single allocation released trade limit")
	}
	opsDo(t, d.database, finance, opsClaim(o, paid, "settle-delivery", "0.05"), "")
	checkSettlementNet(t, d.database, "1.95", "203503.5")
	x := ops.Reversal{OperationID: "undo-allocated", JournalID: recv.ID, Proof: "correction-proof", ExpectedVersion: "1", Reason: "correction"}
	apply(ctx, d.a, paymentApproval(recv.ID, x.Proof)).check(t, nil, false)
	d.submit(t, x, "VERSION_CONFLICT")
	after := opsLine(t, d.database, finance)
	if after.Capacity.Used != "0" || after.Capacity.Daily != "3503.5" {
		t.Fatal("T60 did not settle both sides")
	}
	var tradeID int64
	requireOK(t, d.a.QueryRow(ctx, "SELECT id FROM journals WHERE event_kind='CLIENT_TRADE'").Scan(&tradeID))
	x.JournalID = "J-CASH-" + strconv.FormatInt(tradeID, 10)
	d.submit(t, x, "NOT_FOUND")
	expect(t, d.a, "(SELECT count(*) FROM ops_movements)=2 AND (SELECT count(*) FROM settlement_actions)=2 AND NOT EXISTS(SELECT FROM journals WHERE reverses_journal_id IS NOT NULL)")
}

func TestPaymentReversalForeignKeysDoNotBlockBalanceLocks(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "0-funds", Category: "EQUITY", Owner: "issuer", Subaccount: "funds", Currency: "USD"})).check(t, nil, false)
	register := func(id, qty string) mv.Prepared {
		t.Helper()
		c, v := d.inbound(t, "CAPITAL_IN", id, qty)
		v.Legs[0].Counter = "0-funds"
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
		return d.confirmed(t, c)
	}
	posted := d.submit(t, register("first", "100"), "")
	apply(ctx, d.a, paymentApproval(posted.Current.JournalID, "fix-first")).check(t, nil, false)
	undo := ops.Reversal{OperationID: "undo-first", JournalID: posted.Current.JournalID, ExpectedVersion: "1", Proof: "fix-first", Reason: "verified"}
	next := register("second", "50")
	// At this barrier, the reversal has inserted both legs and holds their
	// KEY SHARE references. Its deferred balances have not been posted. A new
	// writer must serialize on balances only, without waiting for those FKs.
	_, e := paymentRun(ctx, d.a, d.op, undo, func(pgx.Tx) error {
		timeout, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		_, err := paymentRun(timeout, d.b, d.op, next, nil)
		return err
	})
	requireOK(t, e)
	expect(t, d.b, "(SELECT balance FROM ledger_accounts WHERE account_key='0-funds')=-50 AND (SELECT sum(balance) FROM ledger_accounts WHERE category='BANK')=50")
}
func TestPaymentBankToVenueWithFeeAsset(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	target, _ := d.secondBank(t)
	d.save(t, registry.DictionaryChange{Edit: regEdit("allow-usdt"), Kind: "CURRENCY", Code: "USDT", Name: "Tether"})
	d.save(t, registry.DictionaryChange{Edit: regEdit("allow-ethereum"), Kind: "CHANNEL", Code: "ETHEREUM", ChannelType: "CHAIN", Name: "Ethereum"})
	venue := regSpot()
	venue.Assets = []string{"BTC", "USDT"}
	// Import a prior per-asset account. The registry adopts its key when
	// the venue opens the other currency with a new, different key.
	const feeKey = "legacy-btc"
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: feeKey, Category: "VENUE", Owner: "spot", Subaccount: "alias", Currency: "BTC"})).check(t, nil, false)
	d.save(t, venue)
	var key string
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='v' AND currency='USDT'").Scan(&key))
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "exchange", Category: "TRADING", Owner: "issuer", Subaccount: "main", Currency: "USDT"})).check(t, nil, false)
	// BTC is charged on the venue's books. No BTC deposit or withdrawal is
	// involved. Keep the asset and bindings but disable its transfer network.
	d.save(t, registry.DictionaryChange{Edit: regClose("close-btc-channel"), Kind: "CHANNEL", Code: "BITCOIN"})
	c, v := d.transfer(t, target, key, "EXCHANGE", "conversion")
	incoming := &c.Legs[1]
	incoming.ExternalID, incoming.Channel, incoming.Network, incoming.Currency, incoming.Amount, incoming.Reference = "v", "ETHEREUM", "ETHEREUM", "USDT", "19.98", strings.Repeat("3", 64)
	v.Legs[1].Leg = *incoming
	c.Fee = &mv.Fee{LedgerKey: feeKey, ExternalID: "v", ExternalVersion: "1", Currency: "BTC", Amount: "0.00001"}
	v.Fee = c.Fee
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	wrong, fee := c, *c.Fee
	fee.LedgerKey = key
	wrong.Fee = &fee
	d.preview(t, wrong, "EVIDENCE_MISMATCH")
	preview := d.preview(t, c, "")
	if preview.Rate != "0.999" || len(preview.Entries) != 6 || key == feeKey || preview.Entries[2].LedgerKey != key ||
		preview.Entries[4].LedgerKey != feeKey || preview.Entries[4].Currency != "BTC" || preview.Entries[4].Amount != "-0.00001" ||
		preview.Entries[5].Currency != "BTC" || preview.Entries[5].Amount != "0.00001" || preview.Entries[5].Category != "FEE" {
		t.Fatal("wrong cross-currency fee")
	}
	c.Snapshot = preview.Snapshot
	posted := d.submit(t, d.prepare(t, c), "")
	q := bk.BalanceQuery{Tab: "fees", Currency: "BTC", Venue: "spot"}
	fees := bookBalances(t, d.database, d.op, q, "")
	if len(fees.Items) != 1 || fees.Items[0].Amount != "0.00001" || fees.Items[0].Venue != "spot" || fees.Items[0].Currency != "BTC" {
		t.Fatal("venue fee missing from fee history", fees.Items)
	}
	for _, other := range []bk.BalanceQuery{
		{Tab: "fees", Currency: "USDT", Venue: "spot"},
		{Tab: "fees", Currency: "BTC", Venue: "other"},
	} {
		if len(bookBalances(t, d.database, d.op, other, "").Items) != 0 {
			t.Fatal("cross-currency fee appeared under the wrong currency or venue")
		}
	}
	expect(t, d.b, "(SELECT balance=0.00001 FROM ledger_accounts WHERE entity_id='issuer' AND account_key='expense' AND currency='BTC')")
	expect(t, d.b, "(SELECT balance FROM ledger_accounts WHERE category='VENUE' AND currency='BTC')=-0.00001 AND (SELECT balance FROM ledger_accounts WHERE category='VENUE' AND currency='USDT')=19.98 AND (SELECT sum(balance) FROM ledger_accounts WHERE category='BANK')=-20")
	// Reverse the complete registration under a separate authenticated
	// operator. Both principal currencies and the third-asset fee must
	// stay traceable on the original and reverse entry for entry.
	run := paymentConsole(t, d)
	read := func(id string) bk.Journal {
		t.Helper()
		return run.get(t, ops.Query{Resource: "journal", ID: id}).(bk.Journal)
	}
	first := read(posted.Current.JournalID)
	if !first.Reversible || first.Kind != "EXCHANGE" || first.Status != "POSTED" || !slices.Equal(first.Entries, preview.Entries) {
		t.Fatal("registered exchange differs from the six previewed entries")
	}
	undo := ops.Reversal{OperationID: "undo-fee", JournalID: first.ID, ExpectedVersion: first.Version, Proof: "cross-fee-approval", Reason: "verified reversal"}
	apply(ctx, d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	reversed := run.write(t, undo).(ops.Receipt)
	samePayment(t, reversed, run.write(t, undo).(ops.Receipt))
	undo.OperationID = "second-fee-reversal"
	obCashDenied(t, run, undo, "ALREADY_REVERSED")
	checkPaymentReversal(t, first, read(first.ID), read(reversed.Current.(mv.Current).JournalID), preview.Entries)
	net := bookBalances(t, d.database, d.op, q, "").Items
	sameDay := len(net) == 1 && net[0].Amount == "0"
	nextDay := len(net) == 2 && net[0].Day > net[1].Day && net[0].Amount == "-0.00001" && net[1].Amount == "0.00001"
	if !sameDay && !nextDay {
		t.Fatal("reversed BTC fee must net to zero, including across business days", net)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_movement_reversals)
	   AND (SELECT count(*)=1 FROM ops_commands WHERE action='CASH_REVERSE')
	   AND NOT EXISTS(SELECT FROM ledger_accounts WHERE entity_id='issuer' AND balance<>0)`)
}

func TestPaymentProofRoleExclusive(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	first, v := d.inbound(t, "CAPITAL_IN", "original", "1")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	posted := d.submit(t, d.confirmed(t, first), "")
	journalID := posted.Current.JournalID
	apply(ctx, d.a, paymentApproval(journalID, v.Legs[0].Leg.Proof)).check(t, postgres.ErrConflict, false)
	_, other := d.inbound(t, "CAPITAL_IN", "unrelated", "2")
	correction := paymentApproval(journalID, other.Legs[0].Leg.Proof)
	// Both transactions initially see an unclaimed alias. The unique role row
	// arbitrates while the first writer is still uncommitted.
	_, waiter := d.contend(t, correction, paymentTrust(other), false)
	waiter.check(t, postgres.ErrConflict, false)
	apply(ctx, d.b, correction).check(t, nil, true)
	apply(ctx, d.a, paymentTrust(other)).check(t, postgres.ErrConflict, false)
	expect(t, d.a, "(SELECT count(*) FROM ops_movement_proof_roles)=2 AND NOT EXISTS(SELECT FROM ops_pending_payments)")
}

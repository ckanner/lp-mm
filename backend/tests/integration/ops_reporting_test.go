//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	b "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

type financeConsole func(ops.Request) (any, error)

func financeLogin(t *testing.T, d *database, role id.Role) financeConsole {
	t.Helper()
	p := consoleAdmin()
	p.Grants = append(p.Grants, "OPS_CONTEXT", "REGISTRY_READ", "BALANCE_READ", "BALANCE_EXPORT", "JOURNAL_READ", b.EnterBank, b.Verify)
	p.Role = role
	if role != id.Operator {
		p.Principal = "reader"
		p.Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "JOURNAL_READ", "BALANCE_READ", "RECON_READ"}
		p.TradingLead = false
	}
	actor := consoleSubject(t, d, p, true)
	ticket := actor.login(t)
	store := postgres.New(d.a)
	return func(req ops.Request) (any, error) {
		r := actor.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, actor.Rules, ticket, req)
	}
}
func (c financeConsole) get(t *testing.T, q ops.Query) any {
	t.Helper()
	v, e := c(ops.Request{Query: q})
	requireOK(t, e)
	return v
}
func (c financeConsole) write(t *testing.T, x ops.Command) any {
	t.Helper()
	v, e := c(ops.Request{Command: x})
	requireOK(t, e)
	return v
}
func (c financeConsole) reject(t *testing.T, x ops.Command) {
	t.Helper()
	if data, e := c(ops.Request{Command: x}); e == nil || data != nil {
		t.Fatal("unauthorized or stale write returned a result")
	}
}

func TestFinanceConsoleExport(t *testing.T) {
	d, s, _, down := bookSchema(t)
	extendSchema(t, d, "00011_identity")
	opsTrade(t, d)
	opsCashAccounts(t, d)
	j := opsRegister(t, d, s, opsVerified("fund", "USDT", "1751.75", "RECEIPT"))
	run := financeLogin(t, d, id.Operator)
	reader := financeLogin(t, d, id.OpsReader)
	page := reader.get(t, ops.Query{Resource: "journals", ReferenceType: "JOURNAL", Reference: j.ID, Limit: 200}).(bk.JournalPage)
	if len(page.Items) != 1 || page.Items[0].ID != j.ID || page.Items[0].Reversible {
		t.Fatal(page)
	}
	detail := run.get(t, ops.Query{Resource: "journal", ID: j.ID}).(bk.Journal)
	if !detail.Reversible || len(detail.Entries) != 2 || detail.ReversedBy != "" {
		t.Fatal(detail)
	}
	q := ops.Query{Resource: "balances", Tab: "balances", Currency: "USDT", Limit: 1}
	read := reader.get(t, q).(bk.BalancePage)
	x := ops.BalanceExport{OperationID: "export-first", Tab: q.Tab, Currency: q.Currency, Snapshot: read.Snapshot}
	reader.reject(t, x)
	run.reject(t, x)
	account := run.get(t, q).(bk.BalancePage)
	if account.NextCursor == "" {
		t.Fatal("no next page")
	}
	x.Snapshot = account.Snapshot
	first := run.write(t, x).(ops.ExportReceipt)
	file := first.Download
	if file == nil || file.Rows < 2 || bytes.Count(file.Data, []byte("\r\n")) != file.Rows+1 || !bytes.Contains(file.Data, []byte("'USDT")) || bytes.Contains(file.Data, []byte("'BTC")) {
		t.Fatal("wrong selection")
	}
	h := sha256.Sum256(file.Data)
	digest := hex.EncodeToString(h[:])
	a := first.Receipt.Audit
	if file.SHA256 != digest || a.NewValue != digest || a.ResourceID != q.Tab || a.Kind != "BALANCE_EXPORT" || a.Actor != "finance" || a.Version != "1" || len(a.OldValue) != 64 {
		t.Fatal(a)
	}
	if retry := run.write(t, x).(ops.ExportReceipt); retry.Download != nil || *retry.Receipt.Audit != *a {
		t.Fatal("a retry delivered another file")
	}
	rc := run.get(t, ops.Query{Resource: "operations", ID: x.OperationID}).(ops.Receipt)
	if *rc.Audit != *a || rc.Current != nil {
		t.Fatal("stored file or changed receipt")
	}
	x.Currency = "BTC"
	run.reject(t, x)
	x.Currency = q.Currency
	x.OperationID = "export-stale"
	opsRegister(t, d, s, opsVerified("second", "USDT", "1", "RECEIPT"))
	run.reject(t, x)
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_commands WHERE action='BALANCE_EXPORT')
 AND (SELECT count(*)=1 FROM ops_book_exports)
 AND (SELECT row_count=$1 AND file_digest=$2 AND filters->>'tab'='balances' AND filters->>'currency'='USDT'
 AND filters->>'snapshot'=$3 FROM ops_book_exports)
 AND NOT EXISTS(SELECT FROM ops_receipts WHERE receipt ? 'download' OR receipt ? 'data')`, int64(file.Rows), digest, account.Snapshot)
	if _, e := d.a.Exec(t.Context(), `UPDATE ops_book_exports SET row_count=0`); e == nil {
		t.Fatal("audit is mutable")
	}
	code(t, d.migrate(t.Context(), down), "LP007")
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_book_exports)`)
}

func TestFinanceConsoleRecon(t *testing.T) {
	d, _ := boardSchema(t)
	extendSchema(t, d, "00011_identity")
	boardBind(t, d)
	boardScope(t, d, false)
	r := boardCapture(t, d, "finance")
	initial := boardGet(t, d, boardOperator(), r, "")
	run := financeLogin(t, d, id.Operator)
	reader := financeLogin(t, d, id.OpsReader)
	q := ops.Query{Resource: "recon-board", ID: initial.Batch}
	p := reader.get(t, q).(b.Page)
	l, ok := p.Bank("cash", "USD")
	if !ok || l.Version != "0" || l.Severity != b.Yellow {
		t.Fatal(l)
	}
	entry := boardEntry(p, l, "observation", "20")
	reader.reject(t, entry)
	first := run.write(t, entry).(ops.Receipt)
	if a := first.Audit; a.Kind != b.EnterBank || a.Currency != "USD" || a.Version != "1" || a.NewValue != "20" || a.ResourceID != l.ID {
		t.Fatal(a)
	}
	if second := run.write(t, entry).(ops.Receipt); *first.Audit != *second.Audit {
		t.Fatal(second)
	}
	entry.OperationID = "stale"
	run.reject(t, entry)
	p = run.get(t, q).(b.Page)
	l, ok = p.Bank("cash", "USD")
	if !ok || l.Severity != b.Red || l.Observed != "20" || l.Verification != nil {
		t.Fatal(l)
	}
	x := b.Verification{OperationID: "verify-one", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Proof: "correction-bank-close", Reason: "independent statement"}
	reader.reject(t, x)
	run.reject(t, x)
	correction := b.Correction{Entity: p.Entity, Verifier: "control", Proof: x.Proof, Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
	apply(t.Context(), d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, correction)
	}).check(t, nil, false)
	registered := run.write(t, x).(ops.Receipt)
	if a := registered.Audit; a.Kind != b.Verify || a.NewValue != "VERIFIED" || a.ResourceID != l.ID {
		t.Fatal(a)
	}
	actual := run.get(t, ops.Query{Resource: "operations", ID: x.OperationID}).(ops.Receipt)
	if *actual.Audit != *registered.Audit {
		t.Fatal("verification replay")
	}
	if after, ok := reader.get(t, q).(b.Page).Bank("cash", "USD"); !ok || after.Verification == nil || after.Severity != b.Red || after.Observed != l.Observed || after.Expected != l.Expected {
		t.Fatal(after)
	}
	expect(t, d.a, `(SELECT count(*)=2 FROM ops_commands WHERE action IN ('RECON_BANK','RECON_VERIFY')) AND NOT EXISTS(SELECT FROM journals)`)
}

//go:build integration

package integration

import (
	"crypto/rand"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	b "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestFinanceConsoleConcurrentExport(t *testing.T) {
	d, _, _, _ := bookSchema(t)
	extendSchema(t, d, "00011_identity")
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	opsCashAccounts(t, d)
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "OPS_CONTEXT", "BALANCE_READ", "BALANCE_EXPORT")
	actor := consoleSubject(t, d, profile, true)
	ticket := actor.login(t)
	call := func(store *postgres.Store, req ops.Request) (any, error) {
		r := actor.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, actor.Rules, ticket, req)
	}
	data, err := call(postgres.New(d.a), ops.Request{Query: ops.Query{Resource: "balances", Tab: "balances", BookCategory: "BANK", Limit: 1}})
	requireOK(t, err)
	page := data.(bk.BalancePage)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatal("missing next page")
	}
	export := ops.BalanceExport{OperationID: "export-cut", Tab: page.Tab, Category: "BANK", Snapshot: page.Snapshot}
	type response struct {
		value any
		err   error
	}
	ready, done := make(chan struct{}), make(chan response, 2)
	for _, store := range []*postgres.Store{postgres.New(d.a), postgres.New(d.b)} {
		go func() {
			<-ready
			v, e := call(store, ops.Request{Command: export})
			done <- response{v, e}
		}()
	}
	close(ready)
	first, second := <-done, <-done
	requireOK(t, first.err)
	requireOK(t, second.err)
	x, y := first.value.(ops.ExportReceipt), second.value.(ops.ExportReceipt)
	if x.Download == nil {
		x, y = y, x
	}
	if x.Download == nil || x.Download.Rows != 3 || y.Download != nil || *x.Receipt.Audit != *y.Receipt.Audit || x.Download.SHA256 != y.Receipt.Audit.NewValue {
		t.Fatal("concurrent requests must share a receipt and deliver exactly one complete file")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_book_exports)
    AND (SELECT count(*)=1 FROM ops_receipts) AND (SELECT count(*)=1 FROM ops_commands)`)
}

func TestFinanceConsoleReversedVerification(t *testing.T) {
	d, _ := boardSchema(t)
	ctx := t.Context()
	for _, m := range []string{"00011_identity", "00028_recipients", "00029_ops_movements", "00032_ops_ledger"} {
		extendSchema(t, d, m)
	}
	boardBind(t, d)
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("2000"))).check(t, nil, false)
	r := boardCapture(t, d, "closing")
	original := boardGet(t, d, boardOperator(), r, "")
	run := financeLogin(t, d, id.Operator)
	q := ops.Query{Resource: "recon-board", ID: original.Batch, Asset: "USD"}
	row := func() b.Line {
		line, ok := run.get(t, q).(b.Page).Bank("cash", "USD")
		if !ok {
			t.Fatal("missing bank observation")
		}
		return line
	}
	run.write(t, boardEntry(original, row(), "bank-close", "2"))
	j := opsRegister(t, d, boardOperator(), opsVerified("regular", "USD", "2", "RECEIPT"))
	line := row()
	v := b.Verification{OperationID: "verify-source", Batch: original.Batch, FindingID: line.ID, ExpectedVersion: line.Version, Proof: j.Proof, JournalID: j.ID, Reason: "independent registration"}
	first := run.write(t, v).(ops.Receipt)
	if x := row(); x.Verification == nil || x.Verification.JournalID != j.ID {
		t.Fatal("missing verification")
	}
	apply(ctx, d.a, opsCorrection(j.ID, "withdrawal")).check(t, nil, false)
	opsDo(t, d, boardOperator(), ops.Reversal{OperationID: "undo", JournalID: j.ID, Proof: "withdrawal", ExpectedVersion: "1", Reason: "source withdrawn"}, "")
	for i := range 2 {
		// Replaying an old receipt cannot reinstate its revoked evidence.
		if i == 1 {
			if receipt := run.write(t, v).(ops.Receipt); *first.Audit != *receipt.Audit {
				t.Fatal("lost original receipt")
			}
		}
		page := run.get(t, q).(b.Page)
		if x, ok := page.Bank("cash", "USD"); !ok || x.Verification != nil || x.Severity != b.Red || x.Version != line.Version || x.Observed != "2" || page.Checks[8].Unexplained != "1" {
			t.Fatal("reversed payment still explained a discrepancy")
		}
	}
	book := run.get(t, ops.Query{Resource: "journals", ReferenceType: "JOURNAL", Reference: j.ID}).(bk.JournalPage)
	if len(book.Items) != 2 || book.Items[1].Status != "REVERSED" || book.Items[0].Reverses != j.ID {
		t.Fatal("lost reversal linkage")
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM ops_recon_explanations) AND NOT EXISTS(SELECT FROM ops_live_recon_explanations)")
}

func TestFinanceConsoleBankRedaction(t *testing.T) {
	d, _ := boardSchema(t)
	extendSchema(t, d, "00011_identity")
	boardBind(t, d)
	r := boardCapture(t, d, "bank-privacy")
	page := boardGet(t, d, boardOperator(), r, "")
	run := financeLogin(t, d, id.Operator)
	line, ok := page.Bank("cash", "USD")
	if !ok {
		t.Fatal("missing bank")
	}
	entry := boardEntry(page, line, "signed", "2")
	bad := entry
	bad.Proof = regBank().Bank.Number
	run.reject(t, bad)
	bad = entry
	bad.Reason = "checked " + regBank().Bank.Number
	run.reject(t, bad)
	expect(t, d.a, `NOT EXISTS(SELECT FROM ops_recon_banks) AND NOT EXISTS(SELECT FROM ops_receipts)`)
	run.write(t, entry)
}

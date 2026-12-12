package postgres

import (
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	b "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
)

func TestFinanceAPI(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, Grants: []string{"OPS_CONTEXT", b.Read, b.EnterBank, "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}, Accounts: []id.Account{{ID: "ac", Name: "client"}}}
	_, frame := sampleBoard(t)
	frame.Report.Cut.Entity = r.Organization
	x := b.BankEntry{OperationID: "op", Batch: "B-3", Account: "main", Asset: "USD", Day: "2026-02-01", AsOf: "2026-02-01T05:01:00.000000Z", ExpectedVersion: "1", Amount: "0", Proof: "snapshot-2", Reason: "corrected"}
	tk := authn.Issue()
	call := func(store *Store) error {
		data, e := store.RunOperations(t.Context(), r, authPolicy, tk, ops.Request{Command: x})
		if e == nil {
			a := data.(ops.Receipt).Audit
			if a == nil || a.Kind != b.EnterBank || a.ResourceID != "K-3-17" || a.Version != "2" || a.Currency != "USD" || a.Actor != "admin" || a.NewValue != "0" || a.OldValue != "15" {
				t.Fatal(a)
			}
		}
		return e
	}
	steps := []sqlStep{sessionSQL("LockSession", profile, 320000), clockSQL, limitSQL, countOf("SlideSession", 1), auditSQL, sessionSQL("ReadSession", profile, 320000), clockSQL, opClaim(),
		rowOf("LockReconBoard", int64(4)), rowOf("ReadReconBoard", asJSON(frame)), rowOf("SaveBankObservation", int64(2)), opSave(), clockSQL, auditSQL}
	runAccess(t, steps, call, nil, 2)
}

func TestFinanceScope(t *testing.T) {
	s, frame := sampleBoard(t)
	write := func(x ops.Command) transactionCase {
		return func(f *Facts) error { _, e := f.writeFinance(t.Context(), s, x); return e }
	}
	q := ops.Query{Resource: "recon-board", ID: "B-3"}
	opFail(t, nil, opRead(t, s, q), "FORBIDDEN")
	opFail(t, nil, write(b.Verification{}), "FORBIDDEN")
	s.Grants = append(s.Grants, "OPS_CONTEXT", "BALANCE_READ", "BALANCE_EXPORT")
	opSuccess(t, []sqlStep{rowOf("ReadReconBoard", asJSON(frame))}, opRead(t, s, q))
	opFail(t, nil, write(b.BankEntry{}), "INVALID_CONFIG")
	v := b.Verification{OperationID: "verify", Batch: "B-3", FindingID: "K-3-17", ExpectedVersion: "2", Proof: "controller-1", Reason: "accepted"}
	opFail(t, []sqlStep{opClaim(), rowOf("LockReconBoard", int64(4)), rowOf("ReadReconBoard", asJSON(frame))}, write(v), "VERSION_CONFLICT")
	for grant, x := range map[string]ops.Command{b.EnterBank: b.BankEntry{}, b.Verify: v, "BALANCE_EXPORT": ops.BalanceExport{}} {
		a, e := (ops.Request{Command: x}).Access()
		if e != nil || a.Action != id.Configure || a.Resource != grant {
			t.Fatal(grant, a, e)
		}
		step := func(rev int64) []sqlStep {
			return []sqlStep{rowOf("ReadOperation", grant, "abc", rev, "", "", "", true, asJSON(ops.Receipt{OperationID: "cmd", Audit: &ops.Audit{Actor: s.Actor}}), false)}
		}
		read := opRead(t, s, ops.Query{Resource: "operations", ID: "cmd"})
		opSuccess(t, step(s.Revision), read)
		opFail(t, step(s.Revision-1), read, "FORBIDDEN")
		restricted := s
		restricted.AllAccounts = false
		opFail(t, step(s.Revision), opRead(t, restricted, ops.Query{Resource: "operations", ID: "cmd"}), "FORBIDDEN")
	}
}

func TestFinanceWholePages(t *testing.T) {
	s := booksAdmin()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	posts := testPosts()
	rows := func() []sqlStep { return []sqlStep{rowOf("BookJournals", asJSON(posts))} }
	q := ops.Query{Resource: "journals"}
	opSuccess(t, rows(), opRead(t, s, ops.Query{Resource: "journal", ID: "J-CASH-2"}))
	for i := range posts.Items {
		posts.Items[i].LinkCount = 1
		posts.Items[i].Links = []books.Link{{Type: "OPERATION", Reference: strings.Repeat("a", 30000)}}
	}
	var cursor string
	next := func(f *Facts) error {
		v, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			page := v.(books.JournalPage)
			if len(page.Items) != 1 || page.Items[0].ID != "J-CASH-2" || page.NextCursor == "" || len(asJSON(page)) >= 65536 {
				t.Fatal("journal page split")
			}
			cursor = page.NextCursor
		}
		return e
	}
	opSuccess(t, rows(), next)
	q.Cursor = cursor
	posts.Items = posts.Items[1:]
	opSuccess(t, rows(), opRead(t, s, q))
	posts.Items[0].Links[0].Reference += posts.Items[0].Links[0].Reference
	q.Cursor = ""
	opFail(t, rows(), opRead(t, s, q), "REPORT_TOO_LARGE")
	view := books.View{AtUS: orderUS, Zone: "UTC", Rows: []books.Balance{{Kind: "ACCOUNT", LedgerKey: "test", Category: "BANK", Currency: "USD", Amount: "10", Venue: strings.Repeat("v", 65536)}}}
	opFail(t, []sqlStep{rowOf("BookBalances", asJSON(view))}, opRead(t, s, ops.Query{Resource: "balances", Tab: "balances"}), "REPORT_TOO_LARGE")
}

func TestExportReceipt(t *testing.T) {
	s := booksAdmin()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	ctx := t.Context()
	v := books.View{AtUS: orderUS, Zone: "UTC", Rows: []books.Balance{{Kind: "ACCOUNT", LedgerKey: "bank", Category: "BANK", Currency: "USD", Amount: "10"}}}
	row := func() sqlStep { return rowOf("BookBalances", asJSON(v)) }
	x := ops.BalanceExport{OperationID: "export", Tab: "balances"}
	load := func(f *Facts) error {
		d, e := f.ReadOperations(ctx, s, ops.Query{Resource: "balances", Tab: x.Tab})
		if e == nil {
			x.Snapshot = d.(books.BalancePage).Snapshot
		}
		return e
	}
	var result ops.ExportReceipt
	export := func(f *Facts) error {
		d, e := f.writeFinance(ctx, s, x)
		if e == nil {
			result = d.(ops.ExportReceipt)
		} else if d != nil && d.(ops.ExportReceipt).Download != nil {
			t.Fatal("released failed export")
		}
		return e
	}
	opFail(t, []sqlStep{opClaim()}, export, "INVALID_CONFIG")
	opSuccess(t, []sqlStep{row()}, load)
	opSuccess(t, []sqlStep{opClaim(), row(), countOf("RecordBookExport", 1), opSave()}, export)
	if result.Download == nil || result.Download.Rows != 1 || result.Download.SHA256 != result.Receipt.Audit.NewValue || result.Receipt.OperationID != "export" || result.Receipt.Audit.ResourceID != "balances" || !strings.Contains(string(result.Download.Data), "'bank") {
		t.Fatal(result)
	}
	runSQL(t, []sqlStep{opClaim(), row(), sqlError("RecordBookExport", pgx.ErrTxClosed)}, export, pgx.ErrTxClosed)
	v.Rows[0].Venue = strings.Repeat("x", 1<<15)
	for len(v.Rows) < 260 {
		v.Rows = append(v.Rows, v.Rows[0])
	}
	opSuccess(t, []sqlStep{row()}, load)
	opFail(t, []sqlStep{opClaim(), row()}, export, "EXPORT_TOO_LARGE")
}

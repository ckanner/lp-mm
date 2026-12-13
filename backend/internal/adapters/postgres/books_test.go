package postgres

import (
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/jackc/pgx/v5"
)

func booksAdmin() ops.Operator {
	s := opAdmin()
	s.Grants = append(s.Grants, "JOURNAL_READ", "BALANCE_READ", "BALANCE_EXPORT", "REGISTRY_READ")
	return s
}
func testPosts() bookBatch {
	a := books.Posting{ID: 2, AtUS: orderUS, Kind: "RECEIPT", Cash: true, LineCount: 2, Links: []books.Link{},
		Entries: []books.Entry{{LedgerKey: "bank", Category: "BANK", Currency: "USD", Side: "D", Amount: "100"}, {LedgerKey: "client", Category: "CLIENT", Currency: "USD", Side: "C", Amount: "-100"}}}
	b := a
	b.ID = 1
	return bookBatch{AtUS: orderUS + 12, Zone: "UTC", Watermark: 2, Items: []books.Posting{a, b}}
}
func TestBooksFilterScope(t *testing.T) {
	s := booksAdmin()
	for _, q := range []books.JournalQuery{
		{Kind: "CLIENT_TRADE", Party: "customer", LedgerKey: "client/C", Currency: "USD", Limit: 200, From: "2026-12-03T00:00:00.000Z", Until: "2026-12-04T00:00:00.000Z"},
		{ReferenceType: "JOURNAL", Reference: "J-1"}, {ReferenceType: "JOURNAL", Reference: "J-CASH-10"},
		{ReferenceType: "ORDER", Reference: "O1"}, {ReferenceType: "HEDGE", Reference: "H-11"},
		{ReferenceType: "CLIENT_ORDER", Party: "client", Reference: "a"}, {ReferenceType: "OPERATION", Reference: "op1"},
	} {
		p, ok := bookArgs(s, q, "")
		if !ok || p.Org != s.Entity || p.Kind != q.Kind || p.Party != q.Party || p.Account != q.LedgerKey || p.Currency != q.Currency ||
			p.Ref != q.Reference || p.RefType != q.ReferenceType || q.Limit > 0 && (p.MaxRows != 201 || p.FromUs >= p.UntilUs) {
			t.Fatal(q, p)
		}
	}
	for _, q := range []books.JournalQuery{
		{Reference: "abc"}, {ReferenceType: "CLIENT_ORDER", Reference: "abc"}, {ReferenceType: "JOURNAL", Reference: "J-001"},
		{ReferenceType: "ORDER", Reference: "O-1"}, {ReferenceType: "HEDGE", Reference: "H-0"}, {ReferenceType: "QUOTE", Reference: "Q1"},
		{Party: "client space"}, {Currency: "bad"}, {Limit: -1}, {Limit: 201}, {LedgerKey: "account?"}, {Kind: "trade"},
		{From: "2026-01-01"}, {Until: "2026-12-03T01:00:00.000+01:00"}, {From: "2026-01-01T00:00:00.000Z", Until: "2026-01-01T00:00:00.000Z"},
		{Cursor: "invalid"}, {Cursor: "0.1.2.3"}, {Cursor: "4.999999999999999999.2.3"},
	} {
		opFail(t, nil, func(f *Facts) error { _, e := f.ReadJournals(t.Context(), s, q); return e }, "INVALID_CONFIG")
	}
	for _, q := range []books.BalanceQuery{
		{}, {Tab: "fees", Party: "client"}, {Tab: "balances", Category: "OTHER"}, {Tab: "balances", Limit: 201},
		{Tab: "settlement", Party: "client", Venue: "venue"}, {Tab: "settlement", Venue: "?bad"},
		{Tab: "fees", Snapshot: "extra"}, {Tab: "fees", Cursor: "bad"}, {Tab: "fees", Cursor: "a.b.2.bad"},
	} {
		opFail(t, nil, func(f *Facts) error { _, e := f.ReadBalances(t.Context(), s, q); return e }, "INVALID_CONFIG")
	}
	for _, q := range []books.BalanceQuery{{Tab: "balances"}, {Tab: "fees", Snapshot: "1.bad"}, {Tab: "settlement", Snapshot: "1.hash", Limit: 10}} {
		opFail(t, nil, func(f *Facts) error { _, e := f.ExportBalances(t.Context(), s, q); return e }, "INVALID_CONFIG")
	}
	for _, id := range []string{"", "J-x", "J-0", "J-CASH-01"} {
		opFail(t, nil, func(f *Facts) error { _, e := f.ReadJournal(t.Context(), s, id); return e }, "INVALID_CONFIG")
	}
	for _, mutate := range []func(*ops.Operator){
		func(s *ops.Operator) { s.AllAccounts = false }, func(s *ops.Operator) { s.AllParties = false },
		func(s *ops.Operator) { s.Grants = nil }, func(s *ops.Operator) { s.Role = "customer" }, func(s *ops.Operator) { s.Revision = 0 },
	} {
		invalid := s
		mutate(&invalid)
		opFail(t, nil, func(f *Facts) error { _, e := f.ReadJournal(t.Context(), invalid, "J-1"); return e }, "FORBIDDEN")
		opFail(t, nil, func(f *Facts) error {
			_, e := f.ReadBalances(t.Context(), invalid, books.BalanceQuery{Tab: "fees"})
			return e
		}, "FORBIDDEN")
	}
	for _, grant := range []string{"BALANCE_READ", "BALANCE_EXPORT"} {
		reader := s
		reader.Grants = []string{grant}
		opFail(t, nil, func(f *Facts) error {
			_, e := f.ExportBalances(t.Context(), reader, books.BalanceQuery{Tab: "fees"})
			return e
		}, "FORBIDDEN")
	}
}
func TestBookPaging(t *testing.T) {
	ctx := t.Context()
	s := booksAdmin()
	read := func(q books.JournalQuery, dest *books.JournalPage) transactionCase {
		return func(f *Facts) error {
			x, e := f.ReadJournals(ctx, s, q)
			if e == nil {
				*dest = x
			}
			return e
		}
	}
	detail := func(f *Facts) error {
		x, e := f.ReadJournal(ctx, s, "J-CASH-2")
		if e == nil && (x.ID != "J-CASH-2" || !x.Reversible || x.Entries[1].Amount != "-100") {
			t.Fatal(x)
		}
		return e
	}
	rows := func(b bookBatch) []sqlStep { return []sqlStep{rowOf("BookJournals", asJSON(b))} }
	b := testPosts()
	var first, second books.JournalPage
	q := books.JournalQuery{Limit: 1}
	opSuccess(t, rows(b), read(q, &first))
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatal(first)
	}
	// FX links and replacement postings can both widen the result without
	// changing its watermark. Neither generation of old cursor may continue.
	prev := b.Items[0]
	legacy := q
	legacy.Cursor = strings.Join([]string{opNumber(b.AtUS), opNumber(prev.AtUS), opNumber(prev.ID),
		bookDigest(s, q, b.Zone, b.Watermark, b.AtUS, prev.AtUS, prev.ID)}, ".")
	fx := q
	fx.Cursor = strings.Join([]string{opNumber(b.AtUS), opNumber(prev.AtUS), opNumber(prev.ID),
		bookDigest(s, "journals-fx-v2", q, b.Zone, b.Watermark, b.AtUS, prev.AtUS, prev.ID)}, ".")
	q.Cursor = first.NextCursor
	b.Items = b.Items[1:]
	b.AtUS += 10000
	opFail(t, rows(b), read(legacy, &second), "VERSION_CONFLICT")
	opFail(t, rows(b), read(fx, &second), "VERSION_CONFLICT")
	opSuccess(t, rows(b), read(q, &second))
	if len(second.Items) != 1 || second.Items[0].ID != "J-CASH-1" || second.NextCursor != "" || second.AsOf != first.AsOf {
		t.Fatal(second)
	}
	b.Watermark++
	opFail(t, rows(b), read(q, &second), "VERSION_CONFLICT")
	b = testPosts()
	b.Items = b.Items[:1]
	opSuccess(t, rows(b), detail)
	b.Items = []books.Posting{}
	opFail(t, rows(b), detail, "NOT_FOUND")
	opFail(t, []sqlStep{sqlError("BookJournals", pgx.ErrNoRows)}, detail, "NOT_FOUND")
	for _, bad := range []bookBatch{{}, {Zone: "bad/unknown", AtUS: 1, Items: []books.Posting{}}, {Zone: "UTC", AtUS: 1, Items: []books.Posting{{}}}} {
		runSQL(t, rows(bad), detail, ErrInvalid)
	}
}
func TestBooksScopedExport(t *testing.T) {
	ctx := t.Context()
	s := booksAdmin()
	s.Role = "ops-reader"
	q := books.BalanceQuery{Tab: "balances", Limit: 1}
	v := books.View{AtUS: orderUS, Zone: "UTC", Rows: []books.Balance{
		{Kind: "ACCOUNT", LedgerKey: "a", Category: "BANK", Currency: "USD", Amount: "10"},
		{Kind: "ACCOUNT", LedgerKey: "b", Category: "BANK", Currency: "USD", Amount: "20"},
	}}
	rows := func() []sqlStep { return []sqlStep{rowOf("BookBalances", asJSON(v))} }
	var page books.BalancePage
	read := func(f *Facts) error {
		x, e := f.ReadBalances(ctx, s, q)
		if e == nil {
			page = x
		}
		return e
	}
	opSuccess(t, rows(), read)
	if len(page.Items) != 1 || page.NextCursor == "" || page.Items[0].LedgerKey != "a" {
		t.Fatal(page)
	}
	first := page
	q.Cursor = page.NextCursor
	v.AtUS += 10000
	opSuccess(t, rows(), read)
	if page.Items[0].LedgerKey != "b" || page.AsOf != first.AsOf || page.Snapshot != first.Snapshot {
		t.Fatal(page)
	}
	q.Limit = 2
	opFail(t, nil, read, "INVALID_CONFIG")
	q = books.BalanceQuery{Tab: "balances", Snapshot: page.Snapshot}
	export := func(f *Facts) error {
		x, e := f.ExportBalances(ctx, s, q)
		if e == nil && (x.Rows != 2 || !strings.Contains(string(x.Data), "'20")) {
			t.Fatal(x)
		}
		if e != nil && x.Data != nil {
			t.Fatal("partial rows leaked")
		}
		return e
	}
	opFail(t, nil, export, "FORBIDDEN")
	s.Role = "operator"
	opFail(t, rows(), export, "VERSION_CONFLICT")
	q.Snapshot = ""
	opSuccess(t, rows(), read)
	q.Snapshot = page.Snapshot
	opSuccess(t, rows(), export)
	s.Revision++
	opFail(t, rows(), export, "VERSION_CONFLICT")
	s.Revision--
	q.Category = "BANK"
	opFail(t, rows(), export, "VERSION_CONFLICT")
	q.Category = ""
	v.Rows[1].Amount = "19"
	opFail(t, rows(), export, "VERSION_CONFLICT")
	opFail(t, []sqlStep{sqlError("BookBalances", pgx.ErrNoRows)}, export, "NOT_FOUND")
	runSQL(t, []sqlStep{rowOf("BookBalances", []byte("{"))}, export, ErrInvalid)
	v.Zone = "Local"
	runSQL(t, rows(), export, ErrInvalid)
}

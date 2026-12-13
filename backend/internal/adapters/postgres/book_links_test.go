package postgres

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestBookLinkCursor(t *testing.T) {
	s := booksAdmin()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	rows := func(b bookBatch) []sqlStep { return []sqlStep{rowOf("BookJournals", asJSON(b))} }
	batch := func(start, count int, total int64) bookBatch {
		b := testPosts()
		b.Items = b.Items[:1]
		b.Items[0].LinkCount = total
		for i := 0; i < count; i++ {
			b.Items[0].Links = append(b.Items[0].Links, books.Link{Type: "ORDER", Reference: "O" + strconv.Itoa(100+start+i), Party: "client"})
		}
		return b
	}
	query := func(cursor string) ops.Query { return ops.Query{Resource: "journal", ID: "J-CASH-2", Cursor: cursor} }
	read := func(b bookBatch, cursor string) books.Journal {
		t.Helper()
		var got books.Journal
		opSuccess(t, rows(b), func(f *Facts) error {
			out, e := f.ReadOperations(t.Context(), s, query(cursor))
			if e == nil {
				got = out.(books.Journal)
			}
			return e
		})
		return got
	}
	old := read(batch(0, 50, 50), "")
	if old.LinkCount != 0 || old.NextLinkCursor != "" || len(old.Links) != 50 || strings.Contains(string(asJSON(old)), "linkCount") {
		t.Fatal("small journal no longer compatible")
	}
	first := read(batch(0, 50, 101), "")
	if first.LinkCount != 101 || !strings.HasPrefix(first.NextLinkCursor, "L.50.") || len(first.NextLinkCursor) != 69 {
		t.Fatal("missing first continuation")
	}
	token := first.NextLinkCursor
	b := batch(50, 50, 101)
	legacy := "L.50." + bookDigest(s, "journal-links-v1", first.ID, first.Version, first.Reversible,
		first.BlockedReason, b.Zone, b.Watermark, int64(101), int64(50))
	opFail(t, rows(b), opRead(t, s, query(legacy)), "VERSION_CONFLICT")
	second := read(batch(50, 50, 101), token)
	if second.LinkCount != 101 || !strings.HasPrefix(second.NextLinkCursor, "L.100.") || !slices.Equal(first.Entries, second.Entries) {
		t.Fatal("lost continuation before last link")
	}
	last := read(batch(100, 1, 101), second.NextLinkCursor)
	if last.LinkCount != 101 || last.NextLinkCursor != "" || len(last.Links) != 1 || last.Links[0].Reference != "O200" || !slices.Equal(first.Entries, last.Entries) {
		t.Fatal("lost last link")
	}
	for _, cursor := range []string{"1.2.3.4", "L.0." + token[5:], "L.050." + token[5:], "L.49." + token[5:], "L.2147483650." + token[5:], token + "a", token[:68], strings.ToUpper(token)} {
		opFail(t, nil, opRead(t, s, query(cursor)), "INVALID_CONFIG")
	}
	opFail(t, nil, opRead(t, s, ops.Query{Resource: "journals", Cursor: token}), "INVALID_CONFIG")
	for _, bad := range []bookBatch{batch(0, 1, 51), batch(0, 0, -1), batch(0, 50, math.MaxInt32+1)} {
		runSQL(t, rows(bad), opRead(t, s, query("")), ErrInvalid)
	}
	for _, change := range []func(*ops.Operator, *bookBatch){
		func(s *ops.Operator, _ *bookBatch) { s.Actor = "other" },
		func(s *ops.Operator, _ *bookBatch) { s.Entity = "elsewhere" },
		func(s *ops.Operator, _ *bookBatch) { s.Revision++ },
		func(_ *ops.Operator, b *bookBatch) { b.Items[0].ID++ },
		func(_ *ops.Operator, b *bookBatch) { b.Items[0].Allocated = true },
		func(_ *ops.Operator, b *bookBatch) { b.Items[0].LinkCount++ },
		func(_ *ops.Operator, b *bookBatch) { b.Zone = "Asia/Tokyo" },
		func(_ *ops.Operator, b *bookBatch) { b.Watermark++ },
	} {
		who, b := s, batch(50, 50, 101)
		change(&who, &b)
		opFail(t, rows(b), opRead(t, who, query(token)), "VERSION_CONFLICT")
	}
	for _, changed := range []string{"L.50." + strings.Repeat("a", 64), "L.100." + token[5:], "L.150." + token[5:]} {
		opFail(t, rows(batch(50, 50, 101)), opRead(t, s, query(changed)), "VERSION_CONFLICT")
	}
	for _, revoke := range []func(*ops.Operator){
		func(s *ops.Operator) { s.Grants = []string{"JOURNAL_READ"} },
		func(s *ops.Operator) { s.Grants = []string{"OPS_CONTEXT"} },
		func(s *ops.Operator) { s.AllParties = false },
		func(s *ops.Operator) { s.AllAccounts = false },
	} {
		who := s
		revoke(&who)
		opFail(t, nil, opRead(t, who, query(token)), "FORBIDDEN")
	}
}

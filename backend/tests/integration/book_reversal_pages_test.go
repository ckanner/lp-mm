//go:build integration

package integration

import (
	"slices"
	"testing"

	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// An authorized return on an upgraded receipt also reverses its historical
// allocations. The original/correction pointer must travel with every group,
// even though these two postings have no JOURNAL item in the link relation.
func TestBooksPagedReversal(t *testing.T) {
	d, s, source, prior := manyJournalLinks(t, 17)
	for _, name := range []string{"00030_policy_board", "00031_ops_recon", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	cmd := ops.Reversal{OperationID: "undo", JournalID: source.ID, ExpectedVersion: "1", Proof: "chargeback", Reason: "bank returned funds"}
	apply(t.Context(), d.a, opsCorrection(source.ID, cmd.Proof)).check(t, nil, false)
	r := opsDo(t, d, s, cmd, "")
	sameReceipt(t, r, opsDo(t, d, s, cmd, ""))
	opsGet(t, d, s, ops.Query{Resource: "journal", ID: source.ID, Cursor: prior.NextLinkCursor}, "VERSION_CONFLICT")
	correction := r.Journal.ID
	for _, x := range []struct {
		id, reverses, reversedBy, status string
		total                            int
	}{
		{source.ID, "", correction, "REVERSED", 53},
		{correction, source.ID, "", "POSTED", 54},
	} {
		first := bookItem(t, d, s, x.id, "")
		last := opsGet(t, d, s, ops.Query{Resource: "journal", ID: x.id, Cursor: first.NextLinkCursor}, "").(bk.Journal)
		if first.NextLinkCursor == "" || last.NextLinkCursor != "" || len(first.Links) != 50 ||
			len(last.Links) != x.total-50 || !slices.Equal(first.Entries, last.Entries) {
			t.Fatal("missing link page or mismatched posting", x.id)
		}
		for _, page := range []bk.Journal{first, last} {
			if page.ID != x.id || page.Status != x.status || page.Reverses != x.reverses || page.ReversedBy != x.reversedBy ||
				page.LinkCount != x.total || page.Reversible {
				t.Fatal("lost reversal pointer", x.id, page.Reverses, page.ReversedBy)
			}
		}
	}
	// 17 trades, 18 allocations, the collection and their 19 correcting entries.
	q := bk.JournalQuery{ReferenceType: "OPERATION", Reference: cmd.OperationID, Limit: 13}
	seen := map[string]bool{}
	for {
		page := bookList(t, d, s, q, "")
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatal("duplicate related journal", item.ID)
			}
			seen[item.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if len(seen) != 55 || !seen[source.ID] || !seen[correction] {
		t.Fatal("incomplete correction lineage", len(seen))
	}
	expect(t, d.a, `(SELECT count(*)=19 FROM journals WHERE reverses_journal_id IS NOT NULL)
 AND (SELECT count(*)=17 FROM settlement_status WHERE received=0 AND NOT released)`)
}

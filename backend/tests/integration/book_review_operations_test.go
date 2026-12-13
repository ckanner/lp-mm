//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// An operation explains only the trades it first posted. The hedge view
// still explains the whole order, including fills from other channels.
func newBookReview(t *testing.T) (*database, ops.Operator, hedge.Report, string) {
	t.Helper()
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "100")
	for _, entity := range []string{s.Entity, "neighbor"} {
		apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.PutBudget(ctx, postgres.BudgetEdit{Entity: entity, Actor: "treasury"}, dailyRule("100"))
		}).check(t, nil, false)
	}
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	r := hedgeReport(t, d, req)
	return d, s, r, externalID(t, d)
}

func TestBooksReviewOperations(t *testing.T) {
	t.Run("original", bookReviewHistory)
	t.Run("legacy", bookReviewLegacy)
	t.Run("archive", bookReviewArchive)
	t.Run("push", bookReviewPush)
	t.Run("same-number", bookReviewSameNumber)
	t.Run("large", bookReviewLarge)
}

func bookReviewHistory(t *testing.T) {
	d, s, r, id := newBookReview(t)
	ctx := t.Context()
	// A prior PUSH can have the same actor, reference and time as the
	// later manual report. They are different facts.
	r.Reference, r.Actor = "batch-source", s.Actor
	reported(t, d.a, r, hedge.Applied)
	var previous string
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||id FROM journals WHERE event_kind='VENUE_FILL'").Scan(&previous))
	fresh := r.Fills[0]
	fresh.Quantity, fresh.Fee = units(t, "0.02"), units(t, "0.002")
	for _, key := range []string{"trade-3", "trade-2"} {
		fresh.TradeID = key
		r.Fills = append(r.Fills, fresh)
	}
	r.Evidence.Filled = units(t, "0.12")
	submit := func(t *testing.T, action, proof string, report hedge.Report) ops.Receipt {
		t.Helper()
		apply(ctx, d.b, importExternal(id, "verifier", proof, report)).check(t, nil, false)
		read := opsGet(t, d, s, ops.Query{Resource: "review", ID: id}, "").(ops.ReviewCase)
		command := ops.Review{OperationID: action, ExternalID: id, ExpectedVersion: read.Revision, Proof: proof, Reason: "verified independently"}
		receipt := opsDo(t, d, s, command, "")
		sameReceipt(t, receipt, opsDo(t, d, s, command, ""))
		return receipt
	}
	batch := submit(t, "review-batch", r.Reference, r)
	if batch.Status != "APPLIED" {
		t.Fatal("expected two fresh fills", batch.Status)
	}
	q := bk.JournalQuery{ReferenceType: "OPERATION", Reference: batch.OperationID, Limit: 1}
	operation := bk.Link{Type: "OPERATION", Reference: q.Reference}
	var newest string
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||max(id) FROM journals WHERE event_kind='VENUE_FILL'").Scan(&newest))
	expect(t, d.a, "(SELECT count(*)=3 FROM venue_fills) AND (SELECT count(*)=3 FROM journals WHERE event_kind='VENUE_FILL')")
	t.Run("by-operation", func(t *testing.T) {
		first := bookList(t, d, s, q, "")
		if len(first.Items) != 1 || first.Items[0].ID != newest || first.NextCursor == "" {
			t.Fatalf("operation must find both new journal ids in descending pages, got %d rows, cursor=%t", len(first.Items), first.NextCursor != "")
		}
		next := q
		next.Cursor = first.NextCursor
		second := bookList(t, d, s, next, "")
		if len(second.Items) != 1 || second.NextCursor != "" || second.Items[0].ID == newest || second.Items[0].ID == previous || second.AsOf != first.AsOf {
			t.Fatal("mixed prior, duplicate or missing review journal")
		}
	})
	t.Run("by-journal", func(t *testing.T) {
		row := bookItem(t, d, s, newest, "")
		if !slices.Contains(row.Links, operation) || slices.Contains(bookItem(t, d, s, previous, "").Links, operation) {
			t.Fatal("missing or incorrectly attributed review operation in journal links")
		}
	})
	t.Run("scope", func(t *testing.T) {
		reader := s
		reader.Role, reader.Actor, reader.Grants, reader.TradingLead = "ops-reader", "book-reader", []string{"JOURNAL_READ"}, false
		page := bookList(t, d, reader, q, "")
		if len(page.Items) != 1 || !slices.Contains(page.Items[0].Links, operation) || page.NextCursor == "" {
			t.Fatal("authorized read-only trace missing")
		}
		cursor := q
		cursor.Cursor = page.NextCursor
		bookList(t, d, s, cursor, "VERSION_CONFLICT")
		opsGet(t, d, reader, ops.Query{Resource: "operations", ID: q.Reference}, "NOT_FOUND")
		for _, deny := range []func(*ops.Operator){
			func(o *ops.Operator) { o.AllAccounts = false }, func(o *ops.Operator) { o.AllParties = false },
			func(o *ops.Operator) { o.Role = "dealer" }, func(o *ops.Operator) { o.Grants = []string{"EXTERNAL_READ"} },
		} {
			partial := reader
			deny(&partial)
			bookList(t, d, partial, q, "FORBIDDEN")
			bookItem(t, d, partial, newest, "FORBIDDEN")
		}
		other := reader
		other.Entity = "neighbor"
		bookItem(t, d, other, newest, "NOT_FOUND")
		if len(bookList(t, d, other, q, "").Items) != 0 {
			t.Fatal("cross-entity operation trace")
		}
		for _, filter := range []bk.JournalQuery{{Kind: "OPENING"}, {Currency: "ETH"}, {LedgerKey: "capital"}, {Party: "client"}, {Until: page.Items[0].At}} {
			filter.ReferenceType, filter.Reference = q.ReferenceType, q.Reference
			if got := bookList(t, d, s, filter, ""); slices.ContainsFunc(got.Items, func(j bk.Journal) bool { return j.ID == newest }) {
				t.Fatal("operation bypassed a journal filter", filter)
			}
		}
	})
	t.Run("later", func(t *testing.T) {
		// Keep the original review across the payment migration. A later
		// review is a distinct command, even when it includes every trade.
		extendSchema(t, d, "00033_ops_payments")
		stale := q
		stale.Cursor = bookList(t, d, s, q, "").NextCursor
		fresh.TradeID = "trade-4"
		r.Fills = append(r.Fills, fresh)
		r.Evidence.Filled = units(t, "0.14")
		next := submit(t, "review-later", "next-source", r)
		if next.Status != "APPLIED" {
			t.Fatal(next.Status)
		}
		bookList(t, d, s, stale, "VERSION_CONFLICT")
		duplicate := submit(t, "review-unchanged", "no-change", r)
		conflict := r
		conflict.Fills = slices.Clone(r.Fills)
		conflict.Fills[0].Price = units(t, "99.99")
		mismatch := submit(t, "review-dispute", "conflict", conflict)
		r.Evidence.State = venue.Canceled
		closed := submit(t, "review-close", "terminal", r)
		if duplicate.Status != "DUPLICATE" || mismatch.Status != "EXECUTION_MISMATCH" || closed.Status != "APPLIED" {
			t.Fatal("wrong report outcomes", duplicate.Status, mismatch.Status, closed.Status)
		}
		for _, x := range []ops.Receipt{duplicate, mismatch, closed} {
			got := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: x.OperationID}, "")
			if len(got.Items) != 0 || got.NextCursor != "" {
				t.Fatal("no new fills, yet journals returned", x.OperationID)
			}
		}
		check := func(ref string, want int) []bk.Journal {
			page := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: ref}, "")
			if len(page.Items) != want || page.NextCursor != "" {
				t.Fatalf("wrong first-booking count for %s: %d", ref, len(page.Items))
			}
			for _, j := range page.Items {
				if j.Kind != "VENUE_FILL" || j.Reversible || !slices.Contains(j.Links, bk.Link{Type: "OPERATION", Reference: ref}) {
					t.Fatal("journal lost operation")
				}
			}
			return page.Items
		}
		second := check(next.OperationID, 1)[0]
		first := check(batch.OperationID, 2)
		if first[0].ID != newest || first[1].ID == previous || second.ID == newest {
			t.Fatal("wrong review boundary")
		}
		whole := bookList(t, d, s, bk.JournalQuery{ReferenceType: "HEDGE", Reference: id}, "")
		if len(whole.Items) != 4 || whole.NextCursor != "" {
			t.Fatal("whole-order trace broken")
		}
		expected := [][]string{{next.OperationID}, {batch.OperationID}, {batch.OperationID}, nil}
		for i, j := range whole.Items {
			var got []string
			for _, l := range j.Links {
				if l.Type == "OPERATION" {
					got = append(got, l.Reference)
				}
			}
			if !slices.Equal(got, expected[i]) {
				t.Fatalf("wrong attribution of fill %d: %v", i, got)
			}
		}
		expect(t, d.a, "(SELECT count(*)=4 FROM venue_fills) AND (SELECT count(*)=4 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=5 FROM ops_commands) AND (SELECT count(*)=6 FROM hedge_reports)")
	})
}

// Historical manual reports may lack a corresponding console command.
// Fake ambiguous and incomplete archived receipts in the isolated fixture
// only. A query may omit a link but must never invent one.
func historicalReview(t *testing.T, pair bool) (*database, ops.Operator, ops.ReviewCase) {
	t.Helper()
	d, s, r, id := newBookReview(t)
	ctx := t.Context()
	if pair {
		extra := r.Fills[0]
		extra.TradeID = "trade-2"
		extra.Quantity, extra.Fee = units(t, "0.02"), units(t, "0.002")
		r.Fills = append(r.Fills, extra)
		r.Evidence.Filled = units(t, "0.1")
	}
	apply(ctx, d.a, importExternal(id, "verifier", "legacy-source", r)).check(t, nil, false)
	a, err := useProof(ctx, d.a, s.Actor, id, "legacy-source", 1)
	requireOK(t, err)
	current := opsGet(t, d, s, ops.Query{Resource: "review", ID: id}, "").(ops.ReviewCase)
	version := strconv.FormatInt(a.Version+1, 10)
	if current.Revision != version || a.Outcome != hedge.Applied {
		t.Fatal("invalid historical setup")
	}
	return d, s, current
}

func saveBookReview(t *testing.T, d *database, receipt ops.Receipt, party string) {
	t.Helper()
	doc, e := json.Marshal(receipt)
	requireOK(t, e)
	execute(t, d.b, `WITH k AS (
            INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
            VALUES('issuer',$1,$2,1,$5,repeat('a',64)) RETURNING id)
            INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
            SELECT id,'issuer',$4,'','',true,
              jsonb_set($3::jsonb #- '{current,preview}' #- '{current,clientId}' #- '{current,asOf}',
                '{revision}',to_jsonb(CASE WHEN $2='wrong-command' THEN '0' ELSE id::text END))
            FROM k`, receipt.Audit.Actor, receipt.OperationID, doc, party, receipt.Audit.Kind)
}

func bookReviewLegacy(t *testing.T) {
	d, s, current := historicalReview(t, false)
	id, version := current.ExternalID, current.Revision
	var alias, other string
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT id::text FROM journals WHERE event_kind='OPENING' ORDER BY id LIMIT 1").Scan(&other))
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT 'J-CASH-'||id FROM journals WHERE event_kind='VENUE_FILL'").Scan(&alias))
	lookup := func(ref string, want int) {
		t.Helper()
		rows := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: ref}, "").Items
		if len(rows) != want {
			t.Fatalf("archive %s: expected %d, got %d", ref, want, len(rows))
		}
	}
	history := func(ref string) {
		t.Helper()
		rows := bookList(t, d, s, bk.JournalQuery{ReferenceType: "HEDGE", Reference: id}, "").Items
		if len(rows) != 1 {
			t.Fatal("order trace missing")
		}
		got := []string{}
		for _, l := range rows[0].Links {
			if l.Type == "OPERATION" {
				got = append(got, l.Reference)
			}
		}
		if (ref == "" && len(got) != 0) || (ref != "" && !slices.Equal(got, []string{ref})) {
			t.Fatalf("archive attribution: got %v, want %q", got, ref)
		}
	}
	history("")
	archive := func(ref, actor, resource, revision string) {
		t.Helper()
		row := current
		row.ExternalID, row.Revision = resource, revision
		if ref == "wrong-cumulative" {
			row.Confirmed = "0.09"
		}
		receipt := ops.Receipt{OperationID: ref, Status: "APPLIED", Current: row, Audit: &ops.Audit{Section: "external", OperationID: ref, Kind: "EXTERNAL_REVIEW", Actor: actor, Version: revision, ResourceID: resource}}
		party := ""
		switch ref {
		case "damaged":
			// A historical receipt may also contain the generic cash key.
			// It must neither claim a fill nor multiply a real review link.
			receipt.Journal = &ops.Journal{ID: alias}
		case "wrong-order", "review-old", "wrong-kind", "cash-alias":
			pointer := alias
			if ref == "cash-alias" {
				receipt.Audit.Kind = "CASH_REGISTER"
				receipt.Audit.Section = "cash"
				party = "wrong-cash"
			}
			if ref == "wrong-order" {
				party = "unrelated"
			}
			if ref == "wrong-kind" {
				party = "unrelated"
				pointer = "J-CASH-" + other
			}
			receipt.Current = struct {
				ops.ReviewCase
				JournalID string `json:"journalId"`
			}{row, pointer}
		}
		saveBookReview(t, d, receipt, party)
	}
	archive("wrong-actor", "other", id, version)
	archive("wrong-order", s.Actor, "H-900", version)
	archive("wrong-version", s.Actor, id, "900")
	archive("wrong-command", s.Actor, id, version)
	archive("wrong-cumulative", s.Actor, id, version)
	archive("missing-version", s.Actor, id, "")
	archive("damaged", s.Actor, "H-9223372036854775808", version)
	archive("cash-alias", s.Actor, "H-902", version)
	lookup("cash-alias", 0)
	if len(bookList(t, d, s, bk.JournalQuery{Party: "wrong-cash", Kind: "VENUE_FILL"}, "").Items) != 0 {
		t.Fatal("cash alias attached a client to an unrelated fill")
	}
	lookup("damaged", 0)
	lookup("wrong-order", 0)
	archive("wrong-kind", s.Actor, "H-901", version)
	lookup("wrong-kind", 0)
	if len(bookItem(t, d, s, "J-"+other, "").Links) != 0 || len(bookList(t, d, s, bk.JournalQuery{Party: "unrelated"}, "").Items) != 0 {
		t.Fatal("legacy review misidentified an unrelated ledger posting")
	}
	if len(bookList(t, d, s, bk.JournalQuery{Party: "unrelated", Kind: "VENUE_FILL"}, "").Items) != 0 {
		t.Fatal("malformed operation linked an unrelated party")
	}
	history("")
	archive("review-old", s.Actor, id, version)
	lookup("review-old", 1)
	history("review-old")
	archive("review-copy", s.Actor, id, version)
	lookup("review-old", 0)
	lookup("review-copy", 0)
	history("")
	expect(t, d.a, "(SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=1 FROM venue_fills)")
}

// Copy a valid historic header but contradict the original posting. None
// of these archives can identify the operator responsible for this journal.
func bookReviewArchive(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*ops.ReviewCase, *ops.Audit)
	}{
		{"fill", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills[0].FillID = "unrelated-trade" }},
		{"proof", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills[0].Proof = "unrelated-proof" }},
		{"quantity", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills[0].Quantity = "0.09" }},
		{"price", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills[0].Price = "101" }},
		{"time", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills[0].At = "2020-01-01T00:00:00.000Z" }},
		{"extra", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills = append(x.Fills, x.Fills[0]) }},
		{"empty", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills = []ops.Fill{} }},
		{"truncated", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills = x.Fills[:1] }},
		{"null", func(x *ops.ReviewCase, _ *ops.Audit) { x.Fills = nil }},
		{"section", func(_ *ops.ReviewCase, a *ops.Audit) { a.Section = "cash" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, s, row := historicalReview(t, true)
			const ref = "unverified-record"
			audit := &ops.Audit{Section: "external", OperationID: ref, Kind: "EXTERNAL_REVIEW", Actor: s.Actor, Version: row.Revision, ResourceID: row.ExternalID}
			tc.edit(&row, audit)
			saveBookReview(t, d, ops.Receipt{OperationID: ref, Status: "APPLIED", Current: row, Audit: audit}, "")
			byOp := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: ref}, "")
			byHedge := bookList(t, d, s, bk.JournalQuery{ReferenceType: "HEDGE", Reference: row.ExternalID}, "")
			if len(byOp.Items) != 0 || len(byHedge.Items) != 2 || slices.Contains(byHedge.Items[0].Links, bk.Link{Type: "OPERATION", Reference: ref}) || slices.Contains(byHedge.Items[1].Links, bk.Link{Type: "OPERATION", Reference: ref}) {
				t.Fatal("contradictory archive recognized as posting authority")
			}
		})
	}
}

// A copied review with an otherwise matching header and all execution
// details is not a manual booking if the report was a PUSH.
func bookReviewPush(t *testing.T) {
	d, s, r, id := newBookReview(t)
	r.Actor = s.Actor
	reported(t, d.a, r, hedge.Applied)
	row := opsGet(t, d, s, ops.Query{Resource: "review", ID: id}, "").(ops.ReviewCase)
	const ref = "push-copy"
	audit := &ops.Audit{Section: "external", OperationID: ref, Kind: "EXTERNAL_REVIEW", Actor: s.Actor, Version: row.Revision, ResourceID: row.ExternalID}
	saveBookReview(t, d, ops.Receipt{OperationID: ref, Status: "APPLIED", Current: row, Audit: audit}, "")
	if len(bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: ref}, "").Items) != 0 {
		t.Fatal("attributed a PUSH to an unrelated manual command")
	}
}

// Commands are unique per entity, and the receipt belongs to its original
// actor. A second entity can independently use the identical operation id.
func bookReviewSameNumber(t *testing.T) {
	d, s, r, id := newBookReview(t)
	opsCashAccounts(t, d)
	other := s
	other.Actor = "cashier"
	const taken = "cash-number"
	cash := opsRegister(t, d, other, opsVerified(taken, "USDT", "1", "RECEIPT"))
	apply(t.Context(), d.a, importExternal(id, "verifier", "external-source", r)).check(t, nil, false)
	command := ops.Review{OperationID: taken, ExternalID: id, ExpectedVersion: "1", Proof: "external-source", Reason: "independent review"}
	opsDo(t, d, s, command, "OPERATION_MISMATCH")
	opsGet(t, d, s, ops.Query{Resource: "operations", ID: taken}, "NOT_FOUND")
	other.Entity = "neighbor"
	for _, spec := range [][4]string{{"cash", "BANK", "bank", "main"}, {"suspense", "CLIENT", "client", "UNALLOCATED"}} {
		apply(t.Context(), d.a, openAccount(postgres.Account{Entity: other.Entity, Key: spec[0], Category: spec[1], Owner: spec[2], Subaccount: spec[3], Currency: "USDT"})).check(t, nil, false)
	}
	const shared = "shared-number"
	neighbor := opsVerified(shared, "USDT", "2", "RECEIPT")
	neighbor.Entity = other.Entity
	theirCash := opsRegister(t, d, other, neighbor)
	command.OperationID = shared
	saved := opsDo(t, d, s, command, "")
	if saved.Status != "APPLIED" {
		t.Fatal(saved.Status)
	}
	for _, tc := range []struct {
		reader              ops.Operator
		ref, journal, party string
	}{{s, taken, cash.ID, "client"}, {other, shared, theirCash.ID, "client"}, {s, shared, "", ""}} {
		page := bookList(t, d, tc.reader, bk.JournalQuery{ReferenceType: "OPERATION", Reference: tc.ref, Limit: 1}, "")
		if len(page.Items) != 1 || page.NextCursor != "" ||
			!slices.Contains(page.Items[0].Links, bk.Link{Type: "OPERATION", Reference: tc.ref, Party: tc.party}) ||
			(tc.journal != "" && page.Items[0].ID != tc.journal) || (tc.journal == "" && page.Items[0].Kind != "VENUE_FILL") {
			t.Fatal("cash or review operation was lost or misattributed", tc.reader.Entity, tc.ref)
		}
	}
}

func bookReviewLarge(t *testing.T) {
	d, s, r, id := newBookReview(t)
	unit := r.Fills[0]
	unit.Quantity, unit.Fee = units(t, "0.00001"), riskUnits(t, "0")
	r.Fills = make([]venue.Fill, 51)
	for i := range r.Fills {
		unit.TradeID = fmt.Sprintf("trade-%03d", len(r.Fills)-i)
		r.Fills[i] = unit
	}
	r.Evidence.Filled = units(t, "0.00051")
	apply(t.Context(), d.a, importExternal(id, "verifier", "large-source", r)).check(t, nil, false)
	c := ops.Review{OperationID: "review-large", ExternalID: id, ExpectedVersion: "1", Proof: "large-source", Reason: "reviewed batch"}
	saved := opsDo(t, d, s, c, "")
	sameReceipt(t, saved, opsDo(t, d, s, c, ""))
	q := bk.JournalQuery{ReferenceType: "OPERATION", Reference: c.OperationID}
	seen := map[string]bool{}
	for i := 0; ; i++ {
		page := bookList(t, d, s, q, "")
		if len(page.Items) == 0 || i >= 3 {
			t.Fatal("missing or repeated page")
		}
		for _, j := range page.Items {
			if seen[j.ID] || j.Kind != "VENUE_FILL" || !slices.Contains(j.Links, bk.Link{Type: "OPERATION", Reference: c.OperationID}) {
				t.Fatal("duplicate or missing link", j.ID)
			}
			seen[j.ID] = true
		}
		if page.NextCursor == "" {
			if len(seen) != 51 || i == 0 {
				t.Fatal("incomplete journal pages", len(seen))
			}
			break
		}
		q.Cursor = page.NextCursor
	}
}

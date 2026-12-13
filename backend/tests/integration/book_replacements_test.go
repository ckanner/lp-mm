//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func reverseRegistered(t *testing.T, d *paymentBench, journal, id string) string {
	t.Helper()
	x := ops.Reversal{OperationID: id, JournalID: journal, ExpectedVersion: "1", Proof: "correct-" + id, Reason: "correct verified facts"}
	apply(t.Context(), d.a, paymentApproval(journal, x.Proof)).check(t, nil, false)
	return d.submit(t, x, "").Current.JournalID
}

func checkBookTrail(t *testing.T, d *paymentBench, s ops.Operator, q bk.JournalQuery, want ...string) []bk.Journal {
	t.Helper()
	page := bookList(t, d.database, s, q, "")
	got := make([]string, len(page.Items))
	for i, item := range page.Items {
		got[i] = item.ID
	}
	if !slices.Equal(got, want) || page.NextCursor != "" {
		t.Fatalf("trace %s %s %s %s found %v, want %v", q.ReferenceType, q.Reference, q.Party, q.LedgerKey, got, want)
	}
	return page.Items
}

func TestBooksReplacementTrail(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("other", 0, credit("20"))).check(t, nil, false)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "other-cash", Category: "CLIENT", Owner: "other", Subaccount: "UNALLOCATED", Currency: "USD"})).check(t, nil, false)
	reader := ops.Operator{Entity: "issuer", Actor: "reader", Role: "ops-reader", Revision: 2, AllParties: true, AllAccounts: true, Grants: []string{"JOURNAL_READ"}}
	byOp := func(ref string) bk.JournalQuery { return bk.JournalQuery{ReferenceType: "OPERATION", Reference: ref} }
	byID := func(ref string) bk.JournalQuery { return bk.JournalQuery{ReferenceType: "JOURNAL", Reference: ref} }
	// Same currency, amount, customer and bank as another payment is not proof of a correction.
	other, pending := d.inbound(t, "RECEIPT", "separate", "9")
	apply(ctx, d.a, paymentTrust(pending)).check(t, nil, false)
	separate := d.submit(t, d.confirmed(t, other), "").Current.JournalID
	c, v := d.inbound(t, "RECEIPT", "reg-a", "9")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	first := d.submit(t, d.confirmed(t, c), "").Current.JournalID
	undo := reverseRegistered(t, d, first, "void-a")
	correct := func(prior, id, amount, party, counter string) {
		t.Helper()
		v.Replaces, v.Party, v.Legs[0].Counter = prior, party, counter
		v.Legs[0].Leg.Proof, v.Legs[0].Leg.Amount = "proof-"+id, amount
		c.OperationID, c.Party, c.Legs[0] = id, party, v.Legs[0].Leg
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	}
	correct(first, "reg-fixed", "8", "client", "suspense")
	checkBookTrail(t, d, reader, byOp("reg-fixed"))
	checkBookTrail(t, d, reader, byID(first), undo, first)
	middle := d.submit(t, d.confirmed(t, c), "").Current.JournalID
	checkBookTrail(t, d, reader, byOp("reg-a"), middle, undo, first)
	checkBookTrail(t, d, reader, byID(middle), middle, undo, first)
	secondUndo := reverseRegistered(t, d, middle, "void-fixed")
	// Importing a proof alone neither adds an operation nor changes a cursor.
	pageQ := byID(undo)
	pageQ.Limit = 2
	before := bookList(t, d.database, reader, pageQ, "")
	if before.NextCursor == "" || len(before.Items) != 2 || before.Items[0].ID != secondUndo || before.Items[1].ID != middle {
		t.Fatal("missing pending replacement page")
	}
	correct(middle, "reg-other", "7", "other", "other-cash")
	pageQ.Cursor = before.NextCursor
	checkBookTrail(t, d, reader, pageQ, undo, first)
	last := d.submit(t, d.confirmed(t, c), "").Current.JournalID
	bookList(t, d.database, reader, pageQ, "VERSION_CONFLICT")
	expect(t, d.b, `(SELECT balance=-9 FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')
  AND (SELECT balance=-7 FROM ledger_accounts WHERE account_key='other-cash' AND currency='USD')
  AND (SELECT count(*)=6 FROM journals) AND NOT EXISTS(SELECT FROM ops_pending_payments)`)
	want := []string{last, secondUndo, middle, undo, first}
	for _, q := range []bk.JournalQuery{byOp("reg-a"), byOp("void-a"), byOp("reg-fixed"), byOp("void-fixed"), byOp("reg-other"), byID(first), byID(undo), byID(middle), byID(secondUndo), byID(last)} {
		checkBookTrail(t, d, reader, q, want...)
	}
	checkBookTrail(t, d, reader, byOp("separate"), separate)
	// The upstream JOURNAL is the immediate original. Keep its party blank:
	// a link to a prior customer must not qualify the new customer's row.
	for _, item := range []struct{ id, previous string }{{first, ""}, {undo, ""}, {middle, first}, {secondUndo, first}, {last, middle}} {
		row := bookItem(t, d.database, reader, item.id, "")
		if row.Reversible {
			t.Fatal("read-only reversal authority")
		}
		var links []bk.Link
		for _, x := range row.Links {
			if x.Type == "JOURNAL" {
				links = append(links, x)
			}
		}
		if item.previous == "" && len(links) != 0 || item.previous != "" && !slices.Equal(links, []bk.Link{{Type: "JOURNAL", Reference: item.previous}}) {
			t.Fatal("incorrect predecessor", item.id, links)
		}
		raw, err := json.Marshal(row)
		requireOK(t, err)
		if strings.Contains(string(raw), "statement-reg-a") || strings.Contains(string(raw), "proof-reg") || strings.Contains(string(raw), c.Memo) {
			t.Fatal("private receipt fields reached ledger")
		}
	}
	q := byOp("reg-other")
	q.Party = "client"
	checkBookTrail(t, d, reader, q, secondUndo, middle, undo, first)
	q.Party = "other"
	checkBookTrail(t, d, reader, q, last)
	q = byID(first)
	q.LedgerKey = "other-cash"
	checkBookTrail(t, d, reader, q, last)
	q = byID(last)
	q.Kind = "REVERSAL"
	checkBookTrail(t, d, reader, q, secondUndo, undo)
	// Page across the middle two links. No per-page recursion cutoff.
	pageQ.Cursor = ""
	var ids []string
	var at string
	for i := 0; i < 3; i++ {
		page := bookList(t, d.database, reader, pageQ, "")
		if i == 0 {
			at = page.AsOf
		}
		if page.AsOf != at || (page.NextCursor == "") != (i == 2) {
			t.Fatal("cursor drift")
		}
		for _, row := range page.Items {
			ids = append(ids, row.ID)
		}
		pageQ.Cursor = page.NextCursor
	}
	if !slices.Equal(ids, want) {
		t.Fatal("broken chain across page boundary", ids)
	}
	for _, removed := range []string{"party", "account", "grant"} {
		partial := reader
		switch removed {
		case "party":
			partial.AllParties = false
			partial.Parties = []string{"client"}
		case "account":
			partial.AllAccounts = false
			partial.Accounts = []string{d.bank}
		case "grant":
			partial.Grants = nil
		}
		if page := bookList(t, d.database, partial, byID(first), "FORBIDDEN"); len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatal("partial reader saw ledger")
		}
		bookItem(t, d.database, partial, last, "FORBIDDEN")
	}
	neighbor := reader
	neighbor.Entity = "neighbor"
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutBudget(ctx, postgres.BudgetEdit{Entity: neighbor.Entity, Actor: "treasury"}, dailyRule("100"))
	}).check(t, nil, false)
	checkBookTrail(t, d, neighbor, byOp("reg-other"))
	checkBookTrail(t, d, neighbor, byID(first))
	bookItem(t, d.database, neighbor, last, "NOT_FOUND")
}

func TestBooksReplacementFX(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	target, to := d.secondBank(t)
	initial, v := d.transfer(t, target, to, "EXCHANGE", "fx-first")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	first := d.submit(t, d.confirmed(t, initial), "").Current.JournalID
	undo := reverseRegistered(t, d, first, "fx-void")
	// A new one-time beneficiary reveal is mandatory. The physical legs and
	// their timestamps remain the originals, only the verified EUR is fixed.
	fixed, next := d.transfer(t, target, to, "EXCHANGE", "fx-corrected")
	next.Replaces = first
	for i := range next.Legs {
		next.Legs[i].OccurredAt = v.Legs[i].OccurredAt
		next.Legs[i].Leg.Reference = v.Legs[i].Leg.Reference
		fixed.Legs[i].Reference = next.Legs[i].Leg.Reference
	}
	fixed.Legs[1].Amount, next.Legs[1].Leg.Amount = "17", "17"
	apply(ctx, d.a, paymentTrust(next)).check(t, nil, false)
	last := d.submit(t, d.confirmed(t, fixed), "").Current.JournalID
	expect(t, d.b, `(SELECT count(*)=2 FROM ops_movement_proofs WHERE prior_journal IS NOT NULL)
 AND (SELECT count(*)=18 FROM entries)
 AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency HAVING sum(CASE WHEN side='D' THEN amount ELSE -amount END)<>0)`)
	for _, id := range []string{"fx-first", "fx-void", "fx-corrected"} {
		rows := checkBookTrail(t, d, d.op, bk.JournalQuery{ReferenceType: "OPERATION", Reference: id, Currency: "EUR", LedgerKey: to}, last, undo, first)
		if !slices.Equal(rows[0].Links, []bk.Link{{Type: "JOURNAL", Reference: first}, {Type: "OPERATION", Reference: "fx-corrected"}}) ||
			len(rows[0].Entries) != 6 || !rows[0].Reversible || rows[0].Reverses != "" || rows[1].Reverses != first || rows[2].ReversedBy != undo {
			t.Fatal("exchange legs duplicated or changed correction links", rows[0].Links)
		}
	}
}

func TestBooksReplacementAllocation(t *testing.T) {
	b, s, k := stableDollar(t, "USDT")
	d := &paymentBench{registryBench: b.registryBench}
	ctx := t.Context()
	d.op.Grants = append(d.op.Grants, "CASH_READ", "CASH_REGISTER", "CASH_REVERSE", "JOURNAL_READ")
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='b' AND currency='USD'").Scan(&d.bank))
	q := orderQuote(t, d.database, s, orders.Request{Pair: k.Pair, Side: "BUY"}, nil)
	x := orders.Intent{QuoteID: q.QuoteID, ClientOrderID: "replacement-buy", Quantity: "1", SeenPrice: "1.01"}
	var fill orders.Receipt
	apply(ctx, d.a, executeOrder(s, x, &fill)).check(t, nil, false)
	c, v := d.inbound(t, "RECEIPT", "mistake", "1")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	first := d.submit(t, d.confirmed(t, c), "").Current.JournalID
	undo := reverseRegistered(t, d, first, "amend")
	v.Replaces = first
	v.Legs[0].Leg.Proof, v.Legs[0].Leg.Amount = "proof-actual", "2.02"
	c.OperationID, c.Legs[0] = "actual", v.Legs[0].Leg
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	last := d.submit(t, d.confirmed(t, c), "").Journal
	admin := opsAdmin()
	opsDo(t, d.database, admin, opsClaim(opsDue(t, d.database, admin), *last, "allocate", "1.01"), "")
	var trade, allocation string
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||id FROM journals WHERE event_kind='CLIENT_TRADE'").Scan(&trade))
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||id FROM journals WHERE event_kind='ALLOCATION'").Scan(&allocation))
	// The corrected receipt is shared. Direct tracing of a movement should
	// find both orders. An order or its own allocation must not pull in the
	// other trade just because both drew on the same source.
	q2 := orderQuote(t, d.database, s, orders.Request{Pair: k.Pair, Side: "BUY"}, nil)
	another := orders.Intent{QuoteID: q2.QuoteID, ClientOrderID: "other-buy", Quantity: "1", SeenPrice: "1.01"}
	apply(ctx, d.a, executeOrder(s, another, &orders.Receipt{})).check(t, nil, false)
	remaining := opsGet(t, d.database, admin, ops.Query{Resource: "obligations", ID: "S-2"}, "").(ops.Obligation)
	opsDo(t, d.database, admin, opsClaim(remaining, *last, "second", "1.01"), "")
	var nextTrade, nextAllocation string
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||max(id) FROM journals WHERE event_kind='CLIENT_TRADE'").Scan(&nextTrade))
	requireOK(t, d.a.QueryRow(ctx, "SELECT 'J-'||max(id) FROM journals WHERE event_kind='ALLOCATION'").Scan(&nextAllocation))
	for _, filter := range []bk.JournalQuery{
		{ReferenceType: "JOURNAL", Reference: first}, {ReferenceType: "OPERATION", Reference: "amend"},
	} {
		checkBookTrail(t, d, d.op, filter, nextAllocation, nextTrade, allocation, last.ID, undo, first, trade)
	}
	for _, filter := range []bk.JournalQuery{
		{ReferenceType: "JOURNAL", Reference: allocation}, {ReferenceType: "JOURNAL", Reference: trade},
		{ReferenceType: "OPERATION", Reference: "allocate"},
		{ReferenceType: "ORDER", Reference: fill.OrderID}, {ReferenceType: "CLIENT_ORDER", Reference: x.ClientOrderID, Party: "client"},
	} {
		checkBookTrail(t, d, d.op, filter, allocation, last.ID, undo, first, trade)
	}
	expect(t, d.b, `(SELECT count(*)=2 FROM settlement_actions)
 AND (SELECT used=2.02 FROM capacity_usage) AND (SELECT consumed=2.02 FROM daily_limits)`)
}

func TestBooksReplacementRace(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	c, v := d.inbound(t, "RECEIPT", "wrong", "9")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	first := d.submit(t, d.confirmed(t, c), "").Current.JournalID
	undo := reverseRegistered(t, d, first, "refund")
	// Distinct verification aliases cannot branch the same physical payment
	// after a reversal. The second writer must wait for the first commit.
	v.Replaces = first
	v.Legs[0].Leg.Proof, v.Legs[0].Leg.Amount = "proof-again", "8"
	rival := v
	rival.Legs = slices.Clone(v.Legs)
	rival.Legs[0].Leg.Proof, rival.Legs[0].Leg.Amount = "proof-rival", "7"
	_, late := d.contend(t, paymentTrust(v), paymentTrust(rival), false)
	late.check(t, postgres.ErrConflict, false)
	apply(ctx, d.b, paymentTrust(v)).check(t, nil, true)
	c.OperationID, c.Legs[0] = "again", v.Legs[0].Leg
	claim := d.confirmed(t, c)
	c.OperationID = "duplicate"
	duplicate := d.confirmed(t, c)
	trace := bk.JournalQuery{ReferenceType: "OPERATION", Reference: "refund"}
	out, err := paymentRun(ctx, d.b, d.op, claim, func(pgx.Tx) error {
		// The claim, money and receipt on connection B are not visible yet.
		checkBookTrail(t, d, d.op, trace, undo, first)
		return nil
	})
	requireOK(t, err)
	d.submit(t, duplicate, "DUPLICATE_CASH_EVENT")
	checkBookTrail(t, d, d.op, trace, out.Current.JournalID, undo, first)
	checkBookTrail(t, d, d.op, bk.JournalQuery{ReferenceType: "OPERATION", Reference: "duplicate"})
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_movement_proofs WHERE prior_journal IS NOT NULL)
 AND (SELECT count(*)=2 FROM ops_movements) AND (SELECT count(*)=3 FROM ops_commands)
 AND (SELECT count(*)=3 FROM journals) AND (SELECT count(*)=6 FROM entries)
 AND (SELECT balance=-8 FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')`)
}

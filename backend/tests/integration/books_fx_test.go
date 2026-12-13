//go:build integration

package integration

import (
	"context"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// JRN-04: the trade that triggered a net dispatch is an upstream reference,
// never an allocation of the broker quantity. Two accounts can use the
// same execution key, and later dispatches can reuse an account.
func TestBooksFXNetting(t *testing.T) {
	// As in TestOpsTraceFXNetting, obtain a real same-day ExecID collision
	// without backdating the second execution across a UTC day boundary.
	for range 2 {
		if booksFXNetting(t) {
			return
		}
	}
	t.Fatal("could not sample two executions on the same UTC day")
}

func booksFXNetting(t *testing.T) bool {
	t.Helper()
	ctx := t.Context()
	x := newFXTrace(t, "fx", "other")
	a, b := x.brokers[0], x.brokers[1]
	d := a.d
	earlier := x.place("first", "0.008", "400")
	trigger := x.place("last", "0.012", "600")
	a.submit()
	first := brokerNow()
	a.apply(a.exec(2, "E.1", "F", "1", "600", "400", "400", "0.04", first, false))
	last := brokerNow()
	a.apply(a.exec(3, "E.2", "F", "2", "0", "1000", "600", "0.06", last, false))
	a.apply(a.exec(2, "E.1", "F", "1", "600", "400", "400", "0.04", first, true))
	a.x.Base, a.x.Quote = riskUnits(t, "-1000"), units(t, "1118.9")
	a.observe("post-fill", true)
	other := x.place("another", "0.02", "1000")
	b.submit()
	at := brokerNow()
	b.apply(b.exec(2, "E.1", "F", "2", "0", "1000", "1000", "0.10", at, false))
	key := first.Format("20060102") + "-E.1"
	if key != at.Format("20060102")+"-E.1" {
		return false
	}
	later := x.place("follow-on", "0.02", "1000")
	a.r.Intent.Trigger = "follow-on"
	a.submit()
	partial := brokerNow()
	a.apply(a.exec(4, "E.3", "F", "1", "600", "400", "400", "0.04", partial, false))
	expect(t, d.a, `(SELECT count(*)=2 AND count(DISTINCT venue_account)=2 FROM venue_fills WHERE trade_id=$1)
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE')
        AND (SELECT count(*)=4 FROM journals WHERE purpose='broker')
        AND (SELECT count(*)=1 FROM venue_orders WHERE in_flight=600)`, key)

	// Derive expected identifiers directly from the original postings, not
	// from either of the two read models whose agreement is under test.
	type fill struct{ journal, hedge, id, qty, fee string }
	booked := func(b *brokerTrial, key, qty, fee string) (v fill) {
		t.Helper()
		v.qty, v.fee = qty, fee
		requireOK(t, d.b.QueryRow(ctx, `SELECT 'J-'||p.journal_id,'H-'||f.order_id,'F-'||f.id
            FROM venue_fills f JOIN position_events p ON p.entity_id=f.entity_id AND p.venue_fill_id=f.id
            WHERE f.entity_id=$1 AND f.venue=$2 AND f.venue_account=$3 AND f.pair=$4 AND f.trade_id=$5`,
			b.a.Entity, b.a.Venue, b.a.Alias, b.a.Pair, key).Scan(&v.journal, &v.hedge, &v.id))
		return v
	}
	f1 := booked(a, key, "400", "0.04")
	f2 := booked(a, last.Format("20060102")+"-E.2", "600", "0.06")
	f3 := booked(b, key, "1000", "0.1")
	f4 := booked(a, partial.Format("20060102")+"-E.3", "400", "0.04")
	reader := opsAdmin()
	reader.Role, reader.Actor, reader.Grants, reader.TradingLead = "ops-reader", "book-reader", []string{"JOURNAL_READ"}, false
	path := func(q bk.JournalQuery, want ...string) {
		t.Helper()
		page := bookList(t, d, reader, q, "")
		if len(page.Items) != len(want) || page.NextCursor != "" {
			t.Fatalf("%s: got %d journal(s), want %d", q.ReferenceType, len(page.Items), len(want))
		}
		for i, j := range page.Items {
			if j.ID != want[i] {
				t.Fatalf("%s: wrong posting at %d", q.ReferenceType, i)
			}
		}
	}
	check := func(order orders.Receipt, fills ...fill) {
		t.Helper()
		var sale string
		requireOK(t, d.b.QueryRow(ctx, `SELECT 'J-'||p.journal_id FROM position_events p
            WHERE p.entity_id=$1 AND 'O'||p.customer_trade_id=$2`, reader.Entity, order.OrderID).Scan(&sale))
		var want []string
		for _, v := range fills {
			want = append(want, v.journal)
		}
		want = append(want, sale)
		path(bk.JournalQuery{ReferenceType: "ORDER", Reference: order.OrderID}, want...)
		path(bk.JournalQuery{ReferenceType: "CLIENT_ORDER", Reference: order.ClientOrderID, Party: "client"}, want...)
		path(bk.JournalQuery{ReferenceType: "JOURNAL", Reference: sale}, want...)
		if len(fills) == 0 {
			return
		}
		path(bk.JournalQuery{ReferenceType: "HEDGE", Reference: fills[0].hedge}, want...)
		for _, v := range fills {
			path(bk.JournalQuery{ReferenceType: "JOURNAL", Reference: v.journal}, want...)
			j := bookItem(t, d, reader, v.journal, "")
			links := []bk.Link{
				{Type: "CLIENT_ORDER", Reference: order.ClientOrderID, Party: "client"},
				{Type: "FILL", Reference: v.id}, {Type: "HEDGE", Reference: v.hedge},
				{Type: "QUOTE", Reference: order.QuoteID, Party: "client"},
				{Type: "TRIGGER", Reference: order.OrderID, Party: "client"},
			}
			if !slices.Equal(j.Links, links) || j.Kind != "VENUE_FILL" || j.Reversible || j.Source != "HEDGE" {
				t.Fatal("incorrect FX trigger, upstream identifiers or reversal policy")
			}
			if len(j.Entries) != 6 || !slices.Contains(j.Entries, bk.Entry{Currency: "EUR", Category: "TRADING", LedgerKey: "desk", Side: "D", Amount: v.qty}) ||
				!slices.Contains(j.Entries, bk.Entry{Currency: "USD", Category: "FEE", LedgerKey: "expense", Side: "D", Amount: v.fee}) {
				t.Fatal("broker quantity or fee was lost or allocated to a customer")
			}
		}
	}
	check(trigger, f2, f1)
	check(earlier)
	check(other, f3)
	check(later, f4)
	path(bk.JournalQuery{Party: "client", Kind: "VENUE_FILL"}, f4.journal, f3.journal, f2.journal, f1.journal)
	path(bk.JournalQuery{ReferenceType: "ORDER", Reference: trigger.OrderID, LedgerKey: b.a.Position})
	path(bk.JournalQuery{ReferenceType: "CLIENT_ORDER", Reference: trigger.ClientOrderID, Party: "other"})
	path(bk.JournalQuery{ReferenceType: "HEDGE", Reference: f1.hedge, Party: "other"})
	path(bk.JournalQuery{ReferenceType: "ORDER", Reference: trigger.OrderID, Kind: "VENUE_FILL", Currency: "USD", LedgerKey: a.a.Position}, f2.journal, f1.journal)
	q := bk.JournalQuery{ReferenceType: "HEDGE", Reference: f1.hedge, Kind: "VENUE_FILL", Limit: 1}
	page := bookList(t, d, reader, q, "")
	if len(page.Items) != 1 || page.Items[0].ID != f2.journal || page.NextCursor == "" {
		t.Fatal("missing FX continuation")
	}
	q.Cursor = page.NextCursor
	path(q, f1.journal)

	// A customer adds another 1,000 while 600 are still outstanding.
	// The last 600 settle first, so the next dispatch is triggered by a
	// venue revision. Its free-form trigger even matches the customer's
	// reference; neither that string nor the matching amount proves a link.
	pending := x.place("remaining", "0.02", "1000")
	final := brokerNow()
	a.apply(a.exec(5, "E.4", "F", "2", "0", "1000", "600", "0.06", final, false))
	a.x.Base, a.x.Quote = riskUnits(t, "-2000"), units(t, "2237.8")
	a.observe("next-fill", true)
	a.r.Intent.Trigger = pending.ClientOrderID
	a.submit()
	port := brokerNow()
	a.apply(a.exec(6, "E.5", "F", "2", "0", "1000", "1000", "0.10", port, false))
	f5 := booked(a, final.Format("20060102")+"-E.4", "600", "0.06")
	f6 := booked(a, port.Format("20060102")+"-E.5", "1000", "0.1")
	expect(t, d.b, `(SELECT e.kind='VENUE' AND o.quantity=1000 AND o.fx_reference=$2 FROM venue_orders o
        JOIN fx_dispatches d ON d.entity_id=o.entity_id AND d.order_id=o.id
        JOIN risk_actions a ON a.entity_id=d.entity_id AND a.id=d.action_id
        JOIN risk_legs l ON l.entity_id=a.entity_id AND l.instrument=a.instrument AND l.revision=a.revision
        JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id WHERE 'H-'||o.id=$1)`, f6.hedge, pending.ClientOrderID)
	check(later, f5, f4)
	check(pending)
	path(bk.JournalQuery{ReferenceType: "HEDGE", Reference: f6.hedge}, f6.journal)
	path(bk.JournalQuery{ReferenceType: "JOURNAL", Reference: f6.journal}, f6.journal)
	path(bk.JournalQuery{ReferenceType: "HEDGE", Reference: f6.hedge, Party: "client"})
	path(bk.JournalQuery{Party: "client", Kind: "VENUE_FILL"}, f5.journal, f4.journal, f3.journal, f2.journal, f1.journal)
	isolated := bookItem(t, d, reader, f6.journal, "")
	if !slices.Equal(isolated.Links, []bk.Link{{Type: "FILL", Reference: f6.id}, {Type: "HEDGE", Reference: f6.hedge}}) || len(isolated.Entries) != 6 {
		t.Fatal("portfolio execution acquired a customer link or lost its own posting")
	}
	bookList(t, d, reader, q, "VERSION_CONFLICT")
	q.Cursor = ""
	for _, deny := range []func(*ops.Operator){
		func(o *ops.Operator) { o.AllParties = false }, func(o *ops.Operator) { o.AllAccounts = false }, func(o *ops.Operator) { o.Grants = []string{"EXTERNAL_READ"} },
	} {
		restricted := reader
		deny(&restricted)
		bookList(t, d, restricted, q, "FORBIDDEN")
		bookItem(t, d, restricted, f1.journal, "FORBIDDEN")
	}
	neighbor := reader
	neighbor.Entity = "neighbor"
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutBudget(ctx, postgres.BudgetEdit{Entity: neighbor.Entity, Actor: "treasury"}, dailyRule("100"))
	}).check(t, nil, false)
	bookItem(t, d, neighbor, f1.journal, "NOT_FOUND")
	for _, filter := range []bk.JournalQuery{q, {ReferenceType: "ORDER", Reference: trigger.OrderID}, {ReferenceType: "CLIENT_ORDER", Reference: trigger.ClientOrderID, Party: "client"}, {ReferenceType: "JOURNAL", Reference: f1.journal}} {
		if page := bookList(t, d, neighbor, filter, ""); len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatal("FX graph crossed entities")
		}
	}
	return true
}

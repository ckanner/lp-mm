//go:build integration

package integration

import (
	"cmp"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Match independent trades through the actual settlement path. A repeated
// payment to one obligation must not duplicate its order, quote or customer ID.
func manyJournalLinks(t *testing.T, count int) (*database, ops.Operator, ops.Journal, bk.Journal) {
	t.Helper()
	d, s, _, _ := bookSchema(t)
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	scope, _ := configureOrders(t, d)
	opsCashAccounts(t, d)
	older := opsRegister(t, d, s, opsVerified("older", "USDT", "1", "RECEIPT"))
	evidence := opsRegister(t, d, s, opsVerified("many", "USDT", "402", "RECEIPT"))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	for i := 1; i <= count; i++ {
		if i%10 == 0 {
			// Even on a slow race build this fixture must have current
			// inventory as well as current prices. No venue order was sent.
			at := orderClock(t, d)
			for asset, balance := range map[string]string{"BTC": "2", "ETH": "2", "USDT": "200000"} {
				stock := postgres.Stock{
					Entity: "issuer", Venue: key.Venue, Account: "demo", LedgerKey: "inventory",
					Asset: asset, Available: units(t, balance), Observed: at, Expires: at.Add(time.Minute),
				}
				apply(t.Context(), d.a, stockChange(stock, int64(i/10))).check(t, nil, false)
			}
			publishOrderBook(t, d, key, scope.Live[key], int64(i), "69990", [2]string{"70000", "1"})
		}
		number := strconv.Itoa(i)
		q := orderQuote(t, d, scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
		apply(t.Context(), d.a, executeOrder(scope, orders.Intent{ClientOrderID: "client-order-" + number, QuoteID: q.QuoteID, Quantity: "0.001", SeenPrice: "70070"}, &orders.Receipt{})).check(t, nil, false)
		o := opsGet(t, d, s, ops.Query{Resource: "obligations", ID: "S-" + number}, "").(ops.Obligation)
		opsDo(t, d, s, opsClaim(o, evidence, "alloc-"+number, "1"), "")
	}
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), evidence, "another", "1"), "")
	first := bookItem(t, d, s, evidence.ID, "")
	list := bk.JournalQuery{Kind: "RECEIPT", Limit: 1}
	page := bookList(t, d, s, list, "")
	if first.LinkCount != 3*count+2 || len(first.Links) != 50 || !strings.HasPrefix(first.NextLinkCursor, "L.50.") || len(page.Items) != 1 || !reflect.DeepEqual(first, page.Items[0]) || page.NextCursor == "" {
		t.Fatalf("list/detail disagree for %d links", first.LinkCount)
	}
	list.Cursor = page.NextCursor
	next := bookList(t, d, s, list, "")
	if len(next.Items) != 1 || next.Items[0].ID != older.ID || next.NextCursor != "" {
		t.Fatal("older journal inaccessible")
	}
	list.Cursor = first.NextLinkCursor
	bookList(t, d, s, list, "INVALID_CONFIG")
	opsGet(t, d, s, ops.Query{Resource: "journal", ID: first.ID, Cursor: page.NextCursor}, "INVALID_CONFIG")
	return d, s, evidence, first
}

func TestBooksLinkPages(t *testing.T) {
	d, s, evidence, first := manyJournalLinks(t, 17)
	q := ops.Query{Resource: "journal", ID: first.ID, Cursor: first.NextLinkCursor}
	last := opsGet(t, d, s, q, "").(bk.Journal)
	if last.LinkCount != 53 || len(last.Links) != 3 || last.NextLinkCursor != "" || first.Links[0].Type != "CLIENT_ORDER" || last.Links[2].Reference != "Q9" || !slices.Equal(last.Entries, first.Entries) {
		t.Fatal("expected C collation over distinct links and complete posting lines")
	}
	revoked := s
	revoked.AllAccounts = false
	opsGet(t, d, revoked, q, "FORBIDDEN")
	revoked = s
	revoked.Revision++
	opsGet(t, d, revoked, q, "VERSION_CONFLICT")
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), evidence, "late", "1"), "")
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	if retry := bookItem(t, d, s, first.ID, ""); retry.LinkCount != first.LinkCount || retry.NextLinkCursor == first.NextLinkCursor {
		t.Fatal("new settlement did not invalidate old link page")
	}
}

func TestBooksWideJournal(t *testing.T) {
	d, s, _, first := manyJournalLinks(t, 400)
	// Filters must still examine the entire relationship, including an order
	// whose reference is not one of the first 50 links shown by the list.
	needle := bk.Link{Type: "ORDER", Reference: "O400", Party: "client"}
	filter := bk.JournalQuery{Kind: "RECEIPT", ReferenceType: needle.Type, Reference: needle.Reference, Party: needle.Party}
	if result := bookList(t, d, s, filter, ""); slices.Contains(first.Links, needle) || len(result.Items) != 1 || !reflect.DeepEqual(first, result.Items[0]) {
		t.Fatal("filter missed a reference outside the first page")
	}
	all := first
	page := first
	for page.NextLinkCursor != "" {
		if len(all.Links) >= first.LinkCount || !strings.HasPrefix(page.NextLinkCursor, "L."+strconv.Itoa(len(all.Links))+".") {
			t.Fatal("invalid link continuation")
		}
		page = opsGet(t, d, s, ops.Query{Resource: "journal", ID: first.ID, Cursor: page.NextLinkCursor}, "").(bk.Journal)
		if page.ID != first.ID || len(page.Links) == 0 || len(page.Links) > 50 || !slices.Equal(page.Entries, first.Entries) || page.LinkCount != first.LinkCount {
			t.Fatal("partial posting")
		}
		all.Links = append(all.Links, page.Links...)
	}
	if len(all.Links) != 1202 || !slices.Contains(all.Links, needle) {
		t.Fatal(len(all.Links))
	}
	for i, b := range all.Links[1:] {
		a := all.Links[i]
		if cmp.Or(strings.Compare(a.Type, b.Type), strings.Compare(a.Reference, b.Reference), strings.Compare(a.Party, b.Party)) >= 0 {
			t.Fatal("duplicate or unordered links", a, b)
		}
	}
	all.LinkCount, all.NextLinkCursor = 0, ""
	original, err := json.Marshal(all)
	requireOK(t, err)
	if len(original) <= 64<<10 {
		t.Fatal("fixture no longer reaches the original limit")
	}
	t.Logf("unpaged journal %d bytes, %d distinct links", len(original), len(all.Links))
}

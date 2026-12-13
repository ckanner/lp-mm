//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func TestOpsTradeAudit(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	buyer, _ := configureOrders(t, d)
	trader := buyer
	trader.Actor, trader.Channel, trader.CanAdjust = "dealer", orders.Trader, true
	initial := orderQuote(t, d, buyer, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	manual := orders.Override{QuoteID: initial.QuoteID, Quantity: "0.05", Price: "70050", Reason: "按授权调整该档"}
	adjusted := overrideQuote(t, d, trader, manual, nil)
	readQuote(t, d.a, buyer, adjusted.QuoteID, orders.ErrMissing)

	profile := id.Profile{Organization: "issuer", Role: id.OpsReader, Principal: "supervisor",
		Grants: []string{"OPS_CONTEXT", "AUDIT_READ", "RISK_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}
	who := consoleSubject(t, d, profile, true)
	ticket := who.login(t)
	store := postgres.New(d.a)
	get := func(q ops.Query) ops.AuditLog {
		t.Helper()
		request := who.request
		request.RequestID = rand.Text()
		data, e := store.RunOperations(t.Context(), request, who.Rules, ticket, ops.Request{Query: q})
		requireOK(t, e)
		return data.(ops.AuditLog)
	}
	q := ops.Query{Resource: "audit-log", Scope: "trading", Actor: trader.Actor}
	result := get(q)
	if len(result.Items) != 1 || result.Items[0].ResourceID != adjusted.QuoteID {
		t.Fatal("manual quote absent from trader audit")
	}
	row := result.Items[0]
	expected := ops.QuoteAdjustment{ParentID: initial.QuoteID, Pair: initial.Pair, Side: "BUY",
		PriorPrice: "70070", Price: manual.Price, Quantity: manual.Quantity}
	if row.Actor != trader.Actor || row.Kind != "QUOTE_ADJUSTED" || row.Result != "SUCCESS" ||
		row.OperationID != "" || row.Address != "UNKNOWN" || row.Section != "trading" || row.Reason != manual.Reason ||
		row.Trade == nil || row.Trade.Channel != "TRADER" || row.Trade.Party != buyer.Institution ||
		row.Trade.Subject != buyer.Subject || !reflect.DeepEqual(row.Trade.Adjustment, &expected) {
		t.Fatal("wrong target or original terms", row)
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM customer_trades)`)
	for _, ref := range []string{initial.QuoteID, adjusted.QuoteID} {
		byID := q
		byID.ID, byID.ResourceID, byID.Action = buyer.Institution, ref, "QUOTE_ADJUSTED"
		if !reflect.DeepEqual(get(byID).Items, result.Items) {
			t.Fatal("quote lineage not searchable")
		}
	}
	for _, scope := range []string{"operations", "configuration"} {
		if len(get(ops.Query{Resource: "audit-log", Scope: scope, Actor: trader.Actor}).Items) != 0 {
			t.Fatal("trading event leaked into", scope)
		}
	}
	// A later override for the same quantity starts at the next original
	// tier after partial consumption. Neither event is itself a trade.
	clientOrder := orders.Intent{ClientOrderID: "partial", QuoteID: initial.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	var receipt orders.Receipt
	apply(t.Context(), d.a, executeOrder(buyer, clientOrder, &receipt)).check(t, nil, false)
	other := trader
	other.Actor = "another"
	later := overrideQuote(t, d, other, manual, nil)
	if !reflect.DeepEqual(get(q).Items, result.Items) {
		t.Fatal("other dealer changed immutable history")
	}
	changed := get(ops.Query{Resource: "audit-log", Scope: "trading", Actor: other.Actor, ResourceID: initial.QuoteID})
	if len(changed.Items) != 1 || changed.Items[0].ResourceID != later.QuoteID || changed.Items[0].Trade.Adjustment.PriorPrice != "70090" {
		t.Fatal("used current or first tier instead of actual original price")
	}
	expect(t, d.a, `(SELECT count(*)=1 AND bool_and(quote_id=$1) FROM order_receipts)`, initial.QuoteID)

	admin := opsAdmin()
	admin.Grants = append(admin.Grants, "OPS_CONTEXT", "AUDIT_READ")
	for _, remove := range []func(*ops.Operator){
		func(s *ops.Operator) { s.Grants = []string{"OPS_CONTEXT", "AUDIT_READ", "CONFIG_READ"} },
		func(s *ops.Operator) { s.Grants = []string{"OPS_CONTEXT", "RISK_READ"} },
		func(s *ops.Operator) { s.AllAccounts = false },
		func(s *ops.Operator) { s.AllParties = false },
	} {
		denied := admin
		remove(&denied)
		opsGet(t, d, denied, q, "FORBIDDEN")
	}
	// These use the same immutable post-rollback API as Desk.Run. A
	// reference alone must never attribute a refusal to a manual quote.
	record := func(s orders.Scope, ref, code string) {
		t.Helper()
		requireOK(t, store.WithinFacts(t.Context(), func(f *postgres.Facts) error {
			return f.RecordTradeRejection(t.Context(), s, ref, code)
		}))
	}
	record(trader, adjusted.QuoteID, "QUOTE_EXPIRED")
	collision := get(ops.Query{Resource: q.Resource, Scope: q.Scope, ResourceID: adjusted.QuoteID})
	if len(collision.Items) != 2 || collision.Items[0].Trade.Adjustment != nil || collision.Items[0].Reason != "QUOTE_EXPIRED" ||
		collision.Items[0].Kind != "REJECT_QUOTE_EXPIRED" || !reflect.DeepEqual(collision.Items[1], row) {
		t.Fatal("refusal confused with the same-numbered quote")
	}
	foreign := buyer
	foreign.Entity = "different"
	otherParty := buyer
	otherParty.Institution, otherParty.Subject = "branch", "branch-1"
	ref := strings.Repeat("x", 64)
	record(foreign, ref, "NO_QUOTE")
	record(otherParty, ref, "LIMIT_EXCEEDED")
	record(buyer, ref, "QUOTE_BOOK_STALE")
	record(buyer, ref, "QUOTE_BOOK_STALE")
	byRequest := ops.Query{Resource: q.Resource, Scope: q.Scope, Actor: buyer.Actor, ResourceID: ref}
	all := get(byRequest)
	if len(all.Items) != 3 || all.Items[2].Trade.Subject != "branch-1" || all.Items[2].Reason != "LIMIT_EXCEEDED" {
		t.Fatal("actor/request scope missing or mixed between entities")
	}
	byRequest.ID = buyer.Institution
	byRequest.Limit = 1
	one := get(byRequest)
	if len(one.Items) != 1 || one.NextCursor == "" {
		t.Fatal("same-numbered refusals collapsed")
	}
	byRequest.Cursor = one.NextCursor
	two := get(byRequest)
	if len(two.Items) != 1 || two.NextCursor != "" || two.AsOf != one.AsOf || one.Items[0].Trade.EventID == two.Items[0].Trade.EventID {
		t.Fatal("lost or repeated rejection")
	}
	for _, r := range []ops.LogEntry{one.Items[0], two.Items[0]} {
		if r.Kind != "REJECT_QUOTE_BOOK_STALE" || r.Reason != "QUOTE_BOOK_STALE" || r.Result != "DENIED" ||
			r.ResourceID != ref || r.Trade.Party != buyer.Institution || r.Trade.Channel != "CUSTOMER" || r.Trade.Adjustment != nil {
			t.Fatal("incorrect rejection metadata")
		}
	}
	drift := byRequest
	drift.ID = "branch"
	admin.Actor = profile.Principal
	opsGet(t, d, admin, drift, "INVALID_CONFIG")
	revoked := admin
	revoked.Grants = []string{"OPS_CONTEXT", "AUDIT_READ"}
	opsGet(t, d, revoked, byRequest, "FORBIDDEN")
	admin.Actor = "different-reader"
	opsGet(t, d, admin, byRequest, "INVALID_CONFIG")
	admin.Actor = profile.Principal
	admin.Revision++
	opsGet(t, d, admin, byRequest, "INVALID_CONFIG")
	admin.Revision--

	// Late commit before the cut invalidates the continuation; a later
	// event outside the cut never shifts page two.
	byRequest.Cursor = ""
	byRequest.Action = "REJECT_QUOTE_BOOK_STALE"
	requireOK(t, postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		if e := f.RecordTradeRejection(t.Context(), buyer, ref, "QUOTE_BOOK_STALE"); e != nil {
			return e
		}
		first := get(byRequest)
		if first.NextCursor == "" {
			t.Fatal("missing continuation")
		}
		byRequest.Cursor = first.NextCursor
		return nil
	}))
	opsGet(t, d, admin, byRequest, "VERSION_CONFLICT")
	byRequest.Cursor = ""
	frozen := get(byRequest)
	byRequest.Cursor = frozen.NextCursor
	record(buyer, ref, "QUOTE_BOOK_STALE")
	following := get(byRequest)
	if len(following.Items) != 1 || following.AsOf != frozen.AsOf || following.Items[0].Trade.EventID != one.Items[0].Trade.EventID {
		t.Fatal("new records changed the earlier snapshot")
	}
	// A historical manual note can contain an account number. The
	// operator projection must hide the whole note and retain both prices.
	expected.PriorPrice = "70090" // The first tier was already consumed.
	for index, reason := range []string{"请核对 12345678", "客户 １２３４-５６７８", "\ufeff"} {
		manual.Reason = reason
		x := overrideQuote(t, d, trader, manual, nil)
		view := get(ops.Query{Resource: q.Resource, Scope: q.Scope, ResourceID: x.QuoteID})
		want := "原备注含长数字，已隐藏"
		if reason == "\ufeff" {
			want = reason
		}
		if len(view.Items) != 1 {
			t.Fatal("wrong number of trade notes", index, len(view.Items))
		}
		if view.Items[0].Reason != want || !reflect.DeepEqual(view.Items[0].Trade.Adjustment, &expected) {
			t.Fatal("wrong private remark projection", index)
		}
		expect(t, d.a, "(SELECT reason=$2 FROM order_quotes WHERE quote_id=$1 AND entity_id='issuer')", x.QuoteID, reason)
	}
}

func TestOpsTradeAuditSize(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	buyer, _ := configureOrders(t, d)
	initial := orderQuote(t, d, buyer, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	trader := buyer
	trader.Channel, trader.Actor, trader.CanAdjust = orders.Trader, strings.Repeat("d", 64), true
	manual := orders.Override{QuoteID: initial.QuoteID, Quantity: "0.05", Price: "70050", Reason: strings.Repeat("&", 512)}
	issued := map[string]bool{}
	for i := 0; i < 20; i++ {
		issued[overrideQuote(t, d, trader, manual, nil).QuoteID] = true
	}
	reader := opsAdmin()
	reader.Grants = append(reader.Grants, "OPS_CONTEXT", "AUDIT_READ")
	q := ops.Query{Resource: "audit-log", Scope: "trading", Actor: trader.Actor, Limit: 100}
	for i := 0; i < 20; i++ {
		page := opsGet(t, d, reader, q, "").(ops.AuditLog)
		body, err := json.Marshal(page)
		requireOK(t, err)
		if len(body) > 64<<10 || len(page.Items) == 0 || i == 0 && page.NextCursor == "" {
			t.Fatal("audit must page on bytes", len(body), len(page.Items))
		}
		for _, item := range page.Items {
			if !issued[item.ResourceID] || item.Reason != manual.Reason {
				t.Fatal("changed reason or repeated row")
			}
			delete(issued, item.ResourceID)
		}
		if page.NextCursor == "" {
			if len(issued) != 0 {
				t.Fatal("missing final rows")
			}
			return
		}
		q.Cursor = page.NextCursor
	}
	t.Fatal("audit pagination did not terminate")
}

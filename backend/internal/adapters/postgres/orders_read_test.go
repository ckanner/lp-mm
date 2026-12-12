package postgres

import (
	"encoding/base64"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

func sampleReceipt() []byte {
	return asJSON(orders.Receipt{ClientOrderID: "C1", OrderID: "O3", FillID: "F5", QuoteID: "Q1", Pair: "BTC/USDT", Side: "BUY",
		Quantity: "1", Price: "100.1", Amount: "100.1", Revision: 2, FilledAt: sampleTime, RemainingLevels: []orders.Level{}})
}
func TestOrderUnitRead(t *testing.T) {
	ctx := t.Context()
	m := orderFixture(t)
	s := m.scope
	f := orders.Filter{Limit: 1}
	var p orders.Page
	list := func(tx *Facts) error { var e error; p, e = tx.ListOrders(ctx, s, f); return e }
	get := func(tx *Facts) error { _, e := tx.GetOrder(ctx, s, "O3"); return e }
	client := func(tx *Facts) error { _, e := tx.LookupOrder(ctx, s, "C1"); return e }
	export := func(tx *Facts) error { _, e := tx.Confirmation(ctx, s, "O3"); return e }
	quote := func(tx *Facts) error { _, e := tx.LookupQuote(ctx, s, "Q1"); return e }
	found := rowOf("FindReceipt", sampleReceipt())
	runSQL(t, []sqlStep{found}, client, nil)
	runSQL(t, []sqlStep{found}, get, nil)
	runSQL(t, []sqlStep{sqlError("FindReceipt", pgx.ErrNoRows)}, get, orders.ErrMissing)
	runSQL(t, []sqlStep{rowOf("FindReceipt", []byte("null"))}, client, ErrInvalid)
	confirmation := []sqlStep{found, countOf("OrderAudit", 1)}
	runSQL(t, confirmation, export, nil)
	interruptSQL(t, confirmation, export)
	runSQL(t, m.terms()[1:], quote, nil)
	runSQL(t, []sqlStep{sqlError("ReadQuote", pgx.ErrNoRows)}, quote, orders.ErrMissing)
	for _, data := range [][]byte{[]byte("?"), asJSON(quoteEvidence{Levels: []quoteLevel{{Price: "nan"}}})} {
		bad := m.terms()[1:]
		bad[0].values[2] = data
		runSQL(t, bad, quote, ErrInvalid)
	}
	bad := m.terms()[1:]
	bad[0].values[9] = "2"
	runSQL(t, bad, quote, ErrInvalid)
	rows := [][]any{{sampleReceipt(), orderUS, int64(3)}, {sampleReceipt(), orderUS, int64(2)}}
	orderRun(t, []sqlStep{rowOf("ListReceipts", rows)}, list, nil)
	if p.Next == "" || len(p.Items) != 1 || p.Items[0].OrderID != "O3" {
		t.Fatal(p)
	}
	f.Cursor = p.Next
	args, _, e := pageParams(s, f)
	if e != nil || args.BeforeID != 3 || args.BeforeUs != orderUS {
		t.Fatal(e, args)
	}
	orderRun(t, []sqlStep{rowOf("ListReceipts")}, list, nil)
	orderRun(t, []sqlStep{sqlError("ListReceipts", io.EOF)}, list, io.EOF)
	rows[0][0] = []byte("{}")
	orderRun(t, []sqlStep{rowOf("ListReceipts", rows)}, list, ErrInvalid)
	f.Pair = "BTC/EUR"
	runSQL(t, nil, list, orders.ErrInvalid)
	f.Pair = ""
	f.Cursor = base64.RawURLEncoding.EncodeToString([]byte(`{"Micros":1234,"ID":2}`))
	if _, _, e := pageParams(s, f); e != orders.ErrInvalid {
		t.Fatalf("cursor with missing subject binding: %v", e)
	}
	runSQL(t, nil, list, orders.ErrInvalid)
	f = orders.Filter{Limit: 200, From: sampleTime, Until: sampleTime.Add(-time.Second)}
	runSQL(t, nil, list, orders.ErrInvalid)
	s.CanRead, s.CanExport, s.CanQuote = false, false, false
	for _, fn := range []transactionCase{client, get, list, export, quote} {
		runSQL(t, nil, fn, orders.ErrForbidden)
	}
}
func TestOrderUnitReplay(t *testing.T) {
	m := orderFixture(t)
	var r orders.Receipt
	place := func(f *Facts) error { var e error; r, e = f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	used := sqlError("ClaimOrderIntent", pgx.ErrNoRows)
	steps := []sqlStep{used, rowOf("FindReceipt", sampleReceipt())}
	runSQL(t, steps, place, nil)
	if !r.Replay || r.Mismatch || r.FillID != "F5" {
		t.Fatal(r)
	}
	runSQL(t, []sqlStep{used, sqlError("FindReceipt", pgx.ErrNoRows)}, place, orders.ErrMissing)
	m.intent.SeenPrice = "100.11"
	runSQL(t, append(steps, countOf("OrderAudit", 1)), place, nil)
	if !r.Replay || !r.Mismatch || r.Price != "100.1" {
		t.Fatal(r)
	}
	runSQL(t, append(steps, sqlError("OrderAudit", io.EOF)), place, io.EOF)
	m.intent.ClientOrderID = ""
	runSQL(t, nil, place, orders.ErrInvalid)
	m.scope.CanTrade = false
	runSQL(t, nil, place, orders.ErrForbidden)
	record := func(f *Facts) error {
		return f.RecordTradeRejection(t.Context(), m.scope, m.intent.ClientOrderID, "QUOTE_EXPIRED")
	}
	runSQL(t, nil, record, ErrInvalid)
	m.intent.ClientOrderID = "C2"
	runSQL(t, []sqlStep{countOf("OrderAudit", 1)}, record, nil)
}

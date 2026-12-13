package postgres

import (
	"bytes"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

// A historical quote and receipt must remain readable. A new order cannot
// spend that quote, even if the product and price haven't changed.
func TestUnsupportedSettlement(t *testing.T) {
	m := orderFixture(t)
	ctx := t.Context()
	const pair = "BTC/USDC"
	m.req.Pair, m.product.Spot, m.product.Settlement.Asset = pair, pair, "USDC"
	m.level.Spot.Pair = pair
	m.policy.Routes[0].Pair, m.policy.Valuation.From = pair, "USDC"
	steps := m.gates()[:3] // No budget or inventory work before this check.
	orderRun(t, steps, func(f *Facts) error { _, e := f.RequestQuote(ctx, m.scope, m.req); return e }, orders.ErrUnavailable)
	place := func(f *Facts) error { _, e := f.PlaceOrder(ctx, m.scope, m.intent); return e }
	orderRun(t, slices.Concat([]sqlStep{rowOf("ClaimOrderIntent", int64(1))}, m.terms(), steps), place, orders.ErrUnavailable)
	dealer := m.scope
	dealer.Channel, dealer.CanAdjust = orders.Trader, true
	orderRun(t, slices.Concat(steps, steps), func(f *Facts) error { _, e := f.deskLadder(ctx, dealer, m.req); return e }, orders.ErrUnavailable)
	manual := orders.Override{QuoteID: m.intent.QuoteID, Quantity: "1", Price: "100.2", Reason: "requested"}
	orderRun(t, slices.Concat(m.terms(), steps), func(f *Facts) error { _, e := f.AdjustQuote(ctx, dealer, manual); return e }, orders.ErrUnavailable)
	orderRun(t, m.terms()[1:], func(f *Facts) error {
		q, e := f.LookupQuote(ctx, m.scope, m.intent.QuoteID)
		if q.Pair != pair || q.QuoteID != m.intent.QuoteID {
			t.Fatal("missing historical quote", q)
		}
		return e
	}, nil)
	old := bytes.ReplaceAll(sampleReceipt(), []byte("BTC/USDT"), []byte(pair))
	replay := []sqlStep{sqlError("ClaimOrderIntent", pgx.ErrNoRows), rowOf("FindReceipt", old)}
	orderRun(t, replay, func(f *Facts) error {
		got, e := f.PlaceOrder(ctx, m.scope, m.intent)
		if !got.Replay || got.Mismatch || got.FillID != "F5" || got.Pair != pair || got.Amount != "100.1" {
			t.Fatal("historical success changed", got)
		}
		return e
	}, nil)
}

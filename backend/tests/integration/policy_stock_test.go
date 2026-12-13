//go:build integration

package integration

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func stockQuote(t *testing.T, d *boardBench, side string, want error) orders.Quote {
	t.Helper()
	return orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: side}, want)
}

func TestBoardStockCut(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"expired", "expires_us=observed_us+1"},
		{"future", "observed_us=observed_us+3600000000,expires_us=expires_us+3600000000,changed_us=changed_us+3600000000"},
		{"empty", "available=0"},
		{"refresh", "refresh_required=true"},
		{"dust", "available=CASE WHEN asset='USDT' THEN 0.000000000000000001 ELSE 0 END"},
		{"ledger", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := boardSetup(t)
			requireOK(t, d.importPolicy(t, d.approval))
			stockQuote(t, d, "BUY", nil)
			d.depthState(t, false)
			if tc.change != "" {
				execute(t, d.a, "UPDATE hedge_inventory SET "+tc.change+" WHERE entity_id='issuer' AND venue='alpha' AND asset IN ('BTC','USDT')")
			} else {
				var lines []postgres.Entry
				for _, row := range [][2]string{{"BTC", "2"}, {"USDT", "200000"}} {
					asset, q := row[0], row[1]
					lines = append(lines, postgres.Entry{Account: "inventory", Currency: asset, Side: "C", Amount: q}, postgres.Entry{Account: "capital", Currency: asset, Side: "D", Amount: q})
				}
				apply(t.Context(), d.a, post(postgres.Journal{Entity: "issuer", Kind: "TRANSFER", Reference: "stock-cut", Purpose: "fixture", Actor: "operator", Lines: lines})).check(t, nil, false)
			}
			stockQuote(t, d, "BUY", orders.ErrUnavailable)
			stockQuote(t, d, "SELL", orders.ErrUnavailable)
			d.depthState(t, true)
			// Readiness of a new request never withdraws the earlier promise.
			pairs := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
			if len(pairs) != 1 || !pairs[0].Quoting || pairs[0].BookInvalid || !pairs[0].Enabled {
				t.Fatal("lost quote or confused an inventory shortage with invalid data", pairs)
			}
			expect(t, d.b, "(SELECT count(*)=1 FROM order_quotes) AND NOT EXISTS(SELECT FROM order_intents)")
		})
	}
}

func TestBoardStockSide(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	// A customer buy spends the quote asset on the spot hedge. A sell spends base.
	for _, test := range []struct{ asset, offered, missing string }{{"BTC", "SELL", "BUY"}, {"USDT", "BUY", "SELL"}} {
		execute(t, d.a, "UPDATE hedge_inventory SET refresh_required=asset<>$1 WHERE entity_id='issuer' AND venue='alpha'", test.asset)
		stockQuote(t, d, test.offered, nil)
		stockQuote(t, d, test.missing, orders.ErrUnavailable)
		d.mixedState(t, false, "alpha")
	}
	other := mixedDepth(t, false)
	execute(t, other.a, "UPDATE hedge_inventory SET refresh_required=true WHERE entity_id='issuer' AND venue='alpha'")
	other.mixedState(t, false, "beta")
	if got := stockQuote(t, other, "BUY", nil).Levels[0].Price; got != "70170.1" {
		t.Fatal("wrong standby price", got)
	}
	stockQuote(t, other, "SELL", orders.ErrUnavailable)
	// The inventory row still exists. A decoding failure therefore precedes
	// the free-stock check and aborts even with a healthy alternative.
	execute(t, other.a, "UPDATE market_books SET levels=jsonb_set(levels,'{Bids}','[]') WHERE venue='alpha' AND pair='BTC/USDT'")
	stockQuote(t, other, "BUY", market.ErrInvalid)
	other.mixedState(t, true, "beta")
}

func TestBoardStockHold(t *testing.T) {
	d := boardSetup(t)
	statusDispatch(t, d)
	// Use the actual hold amount as the spendable ceiling, not a guessed trade size.
	execute(t, d.a, "UPDATE hedge_inventory i SET available=coalesce((SELECT sum(held) FROM hedge_holds h WHERE h.asset=i.asset),0) WHERE venue='alpha'")
	expect(t, d.b, "(SELECT sum(held)>0 FROM hedge_holds) AND (SELECT sum(available)>0 FROM hedge_inventory)")
	stockQuote(t, d, "SELL", orders.ErrUnavailable)
	stockQuote(t, d, "BUY", orders.ErrUnavailable)
	d.depthState(t, true)
}

func TestBoardStockReview(t *testing.T) {
	d := boardSetup(t)
	r := statusDispatch(t, d)
	r.Channel, r.Sequence = hedge.Query, 0
	reported(t, d.a, r, hedge.Applied)
	d.depthState(t, false)
	bad := r
	bad.Evidence.OrderID = "wrong"
	reported(t, d.b, bad, hedge.Alert)
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_review_accounts WHERE entity_id='issuer' AND venue='alpha' AND venue_account='demo')")
	stockQuote(t, d, "BUY", orders.ErrUnavailable)
	stockQuote(t, d, "SELL", orders.ErrUnavailable)
	d.depthState(t, true)
}

// A checker must neither wait for an in-progress refresh nor return partial
// facts from it. It sees the new state on the next statement after commit.
func TestBoardStockSnapshot(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	writer := connect(t, d.cfg)
	execute(t, d.a, "SET default_transaction_read_only=on")
	execute(t, d.b, "SET default_transaction_read_only=on")
	execute(t, writer, "BEGIN")
	execute(t, writer, "UPDATE hedge_inventory SET refresh_required=true WHERE venue='alpha'")
	d.depthState(t, false)
	execute(t, writer, "COMMIT")
	d.depthState(t, true)
	execute(t, writer, "UPDATE hedge_inventory SET refresh_required=false WHERE venue='alpha'")
	d.depthState(t, false)
}

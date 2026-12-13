//go:build integration

package integration

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// X05. A has the better raw bid and ask. Both routes must remain executable
// so a missing balance or the fixture's original alpha fee cannot decide it.
func twoBookChoice(t *testing.T, reverse, swap bool) (*boardBench, market.Source, market.Source) {
	t.Helper()
	d := mixedDepth(t, false)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange"} {
		extendSchema(t, d.database, name)
	}
	ctx := t.Context()
	p := d.storedTradingPolicy(t)
	pair := btcRisk.Instrument
	beta := p.Routes[1]
	apply(ctx, d.a, post(postgres.Journal{Entity: d.scope.Entity, Kind: "OPENING", Reference: "beta-base", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: beta.Inventory, Currency: "BTC", Side: "D", Amount: "2"}, {Account: "capital", Currency: "BTC", Side: "C", Amount: "2"}}})).check(t, nil, false)
	now := orderClock(t, d.database)
	apply(ctx, d.a, stockChange(postgres.Stock{Entity: d.scope.Entity, Venue: beta.Venue, Account: beta.Account, LedgerKey: beta.Inventory,
		Asset: "BTC", Available: units(t, "2"), Observed: now, Expires: now.Add(time.Minute)}, 0)).check(t, nil, false)

	a := market.Source{Venue: "alpha", Pair: pair}
	b := market.Source{Venue: "beta", Pair: pair}
	// lockBooks sorts by venue. Also move the economics of B to the
	// lexically first venue to catch an implementation that always picks last.
	if swap {
		a, b = b, a
	}
	p.Tiers = []orders.Tier{{Through: "0.2", ExtraBPS: "0"}}
	p.PairBPS = "9"
	p.CustomerBPS = map[string]string{a.Venue: "20", b.Venue: "5"}
	d.approval.Sources[0].FeeBasis, d.approval.Sources[0].FeeRate = "QUOTE", "0"
	d.approval.Expected, d.approval.Proof = 1, "two-books"
	d.approval.Limits[0].USDPerBase = "100"
	control := d.scope.Controls[pair]
	control.USDPerBase = units(t, "100")
	d.scope.Controls[pair] = control
	if reverse {
		slices.Reverse(p.Routes)
		slices.Reverse(d.approval.Sources)
	}
	apply(ctx, d.a, tradingRule(d.scope, pair, p, 2)).check(t, nil, false)
	requireOK(t, d.importPolicy(t, d.approval))
	// B's session, source revision and sequence differ from A's.
	apply(ctx, d.a, configureMarket(b, d.approval.Sources[0].Schedules["normal"], 1)).check(t, nil, false)
	var err error
	d.scope.Live[b], err = postgres.New(d.a).OpenFeed(ctx, b)
	requireOK(t, err)
	for _, r := range p.Routes {
		if r.Venue == a.Venue {
			publishOrderBook(t, d.database, a, d.scope.Live[a], 31, "99.9", [2]string{"100", "1"})
		} else {
			publishOrderBook(t, d.database, b, d.scope.Live[b], 77, "99.85", [2]string{"100.05", "1"})
		}
	}
	return d, a, b
}

func TestTwoBookChoice(t *testing.T) {
	for _, layout := range []struct {
		name          string
		reverse, swap bool
	}{
		{"AB", false, false}, {"BA", true, false}, {"B-first-in-lock-order", false, true},
	} {
		for _, tc := range []struct {
			side, priceA, priceB, amount, rate string
		}{
			{"BUY", "100.2", "100.11", "20.03", "2001/20"},
			{"SELL", "99.7", "99.8", "19.96", "1997/20"},
		} {
			t.Run(layout.name+"/"+tc.side, func(t *testing.T) {
				d, a, b := twoBookChoice(t, layout.reverse, layout.swap)
				req := orders.Request{Pair: b.Pair, Side: tc.side, Quantity: "0.2"}
				quote := func(want string) orders.Quote {
					t.Helper()
					q := orderQuote(t, d.database, d.scope, req, nil)
					if q.Revision != 1 || q.Pair != req.Pair || q.Side != req.Side || len(q.Levels) != 1 || q.Levels[0] != (orders.Level{Quantity: req.Quantity, Price: want}) {
						t.Fatalf("expected %s at %s, got %+v", tc.side, want, q)
					}
					return q
				}
				q := quote(tc.priceB)
				// A wins the next inquiry. The accepted quote must still bind
				// to B's original price, book and customer-specific spread.
				publishOrderBook(t, d.database, b, d.scope.Live[b], 78, "99.55", [2]string{"100.3", "1"})
				next := quote(tc.priceA)
				if next.QuoteID == q.QuoteID {
					t.Fatal("replaced the original quote")
				}
				intent := orders.Intent{ClientOrderID: "two-books", QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: tc.priceB}
				var fill orders.Receipt
				apply(t.Context(), d.a, executeOrder(d.scope, intent, &fill)).check(t, nil, false)
				if fill.QuoteID != q.QuoteID || fill.Side != tc.side || fill.Quantity != req.Quantity || fill.Price != tc.priceB || fill.Amount != tc.amount || fill.Revision != 2 || fill.RemainingQuantity != "0" {
					t.Fatalf("unexpected execution %+v", fill)
				}

				row, err := db.New(d.b).ReadQuote(t.Context(), db.ReadQuoteParams{EntityID: d.scope.Entity, InstitutionID: d.scope.Institution, SubjectID: d.scope.Subject, QuoteID: q.QuoteID})
				requireOK(t, err)
				var evidence struct {
					BoardRevision int64
					Levels        []struct {
						Quantity, Price, Amount, UnitCost, BaseBPS, ExtraBPS, SpreadSource string
						Spot                                                               pricing.Reference
					}
				}
				requireOK(t, json.Unmarshal(row.Snapshot, &evidence))
				if row.PolicyRevision != 3 || row.ProductRevision != 1 || evidence.BoardRevision != 2 || !row.Closed || row.UsedQty != "0.2" || row.Revision != 2 || len(evidence.Levels) != 1 {
					t.Fatalf("unexpected quote versions or usage %+v, evidence %+v", row, evidence)
				}
				level := evidence.Levels[0]
				if level.Spot.Source != b || level.Spot.Version != 77 || level.Spot.PolicyRevision != 2 || level.Spot.Session != d.scope.Live[b] ||
					level.Spot.Rate != pricing.Ratio(tc.rate) || level.UnitCost != tc.rate || level.SpreadSource != "CUSTOMER_VENUE" || level.BaseBPS != "5" ||
					level.ExtraBPS != "0" || level.Quantity != req.Quantity || level.Price != tc.priceB || level.Amount != tc.amount {
					t.Fatalf("unexpected original level %+v", level)
				}
				fresh, err := db.New(d.b).ReadQuote(t.Context(), db.ReadQuoteParams{EntityID: d.scope.Entity, InstitutionID: d.scope.Institution, SubjectID: d.scope.Subject, QuoteID: next.QuoteID})
				requireOK(t, err)
				var updated struct {
					Levels []struct {
						Price, BaseBPS, SpreadSource string
						Spot                         pricing.Reference
					}
				}
				requireOK(t, json.Unmarshal(fresh.Snapshot, &updated))
				if len(updated.Levels) != 1 {
					t.Fatal("missing new quote evidence", updated)
				}
				winner := updated.Levels[0]
				if winner.Spot.Source != a || winner.Spot.Version != 31 || winner.Spot.Session != d.scope.Live[a] ||
					winner.Price != tc.priceA || winner.BaseBPS != "20" || winner.SpreadSource != "CUSTOMER_VENUE" {
					t.Fatalf("unexpected replacement route %+v", winner)
				}
				// The original source must also reach the actual risk event, not
				// just the displayed quote snapshot. The live book is now newer.
				source, err := json.Marshal(level.Spot)
				requireOK(t, err)
				expect(t, d.b, `EXISTS(SELECT FROM order_receipts r JOIN risk_events e
				 ON e.entity_id=r.entity_id AND e.kind='CLIENT' AND e.reference=r.trade_id::text
				 WHERE r.quote_id=$1 AND jsonb_array_length(e.payload->'Legs')=1
				 AND e.payload#>'{Legs,0,Source}'=$2::jsonb)`, q.QuoteID, source)
				expect(t, d.b, `EXISTS (SELECT FROM order_receipts r JOIN obligations o USING (entity_id,trade_id)
				 WHERE r.quote_id=$1 AND o.client_order_id=$2 AND r.receipt->>'Amount'=$3
				 AND CASE WHEN $4::text='BUY' THEN o.receive_currency='USDT' AND o.receivable=$3::text::numeric AND o.pay_currency='BTC' AND o.payable=0.2
				 ELSE o.receive_currency='BTC' AND o.receivable=0.2 AND o.pay_currency='USDT' AND o.payable=$3::text::numeric END)`, q.QuoteID, intent.ClientOrderID, tc.amount, tc.side)
			})
		}
	}
}

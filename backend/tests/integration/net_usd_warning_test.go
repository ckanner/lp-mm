//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// L07 uses a posted, signed USD balance. A BTC mark or the gross value
// of the whole portfolio cannot stand in for that balance.
func TestNetUSDWarning(t *testing.T) {
	for _, tc := range []struct{ name, increase, reduce, amount, net, left, direction string }{
		{"long", "BUY", "SELL", "7000", "7000", "3505", "LONG"},
		{"short", "SELL", "BUY", "6990", "-6990", "-3490", "SHORT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := opsSchema(t)
			ctx := t.Context()
			s, policy := configureOrders(t, d)
			key, product := anchorDefinition()
			changeFiat := func(enabled bool, prior int64) {
				t.Helper()
				apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
					return f.SetFiat(ctx, s.Entity, "USD", enabled, prior, "operator")
				}).check(t, nil, false)
			}
			changeFiat(true, 0)
			apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
			spot := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
			publishOrderBook(t, d, spot, s.Live[spot], 2, "69900", [2]string{"70000", "1"})
			policy.GlobalBPS, policy.Valuation.From = "0", "USD"
			policy.LongUSD, policy.ShortUSD = "7000", "6990"
			apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
			// Tighter spot-only limits must never be counted as fiat gates.
			direct := policy
			direct.LongUSD, direct.ShortUSD, direct.Valuation.From = "1", "1", "USDT"
			apply(ctx, d.a, tradingRule(s, spot.Pair, direct, 1)).check(t, nil, false)
			read := func(entity, expected string) {
				t.Helper()
				report := opsGet(t, d, netReader(entity), ops.Query{Resource: "risk"}, "").(ops.Risk)
				seen := 0
				for _, a := range report.Alerts {
					if strings.HasPrefix(a.ID, "USD-") {
						seen++
						wantText := map[string]string{"LONG": "净多头 ", "SHORT": "净空头 "}[expected] + tc.amount + " USD"
						if !strings.Contains(a.Text, wantText) {
							t.Fatal("wrong side or magnitude", a)
						}
						if a.ID != "USD-"+expected || a.Source != "美元净敞口" || !a.ObservedOnly || a.Since != report.AsOf || a.Reference != "USD_"+expected {
							t.Fatal("wrong denomination, direction or snapshot", a)
						}
					}
				}
				if (expected == "" && seen != 0) || (expected != "" && seen != 1) {
					t.Fatal("wrong number of USD warnings", expected, report.Alerts)
				}
			}
			quote := func(pair, side, qty string, want error) orders.Intent {
				t.Helper()
				q := orderQuote(t, d, s, orders.Request{Pair: pair, Side: side, Quantity: qty}, want)
				if want != nil {
					return orders.Intent{}
				}
				return orders.Intent{ClientOrderID: "dollar-" + side + "-" + strings.ReplaceAll(qty, ".", ""), QuoteID: q.QuoteID, Quantity: qty, SeenPrice: q.Levels[0].Price}
			}
			read(s.Entity, "")
			next := quote(key.Pair, tc.increase, "0.01", nil)
			opening := quote(key.Pair, tc.increase, "0.1", nil)
			var fill orders.Receipt
			apply(ctx, d.a, executeOrder(s, opening, &fill)).check(t, nil, false)
			if fill.Amount != tc.amount || fill.Pair != key.Pair || fill.Side != tc.increase {
				t.Fatal("unexpected opening", fill)
			}
			riskCurrencies(t, d, s.Entity).check(t, "USD", tc.net, "", "", "", "")
			// Even a previously issued quote rechecks the same limit at commit.
			quote(key.Pair, tc.increase, "0.01", orders.ErrLimit)
			apply(ctx, d.b, executeOrder(s, next, &fill)).check(t, orders.ErrLimit, false)
			quote(spot.Pair, tc.increase, "0.01", nil)
			quote(key.Pair, tc.reduce, "0.05", nil)
			read(s.Entity, tc.direction)
			read("neighbor", "")
			changeFiat(false, 1)
			read(s.Entity, "")
			changeFiat(true, 2)
			read(s.Entity, tc.direction)
			off := catalog.Product{}
			apply(ctx, d.a, instrumentWrite(key, off, 1, "operator")).check(t, nil, false)
			read(s.Entity, "")
			apply(ctx, d.a, instrumentWrite(key, product, 2, "operator")).check(t, nil, false)
			read(s.Entity, tc.direction)
			// Neither the latest threshold nor an older enabled revision of
			// an unrelated entity may govern the current entity's net.
			elsewhere, otherKey := s, key
			elsewhere.Entity, otherKey.Entity = "neighbor", "neighbor"
			apply(ctx, d.b, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
				return f.SetFiat(ctx, elsewhere.Entity, "USD", true, 0, "operator")
			}).check(t, nil, false)
			apply(ctx, d.b, instrumentWrite(otherKey, product, 0, "operator")).check(t, nil, false)
			strict := policy
			strict.LongUSD, strict.ShortUSD = "2", "2"
			apply(ctx, d.b, tradingRule(elsewhere, key.Pair, strict, 0)).check(t, nil, false)
			// The unrelated sequence overtakes, then ties our revision.
			apply(ctx, d.b, tradingRule(elsewhere, key.Pair, strict, 1)).check(t, nil, false)
			read(s.Entity, tc.direction)
			relaxed := policy
			relaxed.LongUSD, relaxed.ShortUSD = "7001", "6991"
			apply(ctx, d.a, tradingRule(s, key.Pair, relaxed, 1)).check(t, nil, false)
			read(s.Entity, "")
			// A second subject has a distinct policy. Updating the first one
			// must not erase the second one's alert. Then both must deduplicate.
			other := s
			other.Subject = "alt-user"
			apply(ctx, d.a, tradingRule(other, key.Pair, policy, 0)).check(t, nil, false)
			read(s.Entity, tc.direction)
			apply(ctx, d.a, tradingRule(s, key.Pair, relaxed, 2)).check(t, nil, false)
			read(s.Entity, tc.direction)
			apply(ctx, d.a, tradingRule(s, key.Pair, policy, 3)).check(t, nil, false)
			read(s.Entity, tc.direction)
			for _, include := range []bool{false, true} {
				row, err := db.New(d.a).RiskFrame(ctx, db.RiskFrameParams{Entity: s.Entity, IncludeWarnings: include})
				requireOK(t, err)
				var meta struct {
					USDLimits []struct{ LongUSD, ShortUSD string }
				}
				requireOK(t, json.Unmarshal(row.Summary, &meta))
				if meta.USDLimits == nil || !include && len(meta.USDLimits) != 0 ||
					include && (len(meta.USDLimits) != 1 || meta.USDLimits[0].LongUSD != "7000" || meta.USDLimits[0].ShortUSD != "6990") {
					t.Fatal("wrong scope or repeated thresholds", include, meta)
				}
			}
			read(s.Entity, tc.direction)
			partial := quote(key.Pair, tc.reduce, "0.05", nil)
			apply(ctx, d.b, executeOrder(s, partial, &fill)).check(t, nil, false)
			riskCurrencies(t, d, s.Entity).check(t, "USD", tc.left, "", "", "", "")
			read(s.Entity, "")
			quote(key.Pair, tc.increase, "0.01", nil)
			expect(t, d.a, "(SELECT count(*)=2 FROM order_receipts) AND NOT EXISTS(SELECT FROM venue_orders)")
		})
	}
}

// Exercise the approved option and versioned operations write, with an
// existing book balance held constant throughout the threshold change.
func TestNetUSDBoard(t *testing.T) {
	for _, tc := range []struct{ direction, increase, reduce string }{
		{"LONG", "BUY", "SELL"}, {"SHORT", "SELL", "BUY"},
	} {
		t.Run(tc.direction, func(t *testing.T) {
			b := prepareAnchor(t, true)
			d, s := b.database, b.scope
			for _, migration := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
				extendSchema(t, d, migration)
			}
			id := ops.ResourceID(s.Entity, "USD_"+tc.direction, s.Institution, s.Subject, anchoredPair)
			b.approval.Choices[id] = []string{"600", "800"}
			b.op.Grants = append(b.op.Grants, id)
			requireOK(t, b.importPolicy(t, b.approval))
			quote := func(side, qty string, want error) orders.Quote {
				t.Helper()
				return orderQuote(t, d, s, orders.Request{Pair: anchoredPair, Side: side, Quantity: qty}, want)
			}
			q := quote(tc.increase, "0.01", nil)
			var fill orders.Receipt
			intent := orders.Intent{ClientOrderID: "managed-opening", QuoteID: q.QuoteID, Quantity: "0.01", SeenPrice: q.Levels[0].Price}
			apply(t.Context(), d.a, executeOrder(s, intent, &fill)).check(t, nil, false)
			show := func(want bool) {
				t.Helper()
				r := opsGet(t, d, netReader(s.Entity), ops.Query{Resource: "risk"}, "").(ops.Risk)
				found := false
				for _, v := range r.Alerts {
					if strings.HasPrefix(v.ID, "USD-") {
						if found || v.ID != "USD-"+tc.direction || !strings.Contains(v.Text, fill.Amount+" USD") || !v.ObservedOnly || v.Since != r.AsOf {
							t.Fatal(v, fill.Amount)
						}
						found = true
					}
				}
				if found != want {
					t.Fatal("wrong alarm after board change", r.Alerts, fill)
				}
			}
			change := func(from, to string) {
				t.Helper()
				r := b.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)[0]
				if r.Value != from || !r.Editable || r.Pair != anchoredPair || r.Kind != "USD_"+tc.direction || r.Unit != "USD" {
					t.Fatal(r)
				}
				change := board.Change{OperationID: "managed-" + to, ResourceID: id, ExpectedVersion: r.Version, OldValue: from, Value: to, Reason: "recheck dollar gate"}
				result, e := b.call(t, change)
				requireOK(t, e)
				if result.OldValue != from || result.NewValue != to || result.Currency != "USD" {
					t.Fatal(result)
				}
			}
			show(false)
			quote(tc.increase, "0.001", nil)
			change("200000", "600")
			show(true)
			quote(tc.increase, "0.001", orders.ErrLimit)
			quote(tc.reduce, "0.001", nil)
			change("600", "800")
			show(false)
			// The warning clears. Only another small step fits below 800 USD.
			quote(tc.increase, "0.01", orders.ErrLimit)
			quote(tc.increase, "0.001", nil)
			expect(t, d.a, "(SELECT count(*)=1 FROM order_receipts) AND NOT EXISTS(SELECT FROM venue_orders)")
		})
	}
}

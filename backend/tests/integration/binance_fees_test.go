//go:build integration

package integration

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// T34 uses signed loopback REST, a subscription event, real PG19 and the
// same T16/21/22/24 flow as a normal dispatch. No exchange credentials.
func TestBinanceCommission(t *testing.T) {
	for _, tc := range []struct{ asset, fee, initial, net, base, quote, delta string }{
		{"BTC", "0.0001", "-0.1", "-0.0001", "10.0999", "993000", "0.0999"},
		{"USDT", "6.9999", "0.1", "0", "9.9", "1006992.9001", "-0.1"},
		{"BNB", "0.001", "-0.1", "-0.1", "", "", ""},
	} {
		t.Run(tc.asset, func(t *testing.T) {
			ctx := t.Context()
			d, _ := orderSchema(t)
			s, _ := configureOrders(t, d)
			r, api, sim := faultRoute(t, d, s, func(b *fixtureBridge) { b.feeAsset, b.fee = tc.asset, units(t, tc.fee) })
			x := riskFill(t, btcRisk, 77, tc.initial, "70000", 0)
			x.At = orderClock(t, d).Add(-time.Second)
			apply(ctx, d.a, riskPost(x)).check(t, nil, false)
			initial, err := api.ObserveAccount(ctx)
			if err != nil || len(initial.Balances) != 2 || initial.Balances[0].Available.String() != "10" || initial.Balances[1].Available.String() != "1000000" {
				t.Fatal(initial, err)
			}
			control := postgres.New(d.b)
			g := hedge.NewGate(s.Entity, "spot-1", "session-1")
			requireOK(t, g.Sync(ctx, control))
			var p postgres.HedgeResult
			apply(ctx, d.a, reserveHedge(r, &p)).check(t, nil, false)
			send := g.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, r, api).Claim, api, time.Now)
			issued, err := send.Dispatch(ctx, r.Intent)
			if err != nil || issued.State != venue.Filled || issued.Filled.String() != "0.1" {
				t.Fatal(issued, err)
			}
			e, fills, err := rWithClock(r).Recover(ctx, api, issued.Order)
			if err != nil || len(fills) != 1 || fills[0].FeeAsset != tc.asset || fills[0].Fee.String() != tc.fee {
				t.Fatal(e, fills, err)
			}
			report := hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "rest", Reference: "trades", Evidence: e, Fills: fills}
			if tc.asset == "BNB" {
				a := reported(t, d.b, report, hedge.Alert)
				if !a.Review || a.Reason != "INVALID_FILL" || sim.Stats().Writes != 1 {
					t.Fatal(a, sim.Stats())
				}
				expect(t, d.a, `(SELECT net=-0.1 FROM positions) AND (SELECT held=7000 AND spent=0 FROM hedge_holds)
 AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT count(*)=1 FROM hedge_review_accounts)`)
				x.ID, x.At = 78, orderClock(t, d)
				apply(ctx, d.a, riskPost(x)).check(t, nil, false)
				r.Intent.Trigger = "next"
				requireOK(t, apply(ctx, d.a, reserveHedge(r, &p)).err)
				if p.ID != 0 || sim.Stats().Writes != 1 {
					t.Fatal("unapproved fee account reused", p, sim.Stats())
				}
				t.Log("BNB not approved, no release or second send")
				return
			}
			reported(t, d.a, report, hedge.Applied)
			notice := binanceTradeNotice(t, api, e, fills[0])
			report.Channel, report.Sequence, report.Actor, report.Reference = hedge.Push, 1, "stream", "message"
			report.Evidence, report.Fills = notice.Summary, []venue.Fill{*notice.Last}
			reported(t, d.b, report, hedge.Duplicate)
			balances, err := api.ObserveAccount(ctx)
			if err != nil || balances.Started.Before(initial.Completed) || len(balances.Balances) != 2 ||
				balances.Balances[0].Available.String() != tc.base || balances.Balances[1].Available.String() != tc.quote {
				t.Fatal(balances, err)
			}
			for _, b := range balances.Balances {
				if b.Frozen.Sign() != 0 {
					t.Fatal("nonterminal hold", b)
				}
				stock := postgres.Stock{Entity: s.Entity, Venue: balances.Venue, Account: balances.Account, LedgerKey: "test-stock", Asset: b.Asset,
					Available: b.Available, Observed: balances.Started, Expires: balances.Started.Add(time.Minute)}
				apply(ctx, d.b, stockChange(stock, 1)).check(t, nil, false)
			}
			expect(t, d.a, `(SELECT net=$1::text::numeric FROM positions) AND (SELECT held=0 FROM hedge_holds)
 AND (SELECT count(*)=1 AND sum(quantity)=0.1 FROM venue_fills)
 AND (SELECT delta=$2::text::numeric FROM position_events WHERE venue_fill_id IS NOT NULL)
 AND (SELECT fee=$3::text::numeric AND asset=$4 FROM hedge_fill_costs)
 AND (SELECT count(*)=6 FROM entries e JOIN journals j ON j.id=e.journal_id WHERE j.event_kind='VENUE_FILL')
 AND (SELECT bool_and(i.available=a.balance AND NOT i.refresh_required) FROM hedge_inventory i
      JOIN ledger_accounts a ON a.entity_id=i.entity_id AND a.account_key=i.ledger_key AND i.asset=a.currency WHERE i.ledger_key='test-stock')`,
				tc.net, tc.delta, tc.fee, tc.asset)
			check, err := control.RebuildRisk(ctx, btcRisk)
			if err != nil || !check.Matches || sim.Stats().Writes != 1 {
				t.Fatal(check, err, sim.Stats())
			}
			t.Logf("V02/V06/V11/V12 account=%s trade=%s qty=%s delta=%s fee=%s %s net=%s BTC=%s USDT=%s writes=1", balances.Account, fills[0].TradeID, e.Filled.String(), tc.delta, tc.fee, tc.asset, tc.net, tc.base, tc.quote)
		})
	}
}

func binanceTradeNotice(t *testing.T, api *cex.Client, e venue.Evidence, f venue.Fill) cex.Notice {
	t.Helper()
	raw := fmt.Sprintf(`{"subscriptionId":5,"event":{"e":"executionReport","E":%d,"s":"BTCUSDT","c":%q,"S":%q,"o":"LIMIT","f":"IOC","q":%q,"p":%q,
 "x":"TRADE","X":"FILLED","r":"NONE","i":%s,"l":%q,"z":%q,"L":%q,"n":%q,"N":%q,"T":%d,"t":%s,"I":421}}`,
		e.At.UnixMilli(), e.Order.Key.ClientID, e.Order.Side, e.Order.Quantity.String(), e.Order.Limit.String(), e.OrderID,
		f.Quantity.String(), e.Filled.String(), f.Price.String(), f.Fee.String(), f.FeeAsset, f.At.UnixMilli(), f.TradeID)
	n, err := api.ExecutionReport(t.Context(), []byte(raw), 5, e.Order)
	if err != nil || n.Last == nil || *n.Last != f || n.Summary.OrderID != e.OrderID {
		t.Fatal(n, err)
	}
	return n
}

// RECON-01 compares net risk, while RECON-02 and the trading account
// compare gross execution. The fee is a separate debit to expense.
func TestBinanceNetReconciliation(t *testing.T) {
	d, _ := reconSchema(t)
	s, _ := configureOrders(t, d)
	bookBinanceCommission(t, d, s)
	c := capture(t, d, reconCapture("fee"))
	report := compare(t, d, recon.Request{Entity: s.Entity, CutID: c.ID, Reference: "check-fee", Actor: "operator", Owner: "finance"}, nil)
	for _, f := range report.Findings {
		if f.Check == recon.Movement || f.Check == recon.Trading || f.Check == recon.Rolling || f.Check == recon.Trial {
			t.Error(f)
		}
	}
	expect(t, d.a, `(SELECT net=-0.00005 FROM positions) AND (SELECT quantity=0.05 FROM venue_fills)
 AND (SELECT balance=0.00005 FROM ledger_accounts WHERE account_key='expense' AND currency='BTC')`)
}

func bookBinanceCommission(t *testing.T, d *database, s orders.Scope) {
	t.Helper()
	ctx := t.Context()
	r, api, sim := faultRoute(t, d, s, func(b *fixtureBridge) { b.feeAsset, b.fee = "BTC", units(t, "0.00005") })
	q := orderQuote(t, d, s, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "initial", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	apply(ctx, d.a, executeOrder(s, x, &orders.Receipt{})).check(t, nil, false)
	control := postgres.New(d.b)
	g := hedge.NewGate(s.Entity, "spot-1", "session-1")
	requireOK(t, g.Sync(ctx, control))
	apply(ctx, d.a, reserveHedge(r, &postgres.HedgeResult{})).check(t, nil, false)
	sender := g.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, r, api).Claim, api, time.Now)
	issued, err := sender.Dispatch(ctx, r.Intent)
	requireOK(t, err)
	e, fills, err := rWithClock(r).Recover(ctx, api, issued.Order)
	requireOK(t, err)
	reported(t, d.a, hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "rest", Reference: "checked", Evidence: e, Fills: fills}, hedge.Applied)
	if sim.Stats().Writes != 1 {
		t.Fatal("duplicate order")
	}
}

// A fee contradiction on one order invalidates inventory for other symbols
// on this account, including already queued sends and a newly acquired claim.
func TestBinanceFeeStopsAccount(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(fmt.Sprintf("claimed_%t", claimed), func(t *testing.T) {
			ctx := t.Context()
			d, _ := recoverySchema(t)
			control := postgres.New(d.b)
			epoch, err := control.ChangeExecution(ctx, startExecution())
			requireOK(t, err)
			stockFixture(t, d, "100")
			eth := risk.Key{Entity: btcRisk.Entity, Instrument: "ETH/USDT"}
			hedgePosition(t, d, btcRisk, 1, "-0.3")
			hedgePosition(t, d, eth, 2, "-0.3")
			a, b := hedgeRequest(t, d, btcRisk), hedgeRequest(t, d, eth)
			for _, r := range []postgres.HedgeRequest{a, b} {
				r.Routes[0].SendInterval = time.Microsecond
				r.Routes[0].FeeBasis = hedge.ReceiptFee
				var p postgres.HedgeResult
				apply(ctx, d.a, reserveHedge(r, &p)).check(t, nil, false)
			}
			first := hedgeReport(t, d, a)
			first.Fills[0].FeeAsset = "BNB"
			permit := hedge.Permit{Intent: b.Intent}
			if claimed {
				permit, err = control.AcquireHedge(ctx, b)
				requireOK(t, err)
			}
			requireOK(t, control.CheckHedgeWrite(ctx, epoch, "spot-1", permit))
			reported(t, d.a, first, hedge.Alert)
			if err = control.CheckHedgeWrite(ctx, epoch, "spot-1", permit); !errors.Is(err, venue.ErrUnavailable) {
				t.Fatal("queued send not fenced", err)
			}
			if !claimed {
				if _, err = control.AcquireHedge(ctx, b); !errors.Is(err, venue.ErrUnavailable) {
					t.Fatal("additional claim", err)
				}
			}
			expect(t, d.a, `(SELECT count(*)=1 FROM hedge_review_accounts)
                AND (SELECT count(*)=2 AND bool_and(held=original AND spent=0) FROM hedge_holds)
                AND NOT EXISTS(SELECT FROM venue_fills)`)
			raw, err := os.ReadFile("../../db/migrations/00018_spot_fees.sql")
			requireOK(t, err)
			_, down, _ := strings.Cut(string(raw), "-- +goose Down")
			code(t, d.migrate(ctx, down), "LP007")
		})
	}
}

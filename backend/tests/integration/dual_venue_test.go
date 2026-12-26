//go:build integration

package integration

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// L04. Both venues belong to the same managed customer trade. The two
// scenarios differ only in which response initially fails to reach the desk.
type dualVenue struct {
	b     *brokerTrial
	order orders.Receipt
	req   postgres.HedgeRequest
	sim   *simvenue.Simulator
	sent  venue.Evidence
	fxAt  time.Time
}

func startDualVenue(t *testing.T, lostSpot bool) dualVenue {
	t.Helper()
	ctx := t.Context()
	x, _ := prepareFXTrace(t, "fx")
	b := x.brokers[0]
	d := b.d
	order := x.place("dual-order", "0.02", "1000")
	if order.Pair != "BTC/EUR" || order.Side != "BUY" || order.Price != "50000" || order.Quantity != "0.02" || order.ClientOrderID != "dual-order" {
		t.Fatal("wrong customer receipt")
	}
	wakes, err := b.db.DueRisk(ctx, b.a.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 3)
	requireOK(t, err)
	if len(wakes) != 2 || wakes[0].Key != btcRisk || wakes[1].Key != b.r.Intent.Key || !wakes[0].At.Equal(order.FilledAt) || !wakes[1].At.Equal(order.FilledAt) {
		t.Fatal("expected independent wakes at the customer fill", wakes)
	}

	// The broker sees the actual NewOrderSingle on the loopback FIX link.
	b.submit()
	if !lostSpot {
		requireOK(t, b.peer.Close())
		if b.link.Read(ctx) == nil {
			t.Fatal("missing broker disconnect")
		}
	}
	req := hedgeContract(t, btcRisk, 1)
	req.Intent.Trigger = order.ClientOrderID
	req.Routes[0].Revision = 1
	req.Routes[0].FeeRate = riskUnits(t, "0")
	req.Routes[0].Rules.Price.Max = units(t, "100000")
	req.Risk.Bid, req.Risk.Ask = units(t, "55940"), units(t, "55945")
	req.Risk.USDPerBase = flat(t, "70000")
	req.Marks[b.a.Pair] = flat(t, "1.12")
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	if plan.Decision.Sendable.String() != "0.02" {
		t.Fatal("wrong spot reservation")
	}
	cfg := simvenue.Fixture(72)
	cfg.Venue, cfg.Account, cfg.Start, cfg.Now = "alpha", "demo", time.Now(), time.Now
	cfg.BaseBalance, cfg.QuoteBalance, cfg.FillStep = units(t, "2"), units(t, "200000"), req.Routes[0].Rules.Quantity.Step
	cfg.Book.Bids = []venue.Level{{Price: req.Risk.Bid, Quantity: units(t, "1000000")}}
	cfg.Book.Asks = []venue.Level{{Price: req.Risk.Ask, Quantity: units(t, "1")}}
	if lostSpot {
		cfg.Mode, cfg.EmptyLookups = simvenue.LostReply, 1
	}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	sender := b.control.Bind(postgres.New(d.b).CheckHedgeWrite, dispatchFixture(d.a, req, sim).Claim, sim, time.Now)
	sent, err := sender.Dispatch(ctx, req.Intent)
	if lostSpot {
		if !errors.Is(err, venue.ErrUnknown) || sent.State != venue.Unknown || sent.OrderID != "" {
			t.Fatal("lost spot response must not be a fill", err)
		}
	} else {
		requireOK(t, err)
		if sent.State != venue.Filled {
			t.Fatal("missing direct spot fill")
		}
	}
	if sent.Order.Key.ClientID != req.Intent.ClientID() || sent.Order.Side != venue.Buy || sent.Order.Quantity.String() != "0.02" || sent.Order.Limit.String() != "55945" {
		t.Fatal("wrong order on the spot wire")
	}
	return dualVenue{b: b, order: order, req: req, sim: sim, sent: sent}
}

// Check all amounts while both original orders are present, with either one
// outstanding and after both have been reconciled. Hedge fills never discharge
// the customer's settlement obligation.
func (v dualVenue) check(t *testing.T, spotDone, fxDone bool) ops.Trace {
	t.Helper()
	b, d := v.b, v.b.d
	tr := opsGet(t, d, opsAdmin(), ops.Query{Resource: "traces", ID: v.order.OrderID}, "").(ops.Trace)
	if tr.Pair != v.order.Pair || tr.OrderID != v.order.OrderID || tr.QuoteID != v.order.QuoteID || tr.Amount != "1000" || tr.Quantity != "0.02" ||
		len(tr.Legs) != 3 || tr.Legs[0].Type != "ANCHOR" || len(tr.Legs[0].External) != 0 ||
		tr.Legs[1].Type != "FX" || tr.Legs[1].Pair != b.a.Pair || len(tr.Legs[1].External) != 1 ||
		tr.Legs[2].Type != "SPOT" || tr.Legs[2].Pair != btcRisk.Instrument || len(tr.Legs[2].External) != 1 {
		t.Fatal("missing or unrelated legs on the original customer order")
	}
	fx, spot := tr.Legs[1].External[0], tr.Legs[2].External[0]
	if fx.Side != "SELL" || fx.Venue != b.a.Venue || fx.Requested != "1000" || spot.Side != "BUY" || spot.Venue != "alpha" || spot.Requested != "0.02" || fx.ID == spot.ID {
		t.Fatal("wrong directions, sizes or venues")
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM customer_trades)
 AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT i.client_order_id=$1 AND 'O'||r.trade_id=$6 AND 'F'||r.fill_id=$7 AND r.quote_id=$8
      FROM order_receipts r JOIN order_intents i ON i.id=r.intent_id)
 AND (SELECT count(*)=1 FROM obligations)
 AND (SELECT NOT released AND received=0 AND delivered=0 AND receivable=1000 AND payable=0.02
      AND receive_currency='EUR' AND pay_currency='BTC' AND client_order_id=$1 FROM settlement_status)
 AND (SELECT used=1120 FROM capacity_usage) AND (SELECT consumed=1120 FROM daily_limits)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=2 FROM venue_orders)
 AND (SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM fx_dispatches)
 AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D')
 AND (SELECT count(*)=1 FROM hedge_plans)
 AND (SELECT 'H-'||id=$2 AND plan_id IS NOT NULL AND pair='BTC/USDT' AND quantity=0.02 AND limit_price=55945
        FROM venue_orders WHERE client_order_id=$3)
 AND (SELECT 'H-'||id=$4 AND fx_reference IS NOT NULL AND pair='EUR/USD' AND quantity=1000 AND limit_price=1.119
        FROM venue_orders WHERE client_order_id=$5)`, v.order.ClientOrderID, spot.ID, v.req.Intent.ClientID(), fx.ID, b.r.Intent.ClientID(),
		v.order.OrderID, v.order.FillID, v.order.QuoteID)

	// Independent expected postings for the customer's trade and each fill.
	lines := map[[5]string]bool{
		{v.order.OrderID, "EUR", "1000", "settle", "desk"}: true,
		{v.order.OrderID, "BTC", "0.02", "desk", "settle"}: true,
	}
	fills := 0
	if spotDone {
		if spot.State != "FILLED" || spot.Held != "0" || spot.Confirmed != "0.02" || len(spot.Fills) != 1 || spot.Fills[0].Price != "55945" || spot.Fills[0].Quantity != "0.02" || spot.Fills[0].FillID != "sim-72-1-1" {
			t.Fatal("wrong spot fill", spot)
		}
		assertPending(t, d.b, btcRisk, "0", "0")
		riskCheck(t, d.b, btcRisk, "0", "0", "0")
		expect(t, d.b, `(SELECT asset='USDT' AND original=1118.9 AND held=0 AND spent=1118.9 FROM hedge_holds)
 AND (SELECT closed AND NOT manual FROM hedge_recovery_queue)
 AND (SELECT balance=2.02 FROM ledger_accounts WHERE account_key='inventory' AND currency='BTC')
 AND (SELECT balance=198881.1 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')`)
		fills++
		id := spot.Fills[0].FillID
		lines[[5]string{id, "BTC", "0.02", "inventory", "desk"}] = true
		lines[[5]string{id, "USDT", "1118.9", "desk", "inventory"}] = true
	} else {
		if spot.State != "UNVERIFIED" || spot.Held != "0.02" || spot.Confirmed != "0" || len(spot.Fills) != 0 {
			t.Fatal("unknown spot order released or booked", spot)
		}
		assertPending(t, d.b, btcRisk, "0.02", "0")
		riskCheck(t, d.b, btcRisk, "-0.02", "55945", "0")
		expect(t, d.b, `(SELECT asset='USDT' AND original=1118.9 AND held=1118.9 AND spent=0 FROM hedge_holds)
 AND (SELECT NOT closed AND NOT manual FROM hedge_recovery_queue)
 AND (SELECT balance=2 FROM ledger_accounts WHERE account_key='inventory' AND currency='BTC')
 AND (SELECT balance=200000 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')`)
	}
	if fxDone {
		if fx.State != "FILLED" || fx.Held != "0" || fx.Confirmed != "1000" || len(fx.Fills) != 1 || fx.Fills[0].Price != "1.119" || fx.Fills[0].Quantity != "1000" || fx.Fills[0].FillID != v.fxAt.Format("20060102")+"-EUR1" {
			t.Fatal("wrong FX fill", fx)
		}
		assertPending(t, d.b, b.r.Intent.Key, "0", "0")
		riskCheck(t, d.b, b.r.Intent.Key, "0", "0", "0.1")
		expect(t, d.b, `NOT EXISTS (SELECT FROM fx_broker_holds)
 AND (SELECT balance=-1000 FROM ledger_accounts WHERE account_key=$1 AND currency='EUR')
 AND (SELECT balance=1118.9 FROM ledger_accounts WHERE account_key=$1 AND currency='USD')
 AND (SELECT balance=0.1 FROM ledger_accounts WHERE account_key='expense' AND currency='USD')`, b.a.Position)
		fills++
		id := fx.Fills[0].FillID
		lines[[5]string{id, "EUR", "1000", "desk", b.a.Position}] = true
		lines[[5]string{id, "USD", "1119", b.a.Position, "desk"}] = true
		lines[[5]string{id, "USD", "0.1", "expense", b.a.Position}] = true
	} else {
		if fx.State != "UNVERIFIED" || fx.Held != "1000" || fx.Confirmed != "0" || len(fx.Fills) != 0 {
			t.Fatal("unknown broker order released or booked", fx)
		}
		assertPending(t, d.b, b.r.Intent.Key, "0", "1000")
		riskCheck(t, d.b, b.r.Intent.Key, "1000", "1.1189", "0")
		expect(t, d.b, `(SELECT client_order_id=$1 AND credit=1000 AND margin=20 AND fee_cap=0.1 FROM fx_broker_holds)
 AND NOT EXISTS (SELECT FROM ledger_accounts WHERE account_key=$2 AND balance<>0)
 AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='expense' AND currency='USD')`, b.r.Intent.ClientID(), b.a.Position)
	}
	expect(t, d.b, `(SELECT count(*)=$1 FROM venue_fills) AND (SELECT count(*)=$1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT count(*)=$1 FROM hedge_fill_costs) AND (SELECT count(*)=$1 FROM risk_events WHERE kind='VENUE')
 AND (SELECT balance=200 FROM ledger_accounts WHERE account_key=$2 AND currency='USD')`, fills, b.a.Collateral)
	if len(tr.Evidence) != fills || len(tr.Entries) != len(lines) {
		t.Fatal("unexpected evidence or journal count", len(tr.Evidence), len(tr.Entries))
	}
	for _, entry := range tr.Entries {
		key := [5]string{entry.Source, entry.Asset, entry.Amount, entry.Debit, entry.Credit}
		if !lines[key] {
			t.Fatal("duplicate or misdirected posting", entry)
		}
		delete(lines, key)
	}
	return tr
}

func sameDualEvidence(t *testing.T, before, after ops.Trace) {
	t.Helper()
	if !reflect.DeepEqual(before.Entries, after.Entries) || !reflect.DeepEqual(before.Evidence, after.Evidence) {
		t.Fatal("late reports changed the original financial facts")
	}
	for _, i := range []int{1, 2} {
		a, b := before.Legs[i].External[0], after.Legs[i].External[0]
		if a.ID != b.ID || !reflect.DeepEqual(a.Fills, b.Fills) {
			t.Fatal("changed external order or fills on replay")
		}
	}
}

func TestDualVenue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lostSpot bool
	}{{"spot-reply-lost", true}, {"fx-link-lost", false}} {
		t.Run(tc.name, func(t *testing.T) {
			v := startDualVenue(t, tc.lostSpot)
			b := v.b
			d := b.d
			ctx := t.Context()
			v.check(t, false, false)
			worker := fixtureRecovery(t, postgres.New(d.b), v.req, v.sim)
			fxSeq := 2
			if tc.lostSpot {
				v.sim.Reconnect()
				first := nextProbe(t, worker)
				if first.Order != v.sent.Order || first.Attempt != 1 || first.Reason != hedge.Empty || first.Manual || first.Assessment.Outcome != hedge.Verify {
					t.Fatal("an empty lookup is not a fill", first)
				}
			} else {
				fills, err := v.sim.Fills(ctx, v.sent.Order.Key)
				requireOK(t, err)
				spot := hedge.Report{Intent: v.req.Intent, Channel: hedge.Push, Sequence: 1, Actor: "receiver", Reference: "spot-push", Evidence: v.sent, Fills: fills}
				reported(t, d.b, spot, hedge.Applied)
				before := v.check(t, true, false)
				reported(t, d.b, spot, hedge.Duplicate)
				sameDualEvidence(t, before, v.check(t, true, false))
				b.connect(2)
				b.lookup()
				b.apply(b.exec(3, "0", "I", "0", "1000", "0", "", "", brokerNow(), false))
				expect(t, d.b, `(SELECT state='ACCEPTED' AND outcome='STATUS' FROM fx_trade_received WHERE event_type='I')
 AND (SELECT credit=1000 AND margin=20 AND fee_cap=0.1 FROM fx_broker_holds) AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT used=1120 FROM capacity_usage) AND (SELECT consumed=1120 FROM daily_limits)`)
				assertPending(t, d.b, b.r.Intent.Key, "0", "1000")
				riskCheck(t, d.b, b.r.Intent.Key, "1000", "1.1189", "0")
				fxSeq = 4
			}
			v.fxAt = brokerNow()
			fxReport := func(replay bool) string {
				return b.exec(fxSeq, "EUR1", "F", "2", "0", "1000", "1000", "0.10", v.fxAt, replay)
			}
			b.apply(fxReport(false))
			if tc.lostSpot {
				before := v.check(t, false, true)
				b.apply(fxReport(true))
				sameDualEvidence(t, before, v.check(t, false, true))
				recovered := nextProbe(t, worker)
				if recovered.Order != v.sent.Order || recovered.Attempt != 2 || recovered.Reason != hedge.Received || recovered.Assessment.Outcome != hedge.Applied || recovered.Manual {
					t.Fatal("original spot order was not recovered", recovered)
				}
			}
			before := v.check(t, true, true)
			if tc.lostSpot {
				evidence, fills, err := rWithClock(v.req).Recover(ctx, v.sim, v.sent.Order)
				requireOK(t, err)
				spot := hedge.Report{Intent: v.req.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "spot-recheck", Evidence: evidence, Fills: fills}
				reported(t, d.b, spot, hedge.Duplicate)
			} else {
				b.apply(fxReport(true))
			}
			after := v.check(t, true, true)
			sameDualEvidence(t, before, after)
			for _, leg := range after.Legs[1:] {
				fromVenue := opsGet(t, d, opsAdmin(), ops.Query{Resource: "traces", ID: leg.External[0].ID}, "").(ops.Trace)
				if fromVenue.OrderID != v.order.OrderID || !reflect.DeepEqual(fromVenue.Legs, after.Legs) {
					t.Fatal("external order did not lead back to the original customer order")
				}
				sameDualEvidence(t, after, fromVenue)
			}
			want := simvenue.Stats{Sends: 1, Writes: 1, FillQueries: 1}
			fxChecks := 1
			if tc.lostSpot {
				want.Lookups, want.FillQueries, fxChecks = 3, 2, 0
			}
			if got := v.sim.Stats(); got != want {
				t.Fatal("unexpected spot calls", got, want)
			}
			expect(t, d.b, `(SELECT count(*)=$1 FROM fx_trade_sent WHERE kind='H')
 AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE')
 AND (SELECT count(*)=1 FROM hedge_reports WHERE outcome='DUPLICATE')`, fxChecks)
		})
	}
}

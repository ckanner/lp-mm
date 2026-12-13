//go:build integration

package integration

import (
	"reflect"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// The side is the customer's. The desk is short BTC and long ETH, so
// adding signed USD instead of gross notional would hide the exposure.
type limitMarket struct {
	dualPair
	increase, reduce, half string
}

func positionLimitSetup(t *testing.T, single, gross string) (*database, orders.Scope, limitMarket, limitMarket) {
	t.Helper()
	btc := limitMarket{dualPair{"BTC", "0.1", "99", "100"}, "BUY", "SELL", "0.05"}
	eth := limitMarket{dualPair{"ETH", "0.2", "49.5", "50"}, "SELL", "BUY", "0.1"}
	d, _ := opsSchema(t)
	s, _, _ := dualPairSetup(t, d, btc.dualPair, eth.dualPair)
	// Reuse the two independent books and frozen primary clock of S04.
	// Its tight credit line must not be the reason either trade is refused.
	apply(t.Context(), d.a, limitsFor("client", 2, credit("1000"))).check(t, nil, false)
	for pair, c := range s.Controls {
		c.Config.Long.MaxUSD, c.Config.Short.MaxUSD = units(t, single), units(t, single)
		c.Config.MaxGrossUSD = units(t, gross)
		s.Controls[pair] = c
	}
	return d, s, btc, eth
}

func (m limitMarket) intent(t *testing.T, d *database, s orders.Scope, id, side, quantity string) orders.Intent {
	t.Helper()
	q := orderQuote(t, d, s, orders.Request{Pair: m.pair(), Side: side, Quantity: quantity}, nil)
	price := m.ask
	if side == "SELL" {
		price = m.bid
	}
	if q.Pair != m.pair() || q.Side != side || q.UsedQuantity != "0" || q.Revision != 1 ||
		!slices.Contains(q.Levels, orders.Level{Quantity: quantity, Price: price}) {
		t.Fatal("unexpected executable quote", q)
	}
	return orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: quantity, SeenPrice: price}
}

func fillLimitOrder(t *testing.T, d *database, s orders.Scope, x orders.Intent) orders.Receipt {
	t.Helper()
	var r orders.Receipt
	apply(t.Context(), d.a, executeOrder(s, x, &r)).check(t, nil, false)
	if r.ClientOrderID != x.ClientOrderID || r.QuoteID != x.QuoteID || r.Quantity != x.Quantity || r.Price != x.SeenPrice || r.UsedQuantity != x.Quantity {
		t.Fatal("unexpected customer execution", r)
	}
	return r
}

// Inspect the persisted decision for the last fill. Quotes may check a
// newer portfolio, but must never rewrite the previous decision.
func (m limitMarket) check(t *testing.T, d *database, net, other string, blocked bool) {
	t.Helper()
	expect(t, d.b, `EXISTS(SELECT FROM positions p
 JOIN risk_actions a ON (a.entity_id,a.instrument,a.id,a.revision)=(p.entity_id,p.instrument,p.control_id,p.revision)
 JOIN risk_legs l ON (l.entity_id,l.instrument,l.revision,l.net)=(p.entity_id,p.instrument,p.revision,p.net)
 WHERE p.entity_id='issuer' AND p.instrument=$1 AND p.net=$2::text::numeric AND NOT p.stopped
 AND a.detail->>'net'=$2 AND a.detail->>'other_usd'=$3
 AND (a.detail->>'alarm')::boolean=$4
 AND (a.detail->>'block_buy')::boolean=($4 AND p.net>0)
 AND (a.detail->>'block_sell')::boolean=($4 AND p.net<0))`, m.pair(), net, other, blocked)
}

func positionLimitFacts(t *testing.T, d *database, n int, used string) {
	t.Helper()
	expect(t, d.b, `(SELECT count(*)=$1 FROM order_intents)
 AND (SELECT count(*)=$1 FROM order_receipts) AND (SELECT count(*)=$1 FROM customer_trades)
 AND (SELECT count(*)=$1 FROM quote_usage WHERE used<>0 OR closed OR revision<>1)
 AND (SELECT count(*)=$1 FROM budget_claims) AND (SELECT count(*)=$1 FROM budget_decisions)
 AND (SELECT count(*)=$1 AND sum(amount)=$2::text::numeric FROM capacity_holds)
 AND (SELECT ceiling=1000 AND used=$2::text::numeric FROM capacity_usage)
 AND (SELECT consumed=$2::text::numeric FROM daily_limits)
 AND (SELECT count(*)=$1 FROM obligations) AND (SELECT count(*)=$1 FROM position_events)
 AND (SELECT count(*)=$1 FROM hedge_tasks) AND (SELECT count(*)=$1 FROM risk_events)
 AND (SELECT count(*)=$1 FROM risk_legs) AND (SELECT count(*)=$1 FROM risk_actions)
 AND (SELECT count(*)=$1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=4*$1 FROM entries e JOIN journals j ON (j.entity_id,j.id)=(e.entity_id,e.journal_id) WHERE j.event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY currency HAVING sum(balance)<>0)`, n, used)
}

// P08. Only the marked instrument limit binds. A reducing trade still
// consumes credit. It cannot release any earlier unsettled obligation.
func TestOrderNotionalRecovery(t *testing.T) {
	for _, side := range []string{"BUY", "SELL"} {
		t.Run(side, func(t *testing.T) {
			d, s, btc, eth := positionLimitSetup(t, "10", "100")
			m, net, left, used, after := btc, "-0.1", "-0.05", "9.9", "14.8"
			if side == "SELL" {
				m, net, left, used, after = eth, "0.2", "0.1", "9.8", "14.75"
			}
			open := m.intent(t, d, s, "open", side, m.quantity)
			old := m.intent(t, d, s, "more", side, m.quantity)
			r := fillLimitOrder(t, d, s, open)
			m.check(t, d, net, "0", true)
			orderQuote(t, d, s, orders.Request{Pair: m.pair(), Side: side, Quantity: m.half}, orders.ErrLimit)
			apply(t.Context(), d.b, executeOrder(s, old, &orders.Receipt{})).check(t, orders.ErrLimit, false)
			dualPairReplay(t, d, s, open, old, r)
			positionLimitFacts(t, d, 1, used)
			fillLimitOrder(t, d, s, m.intent(t, d, s, "reduce", m.reduce, m.half))
			m.check(t, d, left, "0", false)
			m.intent(t, d, s, "resumed", side, m.half)
			positionLimitFacts(t, d, 2, after)
		})
	}
}

// P09. Start with USD 5 on each instrument. Both USD 10 increases
// individually fit. A stale decision would accept USD 30 in aggregate.
func TestOrderPortfolioContention(t *testing.T) {
	for _, tc := range []struct {
		name, ceiling      string
		ethFirst, rollback bool
	}{
		{"btc-first", "20", false, false},
		{"eth-first", "20", true, false},
		{"projected", "21", false, false},
		{"rollback", "20", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, s, first, second := positionLimitSetup(t, "100", tc.ceiling)
			for _, m := range []limitMarket{first, second} {
				fillLimitOrder(t, d, s, m.intent(t, d, s, "start-"+m.base, m.increase, m.half))
			}
			if tc.ethFirst {
				first, second = second, first
			}
			win := first.intent(t, d, s, "add-"+first.base, first.increase, first.quantity)
			lose := second.intent(t, d, s, "add-"+second.base, second.increase, second.quantity)
			var booked, waiting orders.Receipt
			// The holder cannot commit until pg_blocking_pids sees the waiter.
			_, out := d.contend(t, executeOrder(s, win, &booked), executeOrder(s, lose, &waiting), tc.rollback)
			if tc.rollback {
				out.check(t, nil, false)
				first, second, win, lose, booked = second, first, lose, win, waiting
			} else {
				out.check(t, orders.ErrLimit, false)
				if !reflect.DeepEqual(waiting, orders.Receipt{}) {
					t.Fatal("refused trade returned a receipt")
				}
			}
			dualPairReplay(t, d, s, win, lose, booked)
			net, other, left, used := "-0.15", "0.1", "-0.05", "19.75"
			if first.base == "ETH" {
				net, other, left, used = "0.3", "-0.05", "0.1", "19.65"
			}
			first.check(t, d, net, "5", tc.ceiling == "20")
			if tc.ceiling == "21" {
				// USD 1 still fits. Mark the existing BTC short from 100
				// to 110 without changing the positions or configured cap.
				// Gross is now 21.50 and each instrument is still below 100.
				first.intent(t, d, s, "fits", first.increase, "0.01")
				// Same ETH price and same USD 0.50 increase on both sides
				// of the mark change. Only BTC's USD conversion moves.
				oldETH := second.intent(t, d, s, "eth-before-mark", second.increase, "0.01")
				positionLimitFacts(t, d, 3, used)
				c := s.Controls[btcRisk.Instrument]
				c.USDPerBase = units(t, "110")
				s.Controls[btcRisk.Instrument] = c
				orderQuote(t, d, s, orders.Request{Pair: second.pair(), Side: second.increase, Quantity: oldETH.Quantity}, orders.ErrLimit)
				var rejected orders.Receipt
				apply(t.Context(), d.b, executeOrder(s, oldETH, &rejected)).check(t, orders.ErrLimit, false)
				if !reflect.DeepEqual(rejected, orders.Receipt{}) {
					t.Fatal("stale ETH quote unexpectedly filled after BTC revaluation")
				}
				dualPairReplay(t, d, s, win, oldETH, booked)
				positionLimitFacts(t, d, 3, used)
			}
			for _, m := range []limitMarket{first, second} {
				orderQuote(t, d, s, orders.Request{Pair: m.pair(), Side: m.increase, Quantity: m.half}, orders.ErrLimit)
				m.intent(t, d, s, "can-reduce", m.reduce, m.half)
			}
			positionLimitFacts(t, d, 3, used)
			fillLimitOrder(t, d, s, first.intent(t, d, s, "reduce", first.reduce, first.quantity))
			first.check(t, d, left, "5", false)
			second.intent(t, d, s, "resumed", second.increase, second.quantity)
			positionLimitFacts(t, d, 4, "29.55")
			// The untouched position still carries its original, pre-race decision.
			second.check(t, d, other, map[string]string{"BTC": "0", "ETH": "5"}[second.base], false)
		})
	}
}

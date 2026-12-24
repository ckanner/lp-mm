//go:build integration

package integration

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
)

// Independent synthetic markets for each customer side. Keep the standard
// 10 bps spread: buy rounds up and sell rounds down to 546702 HKD per BTC.
func hkdQuote(t *testing.T, d *database, side string) (orders.Scope, orders.Policy, orders.Intent) {
	t.Helper()
	ctx := t.Context()
	s, p := configureOrders(t, d)
	for _, a := range []postgres.Account{
		{Key: "settle", Category: "CLIENT", Owner: "client", Subaccount: "trade", Currency: "HKD"},
		{Key: "desk", Category: "TRADING", Owner: "issuer", Subaccount: "main", Currency: "HKD"},
		{Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "HKD"},
		{Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "BTC"},
		{Key: "cash", Category: "BANK", Owner: "bank", Subaccount: "main", Currency: "HKD"},
		{Key: "capital", Category: "EQUITY", Owner: "issuer", Subaccount: "main", Currency: "HKD"},
	} {
		a.Entity = s.Entity
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	}
	opening := postgres.Journal{Entity: s.Entity, Kind: "OPENING", Reference: "bank-hkd", Purpose: "fixture", Actor: "operator",
		Lines: []postgres.Entry{{Account: "cash", Currency: "HKD", Side: "D", Amount: "100000"}, {Account: "capital", Currency: "HKD", Side: "C", Amount: "100000"}}}
	apply(ctx, d.a, post(opening)).check(t, nil, false)
	k, product, _ := catalogFixture(t)
	k.Pair, product.FX = "BTC/HKD", "USD/HKD"
	product.Settlement.Source, product.Settlement.HoldingLimit = "observed", "300000"
	apply(ctx, d.a, instrumentWrite(k, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, s.Entity, "HKD", true, 0, "operator")
	}).check(t, nil, false)

	spot := market.Source{Venue: "alpha", Pair: product.Spot}
	fx := market.Source{Venue: "broker", Pair: product.FX}
	feed := feedPolicy()
	feed.TTL = time.Minute
	apply(ctx, d.a, configureMarket(fx, feed, 0)).check(t, nil, false)
	gen, err := postgres.New(d.a).OpenFeed(ctx, fx)
	requireOK(t, err)
	s.Live[fx] = gen
	if side == "BUY" {
		publishOrderBook(t, d, spot, s.Live[spot], 2, "70010", [2]string{"70019.98", "1"})
		publishOrderBook(t, d, fx, gen, 1, "7.79", [2]string{"7.8", "200000"})
	} else {
		// Two cent-priced bids give a volume-weighted 70160.1602 for 0.10 BTC.
		book := market.Snapshot{Origin: market.SyntheticOrigin, Peg: evenPeg(t, orderClock(t, d)), Source: spot, Session: s.Live[spot], Version: 2, At: orderClock(t, d),
			Bids: []market.Level{{Price: units(t, "70160.17"), Quantity: units(t, "0.002")}, {Price: units(t, "70160.16"), Quantity: units(t, "1")}},
			Asks: []market.Level{{Price: units(t, "70170"), Quantity: units(t, "1")}}}
		requireOK(t, postgres.New(d.a).PublishBook(ctx, book))
		publishOrderBook(t, d, fx, gen, 1, "7.8", [2]string{"7.81", "200000"})
	}
	p.Routes = append(p.Routes, orders.Route{Venue: fx.Venue, Pair: fx.Pair, Account: "broker", Inventory: "margin"})
	c := s.Controls[spot.Pair]
	c.USDPerBase, c.USDPerQuote = flat(t, "1"), units(t, "0.128205128205128205")
	c.Config.Long.MaxQuantity, c.Config.Short.MaxQuantity = units(t, "200000"), units(t, "200000")
	s.Controls[fx.Pair] = c
	s.BrokerLimits = map[market.Source]orders.BrokerLimit{fx: {Base: units(t, "100000"), Quote: units(t, "200000"), At: c.At, Until: c.Until}}
	apply(ctx, d.a, tradingRule(s, k.Pair, p, 0)).check(t, nil, false)
	q := orderQuote(t, d, s, orders.Request{Pair: k.Pair, Side: side, Quantity: "0.1"}, nil)
	if q.Pair != k.Pair || q.Side != side || len(q.Levels) < 2 || q.Levels[1] != (orders.Level{Quantity: "0.1", Price: "546702"}) {
		t.Fatal("wrong executable HKD tier", q)
	}
	return s, p, orders.Intent{ClientOrderID: "trade-hkd", QuoteID: q.QuoteID, Quantity: "0.1", SeenPrice: q.Levels[1].Price}
}

type hkdStep struct {
	kind                                             funding.Kind
	detail, currency, qty, stage, incoming, outgoing string
}

func TestSettlementHKDMirror(t *testing.T) {
	for _, tc := range []struct {
		side, receive, pay, receivable, payable, bank, venue string
		steps                                                []hkdStep
	}{
		{"BUY", "HKD", "BTC", "54670.2", "0.1", "154670.2", "1.9", []hkdStep{
			{funding.Receipt, "one", "HKD", "30000", "PART_RECEIVED", "24670.2", "0.1"},
			{funding.Receipt, "two", "HKD", "24670.2", "WAIT_DELIVERY", "0", "0.1"},
			{funding.Delivery, "coin", "BTC", "0.1", "SETTLED", "0", "0"},
		}},
		{"SELL", "BTC", "HKD", "0.1", "54670.2", "45329.8", "2.1", []hkdStep{
			{funding.Receipt, "coin", "BTC", "0.1", "WAIT_DELIVERY", "0", "54670.2"},
			{funding.Delivery, "one", "HKD", "30000", "PART_DELIVERED", "0", "24670.2"},
			{funding.Delivery, "two", "HKD", "24670.2", "SETTLED", "0", "0"},
		}},
	} {
		t.Run(tc.side, func(t *testing.T) {
			d, _ := orderSchema(t)
			s, _, intent := hkdQuote(t, d, tc.side)
			ctx := t.Context()
			var r orders.Receipt
			apply(ctx, d.a, executeOrder(s, intent, &r)).check(t, nil, false)
			if r.ClientOrderID != intent.ClientOrderID || r.QuoteID != intent.QuoteID || r.Side != tc.side || r.Pair != "BTC/HKD" ||
				r.Quantity != "0.1" || r.Price != "546702" || r.Amount != "54670.2" || r.Replay || r.Mismatch {
				t.Fatal("wrong HKD execution", r)
			}
			k := settlement.Key{Entity: s.Entity, Institution: s.Institution}
			var proof postgres.AdmissionProof
			requireOK(t, d.b.QueryRow(ctx, `SELECT o.id,b.evidence FROM obligations o
 JOIN order_receipts r ON (r.entity_id,r.trade_id)=(o.entity_id,o.trade_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 WHERE o.client_order_id=$1 AND 'O'||r.trade_id=$2 AND 'F'||r.fill_id=$3 AND r.quote_id=$4
 AND b.notional=7009 AND h.currency='USD' AND h.amount=7009`,
				r.ClientOrderID, r.OrderID, r.FillID, r.QuoteID).Scan(&k.ObligationID, &proof))
			control := s.Controls["USD/HKD"]
			if proof.FX != (capacity.Valuation{From: "HKD", Into: "USD", Rate: "0.128205128205128205", Source: "fixture", Revision: 1, FromUS: control.At.UnixMicro(), UntilUS: control.Until.UnixMicro()}) || proof.Pair != r.Pair || proof.Side != tc.side || proof.Cash != r.Amount || proof.Quantity != r.Quantity {
				t.Fatal("execution-time valuation did not survive admission", proof)
			}

			// A later valuation must not affect the original USD release.
			control.USDPerQuote = units(t, "0.13")
			s.Controls["USD/HKD"] = control
			orderQuote(t, d, s, orders.Request{Pair: r.Pair, Side: tc.side, Quantity: "0.01"}, nil)
			check := func(rev int64, stage, incoming, outgoing string) {
				t.Helper()
				state := settledState(t, d, k, rev, stage, incoming, outgoing)
				settled := stage == "SETTLED"
				if state.ReceiveCurrency != tc.receive || state.PayCurrency != tc.pay || state.Receivable.String() != tc.receivable ||
					state.Payable.String() != tc.payable || state.OriginalNotional != "7009" || state.CapacityCurrency != "USD" ||
					state.Released != settled || state.Ready != (incoming == "0" && outgoing != "0") || state.Review != "" {
					t.Fatal("wrong cash direction or release", state)
				}
				expect(t, d.b, `(SELECT used=CASE WHEN $1 THEN 0 ELSE 7009 END FROM capacity_usage)
 AND (SELECT net_qty=CASE WHEN $1 THEN 0 WHEN $2='BUY' THEN 0.1 ELSE -0.1 END FROM budget_heads WHERE asset='BTC')
 AND (SELECT consumed=7009 FROM daily_limits)
 AND (SELECT count(*)=$3 AND count(*) FILTER (WHERE effect='RELEASE')=CASE WHEN $1 THEN 1 ELSE 0 END FROM settlement_actions)
 AND (SELECT balance=$4::text::numeric FROM ledger_accounts WHERE account_key='settle' AND currency=$5)
 AND (SELECT balance=-$6::text::numeric FROM ledger_accounts WHERE account_key='settle' AND currency=$7)
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE account_key='suspense' AND balance<>0)`,
					settled, tc.side, rev, incoming, tc.receive, outgoing, tc.pay)
			}
			check(0, "WAIT_RECEIPT", tc.receivable, tc.payable)
			for i, step := range tc.steps {
				step.allocate(t, d, k, int64(i))
				check(int64(i+1), step.stage, step.incoming, step.outgoing)
			}
			var replay orders.Receipt
			apply(ctx, d.b, executeOrder(s, intent, &replay)).check(t, nil, true)
			replay.Replay = false
			if !reflect.DeepEqual(r, replay) {
				t.Fatal("client replay changed settled order", r, replay)
			}
			check(3, "SETTLED", "0", "0")
			expect(t, d.b, `(SELECT count(*)=1 FROM order_receipts) AND (SELECT count(*)=1 FROM obligations)
 AND (SELECT count(*)=1 FROM capacity_holds) AND (SELECT count(*)=3 FROM cash_evidence)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=3 FROM journals WHERE event_kind='ALLOCATION')
 AND (SELECT balance=$1::text::numeric FROM ledger_accounts WHERE account_key='cash' AND currency='HKD')
 AND (SELECT balance=$2::text::numeric FROM ledger_accounts WHERE account_key='inventory' AND currency='BTC')`, tc.bank, tc.venue)
			trial, err := postgres.New(d.b).TrialBalance(ctx, k.Entity)
			requireOK(t, err)
			if !trial.Balanced {
				t.Fatal("HKD/BTC books did not rebuild and balance")
			}
		})
	}
}

// The credit goes back exactly as it was taken. A release at a later rate would
// not match the hold, and the last payment has to fail as a whole.
func TestSettlementReleaseLaterRate(t *testing.T) {
	for _, tc := range []struct{ name, rate, used string }{{"original", "0.128205128205128205", "0"}, {"later", "0.13", "7009"}} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := orderSchema(t)
			s, _, intent := hkdQuote(t, d, "BUY")
			ctx := t.Context()
			var r orders.Receipt
			apply(ctx, d.a, executeOrder(s, intent, &r)).check(t, nil, false)
			var body string
			requireOK(t, d.a.QueryRow(ctx, "SELECT pg_get_functiondef('apply_settlement_effect()'::regprocedure)").Scan(&body))
			direction := "direction:=CASE WHEN NEW.effect='RELEASE' THEN -1 ELSE 1 END;"
			if strings.Count(body, direction) != 1 {
				t.Fatal("release rule moved")
			}
			execute(t, d.a, strings.Replace(body, direction, direction+"original.notional:=ceil(round(original.notional*"+tc.rate+"/0.128205128205128205,6));", 1))
			k := settlement.Key{Entity: s.Entity, Institution: s.Institution}
			requireOK(t, d.b.QueryRow(ctx, "SELECT id FROM obligations WHERE client_order_id=$1", r.ClientOrderID).Scan(&k.ObligationID))
			for i, step := range []hkdStep{{kind: funding.Receipt, detail: "hkd", currency: "HKD", qty: "54670.2"}, {kind: funding.Delivery, detail: "coin", currency: "BTC", qty: "0.1"}} {
				proof := receiptProof(t, step.detail, step.currency, step.qty)
				proof.Kind, proof.At = step.kind, orderClock(t, d)
				if step.currency == "BTC" {
					proof.AssetClass, proof.Account = "VENUE", "inventory"
				}
				id := apply(ctx, d.a, registerCash(proof)).check(t, nil, false)
				result := apply(ctx, d.a, assignCash(settlement.Allocation{Command: settlement.Command{Key: k, Operation: "apply-" + step.detail, Actor: "finance", Expected: int64(i)}, EvidenceID: id, Quantity: proof.Amount}))
				if i == 1 && tc.used != "0" {
					code(t, result.err, "LP005")
				} else {
					result.check(t, nil, false)
				}
			}
			expect(t, d.b, "(SELECT used=$1::text::numeric FROM capacity_usage)", tc.used)
		})
	}
}

func (step hkdStep) allocate(t *testing.T, d *database, k settlement.Key, rev int64) {
	t.Helper()
	ctx := t.Context()
	proof := receiptProof(t, step.detail, step.currency, step.qty)
	proof.Kind, proof.At = step.kind, orderClock(t, d)
	if step.currency == "BTC" {
		proof.AssetClass, proof.Account = "VENUE", "inventory"
	}
	id := apply(ctx, d.a, registerCash(proof)).check(t, nil, false)
	proof.Operation = "alias-" + step.detail
	if apply(ctx, d.b, registerCash(proof)).check(t, nil, true) != id {
		t.Fatal("same external statement created another payment")
	}
	// Evidence is registered, but not yet applied to this trade.
	expect(t, d.b, `(SELECT used=7009 FROM capacity_usage)
 AND (SELECT revision=$1 AND NOT released FROM settlement_status WHERE id=$2)`, rev, k.ObligationID)
	a := settlement.Allocation{Command: settlement.Command{Key: k, Operation: "apply-" + step.detail, Actor: "finance", Expected: rev},
		EvidenceID: id, Quantity: proof.Amount}
	winner, replay := d.contend(t, assignCash(a), assignCash(a), false)
	if replay.check(t, nil, true) != winner {
		t.Fatal("same allocation command posted twice")
	}
	if step.detail == "one" {
		// The order still has an open HKD balance. Its first bank detail
		// is exhausted, even under a fresh operation and current revision.
		a.Operation, a.Expected, a.Quantity = "reuse-first", rev+1, units(t, "0.01")
		apply(ctx, d.b, assignCash(a)).check(t, postgres.ErrConflict, false)
	}
	expect(t, d.b, `(SELECT e.kind=$3 AND e.currency=$4 AND e.amount=$5::text::numeric AND e.detail_id=$6
 AND a.delta=e.amount AND a.obligation_id=$7 AND a.revision=$8
 AND a.action=CASE WHEN e.kind='RECEIPT' THEN 'RECEIVE' ELSE 'DELIVER' END
 AND a.effect=CASE WHEN a.revision=3 THEN 'RELEASE' ELSE 'HOLD' END
 AND e.account_key=$9 AND e.statement_id=$10 AND e.counter_key='suspense' AND x.side<>y.side
 AND x.side=CASE WHEN e.kind='RECEIPT' THEN 'D' ELSE 'C' END
 AND x.amount=e.amount AND y.amount=e.amount AND x.currency=e.currency AND y.currency=e.currency
 FROM settlement_actions a JOIN cash_evidence e ON (e.entity_id,e.id)=(a.entity_id,a.evidence_id)
 JOIN entries x ON (x.entity_id,x.journal_id)=(e.entity_id,e.journal_id) AND x.account_key=e.account_key
 JOIN entries y ON (y.entity_id,y.journal_id)=(a.entity_id,a.journal_id) AND y.account_key='settle'
 WHERE a.id=$1 AND e.id=$2)`, winner, id, string(step.kind), step.currency, step.qty, step.detail, k.ObligationID, rev+1, proof.Account, proof.Statement)
}

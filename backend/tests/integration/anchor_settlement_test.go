//go:build integration

package integration

import (
	"reflect"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
)

func anchorOrder(t *testing.T, d *database) orders.Receipt {
	t.Helper()
	ctx := t.Context()
	s, policy := configureOrders(t, d)
	store := postgres.New(d.a)
	spot := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	requireOK(t, store.CloseFeed(ctx, spot, s.Live[spot]))
	key, product, _ := catalogFixture(t)
	key.Pair, product.Spot = "USDT/EUR", ""
	product.Settlement.Source, product.Settlement.HoldingLimit = "observed", "300000"
	apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, fiatWrite(s.Entity, true, 0, "operator")).check(t, nil, false)
	direction := grant("USDT")
	direction.Long = "100"
	apply(ctx, d.a, limitsFor(s.Institution, 0, direction)).check(t, nil, false)
	fx := market.Source{Venue: "broker", Pair: product.FX}
	apply(ctx, d.a, configureMarket(fx, feedPolicy(), 0)).check(t, nil, false)
	gen, err := store.OpenFeed(ctx, fx)
	requireOK(t, err)
	s.Live = map[market.Source]int64{fx: gen}
	control := s.Controls[spot.Pair]
	control.USDPerBase = units(t, "1.12")
	control.Config.Long.MaxQuantity, control.Config.Short.MaxQuantity = units(t, "100"), units(t, "100")
	s.Controls = map[string]orders.Control{fx.Pair: control}
	s.BrokerLimits = map[market.Source]orders.BrokerLimit{fx: {Base: units(t, "100"), Quote: units(t, "100"), At: control.At, Until: control.Until}}
	policy.Routes = []orders.Route{{Venue: fx.Venue, Pair: fx.Pair, Account: "broker", Inventory: "margin"}}
	policy.Valuation.From, policy.Valuation.Rate = "EUR", "1.12"
	policy.Tiers = []orders.Tier{{Through: "10.03", ExtraBPS: "0"}}
	apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
	publishOrderBook(t, d, fx, gen, 1, "1.12", [2]string{"1.121", "100"})
	req := orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "10.03"}
	q := orderQuote(t, d, s, req, nil)
	if len(q.Levels) != 1 || q.Levels[0] != (orders.Level{Quantity: "10.03", Price: "0.9"}) {
		t.Fatal("expected the FX-only tier at 0.90 EUR per USDT")
	}
	intent := orders.Intent{ClientOrderID: "anchor-buy", QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[0].Price}
	var fill, replay orders.Receipt
	rev := apply(ctx, d.a, executeOrder(s, intent, &fill)).check(t, nil, false)
	if fill.ClientOrderID != intent.ClientOrderID || fill.QuoteID != q.QuoteID || fill.Side != req.Side ||
		fill.Pair != req.Pair || fill.Quantity != req.Quantity || fill.Price != "0.9" || fill.Amount != "9.03" {
		t.Fatal("customer must pay the rounded EUR amount for 10.03 USDT")
	}
	requireOK(t, store.CloseFeed(ctx, fx, gen))
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	if apply(ctx, d.b, executeOrder(s, intent, &replay)).check(t, nil, true) != rev || !replay.Replay {
		t.Fatal("expected a replay of the existing customer intent")
	}
	replay.Replay = false
	if !reflect.DeepEqual(fill, replay) {
		t.Fatal("a closed FX feed changed the original receipt")
	}
	return fill
}

// L08. Distinguish customer cash rounding, the USD accounting bridge, and
// the independent USD capacity valuation. Only EUR/USD is a risk instrument.
func TestAnchorSettlement(t *testing.T) {
	ctx := t.Context()
	d, _ := orderSchema(t)
	fill := anchorOrder(t, d)
	key := settlement.Key{Entity: "issuer", Institution: "client"}
	requireOK(t, d.b.QueryRow(ctx, `SELECT o.id FROM obligations o JOIN order_receipts r
 ON (o.entity_id,o.institution_id,o.trade_id)=(r.entity_id,r.institution_id,r.trade_id)
 WHERE o.entity_id=$1 AND o.institution_id=$2 AND o.client_order_id=$3 AND 'O'||r.trade_id=$4 AND 'F'||r.fill_id=$5`,
		key.Entity, key.Institution, fill.ClientOrderID, fill.OrderID, fill.FillID).Scan(&key.ObligationID))
	anchorRisk(t, d, key)
	for _, a := range []postgres.Account{
		{Entity: "issuer", Key: "cash", Category: "BANK", Owner: "bank", Subaccount: "main", Currency: "EUR"},
		{Entity: "issuer", Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "EUR"},
		{Entity: "issuer", Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "USDT"},
	} {
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	}
	check := func(rev int64, stage, eur, usdt string) {
		t.Helper()
		s := settledState(t, d, key, rev, stage, eur, usdt)
		used, net := "10.12", "10.03"
		if stage == "SETTLED" {
			used, net = "0", "0"
		}
		if s.ReceiveCurrency != "EUR" || s.PayCurrency != "USDT" || s.CapacityCurrency != "USD" ||
			s.OriginalNotional != "10.12" || s.Released != (stage == "SETTLED") || s.Ready != (eur == "0" && usdt != "0") {
			t.Fatal("unexpected settlement or release", s)
		}
		expect(t, d.b, `(SELECT used=$1::text::numeric FROM capacity_usage)
 AND (SELECT net_qty=$2::text::numeric FROM budget_heads WHERE asset='USDT')
 AND (SELECT consumed=10.12 FROM daily_limits)
 AND (SELECT balance=$3::text::numeric FROM ledger_accounts WHERE account_key='settle' AND currency='EUR')
 AND (SELECT balance=-($4::text::numeric) FROM ledger_accounts WHERE account_key='settle' AND currency='USDT')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE account_key='suspense' AND balance<>0)`, used, net, eur, usdt)
	}
	check(0, "WAIT_RECEIPT", "9.03", "10.03")
	for i, step := range []struct{ ref, currency, qty, stage, eur, usdt string }{
		{"first-in", "EUR", "9.02", "PART_RECEIVED", "0.01", "10.03"},
		{"last-in", "EUR", "0.01", "WAIT_DELIVERY", "0", "10.03"},
		{"first-out", "USDT", "10", "PART_DELIVERED", "0", "0.03"},
		{"last-out", "USDT", "0.03", "SETTLED", "0", "0"},
	} {
		proof := receiptProof(t, step.ref, step.currency, step.qty)
		proof.At = orderClock(t, d)
		suspense := proof.Amount.Neg()
		if step.currency == "USDT" {
			proof.Kind, proof.Account, proof.AssetClass = funding.Delivery, "inventory", "VENUE"
			suspense = proof.Amount
		}
		id := apply(ctx, d.a, registerCash(proof)).check(t, nil, false)
		// The receipt or delivery is still unallocated, even for the last transfer.
		expect(t, d.b, `(SELECT used=10.12 FROM capacity_usage)
 AND (SELECT net_qty=10.03 FROM budget_heads WHERE asset='USDT')
 AND (SELECT NOT released AND revision=$1 FROM settlement_status WHERE id=$2)
 AND (SELECT balance=$3::text::numeric FROM ledger_accounts WHERE account_key='suspense' AND currency=$4)`,
			int64(i), key.ObligationID, suspense.String(), step.currency)
		cmd := settlement.Command{Key: key, Operation: "assign-" + step.ref, Actor: "finance", Expected: int64(i)}
		a := settlement.Allocation{Command: cmd, EvidenceID: id, Quantity: proof.Amount}
		first := apply(ctx, d.a, assignCash(a)).check(t, nil, false)
		if apply(ctx, d.b, assignCash(a)).check(t, nil, true) != first {
			t.Fatal("replay changed allocation", step.ref)
		}
		check(int64(i+1), step.stage, step.eur, step.usdt)
	}
	anchorRisk(t, d, key)
	anchorBooks(t, d)
}

func anchorRisk(t *testing.T, d *database, key settlement.Key) {
	t.Helper()
	// 9.027 EUR + 0.003 EUR = 9.03 EUR. The leg's internal average
	// (10.03 / 9.03) has its own signed residual in USD, not client cash.
	expect(t, d.b, `(SELECT count(*)=1 FROM risk_events) AND (SELECT count(*)=1 FROM risk_legs)
 AND (SELECT count(*)=1 FROM positions) AND NOT EXISTS(SELECT FROM hedge_plans)
 AND NOT EXISTS(SELECT FROM venue_orders) AND NOT EXISTS(SELECT FROM venue_fills)
 AND EXISTS(SELECT FROM obligations o JOIN order_receipts r ON (r.entity_id,r.trade_id)=(o.entity_id,o.trade_id)
 JOIN order_quotes q ON q.quote_id=r.quote_id
 JOIN position_events p ON (p.entity_id,p.customer_trade_id,p.hold_id,p.journal_id)=(o.entity_id,o.trade_id,o.hold_id,o.journal_id)
 JOIN hedge_tasks t ON (t.entity_id,t.position_id,t.asset)=(p.entity_id,p.id,p.asset)
 JOIN risk_events e ON (e.entity_id,e.id)=(r.entity_id,r.fill_id)
 JOIN risk_legs l ON (l.entity_id,l.event_id)=(e.entity_id,e.id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 WHERE o.id=$1 AND o.receivable=9.03 AND o.payable=10.03 AND e.kind='CLIENT'
 AND p.asset='USDT' AND p.delta=-10.03
 AND q.snapshot#>'{Levels,0,Spot}' @> '{"Venue":"","Pair":"","Rate":""}'
 AND q.snapshot#>'{Levels,0,FX}'=e.payload#>'{Legs,0,Source}'
 AND e.reference=r.trade_id::text AND e.confirmed_us=r.filled_us
 AND e.payload @> '{"Pair":"USDT/EUR","Side":"BUY","Price":"0.9","Quantity":"10.03","Cash":"9.03","CashRounding":"0.003",
    "AnchorAsset":"USDT","AnchorRate":"1","AnchorQuantity":"-10.03","AnchorUSD":"10.03","AnchorResidual":"0"}'
 AND jsonb_array_length(e.payload->'Legs')=1
 AND e.payload#>'{Legs,0}' @> '{"Instrument":"EUR/USD","Quantity":"9.03","Value":"-10.03",
    "Price":"1.110741971207087486","Residual":"-0.00000000000000000142","Source":{"Venue":"broker","Pair":"EUR/USD","Rate":"28/25"}}'
 AND l.instrument='EUR/USD' AND l.quantity=o.receivable AND l.counter_value=-(e.payload->>'AnchorUSD')::numeric
 AND l.price*l.quantity+l.counter_value=(e.payload#>>'{Legs,0,Residual}')::numeric
 AND b.signed_quantity=o.payable AND h.currency='USD' AND h.amount=b.notional AND b.notional=10.12
 AND b.evidence @> '{"Cash":"9.03","FX":{"From":"EUR","Into":"USD","Rate":"1.12"}}')`, key.ObligationID)
	riskCheck(t, d.b, risk.Key{Entity: key.Entity, Instrument: "EUR/USD"}, "9.03", "1.110741971207087486", "0")
}

func anchorBooks(t *testing.T, d *database) {
	t.Helper()
	expect(t, d.b, `(SELECT count(*)=4 AND count(*) FILTER(WHERE effect='RELEASE' AND revision=4)=1
 AND count(*) FILTER(WHERE effect='HOLD')=3 FROM settlement_actions)
 AND (SELECT count(*)=4 FROM cash_evidence)
 AND (SELECT balance=9.03 FROM ledger_accounts WHERE account_key='cash' AND currency='EUR')
 AND (SELECT balance=199989.97 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')
 AND (SELECT balance=-9.03 FROM ledger_accounts WHERE account_key='desk' AND currency='EUR')
 AND (SELECT balance=10.03 FROM ledger_accounts WHERE account_key='desk' AND currency='USDT')
 AND NOT EXISTS(WITH actual AS (
   SELECT j.event_kind,e.account_key,e.currency,e.side,e.amount FROM journals j
   JOIN entries e ON (e.entity_id,e.journal_id)=(j.entity_id,j.id) WHERE j.event_kind<>'OPENING'
 ), pairs(kind,debit,credit,currency,amount) AS (VALUES
   ('CLIENT_TRADE','settle','desk','EUR',9.03), ('CLIENT_TRADE','desk','settle','USDT',10.03),
   ('RECEIPT','cash','suspense','EUR',9.02), ('RECEIPT','cash','suspense','EUR',0.01),
   ('ALLOCATION','suspense','settle','EUR',9.02), ('ALLOCATION','suspense','settle','EUR',0.01),
   ('DELIVERY','suspense','inventory','USDT',10), ('DELIVERY','suspense','inventory','USDT',0.03),
   ('ALLOCATION','settle','suspense','USDT',10), ('ALLOCATION','settle','suspense','USDT',0.03)
 ), wanted AS (
   SELECT kind,debit,currency,'D',amount FROM pairs
   UNION ALL SELECT kind,credit,currency,'C',amount FROM pairs
 )
 (TABLE actual EXCEPT ALL TABLE wanted) UNION ALL (TABLE wanted EXCEPT ALL TABLE actual))`)
}

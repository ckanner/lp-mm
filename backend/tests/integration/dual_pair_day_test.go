//go:build integration

package integration

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

type dualPair struct {
	base, quantity, bid, ask string
}

func (p dualPair) pair() string { return p.base + "/USDT" }

// Each instrument has its own book, product, trading rule, direction limit,
// position and quote usage. The USD 20 institution credit is the binding limit.
// 15.15 USDT * 0.9896 = 14.99244 USD, rounded up to USD 15 on either instrument.
func dualPairSetup(t *testing.T, d *database, btc, eth dualPair) (orders.Scope, capacity.Valuation, time.Time) {
	t.Helper()
	ctx := t.Context()
	s, policy := configureOrders(t, d)
	apply(ctx, d.a, limitsFor("client", 1, credit("20"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("ETH"))).check(t, nil, false)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: policy.ClientAccount, Category: "CLIENT", Owner: s.Institution, Subaccount: "trade", Currency: "ETH"})).check(t, nil, false)
	product := catalog.Product{Enabled: true, PrecisionSet: true, Spot: eth.pair(), QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000", Lower: "0.98", Upper: "1.02"}}
	apply(ctx, d.a, instrumentWrite(catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: eth.pair()}, product, 0, "operator")).check(t, nil, false)
	product.Spot = btc.pair()
	apply(ctx, d.a, instrumentWrite(catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: btc.pair()}, product, 1, "operator")).check(t, nil, false)
	source := market.Source{Venue: "alpha", Pair: eth.pair()}
	feed := feedPolicy()
	feed.TTL = time.Minute
	apply(ctx, d.a, configureMarket(source, feed, 0)).check(t, nil, false)
	gen, err := postgres.New(d.a).OpenFeed(ctx, source)
	requireOK(t, err)
	s.Live[source] = gen
	policy.GlobalBPS, policy.SettleWithin = "0", 48*time.Hour
	tether := s.Observations["USDT"]
	tether.Price, tether.High, tether.Version = units(t, "0.9896"), units(t, "0.9896"), 17
	s.Observations["USDT"] = tether
	for _, leg := range []dualPair{btc, eth} {
		var revision int64
		if leg == btc {
			revision = 1
		}
		m := market.Source{Venue: "alpha", Pair: leg.pair()}
		publishOrderBook(t, d, m, s.Live[m], revision+1, leg.bid, [2]string{leg.ask, "1"})
		control := s.Controls[btc.pair()]
		control.USDPerBase, control.USDPerQuote = flat(t, leg.ask), units(t, "0.9896")
		s.Controls[leg.pair()] = control
		policy.Routes[0].Pair = leg.pair()
		policy.Tiers = []orders.Tier{{Through: leg.quantity, ExtraBPS: "0"}}
		apply(ctx, d.a, tradingRule(s, leg.pair(), policy, revision)).check(t, nil, false)
	}
	// Match TestOrderExpiryAndClosedQuote. Freeze only this schema's budget
	// clock, after both markets have published, before the first quote.
	execute(t, d.a, `CREATE TABLE order_clock(at_time timestamptz NOT NULL);
 INSERT INTO order_clock VALUES (clock_timestamp());
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM order_clock; $$;`)
	var at time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT budget_now()").Scan(&at))
	return s, capacity.Valuation{From: "USDT", Into: "USD", Rate: "0.9896", Source: market.SyntheticOrigin, Revision: 17, FromUS: tether.At.UnixMicro(), UntilUS: tether.Until.UnixMicro()}, at.UTC()
}

func (p dualPair) quote(t *testing.T, d *database, s orders.Scope, id, qty string) orders.Intent {
	t.Helper()
	q := orderQuote(t, d, s, orders.Request{Pair: p.pair(), Side: "BUY", Quantity: qty}, nil)
	if q.QuoteID == "" || q.Pair != p.pair() || q.Side != "BUY" || q.Revision != 1 || q.UsedQuantity != "0" ||
		q.RemainingQuantity != qty || len(q.Levels) != 1 || q.Levels[0] != (orders.Level{Quantity: qty, Price: p.ask}) {
		t.Fatal("unexpected executable quote", q)
	}
	return orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: qty, SeenPrice: p.ask}
}

func TestDualPairDay(t *testing.T) {
	btc := dualPair{"BTC", "0.1", "151.4", "151.5"}
	eth := dualPair{"ETH", "0.2", "75.7", "75.75"}
	for _, first := range []dualPair{btc, eth} {
		t.Run(first.base+"-first", func(t *testing.T) {
			d, _ := opsSchema(t)
			s, fx, at := dualPairSetup(t, d, btc, eth)
			second := eth
			if first == eth {
				second = btc
			}
			win := first.quote(t, d, s, "buy-"+first.base, first.quantity)
			lose := second.quote(t, d, s, "buy-"+second.base, second.quantity)
			if win.QuoteID == lose.QuoteID {
				t.Fatal("shared quote would only exercise the quote usage lock")
			}
			expect(t, d.b, `(SELECT count(*)=2 AND bool_and(used=0 AND NOT closed) FROM quote_usage)
 AND (SELECT used=0 AND ceiling=20 AND currency='USD' FROM capacity_usage)
 AND NOT EXISTS(SELECT FROM daily_limits) AND NOT EXISTS(SELECT FROM capacity_holds)`)
			var order, denied orders.Receipt
			// contend observes pg_blocking_pids before the holder can commit.
			_, waiting := d.contend(t, executeOrder(s, win, &order), executeOrder(s, lose, &denied), false)
			waiting.check(t, orders.ErrLimit, false)
			if !reflect.DeepEqual(denied, orders.Receipt{}) || order.Replay || order.Mismatch ||
				order.ClientOrderID != win.ClientOrderID || order.QuoteID != win.QuoteID || !order.FilledAt.Equal(at) ||
				order.Pair != first.pair() || order.Side != "BUY" || order.Quantity != first.quantity || order.Price != first.ask ||
				order.Amount != "15.15" || order.UsedQuantity != first.quantity || order.RemainingQuantity != "0" || order.Revision != 2 {
				t.Fatal("expected one complete customer fill and no losing receipt")
			}
			ctx := t.Context()
			apply(ctx, d.b, executeOrder(s, lose, &denied)).check(t, orders.ErrLimit, false)
			zone, err := time.LoadLocation("Asia/Hong_Kong")
			requireOK(t, err)
			today := at.In(zone)
			check := func(day time.Time, mode, daily string) {
				t.Helper()
				dualPairReplay(t, d, s, win, lose, order)
				dualPairFacts(t, d, order, first, second, fx, today.Format(time.DateOnly))
				dualPairBudget(t, d, first, second, day, mode, daily)
			}
			check(today, capacity.Credit, "15")

			// Prove a smaller buy still fits the USD 5 headroom before
			// withdrawing the credit line. A second USD 15 rejection alone
			// could not detect a policy switch which kept the old headroom.
			small := second.quote(t, d, s, "small", "0.01")
			deposit := credit("20")
			deposit.Mode, deposit.CreditLine, deposit.Rating, deposit.Multiplier = capacity.Deposit, "", "B", "1"
			deposit.Conversions = map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}
			apply(ctx, d.a, limitsFor("client", 2, deposit)).check(t, nil, false)
			apply(ctx, d.b, executeOrder(s, small, &denied)).check(t, orders.ErrLimit, false)
			orderQuote(t, d, s, orders.Request{Pair: second.pair(), Side: "BUY", Quantity: "0.01"}, orders.ErrLimit)
			check(today, capacity.Deposit, "15")

			// Advance to the first instant of the next Hong Kong day. Do
			// not move any trade, exposure, deadline or ledger timestamp.
			next := time.Date(today.Year(), today.Month(), today.Day()+1, 0, 0, 0, 0, zone)
			execute(t, d.a, "UPDATE order_clock SET at_time=$1", next)
			check(next, capacity.Deposit, "0")
		})
	}
}

func dualPairReplay(t *testing.T, d *database, s orders.Scope, win, lose orders.Intent, original orders.Receipt) {
	t.Helper()
	ctx := t.Context()
	var replay, lookup, absent orders.Receipt
	apply(ctx, d.b, executeOrder(s, win, &replay)).check(t, nil, true)
	replay.Replay = false
	store := postgres.New(d.b)
	requireOK(t, store.WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		lookup, err = f.LookupOrder(ctx, s, win.ClientOrderID)
		return err
	}))
	if !reflect.DeepEqual(original, replay) || !reflect.DeepEqual(original, lookup) {
		t.Fatal("winning receipt changed on replay or lookup")
	}
	err := store.WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		absent, err = f.LookupOrder(ctx, s, lose.ClientOrderID)
		return err
	})
	if !errors.Is(err, orders.ErrMissing) || !reflect.DeepEqual(absent, orders.Receipt{}) {
		t.Fatal("rejected order acquired a receipt", err)
	}
	used := readQuote(t, d.b, s, win.QuoteID, nil)
	unused := readQuote(t, d.b, s, lose.QuoteID, nil)
	if used.Revision != 2 || used.UsedQuantity != win.Quantity || used.RemainingQuantity != "0" ||
		unused.Revision != 1 || unused.UsedQuantity != "0" || unused.RemainingQuantity != lose.Quantity {
		t.Fatal("quote usage leaked across the two customer intents")
	}
}

// Check both the admission path and the operations projection. The daily
// counter is shared, the direction grants are not. Neither owns the hold.
func dualPairBudget(t *testing.T, d *database, win, lose dualPair, at time.Time, mode, daily string) {
	t.Helper()
	ctx := t.Context()
	line := opsLine(t, d, opsAdmin())
	c := line.Capacity
	if line.Party != "client" || line.Mode != mode || line.Asset != "USD" || c.Used != "15" || c.Daily != daily ||
		line.AsOf != at.UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Fatal("wrong shared credit, read time or business day", line)
	}
	if mode == capacity.Credit {
		if line.PolicyVersion != "2" || c.Limit != "20" || c.Available != "5" || c.Status != "READY" || c.Gap != "0" || c.Deposit != nil {
			t.Fatal("credit winner should leave exactly USD 5 available", line)
		}
	} else if line.PolicyVersion != "3" || c.Limit != "0" || c.Available != "0" || c.Status != "GAP" || c.Gap != "15" ||
		c.Deposit == nil || c.Deposit.Principal != "0" || c.Deposit.Verified == nil || *c.Deposit.Verified != "0" || c.Deposit.Multiple != "1" {
		t.Fatal("unfunded deposit mode must keep USD 15 outstanding and block new usage", line)
	}
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(currency='USD' AND used=15 AND ceiling=$1::text::numeric)
 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client')`, c.Limit)
	for _, item := range []struct{ asset, net string }{{win.base, win.quantity}, {lose.base, "0"}} {
		var b postgres.BudgetSnapshot
		requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			b, err = f.QuoteBudget(ctx, "issuer", "client", item.asset)
			return err
		}))
		if !b.At.Equal(at) || b.Day != at.Format(time.DateOnly) || b.Limits.Daily != daily || b.Limits.Net != item.net ||
			b.Policy.Mode != mode || b.State.Used.String() != "15" || b.State.Ceiling.String() != c.Limit ||
			b.State.Available.String() != c.Available || b.State.Deficit.String() != c.Gap {
			t.Fatal("inconsistent admission state for", item.asset, b)
		}
	}
}

func dualPairFacts(t *testing.T, d *database, order orders.Receipt, win, lose dualPair, fx capacity.Valuation, day string) {
	t.Helper()
	var proof postgres.AdmissionProof
	var obligation, usage string
	// Derive all links through the committed order, not sequence positions.
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT b.evidence,'S-'||o.id,'U-'||h.id
 FROM order_receipts r JOIN order_intents i ON i.id=r.intent_id
 JOIN settlement_status o ON (o.entity_id,o.trade_id)=(r.entity_id,r.trade_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN budget_claims k ON (k.entity_id,k.id)=(b.entity_id,b.id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 JOIN daily_limits dl ON (dl.entity_id,dl.business_day)=(b.entity_id,b.business_day)
 JOIN risk_legs l ON (l.entity_id,l.event_id)=(r.entity_id,r.fill_id)
 WHERE r.entity_id='issuer' AND r.institution_id='client' AND r.subject_id='client'
 AND 'O'||r.trade_id=$1 AND 'F'||r.fill_id=$2 AND r.quote_id=$3 AND r.pair=$4 AND l.instrument=r.pair
 AND i.client_order_id=$5 AND o.client_order_id=i.client_order_id AND k.client_order_id=i.client_order_id
 AND b.asset=$6 AND b.signed_quantity=$7::text::numeric AND l.quantity=-b.signed_quantity
 AND b.notional=15 AND b.business_day=$8::text::date AND b.valued_at=$9 AND dl.consumed=15
 AND h.amount=15 AND h.currency='USD' AND h.reference='admission:'||k.id
 AND NOT o.released AND o.received=0 AND o.delivered=0 AND o.receive_currency='USDT' AND o.receivable=15.15
 AND o.pay_currency=b.asset AND o.payable=b.signed_quantity`, order.OrderID, order.FillID, order.QuoteID, win.pair(),
		order.ClientOrderID, win.base, win.quantity, day, order.FilledAt).Scan(&proof, &obligation, &usage))
	if proof.Policy != 2 || proof.Direction != 1 || proof.Global != 1 || proof.Mode != capacity.Credit || proof.Currency != "USD" ||
		proof.Used != "0" || proof.Daily != "0" || proof.Ceiling != "20" || proof.FX != fx || proof.Cash != "15.15" ||
		proof.Pair != win.pair() || proof.Side != "BUY" || proof.Quantity != win.quantity {
		t.Fatal("original admission or conversion was lost", proof)
	}
	o := opsGet(t, d, opsAdmin(), ops.Query{Resource: "obligations", ID: obligation}, "").(ops.Obligation)
	if o.ID != obligation || o.UsageID != usage || o.Party != "client" || o.Reserve != "15" || o.State != "RECEIVABLE" ||
		o.Incoming.Asset != "USDT" || o.Incoming.Open != "15.15" || o.Outgoing.Asset != win.base || o.Outgoing.Open != win.quantity {
		t.Fatal("unsettled obligation changed", o)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM order_intents) AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM obligations)
 AND (SELECT count(*)=1 FROM budget_claims) AND (SELECT count(*)=1 FROM budget_decisions)
 AND (SELECT count(*)=1 FROM capacity_holds) AND (SELECT count(*)=1 FROM daily_limits)
 AND (SELECT count(*)=1 FROM quote_usage WHERE used<>0 OR closed OR revision<>1)
 AND (SELECT count(*)=1 FROM risk_events) AND (SELECT count(*)=1 FROM risk_legs)
 AND (SELECT count(*)=1 FROM position_events) AND (SELECT count(*)=1 FROM hedge_tasks)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM settlement_actions) AND NOT EXISTS(SELECT FROM deposit_lots)
 AND (SELECT balance=15.15 FROM ledger_accounts WHERE account_key='settle' AND currency='USDT')
 AND (SELECT balance=-($1::text::numeric) FROM ledger_accounts WHERE account_key='settle' AND currency=$2)
 AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='settle' AND currency=$3)
 AND (SELECT net=-($1::text::numeric) FROM positions WHERE instrument=$4)
 AND NOT EXISTS(SELECT FROM positions WHERE instrument<>$4 AND net<>0)`, win.quantity, win.base, lose.base, win.pair())
}

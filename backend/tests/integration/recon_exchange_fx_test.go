//go:build integration

package integration

import (
	"context"
	"strconv"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// A USDT/JPY trade carries USD/JPY risk but settles only USDT and JPY.
// Keep both USD desks open so the comparison cannot rely on a missing ledger.
func exchangeFXOrders(t *testing.T, d *database, offset bool) {
	t.Helper()
	ctx := t.Context()
	s, policy := configureOrders(t, d)
	for _, a := range []postgres.Account{
		{Entity: "issuer", Key: "settle", Category: "CLIENT", Owner: "client", Subaccount: "trade", Currency: "JPY"},
		{Entity: "issuer", Key: "desk", Category: "TRADING", Owner: "issuer", Subaccount: "main", Currency: "JPY"},
		{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "JPY"},
		{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "USDT"},
		{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "USD"},
	} {
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	}
	key, product, _ := catalogFixture(t)
	key.Pair, product.Spot, product.FX, product.AmountScale = "USDT/JPY", "", "USD/JPY", 0
	product.Settlement.Source, product.Settlement.HoldingLimit = "observed", "300000"
	apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, "issuer", "JPY", true, 0, "operator")
	}).check(t, nil, false)
	direction := grant("USDT")
	direction.Long, direction.Short = "100", "100"
	apply(ctx, d.a, limitsFor(s.Institution, 0, direction)).check(t, nil, false)
	fx := market.Source{Venue: "broker", Pair: product.FX}
	apply(ctx, d.a, configureMarket(fx, feedPolicy(), 0)).check(t, nil, false)
	gen, err := postgres.New(d.a).OpenFeed(ctx, fx)
	requireOK(t, err)
	s.Live = map[market.Source]int64{fx: gen}
	control := s.Controls[btcRisk.Instrument]
	control.USDPerBase, control.USDPerQuote = units(t, "1"), units(t, "0.00667")
	control.Config.Long.MaxQuantity, control.Config.Short.MaxQuantity = units(t, "100"), units(t, "100")
	s.Controls = map[string]orders.Control{fx.Pair: control}
	s.BrokerLimits = map[market.Source]orders.BrokerLimit{fx: {Base: units(t, "100"), Quote: units(t, "15000"), At: control.At, Until: control.Until}}
	policy.Routes = []orders.Route{{Venue: fx.Venue, Pair: fx.Pair, Account: "broker", Inventory: "margin"}}
	policy.Valuation.From, policy.Valuation.Rate = "JPY", "0.00667"
	policy.Tiers = []orders.Tier{{Through: "10", ExtraBPS: "0"}}
	publishOrderBook(t, d, fx, gen, 1, "149.99", [2]string{"150", "100"})
	for _, leg := range []struct{ desk, side string }{{"desk", "BUY"}, {"desk2", "SELL"}} {
		s.Subject, s.Actor = "user-"+leg.desk, "user-"+leg.desk
		policy.TradingAccount = leg.desk
		apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
		if !offset && leg.side == "SELL" {
			continue
		}
		q := orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: leg.side, Quantity: "10"}, nil)
		var fill orders.Receipt
		intent := orders.Intent{ClientOrderID: "fx-" + leg.desk, QuoteID: q.QuoteID, Quantity: "10", SeenPrice: q.Levels[0].Price}
		apply(ctx, d.a, executeOrder(s, intent, &fill)).check(t, nil, false)
	}
}

func exchangeFXTransfer(t *testing.T, r *registryBench) {
	t.Helper()
	ctx := t.Context()
	d := &paymentBench{registryBench: r}
	d.op.Grants = append(d.op.Grants, "CASH_READ", "CASH_REGISTER", "BANK_REVEAL")
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "expense", Category: "FEE", Owner: "issuer", Subaccount: "main", Currency: "USD"})).check(t, nil, false)
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='b' AND currency='USD'").Scan(&d.bank))
	target, to := d.secondBank(t)
	cmd, v := d.transfer(t, target, to, "EXCHANGE", "fx-transfer")
	v.Legs[0].Counter, v.Legs[1].Counter = "desk", "desk"
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, cmd), "")
	expect(t, d.a, `(SELECT balance=-18 FROM ledger_accounts WHERE currency='EUR' AND account_key='desk')
 AND (SELECT balance=1 FROM ledger_accounts WHERE currency='USD' AND account_key='expense')`)
}

// The sealed comparison records the discarded risk component and the
// independently booked USD amount. Neither can replace the exchange itself.
func exchangeFXComponents(t *testing.T, d *database, r recon.Report, riskQty, principal string) {
	t.Helper()
	expect(t, d.a, `(SELECT count(*)=1 AND bool_and(coalesce(m->>'clientRisk','0')=$2 AND coalesce(m->>'otherPrincipal','0')=$3)
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') AS m
 WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset'='USD/JPY')`, r.Cut.ID, riskQty, principal)
}

func TestReconExchangeFX(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset bool
		net, n int
	}{{"offset", true, 0, 2}, {"open", false, -10, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			db := registrySchema(t)
			exchangeFXOrders(t, db, tc.offset)
			expect(t, db.a, `(SELECT count(*)=$1 AND sum(quantity)=$2 AND bool_and(abs(quantity)=10 AND instrument='USD/JPY') FROM risk_legs)
 AND (SELECT net=$2 FROM positions WHERE instrument='USD/JPY')
 AND (SELECT count(*)=$1 AND bool_and((receive_currency,pay_currency) IN (('USDT','JPY'),('JPY','USDT'))) FROM obligations)
 AND (SELECT count(DISTINCT p.definition->>'TradingAccount')=$1 AND bool_and(r.pair='USDT/JPY')
 FROM order_receipts r JOIN order_quotes q USING(entity_id,institution_id,subject_id,quote_id,pair)
 JOIN trading_policies p USING(entity_id,institution_id,subject_id,pair) WHERE q.policy_revision=p.revision)
 AND (SELECT count(*)=4*$1 AND bool_and(e.currency IN ('USDT','JPY')) FROM entries e
 JOIN journals j ON j.entity_id=e.entity_id AND j.id=e.journal_id WHERE j.event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=2 AND bool_and(balance=0) FROM ledger_accounts WHERE currency='USD' AND category='TRADING')`, tc.n, tc.net)
			for _, name := range []string{"00029_ops_movements", "00030_policy_board", "00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange"} {
				extendSchema(t, db, name)
			}
			key, err := registry.NewProtector("demo", []byte("0123456789abcdef0123456789abcdef"))
			requireOK(t, err)
			d := boardDirectory(t, db, key)
			d.save(t, registry.DictionaryChange{Edit: regEdit("add-eur"), Kind: "CURRENCY", Code: "EUR", Name: "Euro"})
			d.save(t, regBank())
			exchangeCheck(t, db, boardCapture(t, db, "split-before-"+tc.name), "USD/JPY", "", "0", "0", "")
			exchangeFXTransfer(t, d)
			expect(t, d.a, `(SELECT balance=20 FROM ledger_accounts WHERE currency='USD' AND account_key='desk')
 AND (SELECT balance=0 FROM ledger_accounts WHERE currency='USD' AND account_key='desk2')`)
			t.Run("clean", func(t *testing.T) {
				r := boardCapture(t, db, "fx-"+tc.name)
				for _, f := range r.Findings {
					if f.Check == recon.Trading || f.Check == recon.Movement || f.Check == recon.Rolling || f.Check == recon.Trial || f.Check == recon.Price {
						t.Errorf("unexpected %s after %s USD/JPY split: %+v", f.Check, tc.name, f)
					}
				}
				exchangeCheck(t, db, r, "USD/JPY", "20", "20", "20", "")
				exchangeFXComponents(t, db, r, strconv.Itoa(tc.net), "0")
			})
			t.Run("shift", func(t *testing.T) {
				// Mimic a pair of synthetic dollar legs with unlinked entries.
				// Both must be reported even when the currency total still agrees.
				exchangeShift(t, db, "USD", "desk", "desk2", "10")
				exchangeMismatch(t, db, "shift-"+tc.name, "USD/JPY", "20", "20",
					deskDifference{"desk", "20", "30", "10"}, deskDifference{"desk2", "0", "-10", "-10"})
			})
		})
	}

	// Conversely, an approved zero-leg stable-dollar deal really posts
	// USD consideration. The ledger must include it once, on its own side.
	for _, tc := range []struct{ side, price, balance, total string }{{"BUY", "1.01", "-1.01", "18.99"}, {"SELL", "0.99", "0.99", "20.99"}} {
		t.Run("stable-"+tc.side, func(t *testing.T) {
			b, s, key := stableDollar(t, "USDT")
			d, ctx := b.database, t.Context()
			extendSchema(t, d, "00034_recon_exchange")
			q := orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: tc.side, Quantity: "1"}, nil)
			x := orders.Intent{ClientOrderID: "dollar-" + tc.side, QuoteID: q.QuoteID, Quantity: "1", SeenPrice: tc.price}
			var fill orders.Receipt
			apply(ctx, d.a, executeOrder(s, x, &fill)).check(t, nil, false)
			expect(t, d.a, `NOT EXISTS(SELECT FROM risk_legs)
 AND (SELECT count(*)=1 FROM order_receipts WHERE pair='USDT/USD')
 AND (SELECT balance=$1::text::numeric FROM ledger_accounts WHERE account_key='desk' AND currency='USD')`, tc.balance)
			// Keep a monitored USD base with zero open risk.
			requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
				_, err := f.LockPosition(ctx, risk.Key{Entity: s.Entity, Instrument: "USD/JPY"})
				return err
			}))
			b.save(t, registry.DictionaryChange{Edit: regEdit("add-eur"), Kind: "CURRENCY", Code: "EUR", Name: "Euro"})
			exchangeCheck(t, d, boardCapture(t, d, "stable-before-"+tc.side), "USD/JPY", "", tc.balance, tc.balance, "")
			exchangeFXTransfer(t, b.registryBench)
			expect(t, d.a, `(SELECT net=0 FROM positions WHERE instrument='USD/JPY')
 AND (SELECT balance=$1::text::numeric FROM ledger_accounts WHERE account_key='desk' AND currency='USD')`, tc.total)
			r := boardCapture(t, d, "stable-"+tc.side)
			exchangeCheck(t, d, r, "USD/JPY", "20", tc.total, tc.total, "")
			exchangeFXComponents(t, d, r, "0", tc.balance)
		})
	}
}

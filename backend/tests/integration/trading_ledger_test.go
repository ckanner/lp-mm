//go:build integration

package integration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// All the dimensions below are legal accounting rows. Only some can be
// referenced by this issuer, customer and instrument as trading accounts.
func tradingLedgers(t *testing.T) (*boardBench, []orders.Policy) {
	t.Helper()
	b := boardSetup(t)
	for _, asset := range []string{"BTC", "USDT"} {
		for _, a := range []postgres.Account{
			{Entity: "issuer", Key: "wrong-owner", Category: "TRADING", Owner: "other", Subaccount: "main", Currency: asset},
			{Entity: "issuer", Key: "other-client", Category: "CLIENT", Owner: "other", Subaccount: "trade", Currency: asset},
		} {
			apply(t.Context(), b.a, openAccount(a)).check(t, nil, false)
		}
	}
	// Neither another currency nor another entity can supply the missing leg.
	for _, a := range []postgres.Account{
		{Entity: "issuer", Key: "partial", Category: "TRADING", Owner: "issuer", Subaccount: "second", Currency: "BTC"},
		{Entity: "issuer", Key: "partial", Category: "TRADING", Owner: "issuer", Subaccount: "second", Currency: "ETH"},
		{Entity: "other", Key: "partial", Category: "TRADING", Owner: "issuer", Subaccount: "second", Currency: "USDT"},
	} {
		apply(t.Context(), b.a, openAccount(a)).check(t, nil, false)
	}
	p := b.storedTradingPolicy(t)
	var bad []orders.Policy
	for _, key := range []string{"expense", "wrong-owner", "partial"} {
		x := p
		x.TradingAccount = key
		bad = append(bad, x)
	}
	for _, key := range []string{"other-client", "suspense", "expense"} {
		x := p
		x.ClientAccount = key
		bad = append(bad, x)
	}
	requireOK(t, b.importPolicy(t, b.approval))
	return b, bad
}

func TestTradingLedgerPublish(t *testing.T) {
	b, bad := tradingLedgers(t)
	for _, p := range bad {
		t.Log(p.ClientAccount, p.TradingAccount)
		apply(t.Context(), b.a, tradingRule(b.scope, btcRisk.Instrument, p, 1)).check(t, postgres.ErrConflict, false)
		expect(t, b.b, "(SELECT count(*)=1 AND max(revision)=1 FROM trading_policies)")
	}
}

func tradingLedgerState(t *testing.T, b *boardBench) func(bool, bool) {
	t.Helper()
	s := b.scope
	buy := lifecycleBuyer(t, b.database, s)
	return func(blocked, outstanding bool) {
		t.Helper()
		pairs := b.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
		if len(pairs) != 1 || !pairs[0].Enabled || pairs[0].Blocked != blocked || pairs[0].Quoting != outstanding {
			t.Errorf("unexpected operations route: %+v", pairs)
		}
		all := buy(desk.Input{Task: desk.Pairs}).Pairs
		if blocked && len(all) > 0 || !blocked && (len(all) != 1 || all[0].Base != "BTC" || all[0].Counter != "USDT") {
			t.Errorf("customer route did not track the latest policy: %+v", all)
		}
		report, err := b.inspect(t, ops.Query{Resource: "checkup"})
		requireOK(t, err)
		if blocked {
			if report.Red != 1 || len(report.Items) != 1 || report.Items[0].Code != "NO_ROUTE" || report.Items[0].Party != s.Institution || report.Items[0].Pair != btcRisk.Instrument || report.Items[0].Subject != s.Subject || !strings.Contains(report.Items[0].Description, "交易户") {
				t.Errorf("missing account diagnosis: %+v", report.Items)
			}
		} else if !report.Complete || len(report.Items) != 0 {
			t.Errorf("complete posting path still blocked: %+v", report.Items)
		}
	}
}

// A direct historical fixture, like TestClientLedgerPriorStop. Importing a
// fresh approval after the old close isolates the ledger check from the
// automatic revocation of an existing approval by the registry trigger.
func TestTradingLedgerPriorStop(t *testing.T) {
	b := boardSetup(t)
	execute(t, b.a, `UPDATE ledger_accounts SET registry_active=false,registry_revision=2
 WHERE entity_id='issuer' AND account_key='desk' AND currency='USDT'`)
	requireOK(t, b.importPolicy(t, b.approval))
	tradingLedgerState(t, b)(true, false)
	orderQuote(t, b.database, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "SELL", Quantity: "0.01"}, orders.ErrUnavailable)
	expect(t, b.b, "NOT EXISTS(SELECT FROM order_quotes) AND NOT EXISTS(SELECT FROM order_intents)")
}

func TestTradingLedgerManaged(t *testing.T) {
	b, bad := tradingLedgers(t)
	d, s, ctx := b.database, b.scope, t.Context()
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}
	state := tradingLedgerState(t, b)
	state(false, false)
	good := b.storedTradingPolicy(t)
	q := orderQuote(t, d, s, req, nil)
	intent := orders.Intent{ClientOrderID: "before", QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[0].Price}
	var first, again orders.Receipt
	apply(ctx, d.a, executeOrder(s, intent, &first)).check(t, nil, false)
	before := lifecycleMoney(t, d)
	revision := int64(1)
	for _, p := range bad {
		t.Log(p.ClientAccount, p.TradingAccount)
		// Model immutable rows accepted before the write-time guard. Keep a
		// good older revision, and an unspent quote for the CURRENT bad one.
		// A revision mismatch alone must not explain a refused order.
		raw, err := json.Marshal(p)
		requireOK(t, err)
		n, err := db.New(d.b).AddTradingPolicy(ctx, db.AddTradingPolicyParams{Entity: s.Entity, Owner: s.Institution, Subject: s.Subject, Symbol: req.Pair, Expected: revision, Payload: raw, Actor: "legacy"})
		requireOK(t, err)
		if n != 1 {
			t.Fatal("missing legacy revision")
		}
		revision++
		pending := intent
		pending.ClientOrderID = "pending"
		requireOK(t, d.b.QueryRow(ctx, `WITH old AS (
 INSERT INTO order_quotes(entity_id,institution_id,subject_id,actor,channel,auth_revision,pair,side,policy_revision,
  product_revision,fiat_revision,created_us,expires_us,maximum,single_use,reason,snapshot)
 SELECT entity_id,institution_id,subject_id,actor,channel,auth_revision,pair,side,$2,
  product_revision,fiat_revision,created_us,expires_us,maximum,single_use,reason,snapshot
 FROM order_quotes WHERE quote_id=$1 RETURNING quote_id)
INSERT INTO quote_usage(quote_id) SELECT quote_id FROM old RETURNING quote_id`, q.QuoteID, revision).Scan(&pending.QuoteID))
		state(true, true)
		open := readQuote(t, d.a, s, pending.QuoteID, nil)
		if !open.ServerTime.Before(open.ExpiresAt) || open.UsedQuantity != "0" || len(open.Levels) == 0 || open.Levels[0].Price != pending.SeenPrice {
			t.Fatal("historical quote was not current", open)
		}
		apply(ctx, d.a, executeOrder(s, pending, &again)).check(t, orders.ErrUnavailable, false)
		orderQuote(t, d, s, req, orders.ErrUnavailable)
		apply(ctx, d.a, executeOrder(s, intent, &again)).check(t, nil, true)
		if again.OrderID != first.OrderID || again.FillID != first.FillID || again.Mismatch || before != lifecycleMoney(t, d) {
			t.Fatal("blocked path changed a prior sale or other monetary facts")
		}
		expect(t, d.b, `(SELECT count(*)=$1 FROM order_quotes)
 AND (SELECT count(*)=1 FROM order_intents)
 AND (SELECT used=0 AND revision=1 AND NOT closed FROM quote_usage WHERE quote_id=$2)`, revision, pending.QuoteID)
	}
	// A corrected policy may deliberately use a non-default trading key.
	apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: "partial", Category: "TRADING", Owner: s.Entity, Subaccount: "second", Currency: "USDT"})).check(t, nil, false)
	good.TradingAccount = "partial"
	apply(ctx, d.a, tradingRule(s, req.Pair, good, revision)).check(t, nil, false)
	state(false, false)
	q = orderQuote(t, d, s, req, nil)
	intent.ClientOrderID, intent.QuoteID, intent.SeenPrice = "after", q.QuoteID, q.Levels[0].Price
	apply(ctx, d.a, executeOrder(s, intent, &again)).check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=2 FROM order_receipts)
 AND (SELECT count(*)=2 FROM ledger_accounts WHERE entity_id='issuer' AND account_key='partial'
   AND (currency='BTC' AND balance=0.01 OR currency='USDT' AND balance=-700.7))
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE account_key IN ('wrong-owner','expense','other-client','suspense') AND balance<>0)`)
}

// Migrated accounts may predate the first dictionary edit. There is no
// registry guard to share yet, so both writers must serialize on the quote
// guard before checking the latest route or the active account state.
func TestTradingLedgerFirstEdit(t *testing.T) {
	for _, name := range []string{"first-close", "first-route"} {
		t.Run(name, func(t *testing.T) {
			db := registrySchema(t)
			extendSchema(t, db, "00029_ops_movements")
			extendSchema(t, db, "00030_policy_board")
			k, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
			requireOK(t, err)
			d := registryBench{database: db, op: opsAdmin(), key: k}
			d.op.Grants = append(d.op.Grants, "REGISTRY_READ", "ACCOUNT_MANAGE")
			for _, asset := range []string{"BTC", "USD"} {
				for _, a := range []postgres.Account{
					{Entity: "issuer", Key: "client", Category: "CLIENT", Owner: "client", Subaccount: "SETTLEMENT", Currency: asset},
					{Entity: "issuer", Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: asset},
					{Entity: "issuer", Key: "trading", Category: "TRADING", Owner: "issuer", Subaccount: "main", Currency: asset},
				} {
					apply(t.Context(), d.a, openAccount(a)).check(t, nil, false)
				}
			}
			expect(t, d.a, "NOT EXISTS(SELECT FROM registry_guards) AND NOT EXISTS(SELECT FROM quote_guards)")
			publish := clientLedgerRule("issuer", "BTC/USD", "client")
			closeUSD := d.write(t, registry.AccountChange{Edit: regClose("retire-usd"), Dimensions: registry.Dimensions{
				Role: "TRADING", Owner: "issuer", Subaccount: "main", Currency: "USD",
			}})
			if name == "first-close" {
				_, lost := d.contend(t, closeUSD, publish, false)
				lost.check(t, postgres.ErrConflict, false)
				expect(t, d.b, `NOT EXISTS(SELECT FROM trading_policies)
 AND (SELECT count(*)=1 FROM registry_events WHERE operation_id='retire-usd' AND action='DISABLE')
 AND (SELECT NOT registry_active AND registry_revision=2 FROM ledger_accounts WHERE account_key='trading' AND currency='USD')`)
			} else {
				_, lost := d.contend(t, publish, closeUSD, false)
				opsWant(t, lost.err, "VERSION_CONFLICT")
				opsWant(t, apply(t.Context(), d.b, closeUSD).err, "VERSION_CONFLICT")
				expect(t, d.b, `(SELECT count(*)=1 FROM trading_policies WHERE revision=1 AND pair='BTC/USD' AND definition->>'TradingAccount'='trading')
 AND NOT EXISTS(SELECT FROM registry_events)
 AND (SELECT registry_active AND registry_revision=1 FROM ledger_accounts WHERE account_key='trading' AND currency='USD')`)
			}
			expect(t, d.a, `(SELECT count(*)=5 AND bool_and(registry_active AND registry_revision=1 AND balance=0)
 FROM ledger_accounts WHERE account_key<>'trading' OR currency<>'USD') AND NOT EXISTS(SELECT FROM order_quotes)`)
		})
	}
}

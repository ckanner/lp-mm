//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func closeClientLedger(id, party, sub, currency string) registry.AccountChange {
	return registry.AccountChange{Edit: regClose(id), Dimensions: registry.Dimensions{
		Role: "CLIENT", Owner: party, Subaccount: sub, Currency: currency,
	}}
}

func clientLedgerRule(entity, pair, account string) operation {
	s := orders.Scope{Entity: entity, Institution: "client", Subject: "desk-user"}
	p := orders.Policy{ClientAccount: account, TradingAccount: "trading", GlobalBPS: "10", TTL: time.Second, SettleWithin: time.Hour,
		Tiers: []orders.Tier{{Through: "0.1", ExtraBPS: "0"}}}
	return tradingRule(s, pair, p, 0)
}

func TestClientLedgerOpening(t *testing.T) {
	d := regBench(t)
	x := clientImport("fresh")
	stop := closeClientLedger("close-opening", x.Party, "UNALLOCATED", "USD")
	var first, replay postgres.ClientAccounts
	_, lost := d.contend(t, importClient(x, &first), d.write(t, stop), false)
	opsWant(t, lost.err, "VERSION_CONFLICT")
	other := closeClientLedger("close-other", x.Party, "SETTLEMENT", "BTC")
	opsWant(t, apply(t.Context(), d.b, d.write(t, other)).err, "VERSION_CONFLICT")
	apply(t.Context(), d.a, importClient(x, &replay)).check(t, nil, true)
	if replay.Settlement != first.Settlement || replay.Unallocated != first.Unallocated {
		t.Fatal("account closure changed verified opening")
	}
	expect(t, d.a, `(SELECT count(*)=4 AND bool_and(registry_active AND registry_revision=1 AND balance=0)
 FROM ledger_accounts WHERE entity_id='issuer' AND owner_key='fresh')
 AND NOT EXISTS(SELECT FROM registry_events WHERE action='DISABLE')
 AND NOT EXISTS(SELECT FROM trading_policies) AND NOT EXISTS(SELECT FROM obligations)`)
	// The receipt for this customer cannot freeze a different one.
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES ('issuer','suspense','CLIENT','client','UNALLOCATED','USD')`)
	d.save(t, closeClientLedger("close-legacy", "client", "UNALLOCATED", "USD"))
}

func TestClientLedgerRoute(t *testing.T) {
	d := regBench(t)
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES ('issuer','suspense','CLIENT','client','UNALLOCATED','USD'),
 ('issuer','suspense','CLIENT','client','UNALLOCATED','BTC'),
 ('issuer','suspense','CLIENT','client','UNALLOCATED','EUR'),
 ('issuer','suspense','CLIENT','client','UNALLOCATED','JPY'),
 ('issuer','other-cash','CLIENT','other','UNALLOCATED','USD')`)
	publish := func(pair string) operation { return clientLedgerRule("issuer", pair, "client") }
	stop := func(ccy string) operation {
		return d.write(t, closeClientLedger("close-"+ccy, "client", "UNALLOCATED", ccy))
	}
	// Even before the first fill, an active route needs both customer
	// currencies. A competing close must see the newly published route.
	_, lost := d.contend(t, publish("BTC/USD"), stop("USD"), false)
	opsWant(t, lost.err, "VERSION_CONFLICT")
	opsWant(t, apply(t.Context(), d.b, stop("BTC")).err, "VERSION_CONFLICT")
	d.save(t, closeClientLedger("close-other", "other", "UNALLOCATED", "USD"))

	// The reverse ordering is equally important. The running INSERT began
	// before DISABLE committed. Its pre-wait statement snapshot is stale.
	apply(t.Context(), d.a, clientLedgerRule("neighbor", "BTC/EUR", "client")).check(t, nil, false)
	_, conflict := d.contend(t, stop("EUR"), publish("BTC/EUR"), false)
	conflict.check(t, postgres.ErrConflict, false)
	_, allowed := d.contend(t, stop("JPY"), publish("BTC/JPY"), true)
	allowed.check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=2 FROM trading_policies WHERE entity_id='issuer' AND pair IN ('BTC/USD','BTC/JPY'))
 AND NOT EXISTS(SELECT FROM trading_policies WHERE entity_id='issuer' AND pair='BTC/EUR')
 AND (SELECT count(*)=2 FROM registry_events WHERE action='DISABLE' AND operation_id IN ('close-other','close-EUR'))
 AND (SELECT count(*)=4 AND bool_and(registry_active=(currency<>'EUR')) FROM ledger_accounts
      WHERE entity_id='issuer' AND account_key='suspense')`)
}

func TestClientLedgerObligation(t *testing.T) {
	// A legacy obligation has no opening receipt and need not have any
	// current trading route. Net zero on a clearing row is not a release.
	db := registrySchema(t)
	key, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	d := boardDirectory(t, db, key)
	d.op.Grants = append(d.op.Grants, "ACCOUNT_MANAGE")
	ctx := t.Context()
	for _, currency := range []string{"BTC", "USD", "ETH"} {
		for _, row := range [][4]string{
			{"cash", "BANK", "bank", "main"}, {"trading", "TRADING", "desk", "main"},
			{"suspense", "CLIENT", "client", "UNALLOCATED"}, {"settle", "CLIENT", "client", "SETTLEMENT"},
		} {
			a := postgres.Account{Entity: "issuer", Key: row[0], Category: row[1], Owner: row[2], Subaccount: row[3], Currency: currency}
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
	}
	apply(ctx, d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("200000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	_, k := dueTrade(t, db, "old", capacity.Buy, "USD", "0.1", "7000")
	expect(t, d.a, `NOT EXISTS(SELECT FROM trading_policies)
 AND NOT EXISTS(SELECT FROM registry_events WHERE action='OPEN_CLIENT')
 AND (SELECT count(*)=3 AND bool_and(balance=0) FROM ledger_accounts WHERE account_key='suspense')`)
	for _, currency := range []string{"USD", "BTC"} {
		x := closeClientLedger("close-"+currency, "client", "UNALLOCATED", currency)
		opsWant(t, apply(ctx, d.a, d.write(t, x)).err, "VERSION_CONFLICT")
	}
	// Isolate each side of one unsettled obligation. With an opposite
	// obligation or an active allocation, another legitimate guard can
	// mask a missing check on the actual receive or pay key.
	balance := apply(ctx, d.a, post(postgres.Journal{
		Entity: "issuer", Kind: "OPENING", Reference: "legacy-offset", Purpose: "balance", Actor: "manager",
		Lines: []postgres.Entry{
			{Account: "settle", Currency: "USD", Side: "C", Amount: "7000"},
			{Account: "trading", Currency: "USD", Side: "D", Amount: "7000"},
			{Account: "settle", Currency: "BTC", Side: "D", Amount: "0.1"},
			{Account: "trading", Currency: "BTC", Side: "C", Amount: "0.1"},
		},
	})).check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=1 FROM settlement_status WHERE NOT released)
 AND NOT EXISTS(SELECT FROM settlement_actions)
 AND (SELECT count(*)=2 AND bool_and(balance=0) FROM ledger_accounts WHERE account_key='settle' AND currency IN ('USD','BTC'))`)
	for _, currency := range []string{"USD", "BTC"} {
		x := closeClientLedger("single-"+currency, "client", "SETTLEMENT", currency)
		opsWant(t, apply(ctx, d.a, d.write(t, x)).err, "VERSION_CONFLICT")
	}
	apply(ctx, d.b, reverse("issuer", "undo-offset", balance)).check(t, nil, false)
	// An opposite trade nets both settlement balances to zero; it must
	// not cancel either obligation or permit key retirement.
	_, opposite := dueTrade(t, db, "offset", capacity.Sell, "USD", "0.1", "7000")
	expect(t, d.a, `(SELECT count(*)=2 AND bool_and(balance=0) FROM ledger_accounts WHERE account_key='settle' AND currency IN ('USD','BTC'))
 AND (SELECT count(*)=2 FROM settlement_status WHERE NOT released)`)
	for _, currency := range []string{"USD", "BTC"} {
		x := closeClientLedger("close-settlement-"+currency, "client", "SETTLEMENT", currency)
		opsWant(t, apply(ctx, d.a, d.write(t, x)).err, "VERSION_CONFLICT")
	}
	d.save(t, closeClientLedger("close-ETH", "client", "UNALLOCATED", "ETH"))
	recv := allocateProof(t, db, k, "receipt", 0, funding.Receipt, "USD", "7000")
	apply(ctx, d.a, assignCash(recv)).check(t, nil, false)
	settledState(t, db, k, 1, "WAIT_DELIVERY", "0", "0.1")
	paid := allocateProof(t, db, k, "delivery", 1, funding.Delivery, "BTC", "0.1")
	apply(ctx, d.a, assignCash(paid)).check(t, nil, false)
	settledState(t, db, k, 2, "SETTLED", "0", "0")
	expect(t, d.b, `(SELECT used=7000 FROM capacity_usage WHERE institution_id='client')`)
	// Record pre-existing evidence in reverse order. No transfer is sent.
	// Both settlement keys are still needed during the resulting review,
	// even after both facts are fully allocated and their balances are zero.
	out := allocateProof(t, db, opposite, "offset-out", 0, funding.Delivery, "USD", "7000")
	apply(ctx, d.a, assignCash(out)).check(t, nil, false)
	settledState(t, db, opposite, 1, "REVIEW", "0.1", "0")
	in := allocateProof(t, db, opposite, "offset-in", 1, funding.Receipt, "BTC", "0.1")
	apply(ctx, d.b, assignCash(in)).check(t, nil, false)
	held := settledState(t, db, opposite, 2, "REVIEW", "0", "0")
	if held.Review != "EARLY_DELIVERY" || held.Released {
		t.Fatal(held)
	}
	expect(t, d.a, `(SELECT used=7000 FROM capacity_usage WHERE institution_id='client')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE account_key='settle' AND balance<>0)`)
	for _, currency := range []string{"USD", "BTC"} {
		x := closeClientLedger("close-review-"+currency, "client", "SETTLEMENT", currency)
		opsWant(t, apply(ctx, d.a, d.write(t, x)).err, "VERSION_CONFLICT")
	}
	resolve := settlement.Review{Command: settlement.Command{Key: opposite, Operation: "resolve", Actor: "manager", Expected: 2}, Resolve: true, Authorized: true, Reason: "VALIDATED"}
	apply(ctx, d.a, reviewDebt(resolve)).check(t, nil, false)
	settledState(t, db, opposite, 3, "SETTLED", "0", "0")
	expect(t, d.b, `(SELECT used=0 FROM capacity_usage WHERE institution_id='client')
 AND (SELECT count(*)=2 FROM settlement_actions WHERE effect='RELEASE')
 AND (SELECT consumed=14000 FROM daily_limits)`)
	// A bank return must still be reversible after release. An active
	// posting may have to hit both the payment and allocation ledgers.
	for _, sub := range []string{"UNALLOCATED", "SETTLEMENT"} {
		stop := closeClientLedger("released-"+sub, "client", sub, "USD")
		opsWant(t, apply(ctx, d.a, d.write(t, stop)).err, "VERSION_CONFLICT")
	}
	c := funding.Correction{Entity: "issuer", Institution: "client", Operation: "returned-usd", Actor: "lead", EvidenceID: recv.EvidenceID, Reason: "BANK_RETURN"}
	apply(ctx, d.a, correctPayment(c)).check(t, nil, false)
	apply(ctx, d.b, correctPayment(c)).check(t, nil, true)
	settledState(t, db, k, 3, "REVIEW", "7000", "0")
	expect(t, d.b, `(SELECT used=7000 FROM capacity_usage WHERE institution_id='client')
 AND (SELECT count(*)=1 FROM settlement_actions WHERE effect='RESTORE')
 AND (SELECT consumed=14000 FROM daily_limits)`)
}

func TestClientLedgerPriorStop(t *testing.T) {
	b := boardSetup(t)
	d, s := b.database, b.scope
	ctx := t.Context()
	// Historical direct database fixture from before the close guard.
	disable := func(currency string) {
		execute(t, d.a, `UPDATE ledger_accounts SET registry_active=false,registry_revision=2
 WHERE entity_id='issuer' AND account_key='suspense' AND currency=$1`, currency)
	}
	disable("USD")
	requireOK(t, b.importPolicy(t, b.approval))
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}
	intent := func(id string) orders.Intent {
		q := orderQuote(t, d, s, req, nil)
		return orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[0].Price}
	}
	success, pending := intent("submitted"), intent("pending")
	var original, again orders.Receipt
	apply(ctx, d.b, executeOrder(s, success, &original)).check(t, nil, false)
	disable("USDT")
	// A registry edit blocks the old profile. Even a fresh signed board
	// cannot make that inactive clearing account usable again.
	b.approval.Expected, b.approval.Proof = 1, "new-proof"
	requireOK(t, b.importPolicy(t, b.approval))
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	apply(ctx, d.b, executeOrder(s, pending, &again)).check(t, orders.ErrUnavailable, false)
	apply(ctx, d.b, executeOrder(s, success, &again)).check(t, nil, true)
	if original.OrderID != again.OrderID || again.Mismatch {
		t.Fatal("prior receipt changed")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM obligations)
 AND NOT EXISTS(SELECT FROM order_intents WHERE client_order_id='pending')`)
}

// Before the first registry edit a migrated customer can own clearing keys
// even though there is no registry_guards row for a route to lock yet.
func TestClientLedgerFirstEdit(t *testing.T) {
	for _, name := range []string{"first-close", "first-route", "dictionary-between"} {
		t.Run(name, func(t *testing.T) {
			db := registrySchema(t)
			db.seed(t)
			key, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
			requireOK(t, err)
			d := registryBench{database: db, op: opsAdmin(), key: key}
			d.op.Grants = append(d.op.Grants, "REGISTRY_READ", "ACCOUNT_MANAGE")
			execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES ('issuer','suspense','CLIENT','client','UNALLOCATED','USD')`)
			expect(t, d.a, `NOT EXISTS(SELECT FROM registry_guards) AND NOT EXISTS(SELECT FROM quote_guards)`)
			stop := d.write(t, closeClientLedger("first-close", "client", "UNALLOCATED", "USD"))
			publish := clientLedgerRule("issuer", "BTC/USD", "client")
			if name == "first-close" {
				_, lost := d.contend(t, stop, publish, false)
				lost.check(t, postgres.ErrConflict, false)
			} else {
				// A starts publishing with no registry guard. B commits the first
				// dictionary item before C tries to retire the cash account.
				// Reuse B's connection after its commit. C must still wait for A.
				if name == "dictionary-between" {
					d.op.Grants = append(d.op.Grants, "DICTIONARY_MANAGE")
					edit := d.write(t, registry.DictionaryChange{Edit: regEdit("first-dictionary"), Kind: "ENTITY", Code: "issuer", Name: "issuer"})
					start := publish
					publish = func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
						result, err := start(ctx, f)
						if err == nil {
							apply(ctx, d.b, edit).check(t, nil, false)
							expect(t, d.b, "EXISTS(SELECT FROM registry_guards) AND NOT EXISTS(SELECT FROM trading_policies)")
						}
						return result, err
					}
				}
				_, lost := d.contend(t, publish, stop, false)
				opsWant(t, lost.err, "VERSION_CONFLICT")
			}
			expect(t, d.a, `(SELECT registry_active FROM ledger_accounts WHERE account_key='suspense')=
 EXISTS(SELECT FROM trading_policies WHERE entity_id='issuer' AND pair='BTC/USD')`)
		})
	}
}

func TestClientLedgerPartial(t *testing.T) {
	d := registrySchema(t)
	k, e := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, e)
	v := boardDirectory(t, d, k)
	v.op.Grants = append(v.op.Grants, "ACCOUNT_MANAGE")
	x := clientImport("client")
	x.Assets = []string{"BTC"}
	var accounts postgres.ClientAccounts
	apply(t.Context(), d.a, importClient(x, &accounts)).check(t, nil, false)
	// A partial extension of a registered customer must not open the
	// pair before both USDT accounts have been independently provisioned.
	publish := clientLedgerRule("issuer", "BTC/USDT", accounts.Settlement)
	apply(t.Context(), d.a, publish).check(t, postgres.ErrConflict, false)
	partial := v.save(t, registry.AccountChange{Edit: regEdit("new-settlement"), Dimensions: registry.Dimensions{
		Role: "CLIENT", Owner: "client", Subaccount: "SETTLEMENT", Currency: "USDT",
	}})
	if partial.AccountKey != accounts.Settlement {
		t.Fatal(partial)
	}
	apply(t.Context(), d.a, publish).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `NOT EXISTS(SELECT FROM trading_policies) AND NOT EXISTS(SELECT FROM obligations)`)
	// A pre-existing nonstandard revision must not be substituted for
	// the incomplete latest one.
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
 VALUES ('issuer','client','desk-user','BTC/USDT',1,'{"ClientAccount":"legacy"}','operator'),
 ('issuer','client','desk-user','BTC/USDT',2,jsonb_build_object('ClientAccount',$1::text),'operator')`, accounts.Settlement)
	ref := db.TradingPolicyParams{EntityID: "issuer", InstitutionID: "client", SubjectID: "desk-user", Pair: "BTC/USDT"}
	if _, err := db.New(d.b).TradingPolicy(t.Context(), ref); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("incomplete policy leaked earlier revision", err)
	}
	v.save(t, registry.AccountChange{Edit: regEdit("new-clearing"), Dimensions: registry.Dimensions{
		Role: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "USDT",
	}})
	row, err := db.New(d.b).TradingPolicy(t.Context(), ref)
	requireOK(t, err)
	if row.Revision != 2 {
		t.Fatal("wrong policy after provisioning", row.Revision)
	}
	s, _ := configureOrderClient(t, d, accounts.Settlement)
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}
	q := orderQuote(t, d, s, req, nil)
	intent := orders.Intent{ClientOrderID: "partial", QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[0].Price}
	var receipt orders.Receipt
	apply(t.Context(), d.b, executeOrder(s, intent, &receipt)).check(t, nil, false)
	expect(t, d.a, `(SELECT count(*)=4 AND bool_and(registry_active) FROM ledger_accounts WHERE category='CLIENT' AND owner_key='client')
 AND (SELECT count(*)=1 FROM obligations WHERE receive_currency='USDT' AND receivable=700.7)`)
}

func TestClientLedgerManaged(t *testing.T) {
	b := boardWithClearing(t)
	d, s := b.database, b.scope
	requireOK(t, b.importPolicy(t, b.approval))
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}
	buy := lifecycleBuyer(t, d, s)
	state := func(blocked bool) {
		t.Helper()
		pairs := b.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
		if len(pairs) != 1 || !pairs[0].Enabled || pairs[0].Blocked != blocked {
			t.Fatalf("wrong route state: %+v", pairs)
		}
		report, err := b.inspect(t, ops.Query{Resource: "checkup"})
		requireOK(t, err)
		if blocked {
			if report.Red != 1 || len(report.Items) != 1 || report.Items[0].Code != "NO_ROUTE" || report.Items[0].Party != "client" || report.Items[0].Pair != req.Pair || report.Items[0].Subject != s.Subject || !strings.Contains(report.Items[0].Description, "待分配") {
				t.Fatalf("incomplete settlement path should identify the operator action: %+v", report.Items)
			}
		} else if !report.Complete || len(report.Items) != 0 {
			t.Fatal("complete settlement path did not recover", report.Items)
		}
		all := buy(desk.Input{Task: desk.Pairs}).Pairs
		if (len(all) == 0) != blocked {
			t.Fatal("customer route did not track account availability", all)
		}
	}
	// A pre-registry trade account is a valid settlement account, but
	// delivery still requires a separate clearing account in each currency.
	for _, asset := range []string{"USDT", "BTC"} {
		state(true)
		orderQuote(t, d, s, req, orders.ErrUnavailable)
		apply(t.Context(), d.a, openAccount(postgres.Account{Entity: s.Entity, Key: "suspense", Category: "CLIENT", Owner: s.Institution, Subaccount: "UNALLOCATED", Currency: asset})).check(t, nil, false)
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM order_quotes) AND NOT EXISTS(SELECT FROM order_intents)")
	state(false)
	orderQuote(t, d, s, req, nil)
}

func TestClientLedgerImpact(t *testing.T) {
	b := boardSetup(t)
	d, s := b.database, b.scope
	ctx := t.Context()
	b.op.Grants = append(b.op.Grants, "ACCOUNT_MANAGE")
	requireOK(t, b.importPolicy(t, b.approval))
	execute(t, d.a, `INSERT INTO risk_books(entity_id,ops_policy) VALUES ('neighbor','{"Blocked":false}'::jsonb)`)
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.01"}
	q := orderQuote(t, d, s, req, nil)
	intent := orders.Intent{ClientOrderID: "settle-impact", QuoteID: q.QuoteID, Quantity: req.Quantity, SeenPrice: q.Levels[0].Price}
	var first, again orders.Receipt
	apply(ctx, d.a, executeOrder(s, intent, &first)).check(t, nil, false)
	// A rejected close must not invalidate the approval. Closing an
	// unused currency, on the other hand, invalidates this entity only.
	opsWant(t, apply(ctx, d.a, b.write(t, closeClientLedger("no-btc", "client", "UNALLOCATED", "BTC"))).err, "VERSION_CONFLICT")
	orderQuote(t, d, s, req, nil)
	b.save(t, closeClientLedger("allow-usd", "client", "UNALLOCATED", "USD"))
	expect(t, d.b, `(SELECT ops_policy->>'Blocked'='true' FROM risk_books WHERE entity_id='issuer')
 AND (SELECT ops_policy->>'Blocked'='false' FROM risk_books WHERE entity_id='neighbor')
 AND NOT EXISTS(SELECT FROM registry_events WHERE operation_id='no-btc')
 AND (SELECT count(*)=1 FROM registry_events WHERE operation_id='allow-usd')`)
	orderQuote(t, d, s, req, orders.ErrUnavailable)
	apply(ctx, d.b, executeOrder(s, intent, &again)).check(t, nil, true)
	if again.OrderID != first.OrderID || again.Mismatch {
		t.Fatal("disabled unrelated currency changed completed request")
	}
	b.approval.Expected, b.approval.Proof = 1, "verified-again"
	requireOK(t, b.importPolicy(t, b.approval))
	orderQuote(t, d, s, req, nil)
}

func TestClientLedgerOffsetPayments(t *testing.T) {
	for _, simultaneous := range []bool{false, true} {
		t.Run(map[bool]string{false: "posted", true: "posting"}[simultaneous], func(t *testing.T) {
			db := registrySchema(t)
			key, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
			requireOK(t, err)
			d := boardDirectory(t, db, key)
			d.op.Grants = append(d.op.Grants, "ACCOUNT_MANAGE")
			ctx := t.Context()
			cashAccounts(t, db, "client", "USD")
			stop := closeClientLedger("retire-usd", "client", "UNALLOCATED", "USD")
			incoming := receiptProof(t, "in", "USD", "8")
			outgoing := receiptProof(t, "out", "USD", "8")
			outgoing.Kind = funding.Delivery
			var receipts [2]int64
			postBoth := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
				var v postgres.Result
				var e error
				for i, p := range []funding.Proof{incoming, outgoing} {
					v, e = f.RecordCash(ctx, p)
					if e != nil {
						return v, e
					}
					receipts[i] = v.ID
				}
				return v, nil
			}
			if simultaneous {
				_, wait := d.contend(t, postBoth, d.write(t, stop), false)
				opsWant(t, wait.err, "VERSION_CONFLICT")
			} else {
				apply(ctx, d.a, postBoth).check(t, nil, false)
				opsWant(t, apply(ctx, d.b, d.write(t, stop)).err, "VERSION_CONFLICT")
			}
			expect(t, d.b, `(SELECT balance=0 AND registry_active FROM ledger_accounts WHERE account_key='suspense')
 AND (SELECT count(*)=2 FROM cash_evidence) AND NOT EXISTS(SELECT FROM settlement_actions)`)
			// After both original facts have been corrected the unused
			// clearing account can be retired with its original version.
			for i, id := range receipts {
				c := funding.Correction{Entity: "issuer", Institution: "client", Operation: []string{"undo-in", "undo-out"}[i], Actor: "lead", EvidenceID: id, Reason: "DUPLICATE"}
				apply(ctx, d.a, cashCorrection(c)).check(t, nil, false)
			}
			d.save(t, stop)
			expect(t, d.b, `(SELECT balance=0 AND NOT registry_active FROM ledger_accounts WHERE account_key='suspense')
 AND (SELECT count(*)=2 FROM cash_corrections) AND (SELECT count(*)=1 FROM registry_events WHERE action='DISABLE')`)
		})
	}
}

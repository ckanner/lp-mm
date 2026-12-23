//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// These tests ask each institutional query alone. The ledger would refuse the
// posting later, so they add the scope to an earlier fixture and write rows
// that the current constraints and triggers would already have stopped.
func walletRows(t *testing.T, d *database, key, category, owner, subaccount string, currencies ...string) {
	t.Helper()
	execute(t, d.a, "ALTER TABLE ledger_accounts ADD COLUMN IF NOT EXISTS business_scope text NOT NULL DEFAULT 'OTC'")
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',$1,$2,$3,$4,unnest($5::text[]),'WALLET'`, key, category, owner, subaccount, currencies)
}

func walletMissing(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("an institutional query accepted a wallet account", err)
	}
}

func TestWalletClientOpening(t *testing.T) {
	d := registrySchema(t)
	laterMigrations(t, d, "00028_recipients", walletMigration)
	k, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	boardDirectory(t, d, k)
	ctx := t.Context()
	var before, after, fresh postgres.ClientAccounts
	apply(ctx, d.a, importClient(clientImport("client"), &before)).check(t, nil, false)
	openWallet(t, d, "USD", "BTC")
	apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "in", "USD", "100", "wallet:bank", "wallet:client"))).check(t, nil, false)
	apply(ctx, d.a, importClient(clientImport("client"), &after)).check(t, nil, true)
	if before.Settlement == "" || before.Settlement != after.Settlement || before.Unallocated != after.Unallocated {
		t.Fatal("a wallet changed the customer's institutional accounts", before, after)
	}
	// The wallet may also come first.
	for _, sub := range []string{"wallet_available", "wallet_withdraw_frozen"} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "wallet:fresh-" + sub, Category: "CLIENT", Owner: "fresh", Subaccount: sub, Currency: "USD", Scope: postgres.ScopeWallet})).check(t, nil, false)
	}
	apply(ctx, d.a, importClient(clientImport("fresh"), &fresh)).check(t, nil, false)
	if fresh.Settlement == "" || strings.HasPrefix(fresh.Settlement, "wallet:") {
		t.Fatal(fresh)
	}
}

func TestWalletRouteFilters(t *testing.T) {
	b := walletBoard(t, "00036_position_lots")
	d := b.database
	extendSchema(t, d, walletMigration)
	openWallet(t, d, "BTC", "USDT")
	buy := lifecycleBuyer(t, d, b.scope)
	state := func(blocked bool) {
		t.Helper()
		pairs := b.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
		report, err := b.inspect(t, ops.Query{Resource: "checkup"})
		requireOK(t, err)
		if visible := len(buy(desk.Input{Task: desk.Pairs}).Pairs) == 1; visible == blocked || len(pairs) != 1 || pairs[0].Blocked != blocked || (report.Red == 1) != blocked {
			t.Fatalf("blocked=%v: customer page %v, operator page %+v, checkup %+v", blocked, visible, pairs, report.Items)
		}
	}
	state(false)
	good := b.storedTradingPolicy(t)
	execute(t, d.a, "ALTER TABLE trading_policies DISABLE TRIGGER trading_policy_scope")
	for i, change := range []func(*orders.Policy){
		func(p *orders.Policy) { p.TradingAccount = "wallet:trading" },
		func(p *orders.Policy) { p.ClientAccount = "wallet:client" },
	} {
		p := good
		change(&p)
		raw, err := json.Marshal(p)
		requireOK(t, err)
		execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
 VALUES ('issuer','client','client','BTC/USDT',$1,$2,'importer')`, i+2, raw)
		state(true)
		orderQuote(t, d, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	}
}

func TestWalletPairTemplate(t *testing.T) {
	d := setupInputs(t, "USD", false)
	original := d.seed.Policies[1].Policy.TradingAccount
	walletRows(t, d.database, "wallet:trading", "TRADING", "issuer", "wallet", "BTC", "USD")
	walletRows(t, d.database, "wallet:bank", "BANK", "wire", "wallet", "EUR", "USD")
	execute(t, d.a, "INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number) VALUES ('issuer','w','BANK','wire','wallet','wallet','h','n','HK','0001',repeat('2',64),'k',decode(repeat('0',72),'hex'))")
	execute(t, d.a, "INSERT INTO registry_bindings SELECT 'issuer','w','wallet:bank',c,'BANK' FROM unnest(ARRAY['EUR','USD']) c")
	d.seed.Policies[1].Policy.TradingAccount = "wallet:trading"
	requireOK(t, d.importPolicy(t, d.approval))
	rule := d.detail(t, d.resource)
	if rule.Editable {
		t.Fatal("an operator could install a template that posts to a wallet")
	}
	_, err := d.call(t, reviewedChange(rule, d.seed.ID))
	opsWant(t, err, "VERSION_CONFLICT")
	d.absent(t)
	frame, err := db.New(d.b).PolicyBoardFrame(t.Context(), db.PolicyBoardFrameParams{Entity: "issuer", PairSetups: true})
	requireOK(t, err)
	if raw := string(frame.Snapshot); !strings.Contains(raw, d.seed.BankKey) || strings.Contains(raw, "wallet:bank") {
		t.Fatal("a wallet bank supports institutional settlement")
	}
	d.seed.Policies[1].Policy.TradingAccount = original
	d.approval.Expected, d.approval.Proof = 1, "corrected"
	requireOK(t, d.importPolicy(t, d.approval))
	if !d.detail(t, d.resource).Editable {
		t.Fatal("the corrected template is still blocked")
	}
}

func TestWalletCashAccounts(t *testing.T) {
	d, _, _ := fundingSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("20"))).check(t, nil, false)
	cashAccounts(t, d, "client", "USD")
	walletRows(t, d, "wallet:bank", "BANK", "bank", "wallet", "USD")
	p := receiptProof(t, "wallet", "USD", "3")
	p.Account = "wallet:bank"
	apply(ctx, d.a, registerCash(p)).check(t, postgres.ErrInvalid, false)
	expect(t, d.b, "NOT EXISTS (SELECT FROM journals) AND NOT EXISTS (SELECT FROM cash_evidence) AND NOT EXISTS (SELECT FROM audit_events)")
	apply(ctx, d.a, registerCash(receiptProof(t, "valid", "USD", "3"))).check(t, nil, false)
}

func TestWalletHedgeAccounts(t *testing.T) {
	b := boardSetup(t)
	d, ctx := b.database, t.Context()
	q := db.New(d.a)
	stock := func(trading, expense string) error {
		_, err := q.LockHedgeStock(ctx, db.LockHedgeStockParams{EntityID: "issuer", Venue: "alpha", VenueAccount: "demo", Asset: "USDT", Trading: trading, Expense: expense})
		return err
	}
	requireOK(t, stock("desk", "expense"))
	walletRows(t, d, "wallet:trading", "TRADING", "issuer", "wallet", "USDT")
	walletRows(t, d, "wallet:fee", "FEE", "issuer", "wallet", "USDT")
	requireOK(t, stock("desk", "expense"))
	walletMissing(t, stock("wallet:trading", "expense"))
	walletMissing(t, stock("desk", "wallet:fee"))

	fx := newBroker(t, "1")
	var head int64
	requireOK(t, fx.d.b.QueryRow(ctx, "SELECT id FROM fx_trade_heads").Scan(&head))
	funds := func() error {
		_, err := db.New(fx.d.a).BrokerFunds(ctx, db.BrokerFundsParams{HeadID: head, AtUs: brokerNow().UnixMicro()})
		return err
	}
	requireOK(t, funds())
	walletRows(t, fx.d, "wallet:base", "TRADING", "issuer", "wallet-a", "EUR")
	walletRows(t, fx.d, "wallet:counter", "TRADING", "issuer", "wallet-b", "USD")
	walletRows(t, fx.d, "wallet:fee", "FEE", "issuer", "wallet", "USD")
	execute(t, fx.d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES ('issuer','wallet:base','TRADING','issuer','half-a','USD'),('issuer','wallet:counter','TRADING','issuer','half-b','EUR')`)
	execute(t, fx.d.a, "ALTER TABLE fx_trade_heads DISABLE TRIGGER fx_trade_binding")
	for _, x := range [][2]string{{"trading_key", "wallet:base"}, {"trading_key", "wallet:counter"}, {"expense_key", "wallet:fee"}} {
		var old string
		requireOK(t, fx.d.b.QueryRow(ctx, "SELECT "+x[0]+" FROM fx_trade_heads").Scan(&old))
		execute(t, fx.d.a, "UPDATE fx_trade_heads SET "+x[0]+"=$1", x[1])
		walletMissing(t, funds())
		execute(t, fx.d.a, "UPDATE fx_trade_heads SET "+x[0]+"=$1", old)
		requireOK(t, funds())
	}
}

// A wallet bank bound to an institutional external account can neither be
// paid from nor be closed together with it.
func TestWalletRegistryBinding(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	laterMigrations(t, d.database, "00028_recipients", walletMigration)
	m := d.payment(t)
	m.Direction, m.RecipientID, m.RecipientRevision, m.Proof, m.RevealID = "INBOUND", "", 0, "", ""
	openWallet(t, d.database, "USD", "EUR")
	bank := regBank()
	bank.Edit, bank.ID, bank.AccountAlias, bank.Assets = regEdit("other-bank"), "w", "wallet1", []string{"EUR"}
	bank.Bank.Number = "192837465002"
	d.save(t, bank)
	execute(t, d.a, "INSERT INTO registry_bindings VALUES ('issuer','w','wallet:bank','USD','BANK')")
	lock := func(m registry.Movement) error {
		return postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error { _, err := f.LockRegistry(ctx, d.op, m); return err })
	}
	preview := func(m registry.Movement) bool {
		t.Helper()
		ok, err := db.New(d.b).PreviewRegistryLeg(ctx, db.PreviewRegistryLegParams{Entity: "issuer", Actor: d.op.Actor, AuthRevision: d.op.Revision,
			OperationID: m.OperationID, LegID: m.LegID, Direction: m.Direction, OwnerKind: m.OwnerKind, Party: m.Party, Channel: m.Channel, LedgerKey: m.LedgerKey,
			Currency: m.Currency, AmountText: m.Amount, ExternalID: m.ExternalID, ExternalRevision: m.ExternalRevision, SessionRef: registry.SessionRef("issuer", m.Session), Occurred: m.At.Format(time.RFC3339Nano)})
		requireOK(t, err)
		return ok
	}
	m.At = time.Now().UTC().Truncate(time.Microsecond)
	if !preview(m) {
		t.Fatal("institutional account refused")
	}
	bad := m
	bad.OperationID, bad.LedgerKey, bad.ExternalID = "wallet-leg", "wallet:bank", "w"
	if preview(bad) {
		t.Fatal("wallet bank previewed as an institutional leg")
	}
	opsWant(t, lock(bad), "NOT_FOUND")
	expect(t, d.b, "NOT EXISTS (SELECT FROM registry_movements)")
	d.reject(t, registry.ExternalChange{Edit: regClose("close-w"), ID: "w"})
	expect(t, d.b, "(SELECT bool_and(registry_active) FROM ledger_accounts WHERE account_key='wallet:bank') AND (SELECT active FROM registry_externals WHERE id='w')")
	// The same lock names the institutional account. Leave before commit, as a
	// later migration also demands the registered payment.
	undo := errors.New("rollback")
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		b, err := f.LockRegistry(ctx, d.op, m)
		if err == nil && b.LedgerKey == m.LedgerKey {
			err = undo
		}
		return err
	})
	if !errors.Is(err, undo) {
		t.Fatal(err)
	}
}

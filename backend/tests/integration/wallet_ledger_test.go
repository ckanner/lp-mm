//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	dbq "github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const walletMigration = "00037_wallet_ledger"

// Synthetic wallet accounts. Every key starts with wallet: so a leak into an
// institutional page can be found by text as well as by amount.
var walletAccounts = []postgres.Account{
	{Key: "wallet:vault", Category: "CUSTODY", Owner: "vault", Subaccount: "main"},
	{Key: "wallet:bank", Category: "BANK", Owner: "bank", Subaccount: "client-money"},
	{Key: "wallet:client", Category: "CLIENT", Owner: "client", Subaccount: "wallet_available"},
	{Key: "wallet:frozen", Category: "CLIENT", Owner: "client", Subaccount: "wallet_withdraw_frozen"},
	{Key: "wallet:hold", Category: "CLIENT", Owner: "client", Subaccount: "wallet_compliance_hold"},
	{Key: "wallet:trading", Category: "TRADING", Owner: "issuer", Subaccount: "wallet"},
	{Key: "wallet:fee", Category: "FEE", Owner: "issuer", Subaccount: "wallet"},
	{Key: "wallet:equity", Category: "EQUITY", Owner: "issuer", Subaccount: "wallet"},
}

func openWallet(t *testing.T, d *database, currencies ...string) {
	t.Helper()
	for _, a := range walletAccounts {
		for _, currency := range currencies {
			a.Entity, a.Currency, a.Scope = "issuer", currency, postgres.ScopeWallet
			id := apply(t.Context(), d.a, openAccount(a)).check(t, nil, false)
			if again := apply(t.Context(), d.a, openAccount(a)).check(t, nil, true); again != id {
				t.Fatal("wallet account changed identity", id, again)
			}
		}
	}
}

func walletEntry(kind, ref, currency, amount, debit, credit string) postgres.Journal {
	return postgres.Journal{Entity: "issuer", Kind: kind, Reference: ref, Purpose: "wallet", Actor: "operator", Lines: []postgres.Entry{
		{Account: debit, Currency: currency, Side: "D", Amount: amount}, {Account: credit, Currency: currency, Side: "C", Amount: amount}}}
}

func walletBalance(t *testing.T, d *database, key, currency, want string) {
	t.Helper()
	expect(t, d.b, "(SELECT balance=$3::text::numeric FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$1 AND currency=$2)", key, currency, want)
}

// All posted facts and receipts. A refused request must leave none behind.
func walletFacts(t *testing.T, d *database) string {
	t.Helper()
	var fields []string
	for _, name := range []string{"ledger_accounts", "journals", "entries", "audit_events", "cash_evidence", "settlement_actions", "obligations",
		"deposit_lots", "ops_movements", "ops_movement_legs", "registry_movements", "ops_commands", "ops_receipts", "trading_policies"} {
		fields = append(fields, "'"+name+"',(SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)) FROM "+name+" r)")
	}
	var out string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT jsonb_build_object("+strings.Join(fields, ",")+")::text").Scan(&out))
	return out
}

func laterMigrations(t *testing.T, d *database, after, until string) {
	t.Helper()
	paths, err := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, err)
	for _, p := range paths {
		if name := strings.TrimSuffix(filepath.Base(p), ".sql"); name > after && name <= until {
			extendSchema(t, d, name)
		}
	}
}

func walletBoard(t *testing.T, until string) *boardBench {
	t.Helper()
	b := boardSetup(t)
	laterMigrations(t, b.database, "00030_policy_board", until)
	b.op.Grants = append(b.op.Grants, "BALANCE_READ", "BALANCE_EXPORT", "JOURNAL_READ", "ACCOUNT_MANAGE", "EXTERNAL_READ", "RECON_READ", "RISK_READ", board.EnterBank, board.Verify)
	requireOK(t, b.importPolicy(t, b.approval))
	q := orderQuote(t, b.database, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	apply(t.Context(), b.a, executeOrder(b.scope, orders.Intent{ClientOrderID: "otc", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}, &orders.Receipt{})).check(t, nil, false)
	for _, a := range [][4]string{{"cash", "BANK", "bank", "main"}, {"equity", "EQUITY", "issuer", "ops"}, {"charges", "FEE", "issuer", "ops"}, {"margin", "MARGIN", "client", "collateral"}} {
		for _, asset := range []string{"USD", "USDT"} {
			apply(t.Context(), b.a, openAccount(postgres.Account{Entity: "issuer", Key: a[0], Category: a[1], Owner: a[2], Subaccount: a[3], Currency: asset})).check(t, nil, false)
		}
	}
	for _, j := range []postgres.Journal{
		walletEntry("OPENING", "capital", "USD", "500", "cash", "equity"),
		walletEntry("CHARGE", "loan", "USD", "100", "settle", "equity"),
		walletEntry("FEE", "wire", "USD", "2.5", "charges", "cash"),
		walletEntry("DEPOSIT", "margin", "USDT", "40", "cash", "margin"),
	} {
		apply(t.Context(), b.a, post(j)).check(t, nil, false)
	}
	return b
}

type institutionalView struct {
	Resume, Trading, Spot, Accounts string
	Balances                        map[string][]bk.Balance
	Journals                        []bk.Journal
	Registry                        []registry.Account
	Lines                           []board.Line
	Findings                        int
}

// Every operator surface that promises institutional facts only.
func (d *boardBench) institutional(t *testing.T, ref string) institutionalView {
	t.Helper()
	v := institutionalView{Balances: map[string][]bk.Balance{}}
	requireOK(t, d.b.QueryRow(t.Context(), `WITH raw AS MATERIALIZED (SELECT recon_material('issuer','[]') AS cut)
 SELECT (SELECT ops_resume_hash(facts,3) FROM ops_resume_state WHERE entity_id='issuer'),
  (SELECT jsonb_agg(m ORDER BY m)::text FROM raw,jsonb_array_elements(cut->'Metrics') m WHERE m->>'Check'='RECON-05'),
  (SELECT jsonb_agg(m ORDER BY m)::text FROM raw,jsonb_array_elements(recon_spot_net('issuer',cut)->'Metrics') m WHERE m->>'Check'='RECON-05'),
  (SELECT jsonb_agg(to_jsonb(a) ORDER BY row_id)::text FROM registry_account_view a)`).Scan(&v.Resume, &v.Trading, &v.Spot, &v.Accounts))
	for _, tab := range []string{"settlement", "balances", "fees"} {
		page := bookBalances(t, d.database, d.op, bk.BalanceQuery{Tab: tab, Limit: 100}, "")
		v.Balances[tab] = page.Items
		if file := bookExport(t, d.database, d.op, bk.BalanceQuery{Tab: tab, Snapshot: page.Snapshot}, ""); file.Rows != len(v.Balances[tab]) || strings.Contains(string(file.Data), "wallet:") {
			t.Fatal("export differs from its page", tab, file.Rows)
		}
	}
	v.Journals = bookList(t, d.database, d.op, bk.JournalQuery{Limit: 100}, "").Items
	v.Registry = d.read(t, d.op, registry.Query{Resource: "accounts", Limit: 100}).Items.([]registry.Account)
	c := capture(t, d.database, recon.Capture{Entity: "issuer", Reference: ref, Actor: "operator", Owner: "finance", Zone: "Asia/Hong_Kong"})
	report := compare(t, d.database, recon.Request{Entity: c.Entity, Reference: ref, Actor: "task", Owner: "finance", CutID: c.ID}, nil)
	v.Findings = len(report.Findings)
	for _, line := range boardGet(t, d.database, d.op, report, "").Items {
		if line.Code == recon.Trading || line.Code == board.Bank {
			line.ID, line.Version, line.RecordedAt = "", "", ""
			v.Lines = append(v.Lines, line)
		}
	}
	raw, err := json.Marshal(v)
	requireOK(t, err)
	if strings.Contains(string(raw), `"wallet:`) || strings.Contains(string(raw), "WALLET_") || strings.Contains(string(raw), "wallet_") {
		t.Fatal("wallet facts reached an institutional view", string(raw))
	}
	return v
}

func TestWalletDeposit(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	b.stopAndAck(t)
	before, risk := b.institutional(t, "before"), riskCurrencies(t, d, "issuer")
	if len(before.Balances["settlement"]) == 0 || len(before.Balances["fees"]) != 1 || len(before.Journals) != 8 || len(before.Registry) == 0 ||
		before.Resume == "" || before.Trading == "" || !slices.ContainsFunc(before.Lines, func(x board.Line) bool { return x.Code == board.Bank }) ||
		!slices.ContainsFunc(before.Lines, func(x board.Line) bool { return x.Code == recon.Trading }) {
		t.Fatalf("the comparison would be vacuous: %d journals %d fees %+v", len(before.Journals), len(before.Balances["fees"]), before.Lines)
	}
	opened := bookList(t, d, b.op, bk.JournalQuery{Limit: 2}, "")
	openWallet(t, d, "USD", "USDT", "BTC")
	deposit := walletEntry("WALLET_DEPOSIT", "chain-1", "USDT", "100", "wallet:vault", "wallet:client")
	id := apply(ctx, d.a, post(deposit)).check(t, nil, false)
	if again := apply(ctx, d.b, post(deposit)).check(t, nil, true); again != id {
		t.Fatal("deposit posted twice", id, again)
	}
	changed := walletEntry("WALLET_DEPOSIT", "chain-1", "USDT", "101", "wallet:vault", "wallet:client")
	apply(ctx, d.b, post(changed)).check(t, postgres.ErrConflict, false)
	walletBalance(t, d, "wallet:vault", "USDT", "100")
	walletBalance(t, d, "wallet:client", "USDT", "-100")
	expect(t, d.b, `(SELECT count(*)=1 AND min(j.line_count)=2 FROM journals j WHERE left(j.event_kind,7)='WALLET_')
 AND (SELECT count(*)=2 AND sum(CASE side WHEN 'D' THEN amount ELSE -amount END)=0 FROM entries WHERE journal_id=$1)
 AND (SELECT count(*)=1 FROM audit_events WHERE journal_id=$1 AND actor='operator')`, id)
	after := riskCurrencies(t, d, "issuer")
	for field, want := range map[string]*string{"net": risk["USDT"]["net"], "bank": risk["USDT"]["bank"], "venue": risk["USDT"]["venue"], "margin": risk["USDT"]["margin"]} {
		if !reflect.DeepEqual(after["USDT"][field], want) {
			t.Fatal("a deposit changed economic exposure", field)
		}
	}
	if risk["USDT"]["custody"] != nil || after["USDT"]["custody"] == nil || *after["USDT"]["custody"] != "100" {
		t.Fatal("custody is missing from the breakdown", after["USDT"])
	}
	if !reflect.DeepEqual(before, b.institutional(t, "deposit")) {
		t.Fatal("a deposit changed an institutional view")
	}
	// Also move every other category the filters name: bank, trading and fee.
	for _, j := range []postgres.Journal{
		walletEntry("WALLET_DEPOSIT", "wire-1", "USD", "300", "wallet:bank", "wallet:client"),
		walletEntry("WALLET_EXCHANGE", "swap-1", "USD", "7", "wallet:client", "wallet:trading"),
		// BTC is the base that RECON-05 compares with the trade.
		walletEntry("WALLET_DEPOSIT", "chain-2", "BTC", "1", "wallet:vault", "wallet:client"),
		walletEntry("WALLET_EXCHANGE", "swap-2", "BTC", "0.3", "wallet:client", "wallet:trading"),
		walletEntry("WALLET_FEE", "gas-1", "USDT", "2.5", "wallet:fee", "wallet:vault"),
		walletEntry("WALLET_FREEZE", "out-1", "USDT", "30", "wallet:client", "wallet:frozen"),
	} {
		id = apply(ctx, d.a, post(j)).check(t, nil, false)
	}
	// The wallet goes back by events of its own. The general reversal knows neither
	// the withdrawal nor its state, and would leave both as they were.
	posted := walletFacts(t, d)
	apply(ctx, d.a, reverse("issuer", "undo-freeze", id)).check(t, postgres.ErrConflict, false)
	if walletFacts(t, d) != posted {
		t.Fatal("a refused reversal left facts behind")
	}
	if later := b.institutional(t, "activity"); !reflect.DeepEqual(before, later) {
		t.Fatalf("wallet activity changed an institutional view:\n%+v\n%+v", before, later)
	}
	// A page opened before all this continues where it stopped.
	if next := bookList(t, d, b.op, bk.JournalQuery{Limit: 2, Cursor: opened.NextCursor}, "").Items; len(next) != 2 || !reflect.DeepEqual(next, before.Journals[2:4]) {
		t.Fatal("wallet postings moved an open journal page", next)
	}
	// The parts must explain the headline in every currency.
	expect(t, d.b, `(SELECT count(*)>0 AND bool_and(net=parts) FROM (
  SELECT e.net,sum(CASE WHEN a.category IN ('BANK','VENUE','BROKER','CUSTODY','CLIENT','MARGIN') THEN a.balance ELSE 0 END) AS parts
  FROM currency_exposures e JOIN ledger_accounts a USING(entity_id,currency) GROUP BY e.entity_id,e.currency,e.net) x)`)
	for _, row := range riskCurrencies(t, d, "issuer") {
		wire, err := json.Marshal(row)
		requireOK(t, err)
		expect(t, d.b, `(SELECT coalesce(sum(CASE key WHEN 'margin' THEN -value::numeric ELSE value::numeric END),0)
  FROM jsonb_each_text($1) WHERE key IN ('bank','venue','broker','custody','client','margin'))=($1::jsonb->>'net')::numeric`, wire)
	}
	trial, err := postgres.New(d.a).TrialBalance(ctx, "issuer")
	requireOK(t, err)
	var wallets int
	for _, a := range trial.Accounts {
		if a.Scope == postgres.ScopeWallet {
			wallets++
		}
	}
	if !trial.Balanced || wallets != 3*len(walletAccounts) {
		t.Fatal("the rebuild must still cover the whole ledger", trial.Balanced, wallets)
	}
}

func TestWalletBooksStaySeparate(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	customer := func(want string) {
		t.Helper()
		var found bool
		for _, x := range bookBalances(t, d, b.op, bk.BalanceQuery{Tab: "settlement", Party: "client", Currency: "USD"}, "").Items {
			found = x.Amount == want
		}
		if !found {
			t.Fatal("institutional balance was netted", want)
		}
	}
	customer("100")
	openWallet(t, d, "USD", "EUR")
	apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "wire", "USD", "100", "wallet:bank", "wallet:client"))).check(t, nil, false)
	customer("100")
	walletBalance(t, d, "settle", "USD", "100")
	walletBalance(t, d, "wallet:client", "USD", "-100")
	expect(t, d.b, "(SELECT net='100' AND open_in='0' FROM ops_book_customers WHERE party='client' AND currency='USD')")
	// Opening compares the company's institutional accounts only, and the
	// wallet accounts neither satisfy nor block it.
	var got []registry.Account
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) (err error) {
		got, err = f.OpenClientAccounts(ctx, b.op, "client", []string{"USD"})
		return err
	}))
	if len(got) != 2 || slices.ContainsFunc(got, func(a registry.Account) bool { return strings.HasPrefix(a.LedgerKey, "wallet:") }) {
		t.Fatal("client opening saw the wallet book", got)
	}
	// An order still finds the same receivable and payable accounts.
	q := orderQuote(t, d, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	apply(ctx, d.a, executeOrder(b.scope, orders.Intent{ClientOrderID: "after", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}, &orders.Receipt{})).check(t, nil, false)
	expect(t, d.b, "NOT EXISTS (SELECT FROM entries e JOIN journals j ON j.id=e.journal_id WHERE left(e.account_key,7)='wallet:' AND left(j.event_kind,7)<>'WALLET_')")
}

func TestWalletPostingGuards(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	openWallet(t, d, "USDT")
	first := apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "in", "USDT", "100", "wallet:vault", "wallet:client"))).check(t, nil, false)
	base := walletFacts(t, d)
	unchanged := func(what string) {
		t.Helper()
		if walletFacts(t, d) != base {
			t.Fatal("a refused posting left facts behind", what)
		}
	}
	for _, change := range []string{"balance=-101", "balance=0", "balance=1"} {
		_, err := d.a.Exec(ctx, "UPDATE ledger_accounts SET "+change+" WHERE account_key='wallet:client'")
		code(t, err, "LP003")
	}
	for _, change := range []string{"business_scope='OTC'", "business_scope='SHARED'", "category='BANK'"} {
		_, err := d.a.Exec(ctx, "UPDATE ledger_accounts SET "+change+" WHERE account_key='wallet:client'")
		code(t, err, "LP003")
	}
	unchanged("direct update")
	for _, x := range []struct {
		name string
		j    postgres.Journal
		want error
		code string
	}{
		{"overdraft", walletEntry("WALLET_WITHDRAW", "out", "USDT", "100.000001", "wallet:client", "wallet:vault"), postgres.ErrOverdraft, "LP011"},
		{"empty freeze", walletEntry("WALLET_RELEASE", "out", "USDT", "1", "wallet:frozen", "wallet:client"), postgres.ErrOverdraft, "LP011"},
		{"mixed credit", walletEntry("WALLET_DEPOSIT", "mix-a", "USDT", "1", "cash", "wallet:client"), postgres.ErrConflict, "LP012"},
		{"mixed debit", walletEntry("DEPOSIT", "mix-b", "USDT", "1", "wallet:vault", "suspense"), postgres.ErrConflict, "LP012"},
		{"institutional event", walletEntry("DEPOSIT", "event", "USDT", "1", "wallet:vault", "wallet:client"), postgres.ErrConflict, "LP012"},
		{"wallet event on OTC", walletEntry("WALLET_DEPOSIT", "event", "USDT", "1", "cash", "suspense"), postgres.ErrConflict, "LP012"},
		{"lookalike event", walletEntry("WALLETS", "event", "USDT", "1", "wallet:vault", "wallet:client"), postgres.ErrConflict, "LP012"},
	} {
		apply(ctx, d.a, post(x.j)).check(t, x.want, false)
		unchanged(x.name)
		err := pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `WITH j AS (INSERT INTO journals(entity_id,event_kind,reference,purpose,content_hash,line_count)
 VALUES ('issuer',$1,'raw','wallet',sha256('raw'),2) RETURNING id), a AS (
 INSERT INTO audit_events(entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM j)
 INSERT INTO entries(entity_id,journal_id,line_count,line_no,account_key,currency,side,amount)
 SELECT 'issuer',j.id,2,v.* FROM j,(VALUES (1,$2,'USDT','D',$4::text::numeric),(2,$3,'USDT','C',$4::text::numeric)) v`, x.j.Kind, x.j.Lines[0].Account, x.j.Lines[1].Account, x.j.Lines[0].Amount)
			return err
		})
		code(t, err, x.code)
		unchanged(x.name)
	}
	for _, x := range [][5]string{
		{"bad", "CUSTODY", "main", "OTC", "ledger_custody_scope"}, {"bad", "CLIENT", "wallet_available", "OTC", "ledger_wallet_subaccounts"},
		{"bad", "BANK", "wallet_available", "OTC", "ledger_wallet_subaccounts"}, {"wallet:bad", "CLIENT", "trade", "WALLET", "ledger_wallet_clients"},
		{"wallet:bad", "CLIENT", "wallet_other", "WALLET", "ledger_wallet_clients"}, {"wallet:bad", "VENUE", "spot", "WALLET", "ledger_wallet_categories"},
		{"wallet:bad", "BROKER", "desk.margin", "WALLET", "ledger_wallet_categories"}, {"wallet:bad", "MARGIN", "main", "WALLET", "ledger_wallet_categories"},
		{"bad", "CLIENT", "main", "SHARED", "ledger_accounts_scope_check"}, {"bad", "CLIENT", "main", "OTHER", "ledger_accounts_scope_check"},
		// A key already routed by an institutional policy, and the reverse.
		{"desk", "TRADING", "wallet", "WALLET", "ledger_wallet_keys"}, {"wallet:trading", "TRADING", "main", "OTC", "ledger_wallet_keys"},
	} {
		_, err := d.a.Exec(ctx, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES ('issuer',$1,$2,'nobody',$3,'SOL',$4)", x[0], x[1], x[2], x[3])
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != x[4] {
			t.Fatalf("%v: want 23514, got %v", x, err)
		}
	}
	// Two withdrawals of 60 from 100: the second waits for the first, reads
	// what it left, and exactly one is paid.
	for _, rollback := range []bool{true, false} {
		pay := func(ref string) operation {
			return post(walletEntry("WALLET_WITHDRAW", ref, "USDT", "60", "wallet:client", "wallet:vault"))
		}
		a, b := "a", "b"
		if rollback {
			a, b = "undone", "kept"
		}
		// Balances move at commit. Settle the first payment early so that it
		// holds the account row while the second one arrives.
		holder := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			r, err := pay(a)(ctx, f)
			if err == nil {
				_, err = d.a.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE")
			}
			return r, err
		}
		_, out := d.contend(t, holder, pay(b), rollback)
		if rollback {
			out.check(t, nil, false)
			apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "refund", "USDT", "60", "wallet:vault", "wallet:client"))).check(t, nil, false)
			walletBalance(t, d, "wallet:client", "USDT", "-100")
			continue
		}
		out.check(t, postgres.ErrOverdraft, false)
		walletBalance(t, d, "wallet:client", "USDT", "-40")
		walletBalance(t, d, "wallet:vault", "USDT", "40")
		expect(t, d.b, "NOT EXISTS (SELECT FROM journals WHERE reference='b') AND (SELECT count(*)=1 FROM journals WHERE reference='a')")
	}
	// A reversal is refused, also when the customer still has the money.
	apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "more", "USDT", "60", "wallet:vault", "wallet:client"))).check(t, nil, false)
	base = walletFacts(t, d)
	apply(ctx, d.a, reverse("issuer", "undo", first)).check(t, postgres.ErrConflict, false)
	unchanged("reversal")
	walletBalance(t, d, "wallet:client", "USDT", "-100")
	walletBalance(t, d, "wallet:vault", "USDT", "100")
}

// The operator console sends account keys. A wallet key is refused before
// anything is claimed, and by the ledger itself if a query ever lets it by.
func TestWalletMovementRefused(t *testing.T) {
	d := payments(t)
	laterMigrations(t, d.database, "00033_ops_payments", walletMigration)
	openWallet(t, d.database, "USD")
	ctx := t.Context()
	apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "in", "USD", "50", "wallet:bank", "wallet:client"))).check(t, nil, false)
	base := walletFacts(t, d.database)
	for _, x := range []struct{ kind, key string }{
		{"RECEIPT", "wallet:client"}, {"RECEIPT", "wallet:hold"}, {"DEPOSIT", "wallet:client"}, {"CAPITAL_IN", "wallet:equity"}, {"CAPITAL_IN", "wallet:client"},
	} {
		for _, own := range []bool{false, true} {
			name := strings.ToLower(x.kind + "-" + strings.TrimPrefix(x.key, "wallet:"))
			c, v := d.inbound(t, x.kind, name, "9")
			if own { // The other side of the same transfer.
				name += "-own"
				c, v = d.inbound(t, x.kind, name, "9")
				c.Legs[0].LedgerKey, v.Legs[0].Leg.LedgerKey = "wallet:bank", "wallet:bank"
			} else {
				v.Legs[0].Counter = x.key
			}
			apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
			signed := c
			signed.Snapshot = strings.Repeat("a", 64)
			p, err := mv.Prepare(d.op.Entity, "session-A", signed)
			requireOK(t, err)
			// A stale snapshot would say VERSION_CONFLICT. Neither code below can
			// be reached with an institutional account.
			want := "EVIDENCE_MISMATCH"
			d.preview(t, c, want)
			if own { // The registry lock answers first and finds no such account.
				want = "NOT_FOUND"
			}
			_, err = paymentRun(ctx, d.a, d.op, p, nil)
			opsWant(t, err, want)
			if walletFacts(t, d.database) != base {
				t.Fatal("a refused movement left facts behind", name)
			}
		}
	}
	walletBalance(t, d.database, "wallet:client", "USD", "-50")
	// The same request through institutional accounts succeeds and replays.
	c, v := d.inbound(t, "RECEIPT", "valid", "9")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	// The lock takes institutional rows only, by key and by customer.
	n, err := dbq.New(d.b).LockMovementAccounts(ctx, dbq.LockMovementAccountsParams{Entity: "issuer", Accounts: []string{d.bank, "wallet:equity"}, Party: "client", Currency: "USD"})
	requireOK(t, err)
	expect(t, d.a, "(SELECT count(*)=$1 AND count(*)>2 FROM ledger_accounts WHERE business_scope='OTC' AND (account_key=$2 OR category='CLIENT' AND owner_key='client' AND currency='USD'))", n, d.bank)
	if view := d.preview(t, c, ""); view.NetBefore != "0" || view.NetAfter != "-9" {
		t.Fatal("the customer's wallet was netted into a preview", view.NetBefore, view.NetAfter)
	}
	d.submit(t, d.confirmed(t, c), "")
	walletBalance(t, d.database, d.bank, "USD", "9")
}

// Deposits must not wait for a trading restart, nor may retiring a wallet
// account revoke the institutional trading policy.
func TestWalletResumeFence(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	openWallet(t, d, "USD", "EUR")
	execute(t, d.b, "SET lock_timeout='2s'")
	requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('lpmm/resume/issuer',0))"); err != nil {
			return err
		}
		apply(ctx, d.b, post(walletEntry("WALLET_DEPOSIT", "during", "USD", "5", "wallet:bank", "wallet:client"))).check(t, nil, false)
		blocked := apply(ctx, d.b, post(walletEntry("OPENING", "during", "USD", "5", "cash", "equity")))
		code(t, blocked.err, "55P03")
		return nil
	}))
	retire := "UPDATE ledger_accounts SET registry_active=false,registry_revision=registry_revision+1,registry_updated_at=clock_timestamp() WHERE balance=0 AND currency=$2 AND account_key=$1"
	execute(t, d.a, retire, "wallet:bank", "EUR")
	expect(t, d.b, "(SELECT ops_policy->>'Blocked'='false' FROM risk_books WHERE entity_id='issuer')")
	execute(t, d.a, retire, "suspense", "EUR")
	expect(t, d.b, "(SELECT ops_policy->>'Blocked'='true' FROM risk_books WHERE entity_id='issuer')")
}

func TestWalletRegistry(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	openWallet(t, d, "USDT")
	base := walletFacts(t, d)
	for _, a := range walletAccounts {
		change := registry.AccountChange{Edit: regClose("stop-" + a.Category + a.Subaccount), Dimensions: registry.Dimensions{Role: a.Category, Owner: a.Owner, Subaccount: a.Subaccount, Currency: "USDT"}}
		p, err := registry.Prepare("issuer", "session-A", b.key, change)
		if err != nil { // CUSTODY is not an operator role and wallet_ is reserved.
			if a.Category != "CUSTODY" && a.Category != "CLIENT" && a.Category != "BANK" {
				t.Fatal(a.Key, err)
			}
			continue
		}
		err = postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error { _, err := f.ApplyRegistry(ctx, b.op, p); return err })
		opsWant(t, err, "FORBIDDEN")
	}
	if walletFacts(t, d) != base {
		t.Fatal("a wallet account was changed from the registry")
	}
	expect(t, d.b, "(SELECT count(*)=8 AND bool_and(registry_active) FROM ledger_accounts WHERE business_scope='WALLET')")
	// An institutional account with the same dimensions is a conflict, not a replay.
	twin := walletAccounts[5]
	twin.Entity, twin.Currency = "issuer", "USDT"
	apply(ctx, d.a, openAccount(twin)).check(t, postgres.ErrInvalid, false)
	twin.Key = "twin"
	apply(ctx, d.a, openAccount(twin)).check(t, postgres.ErrConflict, false)
	if walletFacts(t, d) != base {
		t.Fatal("institutional twin")
	}
}

// Operators choose approved templates and cannot type an account key. The
// importer can, so publishing and reading a route both refuse a wallet key.
func TestWalletPolicyRefused(t *testing.T) {
	b := walletBoard(t, walletMigration)
	d, ctx := b.database, t.Context()
	openWallet(t, d, "BTC", "USDT")
	good := b.storedTradingPolicy(t)
	base := walletFacts(t, d)
	for i, change := range []func(*orders.Policy){
		func(p *orders.Policy) { p.TradingAccount = "wallet:trading" },
		func(p *orders.Policy) { p.ClientAccount = "wallet:client" },
		func(p *orders.Policy) {
			p.Routes = slices.Clone(p.Routes)
			p.Routes[0].Inventory = "wallet:vault"
		},
	} {
		p := good
		change(&p)
		apply(ctx, d.a, tradingRule(b.scope, btcRisk.Instrument, p, 1)).check(t, postgres.ErrConflict, false)
		raw, err := json.Marshal(p)
		requireOK(t, err)
		_, err = d.a.Exec(ctx, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
 VALUES ('issuer','client','client','BTC/USDT',9,$1,'importer')`, raw)
		code(t, err, "LP012")
		if walletFacts(t, d) != base {
			t.Fatal("route change left facts behind", i)
		}
	}
	// The same rows without the trigger: the route is still never read back.
	raw := good
	raw.TradingAccount = "wallet:trading"
	body, err := json.Marshal(raw)
	requireOK(t, err)
	execute(t, d.a, "ALTER TABLE trading_policies DISABLE TRIGGER trading_policy_scope")
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
 VALUES ('issuer','client','client','BTC/USDT',9,$1,'importer')`, body)
	orderQuote(t, d, b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	expect(t, d.b, "(SELECT count(*)=1 FROM customer_trades)")
}

const walletCatalog = `SELECT jsonb_build_object(
 'functions',(SELECT jsonb_agg(pg_get_functiondef(p.oid) ORDER BY p.oid::regprocedure::text) FROM pg_proc p WHERE p.pronamespace=n.oid),
 'views',(SELECT jsonb_agg(jsonb_build_array(c.relname,pg_get_viewdef(c.oid)) ORDER BY c.relname) FROM pg_class c WHERE c.relnamespace=n.oid AND c.relkind='v'),
 'triggers',(SELECT jsonb_agg(pg_get_triggerdef(g.oid) ORDER BY c.relname,g.tgname) FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid WHERE c.relnamespace=n.oid AND NOT g.tgisinternal),
 'constraints',(SELECT jsonb_agg(jsonb_build_array(o.conrelid::regclass::text,o.conname,pg_get_constraintdef(o.oid)) ORDER BY o.conrelid::regclass::text,o.conname) FROM pg_constraint o WHERE o.connamespace=n.oid),
 'indexes',(SELECT jsonb_agg(pg_get_indexdef(i.indexrelid) ORDER BY c.relname) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relnamespace=n.oid),
 'columns',(SELECT jsonb_agg(jsonb_build_array(c.relname,a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull,
    (SELECT pg_get_expr(x.adbin,x.adrelid) FROM pg_attrdef x WHERE x.adrelid=a.attrelid AND x.adnum=a.attnum)) ORDER BY c.relname,a.attnum)
   FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid WHERE c.relnamespace=n.oid AND c.relkind IN ('r','v') AND a.attnum>0 AND NOT a.attisdropped))::text
 FROM pg_namespace n WHERE n.nspname=current_schema()`

func TestWalletMigration(t *testing.T) {
	b := walletBoard(t, "00036_position_lots")
	d, ctx := b.database, t.Context()
	b.stopAndAck(t)
	read := func(query string) (out string) {
		t.Helper()
		requireOK(t, d.b.QueryRow(ctx, query).Scan(&out))
		return out
	}
	ledger := func() string {
		t.Helper()
		return read(`SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(a)-'business_scope' ORDER BY id) FROM ledger_accounts a),
 (SELECT jsonb_agg(to_jsonb(j) ORDER BY id) FROM journals j),(SELECT jsonb_agg(to_jsonb(e) ORDER BY journal_id,line_no) FROM entries e),
 (SELECT jsonb_agg(to_jsonb(e) ORDER BY id) FROM audit_events e))::text`)
	}
	facts, objects, before := ledger(), read(walletCatalog), b.institutional(t, "old")
	// Without the stored credit in its material every old trade stays unexplained.
	var trades int
	requireOK(t, d.b.QueryRow(ctx, "SELECT count(*) FROM customer_trades WHERE entity_id='issuer'").Scan(&trades))
	before.Findings -= trades
	up, down := extendSchema(t, d, walletMigration)
	if trades == 0 || facts != ledger() || !reflect.DeepEqual(before, b.institutional(t, "new")) {
		t.Fatal("the upgrade changed institutional facts")
	}
	expect(t, d.b, "(SELECT count(*)>10 AND bool_and(business_scope='OTC') FROM ledger_accounts)")
	if read(walletCatalog) == objects {
		t.Fatal("the comparison ignores the migration")
	}
	// The real database lets the service role post with the owner's rights. A
	// downgrade must not take that away.
	owned := "ALTER FUNCTION check_and_post_journal() SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp"
	execute(t, d.a, owned)
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "(SELECT prosecdef AND proconfig=ARRAY['search_path=pg_catalog, public, pg_temp'] FROM pg_proc WHERE oid='check_and_post_journal()'::regprocedure)")
	requireOK(t, d.migrate(ctx, up))
	execute(t, d.a, "ALTER FUNCTION check_and_post_journal() SECURITY INVOKER RESET search_path")
	// An institutional ledger may step back and forward without loss.
	requireOK(t, d.migrate(ctx, down))
	if ledger() != facts || read(walletCatalog) != objects {
		t.Fatal("the downgrade is not an exact restore")
	}
	// Neither the event prefix nor the key prefix may already mean something.
	refused := func(reason string) {
		t.Helper()
		err := d.migrate(ctx, up)
		code(t, err, "LP005")
		if !strings.Contains(err.Error(), reason) {
			t.Fatal("want LP005, got another refusal", err)
		}
	}
	execute(t, d.a, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency) VALUES ('issuer','wallet:legacy','FEE','issuer','legacy','USD')")
	refused("reserved wallet key")
	reserved := walletEntry("WALLET_OLD", "early", "USD", "1", "cash", "equity")
	id := apply(ctx, d.a, post(reserved)).check(t, nil, false)
	refused("reserved wallet event")
	expect(t, d.b, "(SELECT event_kind='WALLET_OLD' FROM journals WHERE id=$1) AND NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND column_name='business_scope')", id)

	d = walletBoard(t, "00036_position_lots").database
	up, down = extendSchema(t, d, walletMigration)
	upgraded := read(walletCatalog) // Definitions carry the schema's own name.
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	if read(walletCatalog) != upgraded {
		t.Fatal("the second upgrade differs")
	}
	// An account alone, still at zero, already refuses the older schema.
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "wallet:vault", Category: "CUSTODY", Owner: "vault", Subaccount: "main", Currency: "USDT", Scope: postgres.ScopeWallet})).check(t, nil, false)
	facts = walletFacts(t, d)
	code(t, d.migrate(ctx, down), "LP007")
	if walletFacts(t, d) != facts {
		t.Fatal("a refused downgrade lost data")
	}
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "wallet:client", Category: "CLIENT", Owner: "client", Subaccount: "wallet_available", Currency: "USDT", Scope: postgres.ScopeWallet})).check(t, nil, false)
	apply(ctx, d.a, post(walletEntry("WALLET_DEPOSIT", "in", "USDT", "100", "wallet:vault", "wallet:client"))).check(t, nil, false)
	facts, objects = walletFacts(t, d), read(walletCatalog)
	code(t, d.migrate(ctx, down), "LP007")
	if walletFacts(t, d) != facts || read(walletCatalog) != objects {
		t.Fatal("a refused downgrade lost data")
	}
	walletBalance(t, d, "wallet:client", "USDT", "-100")
}

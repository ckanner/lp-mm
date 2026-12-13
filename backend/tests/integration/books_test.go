//go:build integration

package integration

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func bookSchema(t *testing.T) (*database, ops.Operator, string, string) {
	t.Helper()
	d, _ := opsSchema(t)
	for _, name := range []string{"00027_registry", "00028_recipients", "00029_ops_movements"} {
		extendSchema(t, d, name)
	}
	up, down := extendSchema(t, d, "00032_ops_ledger")
	s := opsAdmin()
	s.Grants = append(s.Grants, "BALANCE_READ", "BALANCE_EXPORT", "JOURNAL_READ", "REGISTRY_READ")
	return d, s, up, down
}

func bookList(t *testing.T, d *database, s ops.Operator, q bk.JournalQuery, want string) (x bk.JournalPage) {
	t.Helper()
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) (e error) { x, e = f.ReadJournals(t.Context(), s, q); return e })
	opsWant(t, err, want)
	return x
}
func bookBalances(t *testing.T, d *database, s ops.Operator, q bk.BalanceQuery, want string) (x bk.BalancePage) {
	t.Helper()
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) (e error) { x, e = f.ReadBalances(t.Context(), s, q); return e })
	opsWant(t, err, want)
	return x
}
func bookItem(t *testing.T, d *database, s ops.Operator, id, want string) (x bk.Journal) {
	t.Helper()
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) (e error) { x, e = f.ReadJournal(t.Context(), s, id); return e })
	opsWant(t, err, want)
	return x
}
func bookExport(t *testing.T, d *database, s ops.Operator, q bk.BalanceQuery, want string) (x bk.Export) {
	t.Helper()
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) (e error) { x, e = f.ExportBalances(t.Context(), s, q); return e })
	opsWant(t, err, want)
	if err != nil && len(x.Data) != 0 {
		t.Fatal("export leaked after failure")
	}
	return x
}
func TestBooksHistory(t *testing.T) {
	d, s, up, down := bookSchema(t)
	ctx := t.Context()
	opsTrade(t, d)
	opsCashAccounts(t, d)
	j := opsRegister(t, d, s, opsVerified("fund", "USDT", "1751.75", "RECEIPT"))
	first := bookList(t, d, s, bk.JournalQuery{Party: "client", Limit: 1}, "")
	if len(first.Items) != 1 || first.NextCursor == "" || first.Items[0].ID != j.ID || !first.Items[0].Reversible || first.Items[0].Entries[1].Amount != "-1751.75" {
		t.Fatal(first)
	}
	next := bk.JournalQuery{Party: "client", Limit: 1, Cursor: first.NextCursor}
	trade := bookList(t, d, s, next, "")
	if first.AsOf != trade.AsOf || trade.NextCursor != "" || len(trade.Items) != 1 || trade.Items[0].Kind != "CLIENT_TRADE" || trade.Items[0].Reversible || len(trade.Items[0].Entries) != 4 {
		t.Fatal(trade)
	}
	if x := bookList(t, d, s, bk.JournalQuery{Currency: "BTC", LedgerKey: "cash"}, ""); len(x.Items) != 0 {
		t.Fatal(x)
	}
	until := trade.Items[0].At
	if x := bookList(t, d, s, bk.JournalQuery{Currency: "BTC", LedgerKey: "settle", Kind: "CLIENT_TRADE", Until: until}, ""); len(x.Items) != 0 {
		t.Fatal(x)
	}
	if x := bookList(t, d, s, bk.JournalQuery{Currency: "BTC", LedgerKey: "settle", Kind: "CLIENT_TRADE", From: until}, ""); len(x.Items) != 1 {
		t.Fatal(x)
	}
	q := bk.BalanceQuery{Tab: "settlement", Party: "client"}
	unlinked := bookBalances(t, d, s, q, "")
	if len(unlinked.Items) != 2 {
		t.Fatal(unlinked)
	}
	x, y := unlinked.Items[0], unlinked.Items[1]
	if x.Currency != "BTC" || x.Amount != "-0.05" || *x.OpenOut != "0.05" || y.Currency != "USDT" || y.Amount != "1751.75" ||
		*y.OpenIn != "3503.5" || *y.Unallocated != "-1751.75" || y.OldestAt == nil || y.AgeDays == nil ||
		*y.Limit != "200000" || *y.Used != "3503.5" || *y.UtilizationPct != "1.75" || y.ShadowRelease != nil || y.ShadowState != "UNALLOCATED" {
		t.Fatal(x, y)
	}
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), j, "assign", "1751.75"), "")
	bookList(t, d, s, next, "VERSION_CONFLICT")
	q.Snapshot = unlinked.Snapshot
	bookExport(t, d, s, q, "VERSION_CONFLICT")
	q.Snapshot = ""
	linked := bookBalances(t, d, s, q, "")
	y = linked.Items[1]
	if y.Amount != "1751.75" || *y.OpenIn != "1751.75" || *y.Unallocated != "0" || *y.Used != "3503.5" || *y.ShadowRelease != "1751.75" || y.ShadowState != "PREVIEW" {
		t.Fatal(y)
	}
	expect(t, d.a, "(SELECT used=3503.5 FROM capacity_usage WHERE institution_id='client') AND NOT EXISTS(SELECT FROM settlement_status WHERE released)")
	for _, filter := range []bk.JournalQuery{{ReferenceType: "JOURNAL", Reference: j.ID}, {ReferenceType: "ORDER", Reference: "O1"},
		{ReferenceType: "CLIENT_ORDER", Reference: "test", Party: "client"}, {ReferenceType: "OPERATION", Reference: "fund"},
		{ReferenceType: "OPERATION", Reference: "assign"}} {
		x := bookList(t, d, s, filter, "")
		if len(x.Items) != 3 || x.Items[0].Kind != "ALLOCATION" || x.Items[1].ID != j.ID || x.Items[2].Kind != "CLIENT_TRADE" ||
			!slices.Contains(x.Items[0].Links, bk.Link{Type: "JOURNAL", Reference: j.ID, Party: "client"}) {
			t.Fatal(filter, x)
		}
	}
	if x := bookItem(t, d, s, j.ID, ""); x.Reversible || x.BlockedReason != "ALLOCATED" {
		t.Fatal(x)
	}
	other := s
	other.Entity = "other"
	bookItem(t, d, other, j.ID, "NOT_FOUND")
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutBudget(ctx, postgres.BudgetEdit{Entity: "other", Actor: "treasury"}, dailyRule("100"))
	}).check(t, nil, false)
	bookItem(t, d, other, j.ID, "NOT_FOUND")
	if x := bookList(t, d, other, bk.JournalQuery{ReferenceType: "OPERATION", Reference: "fund"}, ""); len(x.Items) != 0 {
		t.Fatal("cross-entity trace")
	}
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.a, "(SELECT count(*)=6 FROM journals)")
	requireOK(t, d.migrate(ctx, up))
	if !reflect.DeepEqual(linked.Items, bookBalances(t, d, s, q, "").Items) {
		t.Fatal("rollback changed financial facts")
	}
}
func TestBooksFees(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	reconcileFixture(t, d)
	trace := bookList(t, d, s, bk.JournalQuery{ReferenceType: "HEDGE", Reference: "H-1"}, "")
	if len(trace.Items) != 2 || trace.Items[0].Kind != "VENUE_FILL" || trace.Items[0].Reversible || trace.Items[1].Kind != "CLIENT_TRADE" ||
		!slices.Contains(trace.Items[0].Links, bk.Link{Type: "TRIGGER", Reference: "O1", Party: "client"}) {
		t.Fatal(trace)
	}
	q := bk.BalanceQuery{Tab: "fees", Currency: "USDT", Venue: "alpha", From: trace.Items[0].At}
	fee := bookBalances(t, d, s, q, "")
	zone, err := time.LoadLocation(fee.Zone)
	requireOK(t, err)
	at, err := time.Parse(time.RFC3339, trace.Items[0].At)
	requireOK(t, err)
	if len(fee.Items) != 1 || fee.Items[0].Amount != "0.008" || fee.Items[0].Day != at.In(zone).Format(time.DateOnly) {
		t.Fatal(fee)
	}
	q.Until, q.From = q.From, ""
	if out := bookBalances(t, d, s, q, ""); len(out.Items) != 0 {
		t.Fatal(out)
	}
	broker := bookBalances(t, d, s, bk.BalanceQuery{Tab: "settlement", Venue: "fx"}, "")
	if len(broker.Items) != 1 || broker.Items[0].Kind != "BROKER" || broker.Items[0].Amount != "12" || broker.Items[0].LedgerKey != "broker-pos" {
		t.Fatal(broker)
	}
	accounts := bookBalances(t, d, s, bk.BalanceQuery{Tab: "balances", Category: "BROKER", Limit: 1}, "")
	if len(accounts.Items) != 1 || accounts.NextCursor == "" || accounts.Items[0].Amount != "7" {
		t.Fatal(accounts)
	}
	next := bookBalances(t, d, s, bk.BalanceQuery{Tab: "balances", Category: "BROKER", Limit: 1, Cursor: accounts.NextCursor}, "")
	if next.Snapshot != accounts.Snapshot || len(next.Items) != 1 || next.Items[0].Amount != "12" || next.NextCursor != "" {
		t.Fatal(next)
	}
	readOnly := s
	readOnly.Role = "ops-reader"
	ex := bk.BalanceQuery{Tab: "balances", Category: "BROKER", Snapshot: accounts.Snapshot}
	bookExport(t, d, readOnly, ex, "FORBIDDEN")
	ex.Snapshot = bookBalances(t, d, readOnly, bk.BalanceQuery{Tab: "balances", Category: "BROKER", Limit: 1}, "").Snapshot
	bookExport(t, d, s, ex, "VERSION_CONFLICT")
	ex.Snapshot = accounts.Snapshot
	file := bookExport(t, d, s, ex, "")
	if file.Rows != 2 || !bytes.Contains(file.Data, []byte("'broker-pos")) || !bytes.Contains(file.Data, []byte("'broker-margin")) {
		t.Fatal("incomplete export")
	}
}

func TestBooksSnapshotAndCorrection(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	opsTrade(t, d)
	opsCashAccounts(t, d)
	j := opsRegister(t, d, s, opsVerified("fund", "USDT", "0.000001", "RECEIPT"))
	reader := s
	reader.Role = "ops-reader"
	if x := bookItem(t, d, reader, j.ID, ""); x.Reversible || x.BlockedReason != "FORBIDDEN" {
		t.Fatal(x)
	}
	bad := s
	bad.AllParties = false
	bookItem(t, d, bad, j.ID, "FORBIDDEN")
	bookBalances(t, d, bad, bk.BalanceQuery{Tab: "balances"}, "FORBIDDEN")
	q := bk.BalanceQuery{Tab: "balances", Category: "BANK", Currency: "USDT"}
	snap := bookBalances(t, d, s, q, "")
	if len(snap.Items) != 1 || snap.Items[0].Amount != "0.000001" {
		t.Fatal(snap)
	}
	q.Snapshot = snap.Snapshot
	reversal := ops.Reversal{OperationID: "reverse", JournalID: j.ID, ExpectedVersion: "1", Proof: "cor1", Reason: "duplicate receipt"}
	apply(ctx, d.a, opsCorrection(j.ID, reversal.Proof)).check(t, nil, false)
	var r ops.Receipt
	err := postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		var e error
		r, e = f.WriteOperations(ctx, s, reversal)
		if e != nil {
			return e
		}
		if x := bookItem(t, d, s, j.ID, ""); x.Status != "POSTED" || x.ReversedBy != "" {
			t.Fatal("dirty read", x)
		}
		file := bookExport(t, d, s, q, "")
		if file.Rows != 1 || !bytes.Contains(file.Data, []byte("'0.000001")) {
			t.Fatal("dirty export")
		}
		return nil
	})
	requireOK(t, err)
	bookExport(t, d, s, q, "VERSION_CONFLICT")
	item := bookItem(t, d, s, j.ID, "")
	if item.Status != "REVERSED" || item.Version != "2" || item.ReversedBy != r.Journal.ID || item.Reversible {
		t.Fatal(item)
	}
	page := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: "reverse"}, "")
	if len(page.Items) != 2 || page.Items[0].Reverses != j.ID || page.Items[1].ID != j.ID || page.Items[0].Entries[0].Amount != "-0.000001" {
		t.Fatal(page)
	}
	expect(t, d.a, "(SELECT count(*)=6 FROM journals) AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='cash' AND currency='USDT')")
}

// Seed a committed, fully linked operation without exposing any posting API
// to the console reader. The deferred trigger must also see the proof, leg,
// authorization and receipt before a new movement becomes visible.
func TestBooksRegisteredMovement(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("200000"))).check(t, nil, false)
	for _, spec := range [][4]string{{"vault", "VENUE", "demo", "spot"}, {"capital", "EQUITY", "issuer", "own"}, {"pos", "BROKER", "fx", "alias.position"}, {"margin", "BROKER", "fx", "alias.margin"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: spec[0], Category: spec[1], Owner: spec[2], Subaccount: spec[3], Currency: "USD"})).check(t, nil, false)
	}
	_, e := d.a.Exec(ctx, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES('issuer','demo-bind','CEX','demo','spot','venue','','','','','','',''),
 ('issuer','fx-bind','BROKER','fx','alias','broker','','','','','','','');
 INSERT INTO registry_bindings VALUES ('issuer','demo-bind','vault','USD','VENUE'),
 ('issuer','fx-bind','pos','USD','BROKER_POSITION'),('issuer','fx-bind','margin','USD','BROKER_MARGIN')`)
	requireOK(t, e)
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Purpose: "opening", Reference: "balance", Actor: "operator",
		Lines: []postgres.Entry{{Account: "pos", Currency: "USD", Side: "D", Amount: "11"}, {Account: "margin", Currency: "USD", Side: "D", Amount: "7"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "18"}}})).check(t, nil, false)
	x := bookBalances(t, d, s, bk.BalanceQuery{Tab: "settlement", Venue: "fx"}, "")
	if len(x.Items) != 1 || x.Items[0].Amount != "11" || x.Items[0].LedgerKey != "pos" {
		t.Fatal(x)
	}
	entry := postgres.Journal{Entity: "issuer", Actor: "operator", Kind: "CAPITAL_IN", Reference: "verified", Purpose: "capital",
		Lines: []postgres.Entry{{Account: "vault", Currency: "USD", Side: "D", Amount: "3"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "3"}}}
	e = postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		j, err := f.Post(ctx, entry)
		if err != nil {
			return err
		}
		_, err = d.a.Exec(ctx, `WITH auth AS (
   INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
   VALUES ('issuer','operator','movement',1,'CASH_REGISTER',repeat('f',64)) RETURNING id)
   INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
   SELECT id,'issuer','','','vault',true,'{"operationId":"movement","audit":{}}'::jsonb FROM auth;
   -- This 00032 archive predates the authenticated predecessor column.
   -- Names in the legacy JSON must not join it to the opening balance.
   INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body)
    VALUES('issuer','internal-ref','verifier',repeat('d',64),1704067200000000,'{"sensitive":"opaque","Replaces":"J-CASH-1","prior_journal":1}');
   INSERT INTO registry_movements(entity_id,operation_id,leg_id,actor,direction,owner_kind,party,channel,network,ledger_key,currency,
    amount_text,external_id,external_revision,recipient_revision,target_ref,occurred_at)
    VALUES('issuer','movement','in','operator','INBOUND','OWN','','demo','demo','vault','USD','3','demo-bind',1,0,'','2024-01-01T00:00:00Z');
   INSERT INTO ops_movement_legs VALUES ('issuer','movement','in','internal-ref')`)
		if err != nil {
			return err
		}
		_, err = d.a.Exec(ctx, `INSERT INTO ops_movements(entity_id,operation_id,kind,party,journal_id,memo)
    VALUES('issuer','movement','CAPITAL_IN','',$1,'sensitive')`, j.ID)
		return err
	})
	requireOK(t, e)
	page := bookList(t, d, s, bk.JournalQuery{ReferenceType: "OPERATION", Reference: "movement"}, "")
	if len(page.Items) != 1 || page.Items[0].ID != "J-CASH-2" || page.Items[0].Kind != "CAPITAL_IN" || !page.Items[0].Reversible ||
		!slices.Equal(page.Items[0].Links, []bk.Link{{Type: "OPERATION", Reference: "movement"}}) {
		t.Fatal(page)
	}
	if opening := bookItem(t, d, s, "J-1", ""); opening.Reversible || opening.BlockedReason != "UNSUPPORTED" {
		t.Fatal(opening)
	}
}

func TestBooksTwoSidedRelease(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	receipt := opsRegister(t, d, s, opsVerified("A", "USDT", "3503.5", "RECEIPT"))
	delivery := opsRegister(t, d, s, opsVerified("B", "BTC", "0.05", "DELIVERY"))
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), receipt, "received", "3503.5"), "")
	q := bk.BalanceQuery{Tab: "settlement", Party: "client"}
	rows := bookBalances(t, d, s, q, "").Items
	if len(rows) != 2 || rows[0].Amount != "0" || *rows[0].OpenOut != "0.05" || rows[0].OldestAt == nil ||
		rows[1].Amount != "0" || *rows[1].OpenIn != "0" || rows[1].OldestAt != nil || *rows[1].ShadowRelease != "3503.5" ||
		*rows[1].Used != "3503.5" || opsLine(t, d, s).Capacity.Used != "3503.5" {
		t.Fatal(rows)
	}
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), delivery, "delivered", "0.05"), "")
	if current := bookBalances(t, d, s, q, ""); current.Items == nil || len(current.Items) != 0 || opsLine(t, d, s).Capacity.Used != "0" {
		t.Fatal(current)
	}
}

func TestBooksFeeCorrection(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100"))).check(t, nil, false)
	for _, x := range [][3]string{{"vault", "VENUE", "spot"}, {"expense", "FEE", "firm"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: x[0], Category: x[1], Owner: x[2], Currency: "USD", Subaccount: "main"})).check(t, nil, false)
	}
	id := apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Actor: "operator", Kind: "FEE", Reference: "opening", Purpose: "fee",
		Lines: []postgres.Entry{{Account: "expense", Currency: "USD", Side: "D", Amount: "0.01"}, {Account: "vault", Currency: "USD", Side: "C", Amount: "0.01"}}})).check(t, nil, false)
	q := bk.BalanceQuery{Tab: "fees", Venue: "spot"}
	first := bookBalances(t, d, s, q, "")
	if len(first.Items) != 1 || first.Items[0].Amount != "0.01" {
		t.Fatal(first)
	}
	apply(ctx, d.a, reverse("issuer", "void", id)).check(t, nil, false)
	second := bookBalances(t, d, s, q, "")
	if len(second.Items) == 1 && second.Items[0].Amount == "0" {
		return
	}
	// Crossing midnight is legal. The rebate must then belong to its own day.
	if len(second.Items) != 2 || second.Items[0].Amount != "-0.01" || second.Items[1].Amount != "0.01" ||
		second.Items[0].Day <= second.Items[1].Day {
		t.Fatal(second)
	}
}

func TestBooksTransferFeeVenue(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("10000"))).check(t, nil, false)
	for _, x := range [][3]string{{"from", "VENUE", "alpha"}, {"to", "VENUE", "beta"}, {"expense", "FEE", "firm"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: x[0], Category: x[1], Owner: x[2], Currency: "USD", Subaccount: "main"})).check(t, nil, false)
	}
	j := apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Actor: "operator", Kind: "TRANSFER", Reference: "crossVenue", Purpose: "transfer", Lines: []postgres.Entry{
		{Account: "to", Currency: "USD", Side: "D", Amount: "100"},
		{Account: "from", Currency: "USD", Side: "C", Amount: "100"},
		{Account: "expense", Currency: "USD", Side: "D", Amount: "1"},
		{Account: "from", Currency: "USD", Side: "C", Amount: "1"},
	}})).check(t, nil, false)
	totals := bookBalances(t, d, s, bk.BalanceQuery{Tab: "fees", Currency: "USD"}, "")
	filtered := bookBalances(t, d, s, bk.BalanceQuery{Tab: "fees", Currency: "USD", Venue: "alpha"}, "")
	if len(filtered.Items) != 1 || filtered.Items[0].Amount != "1" {
		t.Fatalf("expected fee 1 USD at alpha, all=%+v alpha=%+v", totals.Items, filtered.Items)
	}
	apply(ctx, d.a, reverse("issuer", "undo", j)).check(t, nil, false)
	expect(t, d.a, "(SELECT count(*)=2 AND sum(amount)=0 FROM ops_book_fees WHERE venue='alpha')")
	// The receiver paid this fee. Do not infer the payer from the principal.
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Actor: "operator", Kind: "TRANSFER", Reference: "receiverFee", Purpose: "transfer", Lines: []postgres.Entry{
		{Account: "to", Currency: "USD", Side: "D", Amount: "100"},
		{Account: "from", Currency: "USD", Side: "C", Amount: "100"},
		{Account: "expense", Currency: "USD", Side: "D", Amount: "1"},
		{Account: "to", Currency: "USD", Side: "C", Amount: "1"},
	}})).check(t, nil, false)
	expect(t, d.a, "(SELECT count(*)=1 AND sum(amount)=1 FROM ops_book_fees WHERE venue='beta')")
}

func TestBooksLegacyBrokerPosition(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("10000"))).check(t, nil, false)
	for _, x := range [][4]string{{"pos", "BROKER", "fx", "paper1.position"}, {"deposit", "BROKER", "fx", "paper1.margin"}, {"capital", "EQUITY", "issuer", "own"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: x[0], Category: x[1], Owner: x[2], Currency: "USD", Subaccount: x[3]})).check(t, nil, false)
	}
	execute(t, d.a, `INSERT INTO fx_trade_heads(entity_id,venue,venue_account,pair,sender,target,trading_key,position_key,collateral_key,expense_key,binding,revision,enabled)
 VALUES ('issuer','fx','paper1','EUR/USD','sender','target','desk','pos','deposit','expense',decode(repeat('00',32),'hex'),1,true)`)
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Actor: "operator", Kind: "OPENING", Reference: "legacy", Purpose: "opening", Lines: []postgres.Entry{
		{Account: "pos", Currency: "USD", Side: "D", Amount: "11"},
		{Account: "deposit", Currency: "USD", Side: "D", Amount: "7"},
		{Account: "capital", Currency: "USD", Side: "C", Amount: "18"},
	}})).check(t, nil, false)
	actual := bookBalances(t, d, s, bk.BalanceQuery{Tab: "balances", Category: "BROKER"}, "")
	filtered := bookBalances(t, d, s, bk.BalanceQuery{Tab: "settlement", Venue: "fx"}, "")
	if len(filtered.Items) != 1 || filtered.Items[0].Amount != "11" {
		t.Fatalf("expected only position 11 USD, all=%+v settlement=%+v", actual.Items, filtered.Items)
	}
}

// Two equal credits make the payer ambiguous from the amounts alone. The
// sealed fee identifies the receiving account, and is repeated on both legs.
func TestBooksTransferFeeEvidence(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("10000"))).check(t, nil, false)
	for _, x := range [][3]string{{"from", "VENUE", "alpha"}, {"to", "VENUE", "beta"}, {"expense", "FEE", "issuer"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: x[0], Category: x[1], Owner: x[2], Currency: "USD", Subaccount: "main"})).check(t, nil, false)
	}
	j := apply(ctx, d.a, post(postgres.Journal{Entity: s.Entity, Actor: "operator", Kind: "TRANSFER", Reference: "equal", Purpose: "verified", Lines: []postgres.Entry{
		{Account: "from", Currency: "USD", Side: "C", Amount: "1"}, {Account: "to", Currency: "USD", Side: "D", Amount: "1"},
		{Account: "to", Currency: "USD", Side: "C", Amount: "1"}, {Account: "expense", Currency: "USD", Side: "D", Amount: "1"},
	}})).check(t, nil, false)
	q := bk.BalanceQuery{Tab: "fees", Currency: "USD"}
	if x := bookBalances(t, d, s, q, ""); len(x.Items) != 1 || x.Items[0].Venue != "" {
		t.Fatal("ambiguous payer", x)
	}
	execute(t, d.a, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES ('issuer','a','CEX','alpha','main','A','','','','','','',''),('issuer','b','CEX','beta','main','B','','','','','','','');
 INSERT INTO registry_bindings VALUES ('issuer','a','from','USD','VENUE'),('issuer','b','to','USD','VENUE');
 INSERT INTO registry_recipients(entity_id,id,owner_kind,party,currency,channel,network,address,tag,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,target_ref)
 VALUES('issuer','self','OWN','','USD','test','test','synthetic','','','','','','','','',repeat('a',64))`)
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := d.a.Exec(ctx, `WITH cmd AS (
     INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
     VALUES ('issuer','operator','transfer',1,'CASH_REGISTER',repeat('a',64)) RETURNING id)
    INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
      SELECT id,'issuer','','','from',true,'{"operationId":"transfer","audit":{}}'::jsonb FROM cmd;
    INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body)
      SELECT 'issuer',leg,'verifier',repeat(key,64),1704067200000000,
      '{"Expense":"expense","Fee":{"ledgerKey":"to","externalId":"b","currency":"USD","amount":"1"}}'::jsonb
      FROM (VALUES('out','a'),('in','b')) parts(leg,key);
    INSERT INTO registry_movements(entity_id,operation_id,leg_id,actor,direction,owner_kind,party,channel,network,ledger_key,currency,
      amount_text,external_id,external_revision,recipient_id,recipient_revision,target_ref,occurred_at)
    VALUES ('issuer','transfer','out','operator','OUTBOUND','OWN','','test','test','from','USD','1','a',1,'self',1,repeat('a',64),'2024-01-01T00:00:00Z'),
           ('issuer','transfer','in','operator','INBOUND','OWN','','test','test','to','USD','1','b',1,NULL,0,'','2024-01-01T00:00:00Z');
    INSERT INTO ops_movement_legs VALUES ('issuer','transfer','out','out'),('issuer','transfer','in','in')`)
		if err != nil {
			return err
		}
		_, err = d.a.Exec(ctx, `INSERT INTO ops_movements(entity_id,operation_id,kind,party,journal_id,memo) VALUES('issuer','transfer','TRANSFER','',$1,'')`, j)
		return err
	}))
	q.Venue = "beta"
	if x := bookBalances(t, d, s, q, ""); len(x.Items) != 1 || x.Items[0].Amount != "1" {
		t.Fatal("fee evidence", x)
	}
	apply(ctx, d.a, reverse("issuer", "undo", j)).check(t, nil, false)
	expect(t, d.a, "(SELECT count(*)=2 AND sum(amount)=0 FROM ops_book_fees WHERE venue='beta')")
}

func TestBooksObligationCut(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	receipt := opsRegister(t, d, s, opsVerified("paid", "USDT", "3503.5", "RECEIPT"))
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), receipt, "received", "3503.5"), "")
	var deadline int64
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT due_us FROM obligations WHERE id=1").Scan(&deadline))
	execute(t, d.a, `CREATE TABLE book_clock(at_time timestamptz);
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM book_clock; $$`)
	execute(t, d.a, "INSERT INTO book_clock VALUES($1)", time.UnixMicro(deadline-1))
	q := bk.BalanceQuery{Tab: "settlement", Party: "client"}
	before := bookBalances(t, d, s, q, "")
	if len(before.Items) != 2 || before.Items[1].Currency != "USDT" || before.Items[1].ShadowState != "PREVIEW" || before.Items[1].ShadowRelease == nil || *before.Items[1].ShadowRelease != "3503.5" {
		t.Fatal("missing live preview immediately before the deadline")
	}
	export := q
	export.Snapshot = before.Snapshot
	if !bytes.Contains(bookExport(t, d, s, export, "").Data, []byte("'3503.5,'PREVIEW")) {
		t.Fatal("missing live preview in export")
	}
	// No settlement or scheduled task has stored OVERDUE yet. Read the
	// obligation, exposure and export at precisely the same business time.
	execute(t, d.a, "UPDATE book_clock SET at_time=$1", time.UnixMicro(deadline))
	if o := opsDue(t, d, s); o.State != "REVIEW" || o.ReviewReason != "OVERDUE" || o.DueAt != time.UnixMicro(deadline).UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("late obligation")
	}
	if u := opsLine(t, d, s).Capacity; u.Status != "FROZEN" || u.Used != "3503.5" || u.Available != "0" {
		t.Fatal("unexpected hold", u)
	}
	current := bookBalances(t, d, s, q, "")
	if len(current.Items) != 2 || current.Items[0].Currency != "BTC" || current.Items[1].Currency != "USDT" {
		t.Fatal("missing leg")
	}
	for _, row := range current.Items {
		if row.ShadowState != "UNAVAILABLE" || row.ShadowRelease != nil || row.Used == nil || *row.Used != "3503.5" {
			t.Fatal("stale preview at deadline", row.Currency, row.ShadowState)
		}
	}
	bookExport(t, d, s, export, "VERSION_CONFLICT")
	export.Snapshot = current.Snapshot
	file := bookExport(t, d, s, export, "")
	if file.Rows != 2 || bytes.Count(file.Data, []byte(",,'UNAVAILABLE\r\n")) != 2 || bytes.Contains(file.Data, []byte("PREVIEW")) {
		t.Fatal("export did not withhold both previews")
	}
	expect(t, d.a, `(SELECT review='' AND NOT released FROM settlement_status WHERE id=1)
	 AND (SELECT count(*)=1 FROM settlement_actions)
	 AND (SELECT used=3503.5 FROM capacity_usage WHERE institution_id='client')`)
}

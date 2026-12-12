//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"

	"path/filepath"
	"strings"
	"testing"
)

func registrySchema(t *testing.T) *database {
	t.Helper()
	d := openDatabase(t)
	paths, e := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, e)
	for _, p := range paths[1:] {
		name := strings.TrimSuffix(filepath.Base(p), ".sql")
		if name >= "00027" {
			break
		}
		extendSchema(t, d, name)
	}
	up1, down1 := extendSchema(t, d, "00027_registry")
	up2, down2 := extendSchema(t, d, "00028_recipients")
	requireOK(t, d.migrate(t.Context(), down2))
	requireOK(t, d.migrate(t.Context(), down1))
	requireOK(t, d.migrate(t.Context(), up1))
	requireOK(t, d.migrate(t.Context(), up2))
	return d
}

func TestRegistryUpgrade(t *testing.T) {
	d := registrySchema(t)
	expect(t, d.a, "to_regclass('registry_movements') IS NOT NULL")
}

type registryBench struct {
	*database
	op  ops.Operator
	key *registry.Protector
}

func regEdit(id string) registry.Edit {
	return registry.Edit{OperationID: id, Action: "CREATE", ExpectedVersion: "0", Reason: "verified locally", Proof: "case-" + id}
}
func regClose(id string) registry.Edit {
	e := regEdit(id)
	e.Action, e.ExpectedVersion = "DISABLE", "1"
	return e
}

func (d *registryBench) write(t *testing.T, c registry.Command) operation {
	t.Helper()
	p, e := registry.Prepare(d.op.Entity, "session-A", d.key, c)
	requireOK(t, e)
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		_, e := f.ApplyRegistry(ctx, d.op, p)
		return postgres.Result{ID: 1}, e
	}
}

func (d *registryBench) save(t *testing.T, c registry.Command) registry.Result {
	t.Helper()
	p, e := registry.Prepare(d.op.Entity, "session-A", d.key, c)
	requireOK(t, e)
	var out registry.Result
	requireOK(t, postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var err error
		out, err = f.ApplyRegistry(t.Context(), d.op, p)
		return err
	}))
	return out
}

func (d *registryBench) reject(t *testing.T, c registry.Command) {
	t.Helper()
	v := apply(t.Context(), d.a, d.write(t, c))
	if v.err == nil {
		t.Fatalf("accepted invalid %T", c)
	}
}

func (d *registryBench) read(t *testing.T, s ops.Operator, q registry.Query) registry.Page {
	t.Helper()
	var out registry.Page
	requireOK(t, postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var err error
		out, err = f.ReadRegistry(t.Context(), s, q)
		return err
	}))
	return out
}

func regBench(t *testing.T) *registryBench {
	t.Helper()
	db := registrySchema(t)
	db.seed(t)
	k, e := registry.NewProtector("demo", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, e)
	d := &registryBench{database: db, op: ops.Operator{Entity: "issuer", Actor: "console", Role: "operator", Revision: 7, AllAccounts: true, AllParties: true,
		Grants: []string{"REGISTRY_READ", "BENEFICIARY_READ", "CASH_REGISTER", "CASH_READ", "ACCOUNT_MANAGE", "BANK_REVEAL", "RECIPIENT_MANAGE", "EXTERNAL_MANAGE", "DICTIONARY_MANAGE"}}, key: k}
	for _, v := range [][3]string{{"ENTITY", "issuer", ""}, {"CHANNEL", "wire", "BANK"}, {"CHANNEL", "BITCOIN", "CHAIN"}, {"VENUE", "spot", ""}, {"VENUE", "fx", ""}, {"CURRENCY", "USD", ""}, {"CURRENCY", "EUR", ""}, {"CURRENCY", "BTC", ""}, {"CURRENCY", "JPY", ""}} {
		d.save(t, registry.DictionaryChange{Edit: regEdit("code-" + v[1]), Kind: v[0], Code: v[1], Name: v[1], ChannelType: v[2]})
	}
	return d
}

func regBank() registry.ExternalChange {
	return registry.ExternalChange{Edit: regEdit("add-bank"), ID: "b", Kind: "BANK", Name: "Regional", Provider: "wire", AccountAlias: "bank1", Assets: []string{"USD", "EUR"},
		Bank: &registry.Bank{Holder: "Office", Number: "192837465001", BankName: "Test", Region: "HK"}}
}
func regSpot() registry.ExternalChange {
	return registry.ExternalChange{Edit: regEdit("add-spot"), ID: "v", Kind: "CEX", Name: "Local", Provider: "spot", AccountAlias: "alias", Assets: []string{"BTC"}}
}
func regTarget() registry.RecipientChange {
	return registry.RecipientChange{Edit: regEdit("add-payee"), ID: "payee", OwnerKind: "CUSTOMER", Party: "client", Currency: "USD", Channel: "wire",
		Bank: &registry.Bank{Holder: "Customer", Number: "997856341234", BankName: "Synthetic", Region: "HK"}}
}
func regCash(ref, key string) postgres.Journal {
	return postgres.Journal{Entity: "issuer", Kind: "TEST", Reference: ref, Purpose: "registry", Actor: "console",
		Lines: []postgres.Entry{{Account: key, Currency: "USD", Side: "C", Amount: "9"}, {Account: "client", Currency: "USD", Side: "D", Amount: "9"}}}
}

func TestRegistryLifecycle(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	bank := regBank()
	d.save(t, bank)
	d.reject(t, bank)
	d.reject(t, registry.DictionaryChange{Edit: regClose("stop-wire"), Kind: "CHANNEL", Code: "wire"})
	d.reject(t, registry.DictionaryChange{Edit: regClose("stop-usd"), Kind: "CURRENCY", Code: "USD"})
	copyBank := regBank()
	copyBank.Edit, copyBank.ID, copyBank.AccountAlias = regEdit("dup-bank"), "another", "alias2"
	d.reject(t, copyBank)
	var accounts, clients []registry.Account
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		var e error
		accounts, e = f.BankBindings(ctx, d.op, "USD")
		if e != nil {
			return e
		}
		clients, e = f.OpenClientAccounts(ctx, d.op, "client", []string{"EUR", "USD"})
		return e
	}))
	if len(accounts) != 1 || len(clients) != 4 || accounts[0].ExternalID != "b" || accounts[0].Category != "BANK" || clients[0].LedgerKey != clients[2].LedgerKey || clients[0].LedgerKey == clients[1].LedgerKey {
		t.Fatal("binding dimensions")
	}
	key := accounts[0].LedgerKey
	page := d.read(t, d.op, registry.Query{Resource: "externals", Kind: "BANK", Status: "ACTIVE", Search: "gio"})
	all := page.Items.([]registry.External)
	if len(all) != 1 || len(all[0].Accounts) != 2 || all[0].Bank.Last4 != "5001" || all[0].Accounts[0].LedgerKey != key {
		t.Fatal("bank projection")
	}
	encoded, _ := json.Marshal(page)
	if strings.Contains(string(encoded), bank.Bank.Number) {
		t.Fatal("unmasked bank")
	}
	limited := d.op
	limited.AllAccounts = false
	if len(d.read(t, limited, registry.Query{Resource: "externals"}).Items.([]registry.External)) != 0 {
		t.Fatal("unauthorized bank")
	}
	limited.Accounts = []string{key}
	if len(d.read(t, limited, registry.Query{Resource: "accounts"}).Items.([]registry.Account)) != 2 {
		t.Fatal("account scope")
	}
	dis := registry.ExternalChange{Edit: regClose("disable-b"), ID: "b"}
	execute(t, d.a, "INSERT INTO registry_pending VALUES ('issuer','approval',$1,'USD')", key)
	d.reject(t, dis)
	execute(t, d.a, "DELETE FROM registry_pending WHERE approval_id='approval'")
	first := regCash("incoming", key)
	id := apply(ctx, d.a, post(first)).check(t, nil, false)
	d.reject(t, dis)
	snapshots := d.read(t, d.op, registry.Query{Resource: "externals", ID: "b"}).Items.([]registry.External)
	if snapshots[0].Accounts[1].Balance != "-9" {
		t.Fatal("stale balance")
	}
	apply(ctx, d.a, reverse("issuer", "correction", id)).check(t, nil, false)
	_, postAfterStop := d.contend(t, d.write(t, dis), post(regCash("late", key)), false)
	if !errors.Is(postAfterStop.err, postgres.ErrConflict) {
		t.Fatalf("post to disabled account: %v", postAfterStop.err)
	}
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(NOT registry_active AND balance=0) FROM ledger_accounts WHERE account_key=$1) AND NOT EXISTS(SELECT FROM journals WHERE reference='late')", key)
	expect(t, d.b, "(SELECT count(*)=2 FROM registry_events WHERE section='externals') AND (SELECT bool_and(to_jsonb(e)::text NOT LIKE '%192837465001%') FROM registry_externals e)")
	e := regEdit("rename")
	e.Action, e.ExpectedVersion = "RENAME", "1"
	change := registry.DictionaryChange{Edit: e, Kind: "CURRENCY", Code: "JPY", Name: "Japanese yen"}
	renamed := d.save(t, change)
	if renamed.OldValue != "JPY" || renamed.Version != "2" {
		t.Fatal("renaming")
	}
	closeJPY := registry.DictionaryChange{Edit: regClose("stop-jpy"), Kind: "CURRENCY", Code: "JPY"}
	d.reject(t, closeJPY)
	closeJPY.ExpectedVersion = "2"
	d.save(t, closeJPY)
	q := registry.Query{Resource: "dictionaries", Limit: 2}
	p := d.read(t, d.op, q)
	if len(p.Items.([]registry.Dictionary)) != 2 || p.NextCursor == "" {
		t.Fatal("cursor absent")
	}
	q.Cursor = p.NextCursor
	next := d.read(t, d.op, q)
	if p.Items.([]registry.Dictionary)[1].Code == next.Items.([]registry.Dictionary)[0].Code {
		t.Fatal("unstable cursor")
	}
	q.Status = "ACTIVE"
	if err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error { _, e := f.ReadRegistry(ctx, d.op, q); return e }); err == nil {
		t.Fatal("cursor crossed filter")
	}
	_, err := d.a.Exec(ctx, "UPDATE registry_codes SET code='CHF' WHERE code='JPY'")
	if err == nil {
		t.Fatal("renamed permanent code")
	}
	_, err = d.a.Exec(ctx, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency) VALUES('issuer','manual','FEE','issuer','test','JPY')")
	code(t, err, "LP005")
	_, err = d.a.Exec(ctx, "UPDATE registry_events SET actor='rewritten'")
	if err == nil {
		t.Fatal("modified audit")
	}
	raw, err := os.ReadFile("../../db/migrations/00028_recipients.sql")
	requireOK(t, err)
	_, down, _ := strings.Cut(string(raw), "-- +goose Down")
	requireOK(t, d.migrate(ctx, down))
	raw, err = os.ReadFile("../../db/migrations/00027_registry.sql")
	requireOK(t, err)
	_, down, _ = strings.Cut(string(raw), "-- +goose Down")
	code(t, d.migrate(ctx, down), "LP007")
}

func TestRegistryVenueRacesAndRollback(t *testing.T) {
	d := regBench(t)
	first := regSpot()
	second := first
	second.ID, second.Kind, second.AccountAlias, second.Edit = "second", "BROKER", "paper", regEdit("add-again")
	_, loser := d.contend(t, d.write(t, first), d.write(t, second), false)
	if loser.err == nil {
		t.Fatal("duplicate routing account")
	}
	d.reject(t, registry.DictionaryChange{Edit: regClose("disable-spot"), Kind: "VENUE", Code: "spot"})
	expect(t, d.a, "(SELECT count(*)=1 FROM registry_externals WHERE provider='spot') AND (SELECT count(*)=1 FROM registry_bindings WHERE role='VENUE')")
	execute(t, d.a, `CREATE FUNCTION fail_second_account() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.currency='USD' AND NEW.role='BROKER_MARGIN' THEN RAISE EXCEPTION 'injected'; END IF; RETURN NEW; END;$$;
 CREATE TRIGGER fail_last BEFORE INSERT ON registry_bindings FOR EACH ROW EXECUTE FUNCTION fail_second_account();`)
	fx := registry.ExternalChange{Edit: regEdit("add-fx"), ID: "fx", Kind: "BROKER", Name: "FX", Provider: "fx", AccountAlias: "paper1", Assets: []string{"EUR", "USD"}}
	d.reject(t, fx)
	expect(t, d.b, "NOT EXISTS(SELECT FROM ledger_accounts WHERE category='BROKER') AND NOT EXISTS(SELECT FROM registry_externals WHERE id='fx') AND NOT EXISTS(SELECT FROM registry_events WHERE operation_id='add-fx')")
	execute(t, d.a, "DROP TRIGGER fail_last ON registry_bindings")
	d.save(t, fx)
	expect(t, d.a, "(SELECT count(*)=4 AND count(DISTINCT account_key)=2 AND bool_and(subaccount IN ('paper1.position','paper1.margin')) FROM ledger_accounts WHERE category='BROKER')")
	a := registry.AccountChange{Edit: regEdit("create-fee"), Dimensions: registry.Dimensions{Role: "FEE", Owner: "issuer", Subaccount: "general", Currency: "EUR"}}
	d.save(t, a)
	a.Edit = regClose("close-fee")
	d.save(t, a)
	d.reject(t, a)
	_, err := d.a.Exec(t.Context(), "UPDATE ledger_accounts SET registry_active=true,registry_revision=1 WHERE category='FEE'")
	code(t, err, "LP005")
}

func (d *registryBench) payment(t *testing.T) registry.Movement {
	t.Helper()
	d.save(t, regBank())
	target := regTarget()
	d.save(t, target)
	a, _ := regBank().Accounts("issuer")
	reveal := registry.Reveal{Edit: regClose("reveal-one"), Target: "RECIPIENT", ID: "payee", MovementID: "payment", LegID: "pay", Currency: "USD", Amount: "9", LedgerKey: a[0].LedgerKey, ExternalID: "b", ExternalRevision: "1"}
	reveal.Action = "REVEAL"
	shown := d.save(t, reveal)
	if shown.Disclosure == nil || shown.Disclosure.Number != target.Bank.Number {
		t.Fatal("failed to reveal")
	}
	encoded, _ := json.Marshal(shown)
	if strings.Contains(string(encoded), target.Bank.Number) {
		t.Fatal("disclosure persisted")
	}
	d.reject(t, reveal)
	proof, e := registry.TargetProof("issuer", d.key, target)
	requireOK(t, e)
	return registry.Movement{OperationID: "payment", LegID: "pay", Direction: "OUTBOUND", OwnerKind: "CUSTOMER", Party: "client", Currency: "USD", Amount: "9", Channel: "wire",
		LedgerKey: a[0].LedgerKey, ExternalID: "b", ExternalRevision: 1, RecipientID: "payee", RecipientRevision: 1, Proof: proof, RevealID: "reveal-one", Session: "session-A", At: time.Now().UTC().Truncate(time.Microsecond)}
}

func registerPayment(s ops.Operator, m registry.Movement) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		b, e := f.LockRegistry(ctx, s, m)
		if e != nil {
			return postgres.Result{}, e
		}
		if b.LedgerKey != m.LedgerKey || b.RecipientID != m.RecipientID || b.TargetRef != m.Proof || b.Category != "BANK" {
			return postgres.Result{}, errors.New("unsafe binding")
		}
		return f.Post(ctx, regCash(m.OperationID, b.LedgerKey))
	}
}

func TestRegistryPayments(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	m := d.payment(t)
	execute(t, d.a, `INSERT INTO registry_reveals(entity_id,reveal_id,actor,auth_revision,session_ref,target,target_id,target_revision,
  operation_id,leg_id,currency,amount_text,ledger_key,external_id,external_revision,issued_at,expires_at)
  SELECT entity_id,'expired',actor,auth_revision,session_ref,target,target_id,target_revision,
   operation_id,leg_id,currency,amount_text,ledger_key,external_id,external_revision,
   clock_timestamp()-interval '5 minutes',clock_timestamp()-interval '3 minutes'
   FROM registry_reveals WHERE reveal_id='reveal-one'`)
	stale := m
	stale.RevealID = "expired"
	if apply(ctx, d.b, registerPayment(d.op, stale)).err == nil {
		t.Fatal("expired disclosure accepted")
	}
	page := d.read(t, d.op, registry.Query{Resource: "recipients", Party: "client", Currency: "USD", Channel: "wire", Status: "ACTIVE"})
	view := page.Items.([]registry.Recipient)
	if len(view) != 1 || view[0].Bank.Last4 != "1234" {
		t.Fatal("missing bank hint")
	}
	limited := d.op
	limited.AllParties = false
	limited.Parties = []string{"other"}
	if len(d.read(t, limited, registry.Query{Resource: "recipients"}).Items.([]registry.Recipient)) != 0 {
		t.Fatal("cross-party read")
	}
	for _, change := range []func(*registry.Movement, *ops.Operator){
		func(m *registry.Movement, _ *ops.Operator) { m.Session = "session-B" },
		func(m *registry.Movement, _ *ops.Operator) { m.Proof = strings.Repeat("a", 64) },
		func(m *registry.Movement, _ *ops.Operator) { m.RecipientRevision++ },
		func(m *registry.Movement, _ *ops.Operator) { m.ExternalRevision++ },
		func(m *registry.Movement, _ *ops.Operator) { m.At = time.Unix(10, 0).UTC() },
		func(m *registry.Movement, _ *ops.Operator) { m.At = m.At.Add(time.Hour) },
		func(m *registry.Movement, _ *ops.Operator) { m.Party = "other" },
		func(m *registry.Movement, _ *ops.Operator) { m.OwnerKind, m.Party = "OWN", "" },
		func(m *registry.Movement, _ *ops.Operator) { m.Amount = "10" },
		func(m *registry.Movement, _ *ops.Operator) { m.LegID = "other" },
		func(m *registry.Movement, _ *ops.Operator) { m.OperationID = "other" },
		func(m *registry.Movement, _ *ops.Operator) { m.Channel = "BITCOIN" },
		func(m *registry.Movement, _ *ops.Operator) { m.Currency = "EUR" },
		func(m *registry.Movement, _ *ops.Operator) { m.ExternalID = "v" },
		func(m *registry.Movement, _ *ops.Operator) { m.LedgerKey = "other" },
		func(m *registry.Movement, _ *ops.Operator) { m.RevealID = "other" },
		func(_ *registry.Movement, s *ops.Operator) { s.Actor = "other" },
		func(_ *registry.Movement, s *ops.Operator) { s.Entity = "neighbor" },
		func(_ *registry.Movement, s *ops.Operator) { s.Revision++ },
		func(_ *registry.Movement, s *ops.Operator) { s.Role = "ops-reader" },
		func(_ *registry.Movement, s *ops.Operator) { *s = limited },
	} {
		copy, s := m, d.op
		change(&copy, &s)
		if apply(ctx, d.a, registerPayment(s, copy)).err == nil {
			t.Fatal("bad proof accepted")
		}
	}
	expect(t, d.a, "NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM journals)")
	// Crash after consuming the disclosure, before receipt. The same proof
	// is still usable after the transaction aborts.
	injected := errors.New("simulated downstream abort")
	e := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, err := registerPayment(d.op, m)(ctx, f); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(e, injected) {
		t.Fatal(e)
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM journals)")
	stop := registry.RecipientChange{Edit: regClose("block-payee"), ID: "payee"}
	_, closed := d.contend(t, registerPayment(d.op, m), d.write(t, stop), false)
	requireOK(t, closed.err)
	if apply(ctx, d.b, registerPayment(d.op, m)).err == nil {
		t.Fatal("reuse after suspension")
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM registry_movements)
  AND (SELECT count(*)=1 FROM journals)
  AND (SELECT count(*)=2 FROM registry_reveals)
  AND NOT EXISTS(SELECT FROM registry_recipients WHERE active)
  AND (SELECT bool_and(to_jsonb(t)::text NOT LIKE '%997856341234%') FROM registry_recipients t)
  AND (SELECT bool_and(to_jsonb(t)::text NOT LIKE '%997856341234%') FROM registry_events t)
  AND (SELECT bool_and(to_jsonb(t)::text NOT LIKE '%997856341234%') FROM registry_reveals t)`)
	raw, e := os.ReadFile("../../db/migrations/00028_recipients.sql")
	requireOK(t, e)
	_, down, _ := strings.Cut(string(raw), "-- +goose Down")
	code(t, d.migrate(ctx, down), "LP007")
}

func TestRegistryRejectLatePayments(t *testing.T) {
	d := regBench(t)
	m := d.payment(t)
	stop := registry.RecipientChange{Edit: regClose("stop-first"), ID: "payee"}
	_, waiter := d.contend(t, d.write(t, stop), registerPayment(d.op, m), false)
	if waiter.err == nil {
		t.Fatal("late payment after deactivation")
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM journals)")
}

func TestRegistryOwnTransfer(t *testing.T) {
	d := regBench(t)
	d.save(t, regSpot())
	d.save(t, registry.DictionaryChange{Edit: regEdit("newVenue"), Kind: "VENUE", Code: "alt", Name: "Other"})
	alt := regSpot()
	alt.Provider, alt.ID, alt.Edit = "alt", "alt1", regEdit("add-alt")
	d.save(t, alt)
	payee := registry.RecipientChange{Edit: regEdit("own-address"), ID: "self", OwnerKind: "OWN", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN",
		Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	d.save(t, payee)
	proof, e := registry.TargetProof("issuer", nil, payee)
	requireOK(t, e)
	view := d.read(t, d.op, registry.Query{Resource: "recipients", OwnerKind: "OWN"}).Items.([]registry.Recipient)
	if len(view) != 1 || view[0].Address != payee.Address {
		t.Fatal("chain address hidden")
	}
	src, _ := regSpot().Accounts("issuer")
	dst, _ := alt.Accounts("issuer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	send := registry.Movement{OperationID: "transfer", LegID: "out", Direction: "OUTBOUND", OwnerKind: "OWN", Currency: "BTC", Amount: "0.01",
		Channel: "BITCOIN", Network: "BITCOIN", LedgerKey: src[0].LedgerKey, ExternalID: "v", ExternalRevision: 1, RecipientID: "self", RecipientRevision: 1, Proof: proof, At: now}
	recv := send
	recv.LegID, recv.Direction, recv.LedgerKey, recv.ExternalID, recv.RecipientID, recv.RecipientRevision, recv.Proof = "in", "INBOUND", dst[0].LedgerKey, "alt1", "", 0, ""
	transfer := func(items ...registry.Movement) error {
		return postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
			rows, e := f.LockRegistryBatch(t.Context(), d.op, items)
			if e != nil {
				return e
			}
			if len(rows) != 2 || rows[0].Venue != "spot" || rows[1].Venue != "alt" {
				return errors.New("wrong transfer order")
			}
			_, e = f.Post(t.Context(), postgres.Journal{Entity: "issuer", Kind: "TEST", Reference: "transfer", Purpose: "own-transfer", Actor: "console", Lines: []postgres.Entry{
				{Account: rows[0].LedgerKey, Side: "C", Currency: "BTC", Amount: "0.01"}, {Account: rows[1].LedgerKey, Side: "D", Currency: "BTC", Amount: "0.01"}}})
			return e
		})
	}
	invalid := recv
	invalid.ExternalRevision++
	if transfer(send, invalid) == nil {
		t.Fatal("invalid receiving leg")
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM registry_movements)")
	invalid = send
	invalid.Party, invalid.OwnerKind = "client", "CUSTOMER"
	if transfer(invalid, recv) == nil {
		t.Fatal("customer confused with own")
	}
	requireOK(t, transfer(send, recv))
	if transfer(send, recv) == nil {
		t.Fatal("duplicate leg")
	}
	d.save(t, registry.RecipientChange{Edit: regClose("deactivate-self"), ID: "self"})
	send.OperationID, recv.OperationID, send.RecipientRevision = "late", "late", 2
	if transfer(send, recv) == nil {
		t.Fatal("inactive recipient accepted with current revision")
	}
	expect(t, d.b, "(SELECT count(*)=2 FROM registry_movements) AND (SELECT sum(balance)=0 AND sum(abs(balance))=0.02 FROM ledger_accounts WHERE category='VENUE')")
}

func TestRegistryOutstandingAndRouteReferences(t *testing.T) {
	d := regBench(t)
	d.save(t, regSpot())
	v, _ := regSpot().Accounts("issuer")
	key := v[0].LedgerKey
	execute(t, d.a, `INSERT INTO hedge_inventory(entity_id,venue,venue_account,asset,ledger_key,revision,available,observed_us,expires_us,changed_us)
  VALUES ('issuer','spot','alias','BTC',$1,1,1,1,2,1)`, key)
	stop := registry.ExternalChange{Edit: regClose("close-v"), ID: "v"}
	d.reject(t, stop)
	execute(t, d.a, "UPDATE hedge_inventory SET available=0,refresh_required=true")
	d.reject(t, stop)
	execute(t, d.a, "UPDATE hedge_inventory SET refresh_required=false")
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
  VALUES('issuer','client','client','BTC/USD',1,jsonb_build_object('Routes',jsonb_build_array(jsonb_build_object('Venue','spot','Inventory',$1::text))),'controller')`, key)
	d.reject(t, stop)
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
  VALUES('issuer','client','client','BTC/USD',2,'{"Routes":[]}'::jsonb,'controller')`)
	d.save(t, stop)
	_, e := d.a.Exec(t.Context(), `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
  VALUES('issuer','client','client','BTC/USD',3,jsonb_build_object('Routes',jsonb_build_array(jsonb_build_object('Venue','spot','Inventory',$1::text))),'controller')`, key)
	code(t, e, "LP005")
	_, e = d.a.Exec(t.Context(), "UPDATE registry_externals SET active=true,revision=1,disabled_at=NULL WHERE id='v'")
	if e == nil {
		t.Fatal("mutated inactive reference")
	}
	execute(t, d.a, `INSERT INTO instrument_versions(entity_id,institution_id,pair,revision,definition,actor)
  VALUES('issuer','client','BTC/USD',1,'{"Enabled":true,"Spot":"BTC/USDT","FX":"USD/JPY"}','controller')`)
	d.reject(t, registry.DictionaryChange{Edit: regClose("close-jpy"), Kind: "CURRENCY", Code: "JPY"})
}

func TestRegistryNetZeroStillBlocks(t *testing.T) {
	d := regBench(t)
	d.save(t, regBank())
	bank, _ := regBank().Accounts("issuer")
	key := bank[0].LedgerKey
	execute(t, d.a, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency) VALUES ('issuer','client','CLIENT','client','main','EUR')")
	j := regCash("fx", key)
	j.Lines = append(j.Lines, postgres.Entry{Account: key, Currency: "EUR", Side: "D", Amount: "9"}, postgres.Entry{Account: "client", Currency: "EUR", Side: "C", Amount: "9"})
	apply(t.Context(), d.a, post(j)).check(t, nil, false)
	expect(t, d.b, "(SELECT sum(balance)=0 AND sum(abs(balance))=18 FROM ledger_accounts WHERE account_key=$1)", key)
	d.reject(t, registry.ExternalChange{Edit: regClose("stop"), ID: "b"})
	expect(t, d.b, "(SELECT bool_and(registry_active) FROM ledger_accounts WHERE account_key=$1)", key)
}

func TestRegistryLegacyReceivingAccount(t *testing.T) {
	d := regBench(t)
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
  VALUES('issuer','original','VENUE','spot','legacy','BTC'),('issuer','original','VENUE','spot','legacy','USD')`)
	alternate := regSpot()
	d.reject(t, alternate)
	same := regSpot()
	same.AccountAlias = "legacy"
	d.reject(t, same)
	expect(t, d.b, "NOT EXISTS(SELECT FROM registry_externals) AND NOT EXISTS(SELECT FROM registry_bindings)")
	same.Assets = []string{"BTC", "USD"}
	d.save(t, same)
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(account_key='original') FROM registry_bindings WHERE external_id='v')")
	_, e := d.a.Exec(t.Context(), `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
   VALUES('issuer','other','VENUE','spot','hidden','BTC')`)
	code(t, e, "LP005")
}

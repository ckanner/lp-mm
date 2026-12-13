//go:build integration

package integration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func TestRegistryHistoricalPrivacy(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	bank, recipient := regBank(), regTarget()
	prepare := func(x registry.Command) registry.Prepared {
		p, err := registry.Prepare("issuer", "session-A", d.key, x)
		requireOK(t, err)
		return p
	}
	// Insert the legacy public columns directly. The protected number still
	// belongs to the same synthetic account and the normal reveal must work.
	const grouped = "1928_3746:5001"
	b := prepare(bank).Bank()
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "bank-20261213", Category: "BANK", Owner: "wire", Subaccount: grouped, Currency: "USD"})).check(t, nil, false)
	execute(t, d.a, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES('issuer','b','BANK','wire',$1,$1,$1,$2,$3,$4,$5,$6,$7)`,
		grouped, bank.Bank.BankName, bank.Bank.Region, b.Last4, b.Index, b.KeyID, b.Ciphertext)
	execute(t, d.a, `INSERT INTO registry_bindings VALUES('issuer','b','bank-20261213','USD','BANK')`)
	// Sealing the number depends on bank, region and ID, not the holder.
	// The target proof *does* depend on the exact historic holder though.
	k := prepare(recipient).Bank()
	recipient.Bank.Holder = grouped
	target, err := registry.TargetProof("issuer", d.key, recipient)
	if err != nil || target != "e03f2d7c54aa87ee0e1577cfe5bff0b07049ed668f335ef6c1413554058500e1" {
		t.Fatal("legacy holder did not reproduce its original target/v1 proof")
	}
	if _, err = registry.Prepare("issuer", "session-A", d.key, recipient); err == nil {
		t.Fatal("historical bank label accepted in a new registration")
	}
	execute(t, d.a, `INSERT INTO registry_recipients(entity_id,id,owner_kind,party,currency,channel,network,address,tag,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,target_ref)
 VALUES('issuer','payee','CUSTOMER','client','USD','wire','','','',$1,$2,$3,$4,$5,$6,$7,$8)`,
		recipient.Bank.Holder, recipient.Bank.BankName, recipient.Bank.Region, k.Last4, k.Index, k.KeyID, k.Ciphertext, target)
	execute(t, d.a, `INSERT INTO registry_codes(entity_id,kind,code,display_name) VALUES('issuer','VENUE','legacy',$1)`, grouped)
	execute(t, d.a, `WITH cmd AS (
 INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
 VALUES('issuer','console','legacy-20261213',7,'DICTIONARY_MANAGE',repeat('a',64)) RETURNING id)
 INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
 SELECT id,'issuer','','','',true,jsonb_build_object('operationId','legacy-20261213','status','APPLIED','audit',
 jsonb_build_object('kind','DICTIONARY_MANAGE','section','dictionaries','resourceId','VENUE:legacy','reason',$1::text,'oldValue',$1::text,'newValue',$1::text)) FROM cmd`, grouped)
	d.op.Grants = append(d.op.Grants, "OPS_CONTEXT", "AUDIT_READ")
	view := func(x any) {
		t.Helper()
		raw, err := json.Marshal(x)
		requireOK(t, err)
		for _, s := range []string{grouped, bank.Bank.Number, recipient.Bank.Number} {
			if strings.Contains(string(raw), s) {
				t.Fatal("ordinary read disclosed bank material")
			}
		}
	}
	reader := d.op
	reader.Role, reader.Grants = "ops-reader", []string{"OPS_CONTEXT", "REGISTRY_READ", "BENEFICIARY_READ", "AUDIT_READ"}
	for _, resource := range []string{"accounts", "externals", "recipients", "dictionaries"} {
		view(d.read(t, reader, registry.Query{Resource: resource}))
	}
	external := d.read(t, reader, registry.Query{Resource: "externals", Search: "b"}).Items.([]registry.External)
	if len(external) != 1 || external[0].Bank.Last4 != b.Last4 || external[0].AccountAlias != "BANK-HIDDEN" ||
		len(external[0].Accounts) != 1 || external[0].Accounts[0].LedgerKey != "bank-20261213" {
		t.Fatal("masked list lost the original account")
	}
	if len(d.read(t, reader, registry.Query{Resource: "externals", Search: "1928"}).Items.([]registry.External)) != 0 {
		t.Fatal("name matched hidden bank digits")
	}
	restricted := reader
	restricted.AllAccounts, restricted.AllParties = false, false
	if len(d.read(t, restricted, registry.Query{Resource: "externals"}).Items.([]registry.External)) != 0 ||
		len(d.read(t, restricted, registry.Query{Resource: "recipients"}).Items.([]registry.Recipient)) != 0 {
		t.Fatal("restricted user received masked but out-of-scope items")
	}
	requireOK(t, postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		bindings, err := f.BankBindings(ctx, reader, "USD")
		if err != nil {
			return err
		}
		view(bindings)
		for _, scope := range []string{"configuration", "operations"} {
			panel, err := f.ReadOperations(ctx, reader, ops.Query{Resource: "audit-log", Scope: scope})
			if err != nil {
				return err
			}
			view(panel)
			items := panel.(ops.AuditLog).Items
			if len(items) != 1 || items[0].OperationID != "legacy-20261213" || items[0].Reason != "原备注含长数字，已隐藏" {
				t.Fatal("audit history omitted an entry or altered a reference")
			}
		}
		for _, resource := range []string{"operations", "audit"} {
			record, err := f.ReadOperations(ctx, d.op, ops.Query{Resource: resource, ID: "legacy-20261213"})
			if err != nil {
				return err
			}
			view(record)
		}
		return nil
	}))
	edit := regClose("rename-legacy")
	edit.Action = "RENAME"
	changed := d.save(t, registry.DictionaryChange{Edit: edit, Code: "legacy", Kind: "VENUE", Name: "新名称"})
	if changed.OldValue != "已隐藏" || changed.NewValue != "新名称" {
		t.Fatal("new event copied a private historical name")
	}
	show := registry.Reveal{Edit: regClose("show-legacy"), Target: "EXTERNAL", ID: "b"}
	show.Action = "REVEAL"
	if r := d.save(t, show); r.Disclosure == nil || r.Disclosure.Number != bank.Bank.Number {
		t.Fatal("authorized access to original lost")
	}
	var storedProof string
	requireOK(t, d.b.QueryRow(ctx, `SELECT bank_holder, target_ref FROM registry_recipients WHERE entity_id='issuer' AND id='payee'`).Scan(&recipient.Bank.Holder, &storedProof))
	again, err := registry.TargetProof("issuer", d.key, recipient)
	if err != nil || recipient.Bank.Holder != grouped || storedProof != target || again != storedProof {
		t.Fatal("public masking changed the original payee or payment verification")
	}
	expect(t, d.b, `(SELECT receipt#>>'{audit,reason}'=$1 FROM ops_receipts WHERE receipt->>'operationId'='legacy-20261213')
 AND (SELECT account_alias=$1 AND display_name=$1 FROM registry_externals WHERE entity_id='issuer' AND id='b')
 AND (SELECT old_value='已隐藏' FROM registry_events WHERE operation_id='rename-legacy')`, grouped)
}

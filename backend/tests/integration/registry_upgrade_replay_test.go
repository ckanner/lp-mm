//go:build integration

package integration

import (
	"crypto/rand"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func TestRegistryUpgradeReplay(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "OPS_CONTEXT", "REGISTRY_READ", "BENEFICIARY_READ", "ACCOUNT_MANAGE", "BANK_REVEAL", "EXTERNAL_MANAGE", "RECIPIENT_MANAGE", "DICTIONARY_MANAGE", "AUDIT_READ")
	manager := consoleSubject(t, d.database, profile, true)
	ticket := manager.login(t)
	store := postgres.NewProtected(d.a, d.key)
	run := func(c ops.Command) (any, error) {
		r := manager.request
		r.RequestID = rand.Text()
		return store.RunOperations(ctx, r, manager.Rules, ticket, ops.Request{Command: c})
	}
	const grouped = "1234-5678"
	dict := registry.DictionaryChange{Edit: regEdit("old-venue"), Kind: "VENUE", Code: "oldv", Name: grouped}
	dict.Reason = grouped
	bank := regBank()
	bank.AccountAlias = "old1234-5678"
	target := regTarget()
	target.Bank.Holder = grouped

	// Fingerprints captured from the three successful commands on 445d09b.
	// Never derive these expected values with the implementation under test.
	for _, old := range []struct {
		cmd                                      ops.Command
		action, section, resource, party, digest string
	}{
		{dict, "DICTIONARY_MANAGE", "dictionaries", "VENUE:oldv", "", "57d35445d35ad031e72f4eda1bf89cb9f666372495d47d2cbd04a984ce5510da"},
		{bank, "EXTERNAL_MANAGE", "externals", "b", "", "a8f9372a442e985d3469118376bb21d3d32bfdf5d4d01dd82c9b988a7da61fdc"},
		{target, "RECIPIENT_MANAGE", "recipients", "payee", "client", "536caa6adabaee0cee96fe924c2d0744f09f00be59e86d900e4881e9a2c0ae5e"},
	} {
		id := old.cmd.CommandID()
		note, value, wantNote, wantValue := "verified locally", "ACTIVE", "verified locally", "ACTIVE"
		if old.section == "dictionaries" {
			note, value, wantNote, wantValue = grouped, grouped, "原备注含长数字，已隐藏", registry.HiddenName
		}
		execute(t, d.a, `WITH cmd AS (
 INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
 VALUES('issuer','finance',$1,1,$2,$3) RETURNING id)
 INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
 SELECT id,'issuer',$4,'','',$4::text='',jsonb_build_object('operationId',$1::text,'status','APPLIED','audit',
 jsonb_build_object('kind',$2::text,'section',$5::text,'resourceId',$6::text,'reason',$7::text,'newValue',$8::text)) FROM cmd`,
			id, old.action, old.digest, old.party, old.section, old.resource, note, value)
		for range 2 {
			got, err := run(old.cmd)
			requireOK(t, err)
			receipt := got.(ops.Receipt)
			a := receipt.Audit
			if receipt.OperationID != id || receipt.Status != "APPLIED" || a == nil || a.Kind != old.action || a.ResourceID != old.resource || a.Reason != wantNote || a.NewValue != wantValue {
				t.Fatalf("wrong masked replay for %s", id)
			}
		}
		expect(t, d.b, `EXISTS(SELECT FROM ops_commands c JOIN ops_receipts r ON r.command_id=c.id
 WHERE c.operation_id=$1 AND c.fingerprint=$2 AND r.receipt#>>'{audit,reason}'=$3 AND r.receipt#>>'{audit,newValue}'=$4)`, id, old.digest, note, value)
	}
	deny := func(c ops.Command, want string) {
		t.Helper()
		got, err := run(c)
		opsWant(t, err, want)
		if got != nil {
			t.Fatal("a rejected registration returned a receipt")
		}
	}
	changed := dict
	changed.Name = "1234-5679"
	deny(changed, "OPERATION_MISMATCH")
	bank.Bank.Number = "192837465002"
	deny(bank, "OPERATION_MISMATCH")
	changed.OperationID = "new-venue"
	deny(changed, "INVALID_CONFIG")
	target.OperationID = "new-payee"
	deny(target, "INVALID_CONFIG")
	expect(t, d.b, `(SELECT count(*)=3 FROM ops_commands WHERE entity_id='issuer' AND actor='finance')
 AND NOT EXISTS(SELECT FROM registry_codes WHERE code='oldv')
 AND NOT EXISTS(SELECT FROM registry_recipients WHERE id='payee')
 AND NOT EXISTS(SELECT FROM registry_externals WHERE id='b')`)
}

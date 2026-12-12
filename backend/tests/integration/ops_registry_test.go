//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestRegistryConsole(t *testing.T) {
	d := regBench(t)
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "OPS_CONTEXT", "REGISTRY_READ", "BENEFICIARY_READ", "ACCOUNT_MANAGE", "BANK_REVEAL", "EXTERNAL_MANAGE", "RECIPIENT_MANAGE", "DICTIONARY_MANAGE", "AUDIT_READ")
	manager := consoleSubject(t, d.database, profile, true)
	ticket := manager.login(t)
	store := postgres.NewProtected(d.a, d.key)
	run := func(req ops.Request) (any, error) {
		r := manager.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, manager.Rules, ticket, req)
	}
	ctx := t.Context()
	bank, target := regBank(), regTarget()
	check := func(data any) {
		t.Helper()
		v, e := json.Marshal(data)
		requireOK(t, e)
		for _, s := range []string{bank.Bank.Number, target.Bank.Number} {
			if strings.Contains(string(v), s) {
				t.Fatal("protected number exposed outside the first response")
			}
		}
	}
	get := func(q ops.Query) any {
		t.Helper()
		v, e := run(ops.Request{Query: q})
		requireOK(t, e)
		check(v)
		return v
	}
	write := func(c ops.Command) ops.Receipt {
		t.Helper()
		v, e := run(ops.Request{Command: c})
		requireOK(t, e)
		check(v)
		a := v.(ops.Receipt)
		if a.Audit == nil || a.Audit.Actor != profile.Principal || a.OperationID != c.CommandID() {
			t.Fatal("unbound receipt")
		}
		return a
	}
	deny := func(c ops.Command) {
		t.Helper()
		if v, e := run(ops.Request{Command: c}); e == nil || v != nil {
			t.Fatal("command not rejected")
		}
	}
	first := write(bank)
	if write(regBank()).Revision != first.Revision {
		t.Fatal("repeated binding")
	}
	alt := regBank()
	alt.Bank.Number = "101010101001"
	deny(alt)
	write(target)
	write(regSpot())
	q := ops.Query{Resource: "accounts", Limit: 1}
	seen := map[string]bool{}
	for {
		page := get(q).(registry.Page)
		items := page.Items.([]registry.Account)
		if len(items) != 1 || seen[items[0].LedgerKey+"|"+items[0].Currency] {
			t.Fatalf("cursor did not advance: seen=%d items=%d next=%v", len(seen), len(items), page.NextCursor != "")
		}
		seen[items[0].LedgerKey+"|"+items[0].Currency] = true
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
		q.Currency = "JPY"
		if v, e := run(ops.Request{Query: q}); e == nil || v != nil {
			t.Fatal("cursor accepted with other filters")
		}
		q.Currency = ""
	}
	if len(seen) != 7 {
		t.Fatal("wrong number of account bindings")
	}
	for _, name := range []string{"externals", "recipients", "dictionaries"} {
		get(ops.Query{Resource: name})
	}
	show := registry.Reveal{Edit: regClose("show"), Target: "EXTERNAL", ID: "b"}
	show.Action = "REVEAL"
	bad := show
	bad.ExpectedVersion = "2"
	deny(bad)
	unprotected := postgres.New(d.a)
	if v, e := unprotected.RunOperations(ctx, manager.request, manager.Rules, ticket, ops.Request{Command: show}); !errors.Is(e, registry.ErrProtected) || v != nil {
		t.Fatal("key required", e)
	}
	result, e := run(ops.Request{Command: show})
	requireOK(t, e)
	disclosure := result.(ops.RevealReceipt)
	if disclosure.Disclosure == nil || disclosure.Disclosure.Number != bank.Bank.Number || disclosure.Disclosure.RevealID != show.OperationID {
		t.Fatal("missing disclosure")
	}
	check(disclosure.Receipt)
	replay, e := run(ops.Request{Command: show})
	requireOK(t, e)
	if retry := replay.(ops.RevealReceipt); retry.Disclosure != nil || retry.Receipt.Revision != disclosure.Receipt.Revision {
		t.Fatal("second disclosure or unstable receipt")
	}
	get(ops.Query{Resource: "operations", ID: "show"})
	get(ops.Query{Resource: "audit", ID: "show"})
	access := ops.Query{Resource: "audit-log", Scope: "operations", Action: "BANK_REVEAL"}
	reads := get(access).(ops.AuditLog)
	if len(reads.Items) != 1 || reads.Items[0].OperationID != show.OperationID || reads.Items[0].OldValue != "MASKED" || reads.Items[0].NewValue != "DISCLOSED_ONCE" {
		t.Fatal("missing bank read audit")
	}
	access.Scope = "configuration"
	if len(get(access).(ops.AuditLog).Items) != 0 {
		t.Fatal("an authorized bank read is not a configuration change")
	}
	for _, kind := range []string{"operations", "configuration"} {
		get(ops.Query{Resource: "audit-log", Scope: kind})
	}
	ticket, e = store.Session(ctx, manager.request, manager.Rules, ticket, id.Renew)
	requireOK(t, e)
	deny(show)
	reader := consoleSubject(t, d.database, id.Profile{Organization: "issuer", Principal: "observer", Role: id.OpsReader, Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}, true)
	rt := reader.login(t)
	for _, in := range []ops.Request{{Command: show}, {Query: ops.Query{Resource: "operations", ID: "show"}}, {Query: ops.Query{Resource: "recipients"}}} {
		if data, err := store.RunOperations(ctx, reader.request, reader.Rules, rt, in); err == nil || data != nil {
			t.Fatal("cross-actor access")
		}
	}
	for _, table := range []string{"ops_commands", "ops_receipts", "registry_events", "registry_externals", "registry_recipients", "registry_reveals", "access_events"} {
		var leaked bool
		requireOK(t, d.a.QueryRow(ctx, "SELECT EXISTS(SELECT FROM "+table+" r WHERE row_to_json(r)::text LIKE '%'||$1::text||'%' OR row_to_json(r)::text LIKE '%'||$2::text||'%')", bank.Bank.Number, target.Bank.Number).Scan(&leaked))
		if leaked {
			t.Fatalf("unmasked bank material persisted in %s", table)
		}
	}
	expect(t, d.a, "(SELECT count(*) FROM registry_reveals)=1 AND (SELECT count(*) FROM ops_receipts)=4")
}

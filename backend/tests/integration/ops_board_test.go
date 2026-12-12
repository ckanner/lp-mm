//go:build integration

package integration

import (
	"crypto/rand"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"slices"
	"testing"
)

func TestBoardConsole(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "AUDIT_READ")
	for _, grant := range d.op.Grants {
		if !slices.Contains(profile.Grants, grant) {
			profile.Grants = append(profile.Grants, grant)
		}
	}
	leader := consoleSubject(t, d.database, profile, true)
	ticket := leader.login(t)
	store := postgres.NewProtected(d.a, d.key)
	run := func(req ops.Request) (any, error) {
		r := leader.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, leader.Rules, ticket, req)
	}
	get := func(q ops.Query) any {
		t.Helper()
		v, e := run(ops.Request{Query: q})
		requireOK(t, e)
		return v
	}
	write := func(c ops.Command) ops.Receipt {
		t.Helper()
		v, e := run(ops.Request{Command: c})
		requireOK(t, e)
		x := v.(ops.Receipt)
		if x.Audit == nil || x.OperationID != c.CommandID() || x.Audit.Actor != profile.Principal {
			t.Fatal("wrong actor")
		}
		return x
	}
	deny := func(req ops.Request) {
		t.Helper()
		if v, e := run(req); e == nil || v != nil {
			t.Fatal("accepted stale, unsupported or unverified input")
		}
	}
	for _, q := range []ops.Query{{Resource: "venue-status"}, {Resource: "active-pairs"}} {
		if get(q).(board.Page).Revision == "" {
			t.Fatal(q)
		}
	}
	report := get(ops.Query{Resource: "checkup"}).(checkup.Report)
	if !report.Complete || report.Red != 0 || report.SettingsRevision != "1" {
		t.Fatal(report)
	}
	rules := ops.Query{Resource: "rules", Limit: 2}
	first := get(rules).(board.Page)
	rules.Cursor = first.NextCursor
	second := get(rules).(board.Page)
	if first.NextCursor == "" || first.NextCursor == second.NextCursor || first.Revision != second.Revision {
		t.Fatal("pagination")
	}
	r := d.rule(t, "SHORT_BAND")
	c := board.Change{OperationID: "edit-one", ResourceID: r.ResourceID, ExpectedVersion: r.Version, OldValue: "0", Value: "0.1", Reason: "核对小额区间"}
	receipt := write(c)
	if receipt.Audit.Currency != "BTC" || receipt.Audit.NewValue != c.Value || receipt.Audit.OldValue != c.OldValue || receipt.Audit.Version != "2" {
		t.Fatal(receipt.Audit)
	}
	if write(c).Revision != receipt.Revision || get(ops.Query{Resource: "operations", ID: c.OperationID}).(ops.Receipt).Revision != receipt.Revision {
		t.Fatal("replay")
	}
	c.Value = "0.2"
	deny(ops.Request{Command: c})
	c.OperationID = "stale"
	deny(ops.Request{Command: c})
	deny(ops.Request{Query: rules})
	if get(ops.Query{Resource: "checkup"}).(checkup.Report).Revision == report.Revision {
		t.Fatal("stale report")
	}
	h := board.Halt{OperationID: "stop", Reason: "暂停新对冲"}
	halt := write(h)
	if halt.Audit.NewValue != "HALTED" || write(h).Revision != halt.Revision {
		t.Fatal("halt replay")
	}
	deny(ops.Request{Command: board.Resume{OperationID: "run", ExpectedVersion: halt.Audit.Version, Proof: "not-verified", Reason: "尝试恢复"}})
	expect(t, d.a, `(SELECT count(*)=2 FROM ops_policy_versions) AND (SELECT count(*)=1 FROM execution_controls WHERE halted)
 AND (SELECT count(*)=1 FROM ops_commands WHERE action='RULE_MANAGE') AND (SELECT count(*)=1 FROM ops_commands WHERE action='HALT')`)
	route := d.rule(t, "SOURCE_ENABLED")
	change := board.Change{OperationID: "pause-route", ResourceID: route.ResourceID, ExpectedVersion: route.Version, OldValue: "true", Value: "false", Reason: "核对场所停用"}
	saved := write(change)
	if saved.Audit.Section != "venues" || write(change).Revision != saved.Revision {
		t.Fatal("wrong source audit")
	}
	for _, scope := range []string{"operations", "configuration"} {
		log := get(ops.Query{Resource: "audit-log", Scope: scope, Actor: profile.Principal, Action: "RULE_MANAGE", ResourceID: route.ResourceID}).(ops.AuditLog)
		if len(log.Items) != 1 {
			t.Fatalf("%s should show the venue change exactly once, got %d", scope, len(log.Items))
		}
		row := log.Items[0]
		if row.OperationID != change.OperationID || row.OldValue != "true" || row.NewValue != "false" || row.Section != "venues" || row.Reason != change.Reason {
			t.Fatal(row)
		}
	}
}

// The pre-BG09 registry check alone can neither post an unlinked
// journal nor leave a consumed bank disclosure committed.
func TestMovementEnvelope(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	m := d.payment(t)
	up, down := extendSchema(t, d.database, "00029_ops_movements")
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	if e := apply(ctx, d.a, registerPayment(d.op, m)).err; e == nil {
		t.Fatal("accepted orphan payment")
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM ops_movements) AND NOT EXISTS(SELECT FROM journals WHERE entity_id='issuer')`)
	execute(t, d.a, `INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body)
    VALUES('issuer','sample','verifier',repeat('1',64),1,'{}')`)
	_, err := d.a.Exec(ctx, `INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body)
    VALUES('issuer','other','verifier',repeat('1',64),1,'{}')`)
	code(t, err, "23505")
	_, err = d.a.Exec(ctx, "DELETE FROM ops_movement_proofs")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
	old := regBench(t)
	pay := old.payment(t)
	apply(ctx, old.a, registerPayment(old.op, pay)).check(t, nil, false)
	code(t, old.migrate(ctx, up), "LP007")
}

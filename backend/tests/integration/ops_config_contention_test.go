//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// T38. Both writers have independently authenticated and reviewed the same
// approved rule. Neither an unauthorized write nor a retry counts as a race.
func TestOpsAcceptanceConcurrentConfig(t *testing.T) {
	d := boardSetup(t)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d.database, name)
	}
	requireOK(t, d.importPolicy(t, d.approval))
	key := ops.ResourceID("issuer", "SHORT_BAND", "", "", btcRisk.Instrument)
	read := func(client financeConsole) board.Rule {
		t.Helper()
		page := client.get(t, ops.Query{Resource: "rules", ID: key}).(board.Page)
		rows := page.Items.([]board.Rule)
		if len(rows) != 1 || rows[0].ResourceID != key || !rows[0].Editable {
			t.Fatal("expected one authorized rule")
		}
		return rows[0]
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conns := [2]*pgx.Conn{d.a, d.b}
	actors := [2]string{"config-a", "config-b"}
	peers := [2]string{"127.0.0.1", "127.0.0.2"}
	edits := [2]board.Change{
		{OperationID: "band-one", ResourceID: key, Value: "0.1", Reason: "initial adjustment"},
		{OperationID: "band-two", ResourceID: key, Value: "0.2", Reason: "alternative adjustment"},
	}
	var clients [2]financeConsole
	for i, conn := range conns {
		user := consoleSubject(t, d.database, id.Profile{
			Organization: "issuer", Principal: actors[i], Role: id.Operator, TradingLead: true,
			Grants: []string{"OPS_CONTEXT", "CONFIG_READ", "AUDIT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "RULE_MANAGE", key},
		}, true)
		user.request.Address = peers[i]
		ticket := user.login(t)
		store := postgres.New(conn)
		clients[i] = func(input ops.Request) (any, error) {
			req := user.request
			req.RequestID = rand.Text()
			return store.RunOperations(ctx, req, user.Rules, ticket, input)
		}
		rule := read(clients[i])
		if rule.Version != "1" || rule.Value != "0" || !slices.Contains(rule.Options, edits[i].Value) {
			t.Fatal("writers did not start from the same approved version")
		}
		edits[i].ExpectedVersion, edits[i].OldValue = rule.Version, rule.Value
	}

	// Pause the winner at its receipt insert, after the version write. Verify
	// the second backend waits on the first, not on the test's table lock.
	var results [2]struct {
		data any
		err  error
	}
	func() {
		guard := connect(t, d.cfg)
		tx, err := guard.Begin(ctx)
		requireOK(t, err)
		var writers sync.WaitGroup
		defer writers.Wait()
		defer func() { requireOK(t, tx.Rollback(t.Context())) }()
		_, err = tx.Exec(ctx, "LOCK TABLE ops_receipts IN SHARE MODE")
		requireOK(t, err)
		blocker := int32(guard.PgConn().PID())
		for i, conn := range conns {
			pid := int32(conn.PgConn().PID())
			done := make(chan struct{})
			writers.Go(func() {
				defer close(done)
				results[i].data, results[i].err = clients[i](ops.Request{Command: edits[i]})
			})
			for {
				select {
				case <-done:
					t.Fatalf("writer %d returned before the barrier: %v", i, results[i].err)
				default:
				}
				var waiting bool
				requireOK(t, tx.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, pid).Scan(&waiting))
				if waiting {
					break
				}
			}
			var editing bool
			requireOK(t, tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND granted
                AND relation='quote_guards'::regclass AND mode='RowExclusiveLock')`, pid).Scan(&editing))
			if !editing {
				t.Fatal("writer blocked before acquiring the board write path")
			}
			blocker = pid
		}
		var unchanged bool
		requireOK(t, tx.QueryRow(ctx, `SELECT (SELECT count(*)=1 FROM ops_policy_versions)
              AND (SELECT ops_policy->>'Revision'='1' AND ops_policy#>>'{Limits,0,ShortBand}'='0'
                   FROM risk_books WHERE entity_id='issuer')
              AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM ops_receipts)
              AND (SELECT count(*)=2 AND bool_and(outcome='ADMITTED') FROM access_events
                   WHERE action='CONFIGURE' AND resource='RULE_MANAGE')`).Scan(&unchanged))
		if !unchanged {
			t.Fatal("a provisional edit became visible before its receipt committed")
		}
	}()
	requireOK(t, results[0].err)
	won := results[0].data.(ops.Receipt)
	a := won.Audit
	if won.Status != "APPLIED" || won.OperationID != edits[0].OperationID || a == nil ||
		a.Actor != actors[0] || a.OperationID != won.OperationID || a.Kind != "RULE_MANAGE" || a.ResourceID != key ||
		a.Version != "2" || a.OldValue != "0" || a.NewValue != "0.1" || a.Reason != edits[0].Reason {
		t.Fatal("winner receipt lost its identity, version or values")
	}
	var conflict *ops.Failure
	if results[1].data != nil || !errors.As(results[1].err, &conflict) || conflict.Code != "VERSION_CONFLICT" || conflict.CurrentVersion != a.Version {
		t.Fatalf("second writer did not see the winning version: %v", results[1].err)
	}
	for i, outcome := range []string{"OK", "REJECTED"} {
		expect(t, d.a, `(SELECT count(DISTINCT request_id)=1 AND bool_and(peer=$2 AND revision=1)
            AND array_agg(outcome ORDER BY id)=ARRAY['ADMITTED',$3::text] FROM access_events
            WHERE entity_id='issuer' AND site='ops' AND principal=$1 AND action='CONFIGURE' AND resource='RULE_MANAGE')`,
			actors[i], peers[i], outcome)
	}

	fresh := read(clients[1])
	stamp, err := time.Parse(time.RFC3339Nano, fresh.UpdatedAt)
	requireOK(t, err)
	if fresh.Version != a.Version || fresh.Value != a.NewValue || fresh.Actor != a.Actor || stamp.UTC().Format("2006-01-02T15:04:05.000Z") != a.EffectiveAt {
		t.Fatal("loser could not reload the winning change")
	}
	sameReceipt(t, won, clients[0].write(t, edits[0]).(ops.Receipt))
	sameReceipt(t, won, clients[0].get(t, ops.Query{Resource: "operations", ID: won.OperationID}).(ops.Receipt))
	for _, edit := range edits {
		data, err := clients[1](ops.Request{Query: ops.Query{Resource: "operations", ID: edit.OperationID}})
		opsWant(t, err, "NOT_FOUND")
		if data != nil {
			t.Fatal("loser obtained a private or uncommitted receipt")
		}
	}
	log := clients[1].get(t, ops.Query{Resource: "audit-log", Scope: "configuration", ResourceID: key}).(ops.AuditLog)
	want := ops.LogEntry{Actor: a.Actor, OperationID: won.OperationID, Address: peers[0], Section: "risk", Kind: a.Kind,
		ResourceID: key, At: a.EffectiveAt, OldValue: a.OldValue, NewValue: a.NewValue, Result: "SUCCESS", Reason: a.Reason}
	if len(log.Items) != 1 || log.Items[0] != want || log.NextCursor != "" {
		t.Fatal("configuration audit did not identify the only committed edit")
	}
	rejected := clients[0].get(t, ops.Query{Resource: "audit-log", Scope: "operations", Actor: actors[1],
		Action: "CONFIGURE", ResourceID: "RULE_MANAGE"}).(ops.AuditLog)
	if len(rejected.Items) != 1 || rejected.NextCursor != "" || rejected.Items[0].Actor != actors[1] ||
		rejected.Items[0].Address != peers[1] || rejected.Items[0].Result != "FAILED" || rejected.Items[0].Reason != "REJECTED" {
		t.Fatal("the rejected edit was not separately visible in the operations log")
	}
	expect(t, d.b, `(SELECT count(*)=2 FROM ops_policy_versions)
      AND (SELECT count(*)=1 FROM ops_policy_versions v JOIN risk_books b USING(entity_id)
           WHERE v.revision=2 AND NOT v.imported AND v.actor=$1 AND v.profile=b.ops_policy
             AND v.profile#>>'{Limits,0,ShortBand}'='0.1')
      AND (SELECT count(*)=1 FROM ops_commands) AND (SELECT count(*)=1 FROM ops_receipts)
      AND (SELECT count(*)=1 FROM ops_commands c JOIN ops_receipts r ON r.entity_id=c.entity_id AND r.command_id=c.id
           JOIN access_events e ON e.entity_id=c.entity_id AND e.principal=c.actor AND e.request_id=c.request_id
           WHERE c.actor=$1 AND c.operation_id=$2 AND c.action='RULE_MANAGE' AND e.outcome='OK' AND c.peer=e.peer)`,
		actors[0], won.OperationID)
}

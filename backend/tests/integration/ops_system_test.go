//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"strings"
	"testing"
	"time"
)

func TestOpsStaffAudit(t *testing.T) {
	d, downs := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	configureOrders(t, d)
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "OPS_CONTEXT", "STAFF_READ", "STAFF_ADMIN", "AUDIT_READ", "HEALTH_READ")
	leader := consoleSubject(t, d, profile, true)
	target := consoleSubject(t, d, id.Profile{Organization: "issuer", Role: id.Operator, Principal: "clerk", Grants: []string{"CASH_REGISTER", "CASH_READ"}}, true)
	targetTicket := target.login(t)
	client := consoleSubject(t, d, consoleClient(), true)
	protected := consoleAdmin()
	protected.Principal = "other"
	protected.TradingLead = false
	consoleSubject(t, d, protected, true)
	ticket := leader.login(t)
	store := postgres.New(d.a)
	run := func(in ops.Request) (any, error) {
		r := leader.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, leader.Rules, ticket, in)
	}
	get := func(q ops.Query) any { t.Helper(); v, e := run(ops.Request{Query: q}); requireOK(t, e); return v }
	context := get(ops.Query{Resource: "context"}).(ops.DeskContext)
	if context.Zone != "Asia/Hong_Kong" || context.Entity != "issuer" || context.Revision != "1" {
		t.Fatal(context)
	}
	q := ops.Query{Resource: "staff", Limit: 1}
	seen := map[string]bool{}
	stamp := ""
	for {
		page := get(q).(ops.StaffPage)
		if len(page.Items) != 1 || stamp != "" && stamp != page.AsOf {
			t.Fatal(page)
		}
		x := page.Items[0]
		stamp = page.AsOf
		if seen[x.Principal] || x.Principal == client.user.Principal || x.Editable != (x.Principal == "clerk") {
			t.Fatal(x)
		}
		seen[x.Principal] = true
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
	change := ops.StaffChange{OperationID: "role", ExpectedVersion: "1", Principal: "clerk", Role: "ops-reader", Enabled: true, Reason: "岗位调整"}
	for _, principal := range []string{"alice", "finance", "other", "invalid"} {
		bad := change
		bad.Principal = principal
		if result, e := run(ops.Request{Command: bad}); e == nil || result != nil {
			t.Fatal(principal, result, e)
		}
	}
	submit := func(c ops.Command) ops.Receipt {
		t.Helper()
		v, e := run(ops.Request{Command: c})
		requireOK(t, e)
		return v.(ops.Receipt)
	}
	a := submit(change)
	sameReceipt(t, a, submit(change))
	if a.Audit.Version != "2" || a.Audit.Actor != "finance" || !strings.Contains(a.Audit.NewValue, "ops-reader") {
		t.Fatal(a)
	}
	if data, e := store.RunOperations(t.Context(), target.request, target.Rules, targetTicket, ops.Request{Query: ops.Query{Resource: "cash-events"}}); !errors.Is(e, id.ErrLogin) || data != nil {
		t.Fatal("old session usable", e)
	}
	expect(t, d.a, "(SELECT revision=2 AND profile->>'Role'='ops-reader' AND profile->>'Grants' IS NULL FROM access_users WHERE principal='clerk')")
	change.OperationID = "stale"
	_, e := run(ops.Request{Command: change})
	opsWant(t, e, "VERSION_CONFLICT")
	price := ops.Change{OperationID: "raise", ResourceID: ops.ResourceID("issuer", "CREDIT_LIMIT", "client", "", ""), ExpectedVersion: "1", Value: "224000", Reason: "signed limit"}
	submit(price)
	filter := ops.Query{Resource: "audit-log", Scope: "configuration", Actor: "finance", Action: "CREDIT_LIMIT", ResourceID: price.ResourceID, From: "2000-01-01T00:00:00.000Z", Until: "2100-01-01T00:00:00.000Z"}
	config := get(filter).(ops.AuditLog)
	if len(config.Items) != 1 || config.Items[0].OldValue != "200000" || config.Items[0].NewValue != "224000" || config.Items[0].OperationID != "raise" || config.Items[0].Address != "127.0.0.1" {
		t.Fatal(config)
	}
	filter.Until = config.Items[0].At
	if len(get(filter).(ops.AuditLog).Items) != 0 {
		t.Fatal("upper bound included")
	}
	filter.Until = ""
	filter.Actor = "clerk"
	if len(get(filter).(ops.AuditLog).Items) != 0 {
		t.Fatal("actor filter escaped")
	}
	log := ops.Query{Resource: "audit-log", Scope: "operations", Limit: 1, Actor: "finance"}
	first := get(log).(ops.AuditLog)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatal(first)
	}
	log.Cursor = first.NextCursor
	wrong := log
	wrong.Actor = "clerk"
	if _, e = run(ops.Request{Query: wrong}); e == nil {
		t.Fatal("cursor crossed actor")
	}
	second := get(log).(ops.AuditLog)
	if second.AsOf != first.AsOf || second.NextCursor == first.NextCursor {
		t.Fatal(second, first)
	}
	log.Cursor = ""
	log.Limit = 100
	changes, refused := 0, 0
	for _, x := range get(log).(ops.AuditLog).Items {
		if x.Reason == "ADMITTED" {
			t.Fatal("provisional admission leaked into operation log")
		}
		if x.Kind == "STAFF_ADMIN" && x.OperationID == "role" && x.Reason == "岗位调整" && x.ResourceID == "clerk" {
			changes++
		}
		if x.Result == "FAILED" && x.Reason == "REJECTED" {
			refused++
		}
	}
	if changes != 1 || refused < 5 {
		t.Fatal(changes, refused)
	}
	raw, _ := json.Marshal(get(log))
	for _, key := range []string{"encrypted_factor", "password", "credential", "Grants", "salt"} {
		if strings.Contains(string(raw), key) {
			t.Fatal(key)
		}
	}
	code(t, d.migrate(t.Context(), downs[len(downs)-1]), "LP007")
}

func TestOpsHealth(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	laterMigrations(t, d, "00026_ops_system", "00043_wallet_recon")
	configureOrders(t, d)
	p := id.Profile{Role: id.OpsReader, Organization: "issuer", Principal: "monitor", Grants: []string{"OPS_CONTEXT", "HEALTH_READ", "AUDIT_READ", "STAFF_READ"}}
	u := consoleSubject(t, d, p, true)
	ticket := u.login(t)
	store := postgres.New(d.a)
	for _, name := range []string{"staff", "audit-log"} {
		if result, e := store.RunOperations(t.Context(), u.request, u.Rules, ticket, ops.Request{Query: ops.Query{Resource: name}}); e == nil || result != nil {
			t.Fatal(name)
		}
	}
	q := ops.Request{Query: ops.Query{Resource: "health"}}
	health := func(want string) ops.HealthCard {
		t.Helper()
		v, e := store.RunOperations(t.Context(), u.request, u.Rules, ticket, q)
		requireOK(t, e)
		m := v.(ops.HealthSnapshot)
		if len(m.Items) != 13 || m.Items[3].State != want || len(m.Items[3].Diagnostics) != 0 || m.Items[3].ID != "binance-trade" || m.Items[0].State != "ONLINE" || m.Items[1].State != "ONLINE" {
			t.Fatal(m)
		}
		return m.Items[3]
	}
	at := time.Now().UTC().Add(-30 * time.Second)
	emit := func(state string, sec int, life int) {
		t.Helper()
		if !store.ObserveSystem("issuer", "binance-trade", ops.Signal{State: state, At: at.Add(time.Duration(sec) * time.Second), Until: at.Add(time.Duration(sec+life) * time.Second)}) {
			t.Fatal(state)
		}
	}
	health("UNKNOWN")
	// The provider of identity reviews tells the operators why nothing leaves. Another
	// channel of a provider, or another entity, is not what they asked about.
	vendor := func(state, summary string) {
		t.Helper()
		v, e := store.RunOperations(t.Context(), u.request, u.Rules, ticket, q)
		requireOK(t, e)
		if card := v.(ops.HealthSnapshot).Items[12]; card.ID != "kyc-vendor" || card.State != state || card.Summary != summary {
			t.Fatal(card)
		}
	}
	mark := func(sql string) {
		t.Helper()
		_, e := d.a.Exec(t.Context(), sql)
		requireOK(t, e)
	}
	mark("INSERT INTO channel_health(entity_id,provider,environment,channel,status) VALUES('issuer','other','sandbox','KYT','ONLINE'),('other','sumsub','sandbox','KYC','ONLINE')")
	vendor("UNKNOWN", "送审进程没有运行过")
	mark("INSERT INTO channel_health(entity_id,provider,environment,channel,status) VALUES('issuer','before','sandbox','KYC','ONLINE')")
	vendor("ONLINE", "已响应")
	mark("INSERT INTO channel_health(entity_id,provider,environment,channel,status,error_code) VALUES('issuer','sumsub','UNCONFIGURED','KYC','UNKNOWN','NOT_CONFIGURED')")
	vendor("UNKNOWN", "未配置渠道凭据，已停止送审")
	mark("UPDATE channel_health SET status='ONLINE',error_code=NULL WHERE entity_id='issuer' AND provider='before'")
	vendor("ONLINE", "已响应")
	emit("ONLINE", 0, 60)
	last := health("ONLINE").LastHealthyAt
	emit("DISCONNECTED", 1, 60)
	if last == "" || last != health("DISCONNECTED").LastHealthyAt {
		t.Fatal(last)
	}
	emit("ONLINE", 2, 1)
	health("TIMEOUT")
	emit("ONLINE", 3, 60)
	if last == health("ONLINE").LastHealthyAt {
		t.Fatal("no recovery")
	}
	// A primary failure cannot fall back to a cached all-green page.
	_, e := d.a.Exec(t.Context(), "ALTER TABLE budget_heads RENAME TO lost_budget")
	requireOK(t, e)
	if v, e := store.RunOperations(t.Context(), u.request, u.Rules, ticket, q); e == nil || v != nil {
		t.Fatal("stale health snapshot")
	}
}

// A durable receipt records both the operator action and any adverse
// business outcome. A database commit alone is not a successful assessment.
func TestOpsAuditOutcome(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	actor := opsAdmin()
	actor.Grants = append(actor.Grants, "OPS_CONTEXT", "AUDIT_READ")
	for _, status := range []string{"ACK", "DUPLICATE", "VERIFY", "EXECUTION_MISMATCH"} {
		execute(t, d.a, `WITH claimed AS (
    INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
    VALUES('issuer','operator',$1,1,'EXTERNAL_REVIEW',repeat('a',64)) RETURNING id,operation_id
  )
  INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
  SELECT id,'issuer','','','',true,jsonb_build_object('operationId',operation_id,'status',operation_id,
   'audit',jsonb_build_object('section','external','kind','EXTERNAL_REVIEW','resourceId','venue-order','reason','evidence checked','oldValue','PENDING','newValue','HELD'))
  FROM claimed`, status)
	}
	page := opsGet(t, d, actor, ops.Query{Resource: "audit-log", Scope: "operations", Action: "EXTERNAL_REVIEW"}, "").(ops.AuditLog)
	if len(page.Items) != 4 {
		t.Fatal("review missing")
	}
	for _, x := range page.Items {
		want := map[string]string{"ACK": "SUCCESS", "DUPLICATE": "SUCCESS", "VERIFY": "VERIFY", "EXECUTION_MISMATCH": "EXECUTION_MISMATCH"}[x.OperationID]
		if x.Result != want || x.Reason != "evidence checked" {
			t.Fatal(x.OperationID, x.Result, want)
		}
	}
}

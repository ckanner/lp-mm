//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func historySession(t *testing.T, d *boardBench, p id.Profile) func(ops.Request, string) any {
	t.Helper()
	user := consoleSubject(t, d.database, p, true)
	ticket := user.login(t)
	store := postgres.NewProtected(d.a, d.key)
	return func(req ops.Request, want string) any {
		t.Helper()
		r := user.request
		r.RequestID = rand.Text()
		value, e := store.RunOperations(t.Context(), r, user.Rules, ticket, req)
		if want == "ACCESS_DENIED" {
			if !errors.Is(e, id.ErrDenied) || value != nil {
				t.Fatal("role was not denied before operations", e)
			}
			return nil
		}
		opsWant(t, e, want)
		if want == "REPORT_TOO_LARGE" {
			var issue *ops.Failure
			if !errors.As(e, &issue) || issue.OperationID != req.Command.CommandID() {
				t.Fatal("unbound rejection", e)
			}
		}
		return value
	}
}

func historyLead(d *boardBench) id.Profile {
	profile := consoleAdmin()
	for _, grant := range d.op.Grants {
		if !slices.Contains(profile.Grants, grant) {
			profile.Grants = append(profile.Grants, grant)
		}
	}
	return profile
}

// The same labels can acquire different meanings through trusted imports.
// Read back the actual selection after replacing all three approval sets.
func TestRuleHistory(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	quote := ops.ResourceID(d.op.Entity, "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	rating := ops.ResourceID(d.op.Entity, "RATING", "client", "", "")
	schedule := ops.ResourceID(d.op.Entity, "SCHEDULE", "", "", btcRisk.Instrument+"@alpha@demo")
	d.op.Grants = append(d.op.Grants, quote, rating)
	d.approval.Choices[quote] = []string{"private", "small"}
	d.approval.Choices[rating] = []string{"A", "B", "private"}
	var raw []byte
	var policy orders.Policy
	requireOK(t, d.a.QueryRow(ctx, "SELECT definition FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND pair='BTC/USDT' AND revision=1").Scan(&raw))
	requireOK(t, json.Unmarshal(raw, &policy))
	policy.Tiers = append(policy.Tiers, orders.Tier{Through: "0.3", ExtraBPS: "1.7"}, orders.Tier{Through: "0.4", ExtraBPS: "2.5"})
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, policy, 1)).check(t, nil, false)
	templates := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 2, Actor: "reviewer", Proof: "initial",
		Templates: map[string][]orders.Tier{"small": {{Through: "0.02", ExtraBPS: "1.5"}}, "private": {{Through: "0.03", ExtraBPS: "3"}}}}
	apply(ctx, d.a, approveOptions(templates)).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 1, depositPolicy())).check(t, nil, false)
	ratings := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Expected: 2, Actor: "treasury", Proof: "approve-ratings", Ratings: map[string]string{"A": "4", "B": "1.5", "private": "9"}}
	apply(ctx, d.a, approveOptions(ratings)).check(t, nil, false)
	source := d.approval.Sources[0].Schedules
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	source["pause"] = market.Policy{Enabled: true, TTL: time.Minute, MaxLevels: 17, Hours: catalog.Calendar{Sessions: []catalog.Window{{Start: start, End: start + 8000000}}}, Pauses: []catalog.Window{{Start: start + 123, End: start + 456}}}
	requireOK(t, d.importPolicy(t, d.approval))
	lead := historySession(t, d, historyLead(d))
	reader := consoleAdmin()
	reader.Principal, reader.Role, reader.TradingLead = "auditor", id.OpsReader, false
	reader.Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "CONFIG_READ", "AUDIT_READ"}
	inspect := historySession(t, d, reader)
	// Simulate a command admitted in the prior minute. The board changes
	// only after the writer acquires its lock, never at admission.
	_, err := d.a.Exec(ctx, `CREATE FUNCTION older_admission() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN NEW.started_at := NEW.started_at - interval '1 minute'; RETURN NEW; END $$;
	CREATE TRIGGER older_admission BEFORE INSERT ON ops_commands FOR EACH ROW EXECUTE FUNCTION older_admission()`)
	requireOK(t, err)
	var check []func()
	for _, step := range [][2]string{{quote, "small"}, {rating, "B"}, {schedule, "pause"}} {
		before := d.detail(t, step[0])
		command := reviewedChange(before, step[1])
		issued := ops.Request{Command: command}
		accepted := lead(issued, "").(ops.Receipt)
		a := *accepted.Audit
		published, err := time.Parse(time.RFC3339Nano, d.detail(t, step[0]).UpdatedAt)
		requireOK(t, err)
		if a.EffectiveAt != published.UTC().Format("2006-01-02T15:04:05.000Z") {
			t.Fatal("archived admission instead of effective time", a.EffectiveAt, published)
		}
		for _, scope := range []string{"configuration", "operations"} {
			q := ops.Query{Resource: "audit-log", Scope: scope, Actor: a.Actor, ResourceID: step[0], From: a.EffectiveAt, Limit: 2}
			entries := inspect(ops.Request{Query: q}, "").(ops.AuditLog).Items
			if len(entries) != 1 || entries[0].At != a.EffectiveAt || entries[0].OperationID != a.OperationID {
				t.Fatal("audit and configuration clocks diverged", scope, entries, a)
			}
		}
		request := ops.Request{Query: ops.Query{Resource: "rule-history", ID: a.OperationID, Actor: a.Actor, ResourceID: a.ResourceID}}
		lead(request, "FORBIDDEN")
		get := ops.Request{Query: ops.Query{Resource: "operations", ID: a.OperationID}}
		inspect(get, "NOT_FOUND")
		wrong := request
		wrong.Query.Actor = reader.Principal
		inspect(wrong, "NOT_FOUND")
		wrong = request
		wrong.Query.ResourceID = ops.ResourceID("other", before.Kind, "", "", "")
		inspect(wrong, "NOT_FOUND")
		seen := inspect(request, "").(ops.RuleHistory)
		detail := seen.Detail
		if seen.Status != "RECORDED" || seen.Audit != a || detail == nil || detail.Kind != before.Kind || detail.ResourceID != a.ResourceID ||
			detail.BoardBefore != before.Version || detail.BoardAfter != a.Version || detail.DetailFingerprint != command.DetailFingerprint ||
			!reflect.DeepEqual(detail.Current, before.Detail.Current) || !reflect.DeepEqual(detail.Selected, before.Detail.Options[slices.Index(before.Options, step[1])]) {
			t.Fatal("wrong archived selection", seen, detail)
		}
		if step[0] == schedule {
			if detail.SourceBefore != "" || detail.SourceAfter != "" || detail.Account != "demo" || detail.Venue != "alpha" || detail.Instrument != btcRisk.Instrument {
				t.Fatal(detail)
			}
		} else if detail.SourceBefore != "3" || detail.SourceAfter != "4" || detail.Party != "client" {
			t.Fatal(detail)
		}
		if step[0] == quote && (detail.Subject != "client" || detail.Pair != btcRisk.Instrument || len(detail.Current.Tiers) != 5) {
			t.Fatal(detail)
		}
		data, e := json.Marshal(seen)
		requireOK(t, e)
		if strings.Contains(string(data), "private") || strings.Contains(string(data), "options") || len(data) > 56<<10 {
			t.Fatal("exposed alternatives or exceeded response budget")
		}
		log := inspect(ops.Request{Query: ops.Query{Resource: "audit-log", Scope: "configuration", Actor: a.Actor, ResourceID: a.ResourceID}}, "").(ops.AuditLog)
		if len(log.Items) != 1 {
			t.Fatal(log)
		}
		entry := log.Items[0]
		if entry.OperationID != a.OperationID || entry.Actor != a.Actor || entry.At != a.EffectiveAt || entry.ResourceID != a.ResourceID ||
			entry.Kind != a.Kind || entry.OldValue != a.OldValue || entry.NewValue != a.NewValue || entry.Reason != a.Reason || entry.Result != "SUCCESS" {
			t.Fatal(entry, a)
		}
		check = append(check, func() {
			if !reflect.DeepEqual(seen, inspect(request, "")) {
				t.Fatal("history followed live choices", a)
			}
			sameReceipt(t, accepted, lead(issued, "").(ops.Receipt))
			sameReceipt(t, accepted, lead(get, "").(ops.Receipt))
			changed := command
			changed.DetailFingerprint = strings.Repeat("0", 64)
			lead(ops.Request{Command: changed}, "OPERATION_MISMATCH")
		})
	}
	templates.Expected, templates.Proof = 4, "revised-template"
	templates.Templates["small"] = []orders.Tier{{Through: "0.05", ExtraBPS: "12"}}
	apply(ctx, d.a, approveOptions(templates)).check(t, nil, false)
	ratings.Expected, ratings.Proof, ratings.Ratings["A"] = 4, "revised-rating", "3"
	apply(ctx, d.a, approveOptions(ratings)).check(t, nil, false)
	source["pause"] = source["normal"]
	d.approval.Expected, _ = strconv.ParseInt(d.detail(t, schedule).Version, 10, 64)
	d.approval.Proof = "revised-schedule"
	requireOK(t, d.importPolicy(t, d.approval))
	for _, f := range check {
		f()
	}
	expect(t, d.a, "(SELECT count(*)=3 FROM ops_receipts WHERE receipt ? '_ruleHistory' AND NOT (receipt ? 'current')) AND (SELECT count(*)=3 FROM ops_commands WHERE action='RULE_MANAGE')")
	if _, err := d.a.Exec(ctx, "UPDATE ops_receipts SET receipt=receipt-'_ruleHistory' WHERE receipt ? '_ruleHistory'"); err == nil {
		t.Fatal("rewrote applied facts")
	}
}

// The detail fits, but adding the longest escaped audit reason would make
// the saved readback undeliverable. Roll back the published board as well as
// the operation number, then admit a revised confirmation under that number.
func TestRuleHistoryAtomicLimit(t *testing.T) {
	d := boardSetup(t)
	field := ops.ResourceID(d.op.Entity, "SCHEDULE", "", "", btcRisk.Instrument+"@alpha@demo")
	d.approval.Choices[field] = []string{"pause"}
	schedules := d.approval.Sources[0].Schedules
	candidate := schedules["pause"]
	requireOK(t, d.importPolicy(t, d.approval))
	first := d.detail(t, field)
	raw, e := json.Marshal(first)
	requireOK(t, e)
	width, e := json.Marshal(first.Detail.Options[0].Pauses[0])
	requireOK(t, e)
	n := ((56 << 10) - len(raw) - 420) / (len(width) + 1)
	for i := 0; i < n; i++ {
		start := candidate.Pauses[i].End + 1
		candidate.Pauses = append(candidate.Pauses, catalog.Window{Start: start, End: start + 1})
	}
	schedules["pause"] = candidate
	d.approval.Expected = 1
	d.approval.Proof = "valid-large-calendar"
	requireOK(t, d.importPolicy(t, d.approval))
	before := d.detail(t, field)
	cmd := reviewedChange(before, "pause")
	cmd.Reason = strings.Repeat("<", 120)
	lead := historySession(t, d, historyLead(d))
	lead(ops.Request{Command: cmd}, "REPORT_TOO_LARGE")
	if !reflect.DeepEqual(before, d.detail(t, field)) {
		t.Fatal("board committed without readable history")
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM ops_policy_versions) AND NOT EXISTS(SELECT FROM ops_commands WHERE action='RULE_MANAGE')")
	cmd.Reason = "reviewed"
	accepted := lead(ops.Request{Command: cmd}, "").(ops.Receipt)
	after := d.detail(t, field)
	if after.Editable || after.Options == nil || len(after.Options) != 0 || after.Detail.Options == nil ||
		!reflect.DeepEqual(after.Detail.Current, before.Detail.Options[0]) {
		t.Fatal("activated calendar not readable in full")
	}
	if row := d.rule(t, "SCHEDULE"); row.Editable || row.Value != after.Value || row.Options == nil || len(row.Options) != 0 {
		t.Fatal("list differs from sole active option")
	}
	sameReceipt(t, accepted, lead(ops.Request{Command: cmd}, "").(ops.Receipt))
	profile := consoleAdmin()
	profile.Principal, profile.Role, profile.TradingLead = "auditor", id.OpsReader, false
	profile.Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "CONFIG_READ"}
	inspect := historySession(t, d, profile)
	auditView := inspect(ops.Request{Query: ops.Query{Resource: "rules", ID: field}}, "").(board.Page)
	if !reflect.DeepEqual(auditView.Items, []board.Rule{after}) {
		t.Fatal("read-only operator lost full schedule")
	}
	inspect(ops.Request{Command: cmd}, "ACCESS_DENIED")
	reader := d.op
	reader.Grants = append(reader.Grants, "AUDIT_READ")
	got := opsGet(t, d.database, reader, ops.Query{Resource: "rule-history", Actor: accepted.Audit.Actor, ID: cmd.OperationID, ResourceID: field}, "").(ops.RuleHistory)
	data, e := json.Marshal(got)
	requireOK(t, e)
	if len(data) > 56<<10 || got.Detail == nil || !reflect.DeepEqual(got.Detail.Selected, before.Detail.Options[0]) {
		t.Fatal("lost windows", len(data))
	}
	t.Logf("complete near-limit response %d bytes, %d pauses", len(data), len(got.Detail.Selected.Pauses))
}

// Exercise the original pre-board writer and projection. The second page
// must resume at the last emitted row, even after a new operation arrives.
func TestRuleHistoryAuditPages(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	configureOrders(t, d)
	s := opsAdmin()
	field := ops.ResourceID(s.Entity, "CREDIT_LIMIT", "client", "", "")
	s.Grants = append(s.Grants, "OPS_CONTEXT", "AUDIT_READ", field)
	change := func(i int) string {
		t.Helper()
		command := ops.Change{OperationID: "update-" + strings.Repeat("n", 52) + strconv.Itoa(i), ResourceID: field, ExpectedVersion: strconv.Itoa(i), Value: strconv.Itoa(200000 + i), Reason: strings.Repeat("核<\"\\", 30)}
		opsDo(t, d, s, command, "")
		return command.OperationID
	}
	var original []string
	for i := 1; i <= 100; i++ {
		original = append(original, change(i))
	}
	slices.Reverse(original)
	q := ops.Query{Resource: "audit-log", Scope: "configuration", Actor: s.Actor, ResourceID: field, Limit: 100}
	var seen []string
	var stamp string
	for {
		page := opsGet(t, d, s, q, "").(ops.AuditLog)
		raw, e := json.Marshal(page)
		requireOK(t, e)
		if len(page.Items) == 0 || len(raw) > 64<<10 || len(seen)+len(page.Items) > 100 {
			t.Fatal("unsafe page", len(page.Items), len(raw))
		}
		if stamp == "" {
			if page.NextCursor == "" || len(page.Items) >= 100 {
				t.Fatal("no byte cut", len(raw))
			}
			stamp = page.AsOf
			other := q
			other.Cursor, other.Scope = page.NextCursor, "operations"
			opsGet(t, d, s, other, "INVALID_CONFIG")
			change(101)
		} else if stamp != page.AsOf {
			t.Fatal("cut changed")
		}
		t.Logf("historical audit page %d rows, %d bytes", len(page.Items), len(raw))
		for _, event := range page.Items {
			seen = append(seen, event.OperationID)
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if !slices.Equal(seen, original) {
		t.Fatal("skipped or duplicated an audit event")
	}
}

// A new row can be hidden by an open transaction even though its effective
// timestamp is earlier than the first page. The continuation must restart.
func TestRuleHistoryLateCommit(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	configureOrders(t, d)
	s := opsAdmin()
	field := ops.ResourceID(s.Entity, "CREDIT_LIMIT", "client", "", "")
	s.Grants = append(s.Grants, "OPS_CONTEXT", "AUDIT_READ", field)
	change := func(i int) ops.Change {
		return ops.Change{OperationID: "delayed-" + strconv.Itoa(i), ResourceID: field, ExpectedVersion: strconv.Itoa(i), Value: strconv.Itoa(200000 + i), Reason: "audit visibility"}
	}
	opsDo(t, d, s, change(1), "")
	opsDo(t, d, s, change(2), "")
	q := ops.Query{Resource: "audit-log", Scope: "configuration", Actor: s.Actor, ResourceID: field, Limit: 1}
	ctx := t.Context()
	err := postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, err := f.WriteOperations(ctx, s, change(3)); err != nil {
			return err
		}
		first := opsGet(t, d, s, q, "").(ops.AuditLog)
		if len(first.Items) != 1 || first.Items[0].OperationID != "delayed-2" || first.NextCursor == "" {
			t.Fatal("unexpected first page", first)
		}
		q.Cursor = first.NextCursor
		return nil
	})
	requireOK(t, err)
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	q.Cursor = ""
	restarted := opsGet(t, d, s, q, "").(ops.AuditLog)
	if len(restarted.Items) != 1 || restarted.Items[0].OperationID != "delayed-3" {
		t.Fatal("new cut omitted late commit", restarted)
	}
}

// A deferred failure after the source, profile and receipt were all inserted
// must leave neither a changed quote nor a stranded operation number.
func TestRuleHistoryCommitFailure(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	field := ops.ResourceID(d.op.Entity, "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, field)
	d.approval.Choices[field] = []string{"small"}
	x := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 1, Actor: "reviewer", Proof: "approve-small",
		Templates: map[string][]orders.Tier{"small": {{Through: "0.02", ExtraBPS: "1.5"}}}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	requireOK(t, d.importPolicy(t, d.approval))
	user := consoleSubject(t, d.database, historyLead(d), true)
	ticket := user.login(t)
	store := postgres.NewProtected(d.a, d.key)
	before := d.detail(t, field)
	change := reviewedChange(before, "small")
	run := func() (any, error) {
		req := user.request
		req.RequestID = rand.Text()
		return store.RunOperations(ctx, req, user.Rules, ticket, ops.Request{Command: change})
	}
	execute(t, d.a, `CREATE CONSTRAINT TRIGGER reject_saved_rule AFTER INSERT ON ops_receipts
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.receipt ? '_ruleHistory')
 EXECUTE FUNCTION reject_fact_mutation()`)
	result, err := run()
	code(t, err, "LP003")
	if result != nil || !reflect.DeepEqual(d.detail(t, field), before) {
		t.Fatal("failed commit made a policy visible")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_policy_versions)
 AND (SELECT max(revision)=2 FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND pair='BTC/USDT')
 AND NOT EXISTS (SELECT FROM ops_commands WHERE action='RULE_MANAGE')
 AND NOT EXISTS (SELECT FROM ops_receipts WHERE receipt ? '_ruleHistory')`)
	execute(t, d.a, "DROP TRIGGER reject_saved_rule ON ops_receipts")
	result, err = run()
	requireOK(t, err)
	if result.(ops.Receipt).Audit.NewValue != "small" || d.detail(t, field).Value != "small" {
		t.Fatal("failed intent remained claimed")
	}
	expect(t, d.a, `(SELECT count(*)=2 FROM ops_policy_versions)
 AND (SELECT max(revision)=3 FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND pair='BTC/USDT')
 AND (SELECT count(*)=1 FROM ops_receipts WHERE receipt ? '_ruleHistory')`)
}

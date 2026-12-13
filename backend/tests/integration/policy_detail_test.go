//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func (d *boardBench) detail(t *testing.T, id string) board.Rule {
	t.Helper()
	p := d.query(t, ops.Query{Resource: "rules", ID: id})
	rows := p.Items.([]board.Rule)
	if len(rows) != 1 || rows[0].Detail == nil || rows[0].ResourceID != id || p.NextCursor != "" {
		t.Fatalf("missing detail %s", id)
	}
	v := rows[0]
	if v.Value != v.Detail.Current.Value || len(v.Detail.Fingerprint) != 64 || len(v.Detail.Options) != len(v.Options) {
		t.Fatal(v)
	}
	for i, option := range v.Detail.Options {
		if option.Value != v.Options[i] {
			t.Fatal(option)
		}
	}
	return v
}

func reviewedChange(v board.Rule, value string) board.Change {
	return board.Change{OperationID: "reviewed-" + v.Kind, ResourceID: v.ResourceID, ExpectedVersion: v.Version, OldValue: v.Value, Value: value, Reason: "reviewed approved terms", DetailFingerprint: v.Detail.Fingerprint}
}

func (d *boardBench) pending(t *testing.T, c board.Change) operation {
	t.Helper()
	p, e := board.Prepare(d.op.Entity, c)
	requireOK(t, e)
	return func(ctx context.Context, tx *postgres.Facts) (postgres.Result, error) {
		_, err := tx.ApplyPolicyBoard(ctx, d.op, p)
		return postgres.Result{ID: 1}, err
	}
}

// A previously custom five-tier policy must be readable and replaceable
// without exposing another subject's ladder or silently taking a fifth tier.
func TestPolicySameNameReplacement(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	var policy orders.Policy
	var raw []byte
	requireOK(t, d.a.QueryRow(ctx, "SELECT definition FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND pair='BTC/USDT' AND revision=1").Scan(&raw))
	requireOK(t, json.Unmarshal(raw, &policy))
	policy.Tiers = append(policy.Tiers, orders.Tier{Through: "0.3", ExtraBPS: "1.7"}, orders.Tier{Through: "0.4", ExtraBPS: "2.5"})
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, policy, 1)).check(t, nil, false)
	id := ops.ResourceID(d.op.Entity, "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, id)
	d.approval.Choices[id] = []string{"small", "withdrawn"}
	x := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 2, Actor: "reviewer", Proof: "approval-one",
		Templates: map[string][]orders.Tier{"small": {{Through: "0.02", ExtraBPS: "1"}}, "private": {{Through: "0.06", ExtraBPS: "3"}}}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	requireOK(t, d.importPolicy(t, d.approval))
	legacy := opsChoice(t, d.database, d.op, "prices", "QUOTE_TEMPLATE")
	if legacy.Editable || legacy.Reason != "READ_ONLY" || legacy.Options == nil || len(legacy.Options) != 0 {
		t.Fatal("managed template exposed unfiltered options through the legacy catalogue")
	}
	if d.rule(t, "QUOTE_TEMPLATE").Detail != nil {
		t.Fatal("list exposed detail")
	}
	v := d.detail(t, id)
	if !v.Editable || v.Value != "" || len(v.Detail.Current.Tiers) != 5 || v.Detail.Current.Tiers[4].ExtraBPS != "2.5" ||
		!slices.Equal(v.Options, []string{"small"}) || v.Detail.Options[0].Tiers[0].Through != "0.02" {
		t.Fatal(v)
	}
	c := reviewedChange(v, "small")
	x.Expected, x.Proof = 3, "approval-two"
	x.Templates["small"] = []orders.Tier{{Through: "0.03", ExtraBPS: "17"}}
	_, race := d.contend(t, approveOptions(x), d.pending(t, c), false)
	opsWant(t, race.err, "VERSION_CONFLICT")
	now := d.detail(t, id)
	if now.Version != v.Version || now.Value != v.Value || now.Detail.Fingerprint == v.Detail.Fingerprint || now.Detail.Options[0].Tiers[0].ExtraBPS != "17" {
		t.Fatal("source change lost")
	}
	_, err := d.call(t, c)
	opsWant(t, err, "VERSION_CONFLICT")
	// Even a numerically identical re-approval gets a distinct source revision.
	x.Expected, x.Proof = 4, "approval-three"
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	_, err = d.call(t, reviewedChange(now, "small"))
	opsWant(t, err, "VERSION_CONFLICT")
	latest := d.detail(t, id)
	_, err = d.call(t, reviewedChange(latest, "small"))
	requireOK(t, err)
	q := orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	if q.MaxQuantity != "0.03" || q.Levels[0].Price != "70189" {
		t.Fatal("did not apply reviewed terms", q)
	}
	x.Expected, x.Proof, x.Templates = 6, "withdrawal", map[string][]orders.Tier{}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	revoked := d.detail(t, id)
	if revoked.Editable || len(revoked.Options) != 0 || revoked.Detail.Options == nil || revoked.Value != "" ||
		!slices.Equal(revoked.Detail.Current.Tiers, latest.Detail.Options[0].Tiers) {
		t.Fatal("lost the current ladder on withdrawal")
	}
}

func TestPolicyRatingReplacement(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	id := ops.ResourceID(d.op.Entity, "RATING", "client", "", "")
	d.op.Grants = append(d.op.Grants, id)
	d.approval.Choices[id] = []string{"B", "A", "withdrawn"}
	apply(ctx, d.a, limitsFor("client", 1, depositPolicy())).check(t, nil, false)
	x := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Expected: 2, Actor: "treasury", Proof: "approve-ratings", Ratings: map[string]string{"A": "4", "B": "1.5", "C": "9"}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	requireOK(t, d.importPolicy(t, d.approval))
	v := d.detail(t, id)
	if !slices.Equal(v.Options, []string{"B", "A"}) || v.Detail.Current.Multiplier != "4" || v.Detail.Options[0].Multiplier != "1.5" {
		t.Fatal(v)
	}
	old := opsChoice(t, d.database, d.op, "parties", "RATING")
	if old.Editable || old.Reason != "READ_ONLY" || old.Options == nil || len(old.Options) != 0 {
		t.Fatal("legacy picker enabled or exposing unfiltered rating options")
	}
	opsDo(t, d.database, d.op, pick(old, "legacy", "B"), "FORBIDDEN")
	c := reviewedChange(v, "B")
	x.Expected, x.Proof, x.Ratings["B"] = 3, "amend-ratings", "2.5"
	_, race := d.contend(t, approveOptions(x), d.pending(t, c), false)
	opsWant(t, race.err, "VERSION_CONFLICT")
	_, err := d.call(t, c)
	opsWant(t, err, "VERSION_CONFLICT")
	fresh := d.detail(t, id)
	if fresh.Detail.Options[0].Multiplier != "2.5" || fresh.Version != v.Version {
		t.Fatal(fresh)
	}
	_, err = d.call(t, reviewedChange(fresh, "B"))
	requireOK(t, err)
	if d.detail(t, id).Detail.Current.Multiplier != "2.5" {
		t.Fatal("rating multiplier not applied")
	}
}

func TestPolicyScheduleReview(t *testing.T) {
	d := boardSetup(t)
	id := ops.ResourceID(d.op.Entity, "SCHEDULE", "", "", btcRisk.Instrument+"@alpha@demo")
	a := d.approval
	a.Choices[id] = []string{"pause", "normal", "unknown"}
	source := a.Sources[0].Schedules
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	source["pause"] = market.Policy{Enabled: true, TTL: time.Minute, MaxLevels: 17, Hours: catalog.Calendar{Sessions: []catalog.Window{{Start: before, End: before + 8000000}}},
		Pauses: []catalog.Window{{Start: before + 123, End: before + 456}}}
	source["unapproved"] = source["pause"]
	requireOK(t, d.importPolicy(t, a))
	v := d.detail(t, id)
	pause := v.Detail.Options[0]
	if !slices.Equal(v.Options, []string{"pause"}) || !v.Detail.Current.Always || len(v.Detail.Current.Sessions) != 0 || v.Detail.Current.Sessions == nil ||
		v.Detail.Current.Pauses == nil || pause.Zone != "UTC" || pause.Always || pause.MaxLevels != 17 ||
		pause.Sessions[0].Start != "2026-01-01T00:00:00.000000Z" || pause.Sessions[0].End != "2026-01-01T00:00:08.000000Z" ||
		pause.Pauses[0].Start != "2026-01-01T00:00:00.000123Z" || pause.Pauses[0].End != "2026-01-01T00:00:00.000456Z" {
		t.Fatal("calendar projection changed")
	}
	c := reviewedChange(v, "pause")
	c.DetailFingerprint = ""
	_, err := d.call(t, c)
	opsWant(t, err, "VERSION_CONFLICT")
	// A valid but oversized approved calendar affects only its detail view.
	large := source["pause"]
	large.Pauses = nil
	for i := int64(0); i < 800; i++ {
		large.Pauses = append(large.Pauses, catalog.Window{Start: before + i*2, End: before + i*2 + 1})
	}
	source["pause"] = large
	a.Expected, a.Proof = 1, "long-calendar"
	requireOK(t, d.importPolicy(t, a))
	opsGet(t, d.database, d.op, ops.Query{Resource: "rules", ID: id}, "REPORT_TOO_LARGE")
	current := d.rule(t, "SCHEDULE")
	c.ExpectedVersion, c.DetailFingerprint = current.Version, strings.Repeat("0", 64)
	_, err = d.call(t, c)
	opsWant(t, err, "REPORT_TOO_LARGE")
	d.edit(t, "SHORT_BAND", "0.1", true)
	if d.rule(t, "SCHEDULE").Value != "normal" {
		t.Fatal("unreviewed write")
	}
}

func TestPolicyReceiptUpgrade(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, d.down))
	id := ops.ResourceID(d.op.Entity, "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, id)
	d.approval.Choices[id] = []string{"small", "large"}
	x := postgres.PolicyChoices{Entity: d.op.Entity, Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 1, Actor: "reviewer", Proof: "initial",
		Templates: map[string][]orders.Tier{"small": {{Through: "0.02", ExtraBPS: "1"}}, "large": {{Through: "0.1", ExtraBPS: "2"}}}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	before := opsChoice(t, d.database, d.op, "prices", "QUOTE_TEMPLATE")
	if !before.Editable || !slices.Equal(before.Options, []string{"large", "small"}) {
		t.Fatal("unmanaged legacy choice list changed")
	}
	// Before managed rules, the legacy form is bound to the source's
	// own revision. A same-name replacement still fences the pending write.
	x.Expected, x.Proof = 2, "revised"
	x.Templates["small"] = []orders.Tier{{Through: "0.03", ExtraBPS: "1.5"}}
	_, stale := d.contend(t, approveOptions(x), opsWrite(d.op, pick(before, "prior-stale", "small"), nil), false)
	opsWant(t, stale.err, "VERSION_CONFLICT")
	command := pick(opsChoice(t, d.database, d.op, "prices", "QUOTE_TEMPLATE"), "prior", "small")
	approved := opsDo(t, d.database, d.op, command, "")
	extendSchema(t, d.database, "00030_policy_board")
	requireOK(t, d.importPolicy(t, d.approval))
	sameReceipt(t, approved, opsDo(t, d.database, d.op, command, ""))
	sameReceipt(t, approved, opsGet(t, d.database, d.op, ops.Query{Resource: "operations", ID: command.OperationID}, "").(ops.Receipt))
	auditor := d.op
	auditor.Actor, auditor.Role, auditor.TradingLead = "reader", "ops-reader", false
	auditor.Grants = []string{"OPS_CONTEXT", "AUDIT_READ", "CONFIG_READ"}
	legacy := opsGet(t, d.database, auditor, ops.Query{Resource: "rule-history", Actor: d.op.Actor, ID: command.OperationID, ResourceID: id}, "").(ops.RuleHistory)
	if legacy.Status != "LEGACY_UNAVAILABLE" || legacy.Detail != nil || legacy.Audit != *approved.Audit {
		t.Fatal("inferred a historical template from today's references", legacy)
	}
	old := opsChoice(t, d.database, d.op, "prices", "QUOTE_TEMPLATE")
	if old.Editable || old.Value != "small" {
		t.Fatal("unreviewed managed command enabled")
	}
	opsDo(t, d.database, d.op, pick(old, "legacy-new", "large"), "FORBIDDEN")

	// A successful typed write keeps its receipt after the board revision
	// changes. Altering the reviewed digest is a different operation.
	profile := consoleAdmin()
	for _, grant := range d.op.Grants {
		if !slices.Contains(profile.Grants, grant) {
			profile.Grants = append(profile.Grants, grant)
		}
	}
	leader := consoleSubject(t, d.database, profile, true)
	ticket := leader.login(t)
	store := postgres.NewProtected(d.a, d.key)
	run := func(req ops.Request, want string) any {
		t.Helper()
		r := leader.request
		r.RequestID = rand.Text()
		value, e := store.RunOperations(ctx, r, leader.Rules, ticket, req)
		opsWant(t, e, want)
		return value
	}
	v := run(ops.Request{Query: ops.Query{Resource: "rules", ID: id}}, "").(board.Page).Items.([]board.Rule)[0]
	c := reviewedChange(v, "large")
	target := ops.Request{Command: c}
	accepted := run(target, "").(ops.Receipt)
	sameReceipt(t, accepted, run(target, "").(ops.Receipt))
	c.DetailFingerprint = strings.Repeat("0", 64)
	run(ops.Request{Command: c}, "OPERATION_MISMATCH")
	if accepted.Audit.OldValue != "small" || accepted.Audit.NewValue != "large" || d.detail(t, id).Value != "large" {
		t.Fatal("wrong audited template")
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM ops_policy_versions) AND (SELECT count(*)=1 FROM ops_commands WHERE action='RULE_MANAGE')")
}

// A large but valid approval may fit only if one drops the public actor
// and change time. The locked write checks the same budget as GET, even
// when the caller already knows the independently approved fingerprint.
func TestBoardStampDetailBudget(t *testing.T) {
	d := boardSetup(t)
	a := d.approval
	id := ops.ResourceID(d.op.Entity, "SCHEDULE", "", "", btcRisk.Instrument+"@alpha@demo")
	a.Choices[id] = []string{"pause", "select"}
	small := a.Sources[0].Schedules["normal"]
	small.MaxLevels = 4
	a.Sources[0].Schedules["select"] = small
	requireOK(t, d.importPolicy(t, a))
	v := d.detail(t, id)
	v.Actor, v.UpdatedAt = "", ""
	encoded, _ := json.Marshal(v)
	window, _ := json.Marshal(v.Detail.Options[0].Pauses[0])
	const budget = 56 << 10
	extra := (budget - 10 - len(encoded) - 1) / (len(window) + 1)
	padding := (budget - 10 - len(encoded) - 1 - extra*(len(window)+1)) / 2
	name := "pause" + strings.Repeat("x", padding)
	profile := &a.Sources[0]
	calendar := profile.Schedules["pause"]
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calendar.Pauses = nil
	v.Detail.Options[0].Pauses = nil
	for i := 0; i <= extra; i++ {
		start := before.Add(time.Duration(i) * 2 * time.Minute)
		end := start.Add(time.Minute)
		calendar.Pauses = append(calendar.Pauses, catalog.Window{Start: start.UnixMicro(), End: end.UnixMicro()})
		const format = "2006-01-02T15:04:05.000000Z"
		v.Detail.Options[0].Pauses = append(v.Detail.Options[0].Pauses, board.Window{Start: start.Format(format), End: end.Format(format)})
	}
	profile.Schedules[name] = calendar
	a.Choices[id][0] = name
	a.Expected, a.Proof = 1, "approved-large-calendar"
	requireOK(t, d.importPolicy(t, a))
	current := d.rule(t, "SCHEDULE")
	v.Options[0], v.Detail.Options[0].Value = name, name
	v.Version = current.Version
	body, _ := json.Marshal([]any{d.op.Entity, id, v.Version, profile.Revision, append([]board.Selection{v.Detail.Current}, v.Detail.Options...)})
	digest := sha256.Sum256(body)
	v.Detail.Fingerprint = hex.EncodeToString(digest[:])
	unstamped, _ := json.Marshal(v)
	v.Actor, v.UpdatedAt = current.Actor, current.UpdatedAt
	stamped, _ := json.Marshal(v)
	t.Logf("approved %d windows name=%d bytes: unstamped=%d stamped=%d", extra+1, len(name), len(unstamped)+1, len(stamped)+1)
	if len(unstamped)+1 > budget || len(stamped)+1 <= budget {
		t.Fatal("invalid boundary witness")
	}
	opsGet(t, d.database, d.op, ops.Query{Resource: "rules", ID: id}, "REPORT_TOO_LARGE")
	lead := historySession(t, d, historyLead(d))
	lead(ops.Request{Command: reviewedChange(v, "select")}, "REPORT_TOO_LARGE")
	if after := d.rule(t, "SCHEDULE"); after.Version != v.Version || after.Value != v.Value {
		t.Fatal("saved unreadable calendar")
	}
}

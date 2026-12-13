//go:build integration

package integration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Compare the live row with an immutable earlier read. The board and source
// revisions may advance independently, so neither identifies the last editor.
func (d *boardBench) unchangedStamp(t *testing.T, prior ...board.Rule) {
	t.Helper()
	rows := d.query(t, ops.Query{Resource: "rules", Limit: 100}).Items.([]board.Rule)
	current := map[string]board.Rule{}
	for _, x := range rows {
		current[x.ResourceID] = x
	}
	for _, want := range prior {
		v := current[want.ResourceID]
		if want.Actor == "" || want.UpdatedAt == "" || v.Actor != want.Actor || v.UpdatedAt != want.UpdatedAt || v.Value != want.Value {
			t.Errorf("%s: %q %s %s changed to %q %s %s", want.Kind, want.Value, want.Actor, want.UpdatedAt, v.Value, v.Actor, v.UpdatedAt)
		}
	}
}

func (d *boardBench) stamp(t *testing.T, kind, actor string) board.Rule {
	t.Helper()
	v := d.rule(t, kind)
	if v.Actor != actor || (v.UpdatedAt == "") != (actor == "") {
		t.Fatalf("%s value %q expected actor %q, got %q %q", kind, v.Value, actor, v.Actor, v.UpdatedAt)
	}
	return v
}

func (d *boardBench) storedTradingPolicy(t *testing.T) orders.Policy {
	t.Helper()
	var raw []byte
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT definition FROM trading_policies WHERE entity_id='issuer' AND institution_id='client' AND subject_id='client' AND pair='BTC/USDT' ORDER BY revision DESC LIMIT 1").Scan(&raw))
	var p orders.Policy
	requireOK(t, json.Unmarshal(raw, &p))
	return p
}

func TestBoardItemStamps(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	initial := []board.Rule{}
	for _, kind := range []string{"GLOBAL_BPS", "PAIR_BPS", "MANUAL_BPS", "USD_LONG", "USD_SHORT", "CUSTOMER_BPS", "VENUE_ENABLED", "TIER_1"} {
		initial = append(initial, d.stamp(t, kind, "manager"))
	}
	d.edit(t, "QUOTE_TTL", "900", true)
	ttl := d.stamp(t, "QUOTE_TTL", "console")
	d.unchangedStamp(t, initial...)
	// A non-board importer edits a previously stamped field. A -> B -> A
	// must select the last A, never the first equal value or a stale stamp.
	p := d.storedTradingPolicy(t)
	p.TTL = 30 * time.Second
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, p, 2)).check(t, nil, false)
	current := d.stamp(t, "QUOTE_TTL", "manager")
	var recorded time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND revision=3").Scan(&recorded))
	if current.UpdatedAt != recorded.UTC().Format("2006-01-02T15:04:05.000000Z") || ttl.Value == current.Value {
		t.Fatal("wrong application time", current)
	}
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, p, 3)).check(t, nil, false)
	d.unchangedStamp(t, append(initial, current)...)
}

func TestBoardTemplateStamps(t *testing.T) {
	d := boardSetup(t)
	id := ops.ResourceID("issuer", "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, id)
	d.approval.Choices[id] = []string{"next"}
	requireOK(t, d.importPolicy(t, d.approval))
	ctx := t.Context()
	d.stamp(t, "QUOTE_TEMPLATE", "") // A custom ladder has no recorded template.
	first := d.stamp(t, "TIER_1", "manager")
	last := d.stamp(t, "TIER_3", "manager")
	bps := d.stamp(t, "GLOBAL_BPS", "manager")
	old := d.storedTradingPolicy(t)
	next := append([]orders.Tier(nil), old.Tiers...)
	next[1].Through = "0.12"
	x := postgres.PolicyChoices{Entity: "issuer", Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 1, Actor: "curator", Proof: "template-one", Templates: map[string][]orders.Tier{"next": next, "initial": old.Tiers}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	// A name for the live ladder is visible as current even if not selectable.
	// A read-only legacy directory never lists the other candidates.
	current := d.stamp(t, "QUOTE_TEMPLATE", "curator")
	legacy := opsChoice(t, d.database, d.op, "prices", "QUOTE_TEMPLATE")
	if current.Value != "initial" || len(current.Options) != 1 || current.Options[0] != "next" ||
		legacy.Value != "initial" || legacy.Editable || len(legacy.Options) != 0 {
		t.Fatal("current template and approved candidates must be distinct")
	}
	d.unchangedStamp(t, first, last, bps)
	d.edit(t, "QUOTE_TEMPLATE", "next", true)
	installed := d.stamp(t, "QUOTE_TEMPLATE", "console")
	second := d.stamp(t, "TIER_2", "console")
	d.unchangedStamp(t, first, last, bps)
	x.Expected, x.Proof = 3, "unselected"
	delete(x.Templates, "initial")
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	d.unchangedStamp(t, first, second, last, installed, bps)
	// Changing the approved definition under the same name cannot backfill
	// a name for the actual old ladder or rewrite its individual authors.
	x.Expected, x.Proof = 4, "new-definition"
	next[1].Through = "0.13"
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	d.stamp(t, "QUOTE_TEMPLATE", "")
	d.unchangedStamp(t, first, second, last, bps)
	d.edit(t, "QUOTE_TEMPLATE", "next", true)
	d.stamp(t, "QUOTE_TEMPLATE", "console")
	d.stamp(t, "TIER_2", "console")
	d.unchangedStamp(t, first, last, bps)
}

func TestBoardProfileStamps(t *testing.T) {
	d := boardSetup(t)
	a := d.approval
	requireOK(t, d.importPolicy(t, a))
	anchor := d.stamp(t, "ANCHOR_RATE", "importer")
	schedule := d.stamp(t, "SCHEDULE", "importer")
	fee := d.stamp(t, "FEE_RATE", "importer")
	d.edit(t, "SHORT_BAND", "0.1", true)
	band := d.stamp(t, "SHORT_BAND", "console")
	a.Expected, a.Proof, a.Verifier = 2, "renewal", "reviewer"
	a.Limits[0].ShortBand = "0.1"
	delete(a.Sources[0].Schedules, "pause")
	a.Choices[schedule.ResourceID] = []string{"normal"}
	requireOK(t, d.importPolicy(t, a))
	d.unchangedStamp(t, anchor, schedule, fee, band)
	a.Expected, a.Proof, a.Verifier = 3, "calendar", "calendar-review"
	c := a.Sources[0].Schedules["normal"]
	c.MaxLevels++
	a.Sources[0].Schedules["normal"] = c
	requireOK(t, d.importPolicy(t, a))
	d.stamp(t, "SCHEDULE", "calendar-review")
	d.unchangedStamp(t, anchor, fee, band)
}

func TestBoardBudgetStamps(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	day := d.stamp(t, "DAILY_LIMIT", "treasury")
	d.edit(t, "SINGLE_LIMIT", "499999", true)
	d.stamp(t, "SINGLE_LIMIT", "console")
	left := d.stamp(t, "LONG_LIMIT", "treasury")
	threshold := d.stamp(t, "QUANTITY_THRESHOLD", "treasury")
	b := grant("BTC")
	b.Short = "1"
	apply(ctx, d.a, limitsFor("client", 1, b)).check(t, nil, false)
	d.unchangedStamp(t, day, left, threshold)
	// A stored multiplier is part of the rating, even under the same name.
	p := depositPolicy()
	apply(ctx, d.a, limitsFor("client", 1, p)).check(t, nil, false)
	deposit := d.stamp(t, "DEPOSIT_LIMIT", "treasury")
	near := d.stamp(t, "NEAR_LIMIT", "treasury")
	p.Multiplier = "3"
	apply(ctx, d.a, limitsFor("client", 2, p)).check(t, nil, false)
	var recorded time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM budget_versions WHERE entity_id='issuer' AND institution_id='client' AND asset='' AND revision=3").Scan(&recorded))
	if v := d.stamp(t, "RATING", "treasury"); v.UpdatedAt != recorded.UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("rating precision or attribution", v)
	}
	d.unchangedStamp(t, day, deposit, near)
	apply(ctx, d.a, fiatWrite("issuer", true, 0, "finance")).check(t, nil, false)
	eur := d.stamp(t, "FIAT_ENABLED", "finance")
	apply(ctx, d.a, fiatWrite("issuer", true, 1, "reviewer")).check(t, nil, false)
	d.unchangedStamp(t, eur)
	apply(ctx, d.a, fiatWrite("issuer", false, 2, "reviewer")).check(t, nil, false)
	d.stamp(t, "FIAT_ENABLED", "reviewer")
}

func TestBoardStampSequence(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	d.op.Actor = "manager"
	first := d.stamp(t, "GLOBAL_BPS", "manager")
	for _, price := range []string{"20", "10", "20"} {
		d.edit(t, "GLOBAL_BPS", price, true)
		got := d.stamp(t, "GLOBAL_BPS", "manager")
		var us int64
		requireOK(t, d.a.QueryRow(ctx, "SELECT changed_us FROM ops_policy_versions WHERE entity_id='issuer' ORDER BY revision DESC LIMIT 1").Scan(&us))
		if got.UpdatedAt != time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000000Z") || got.UpdatedAt == first.UpdatedAt {
			t.Fatalf("same operator revert used an earlier stamp: %v", got)
		}
	}
	// The source revision, never the recorded clock, breaks an exact tie.
	_, err := d.a.Exec(ctx, `INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor,recorded_at)
        VALUES ('issuer','EUR',1,true,'first','2001-01-08 00:00:00Z'),
        ('issuer','EUR',2,false,'second','2001-01-08 00:00:00Z'),
        ('issuer','EUR',3,true,'third','2001-01-08 00:00:00Z'),
        ('issuer','EUR',4,true,'revalidated','2001-01-08 00:00:00Z')`)
	requireOK(t, err)
	d.stamp(t, "FIAT_ENABLED", "third")
}

func TestBoardStampGap(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	// Synthetic, historical data only. An unknown first revision, a gap,
	// or a future source must not hide the value or invent its editor.
	_, err := d.a.Exec(ctx, `INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor)
        VALUES ('issuer','EUR',2,true,'incomplete')`)
	requireOK(t, err)
	d.stamp(t, "FIAT_ENABLED", "")
	apply(ctx, d.a, fiatWrite("issuer", false, 2, "known")).check(t, nil, false)
	d.stamp(t, "FIAT_ENABLED", "known")
	_, err = d.a.Exec(ctx, `INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor)
        VALUES ('issuer','EUR',5,false,'gap'),('issuer','EUR',6,false,'again')`)
	requireOK(t, err)
	d.stamp(t, "FIAT_ENABLED", "")
	_, err = d.a.Exec(ctx, `INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor,recorded_at)
        VALUES ('issuer','EUR',7,true,'future',clock_timestamp()+interval '2 days')`)
	requireOK(t, err)
	if d.stamp(t, "FIAT_ENABLED", "").Value != "true" {
		t.Fatal("unknown origin hid a readable value")
	}
	d.stamp(t, "PAIR_ENABLED", "operator")
}

func TestBoardStampLegacy(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	id := ops.ResourceID("issuer", "QUOTE_TEMPLATE", "client", "client", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, id)
	d.approval.Choices[id] = []string{"tiny"}
	x := postgres.PolicyChoices{Entity: "issuer", Party: "client", Subject: "client", Pair: btcRisk.Instrument, Expected: 1, Actor: "approver", Proof: "legacy-choice", Templates: map[string][]orders.Tier{"tiny": {{Through: "0.1", ExtraBPS: "0"}}}}
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	requireOK(t, d.importPolicy(t, d.approval))
	// Preserve the signed receipt while emulating a profile written before
	// direct source bindings. This isolated clock gap also detects a silent
	// fallback to the INSERT clock when the archived revision is present.
	_, err := d.a.Exec(ctx, `CREATE FUNCTION old_board_origin() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      NEW.profile := jsonb_set(NEW.profile,'{Changes}',(SELECT jsonb_object_agg(k,v-'SourceAfter') FROM jsonb_each(NEW.profile->'Changes') m(k,v)));
      RETURN NEW;
    END $$;
    CREATE TRIGGER old_origin BEFORE INSERT ON ops_policy_versions FOR EACH ROW EXECUTE FUNCTION old_board_origin();
    CREATE FUNCTION delay_board_origin() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN PERFORM pg_sleep(0.004); NEW.recorded_at := clock_timestamp(); RETURN NEW; END $$;
    CREATE TRIGGER delayed_origin BEFORE INSERT ON trading_policies FOR EACH ROW EXECUTE FUNCTION delay_board_origin()`)
	requireOK(t, err)
	lead := historySession(t, d, historyLead(d))
	submission := reviewedChange(d.detail(t, id), "tiny")
	accepted := lead(ops.Request{Command: submission}, "").(ops.Receipt)
	for _, kind := range []string{"QUOTE_TEMPLATE", "TIER_1"} {
		stamp := d.stamp(t, kind, accepted.Audit.Actor)
		at, e := time.Parse(time.RFC3339Nano, stamp.UpdatedAt)
		requireOK(t, e)
		if at.UTC().Format("2006-01-02T15:04:05.000Z") != accepted.Audit.EffectiveAt {
			t.Fatal("legacy command lost its verified publication", kind, stamp, accepted.Audit.EffectiveAt)
		}
	}
	// Without a source version in either the old stamp or a receipt, only
	// the date on the immutable trading source itself is trustworthy.
	d.op.Actor = accepted.Audit.Actor
	d.edit(t, "QUOTE_TTL", "900", true)
	var at time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND revision=4").Scan(&at))
	if got := d.stamp(t, "QUOTE_TTL", accepted.Audit.Actor); got.UpdatedAt != at.UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("unverified legacy stamp took precedence", got)
	}
}

// Exercise the cached generic SQL plan, where a constant false parameter
// cannot simply be folded away by the planner. The immutable budget source
// is used by the new history projection only; current values use the heads.
func TestBoardStampReadScope(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, e := d.a.Exec(ctx, "SET LOCAL plan_cache_mode = force_generic_plan"); e != nil {
			return e
		}
		scans := func() int64 {
			t.Helper()
			var count int64
			requireOK(t, d.a.QueryRow(ctx, "SELECT coalesce(seq_scan,0)+coalesce(idx_scan,0) FROM pg_stat_xact_user_tables WHERE relid='budget_versions'::regclass").Scan(&count))
			return count
		}
		initial := scans()
		if _, e := f.ApprovePolicyBoard(ctx, d.approval); e != nil {
			return e
		}
		for _, resource := range []string{"", "active-pairs", "venue-status", "rules"} {
			if resource != "" {
				if _, e := f.ReadPolicyBoard(ctx, d.op, ops.Query{Resource: resource}); e != nil {
					return e
				}
			}
			if current := scans(); (current > initial) != (resource == "rules") {
				t.Fatalf("budget history scans after %q: %d (initially %d)", resource, current, initial)
			}
		}
		return nil
	})
	requireOK(t, err)
}

func TestBoardStampUnboundSource(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	d.op.Actor = "manager"
	// The auxiliary binding in a malformed historical profile is not evidence
	// about a later change by that same editor, even if it names that version.
	_, e := d.a.Exec(ctx, `CREATE FUNCTION wrong_source() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      NEW.profile := jsonb_set(NEW.profile,'{Changes}',(SELECT jsonb_object_agg(k,jsonb_set(v,'{SourceAfter}','3'::jsonb)) FROM jsonb_each(NEW.profile->'Changes') m(k,v)));
      RETURN NEW;
    END $$;
    CREATE TRIGGER wrong_origin BEFORE INSERT ON ops_policy_versions FOR EACH ROW EXECUTE FUNCTION wrong_source()`)
	requireOK(t, e)
	d.edit(t, "QUOTE_TTL", "900", true)
	var written time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND revision=2").Scan(&written))
	if got := d.stamp(t, "QUOTE_TTL", "manager"); got.UpdatedAt != written.UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("an unrelated source revision supplied the displayed date", got)
	}
	p := d.storedTradingPolicy(t)
	p.TTL = 30 * time.Second
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, p, 2)).check(t, nil, false)
	var at time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM trading_policies WHERE entity_id='issuer' AND subject_id='client' AND revision=3").Scan(&at))
	if got := d.stamp(t, "QUOTE_TTL", "manager"); got.UpdatedAt != at.UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("an out-of-order stamp was trusted", got)
	}
	// A corrupt optional legacy hint must not take down a readable rules list.
	_, e = d.a.Exec(ctx, `UPDATE risk_books SET ops_policy=jsonb_set(ops_policy,'{Changes}','"unavailable"'::jsonb) WHERE entity_id='issuer'`)
	requireOK(t, e)
	if got := d.stamp(t, "QUOTE_TTL", "manager"); got.Value != "30000" || got.UpdatedAt != at.UTC().Format("2006-01-02T15:04:05.000000Z") {
		t.Fatal("lost the verified source value", got)
	}
}

// A first board import follows independently versioned risk configuration.
func TestBoardStampImportJump(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	_, e := d.a.Exec(ctx, `INSERT INTO positions(entity_id,instrument,config_revision) VALUES('issuer','BTC/USDT',11)
 ON CONFLICT(entity_id,instrument) DO UPDATE SET config_revision=11`)
	requireOK(t, e)
	requireOK(t, d.importPolicy(t, d.approval))
	term := d.stamp(t, "LONG_BAND", "importer")
	if term.Version != "12" {
		t.Fatal("first import did not follow position", term)
	}
	d.edit(t, "SHORT_BAND", "0.1", true)
	d.unchangedStamp(t, term)
	d.stamp(t, "SHORT_BAND", "console")
}

func TestBoardStampAliases(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	for i, actor := range []string{"finance/import", strings.Repeat("i", 128), "agency12345678", "ACTOR-REF-pretend", "ops.lead"} {
		apply(ctx, d.a, fiatWrite("issuer", i%2 == 0, int64(i), actor)).check(t, nil, false)
		v := d.rule(t, "FIAT_ENABLED")
		want := actor
		if i != 4 {
			var at time.Time
			requireOK(t, d.a.QueryRow(ctx, "SELECT recorded_at FROM fiat_versions WHERE entity_id='issuer' AND currency='EUR' AND revision=$1", i+1).Scan(&at))
			want = ops.ResourceID("issuer", "ACTOR-REF", v.ResourceID, "", at.UTC().Format("2006-01-02T15:04:05.000000Z"))
		}
		if v.Actor != want || !catalog.ValidSubject(v.Actor) || v.UpdatedAt == "" {
			t.Fatalf("invalid public stamp at revision %d", i+1)
		}
		d.unchangedStamp(t, v)
		expect(t, d.a, "(SELECT actor=$1 FROM fiat_versions WHERE entity_id='issuer' AND currency='EUR' AND revision=$2)", actor, i+1)
	}
}

func TestBoardStampRiskTransitions(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	d.approval.Limits[0].MaxLossUSD = "1"
	requireOK(t, d.importPolicy(t, d.approval))
	id := ops.ResourceID("issuer", "RESUME_RISK", "", "", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, id)
	fill := riskFill(t, btcRisk, 1, "0.5", "100", 0)
	fill.At = orderClock(t, d.database)
	apply(ctx, d.a, riskPost(fill)).check(t, nil, false)
	evaluate := func(bid string, stopped bool) {
		t.Helper()
		in := riskCase(t, btcRisk, 1)
		in.At = orderClock(t, d.database)
		in.Bid = units(t, bid)
		var decision risk.Decision
		apply(ctx, d.a, riskRun(in, nil, &decision)).check(t, nil, false)
		if decision.StopLatched != stopped {
			t.Fatal("unexpected risk decision", decision.Reason)
		}
	}
	evaluate("98", true)
	first := d.stamp(t, "RESUME_RISK", "SYSTEM")
	for range 66 {
		evaluate("99", true)
	}
	latest := d.rule(t, "RESUME_RISK")
	if latest.Version == first.Version || latest.UpdatedAt != first.UpdatedAt || latest.Actor != first.Actor {
		t.Error("unchanged risk decision replaced last stop origin or stale control escaped")
	}
	restore := board.Restore{OperationID: "restore", Instrument: btcRisk.Instrument, ExpectedVersion: first.Version, PositionVersion: first.PositionVersion, Reason: "local approval"}
	if _, err := d.call(t, restore); err == nil {
		t.Fatal("stale control allowed restore")
	}
	restore.ExpectedVersion = latest.Version
	_, err := d.call(t, restore)
	requireOK(t, err)
	back := d.stamp(t, "RESUME_RISK", "console")
	for range 66 {
		evaluate("99", false)
	}
	d.unchangedStamp(t, back)
	// Latest activity can be much newer than the transition. Under a
	// generic plan the rules reader must still use a bounded set of key
	// probes and unrelated board reads must not inspect the audit chain.
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, e := d.a.Exec(ctx, "SET LOCAL plan_cache_mode=force_generic_plan"); e != nil {
			return e
		}
		scans := func() (int64, int64) {
			t.Helper()
			var sequential, indexed int64
			requireOK(t, d.a.QueryRow(ctx, "SELECT seq_scan,idx_scan FROM pg_stat_xact_user_tables WHERE relid='risk_actions'::regclass").Scan(&sequential, &indexed))
			return sequential, indexed
		}
		prevSeq, prevIndex := scans()
		for _, resource := range []string{"active-pairs", "venue-status", "rules"} {
			if _, e := f.ReadPolicyBoard(ctx, d.op, ops.Query{Resource: resource}); e != nil {
				return e
			}
			sequential, indexed := scans()
			probes := indexed - prevIndex
			if sequential != prevSeq || resource != "rules" && probes != 0 || resource == "rules" && (probes < 1 || probes > 8) {
				t.Fatalf("unexpected risk history reads for %s, sequential=%d indexed=%d", resource, sequential-prevSeq, probes)
			}
			prevSeq, prevIndex = sequential, indexed
		}
		return nil
	}))
	current := d.rule(t, "RESUME_RISK")
	if current.Version == back.Version || current.Value != "false" {
		t.Fatal("restore stamp replaced control fence")
	}
	evaluate("98", true)
	again := d.stamp(t, "RESUME_RISK", "SYSTEM")
	if again.UpdatedAt <= back.UpdatedAt || again.Value != "true" {
		t.Fatal("new stop was hidden")
	}
}

// Historical rows lack a stop_origin. Never bridge missing or foreign
// controls or use an invalid hint to attribute a transition to an actor.
func TestBoardStampRiskHistory(t *testing.T) {
	d := boardSetup(t)
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('other');
 INSERT INTO positions(entity_id,instrument) VALUES ('issuer','BTC/USDT'),('issuer','ETH/USDT'),('other','BTC/USDT') ON CONFLICT DO NOTHING;
 INSERT INTO risk_actions(id,entity_id,instrument,revision,config_revision,reason,actor,at_us,detail)
 OVERRIDING SYSTEM VALUE
 SELECT n, CASE n WHEN 9 THEN 'other' ELSE 'issuer' END,
        CASE n WHEN 10 THEN 'ETH/USDT' ELSE 'BTC/USDT' END,0,1,
        CASE WHEN n IN (3,8) THEN 'STOP_RESTORED' ELSE 'HOLD' END,
        'operator-'||n,1700000000000000+CASE n WHEN 14 THEN 6 ELSE n END,doc::jsonb
 FROM (VALUES
  (1,'{"prior_control":0,"stop":true}'),
  (2,'{"prior_control":1,"stop":true}'),
  (3,'{"prior_control":2}'),
  (4,'{"prior_control":3,"stop":false}'),
  (5,'{"prior_control":5,"stop":true}'),
  (6,'{"prior_control":4,"stop":false,"stop_origin":999999999999999999999999}'),
  (7,'{"prior_control":4,"stop":true,"stop_origin":"SELF"}'),
  (8,'{"prior_control":4}'),
  (9,'{"prior_control":0,"stop":true,"stop_origin":"SELF"}'),
  (10,'{"prior_control":0,"stop":true,"stop_origin":"SELF"}'),
  (11,'{"prior_control":9,"stop":true}'),
  (12,'{"prior_control":10,"stop":true}'),
  (13,'{"prior_control":"7","stop":true}'),
  (14,'{"prior_control":7,"stop":true}'),
  (15,'{"prior_control":7,"stop":true,"stop_origin":7}'),
  (16,'{"prior_control":15,"stop":true,"stop_origin":1}'),
  (17,'{"prior_control":15,"stop":false}'),
  (18,'{"prior_control":15,"stop":true,"stop_origin":9}'),
  (19,'{"prior_control":15,"stop":true,"stop_origin":10}'),
  (21,'{"prior_control":20,"stop":true,"stop_origin":7}'),
  (22,'{"prior_control":15,"stop":true,"stop_origin":"SELF"}'),
  (23,'{"prior_control":0,"stop":false,"stop_origin":0}'),
  (24,'{"prior_control":0,"stop":false}'),
  (25,'{"prior_control":9999999999999999999999,"stop":true}'),
  (26,'{"prior_control":10,"stop":false}'),
  (27,'{"prior_control":9,"stop":false}'),
  (28,'{"prior_control":4,"stop":null}'),
  (29,'{"prior_control":15,"stop":false}')
 ) data(n,doc);
 INSERT INTO risk_actions(id,entity_id,instrument,revision,config_revision,reason,actor,at_us,detail)
 OVERRIDING SYSTEM VALUE
 SELECT n,'issuer','BTC/USDT',0,1,'HOLD','operator-'||n,1700000000000000+n,
 jsonb_build_object('prior_control',CASE WHEN n=100 THEN 0 ELSE n-1 END,'stop',true)
 FROM generate_series(100,164) n`)
	id := ops.ResourceID("issuer", "RESUME_RISK", "", "", btcRisk.Instrument)
	for _, tc := range []struct {
		control int
		latched bool
		actor   string
	}{
		{1, true, "operator-1"}, {2, true, "operator-1"}, {3, false, "operator-3"}, {4, false, "operator-3"},
		{5, true, ""}, {6, false, ""}, {7, true, "operator-7"}, {8, false, ""}, {9, true, ""}, {10, true, ""},
		{11, true, ""}, {12, true, ""}, {13, true, ""}, {14, true, ""}, {15, true, "operator-7"}, {15, false, ""}, {16, true, ""},
		{17, true, ""}, {18, true, ""}, {19, true, ""}, {21, true, ""}, {22, true, ""}, {23, false, ""}, {24, false, ""},
		{25, true, ""}, {26, false, ""}, {27, false, ""}, {28, false, ""}, {29, false, ""}, {163, true, "operator-100"}, {164, true, ""},
	} {
		_, e := d.a.Exec(t.Context(), "UPDATE positions SET control_id=$1,stopped=$2 WHERE entity_id='issuer' AND instrument='BTC/USDT'", tc.control, tc.latched)
		requireOK(t, e)
		rows := d.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)
		if len(rows) != 1 || rows[0].Actor != tc.actor || (rows[0].UpdatedAt == "") != (tc.actor == "") {
			t.Fatalf("incorrect attribution for control %d: %+v", tc.control, rows)
		}
	}
	// Cross-linking two otherwise valid controls must not assign either
	// stamp through the other product's head.
	execute(t, d.a, `UPDATE positions SET stopped=true,control_id=CASE instrument WHEN 'BTC/USDT' THEN 10 ELSE 1 END
		WHERE entity_id='issuer' AND instrument IN ('BTC/USDT','ETH/USDT')`)
	for _, pair := range []string{"BTC/USDT", "ETH/USDT"} {
		resource := ops.ResourceID("issuer", "RESUME_RISK", "", "", pair)
		rows := d.query(t, ops.Query{Resource: "rules", ID: resource}).Items.([]board.Rule)
		if len(rows) != 1 || rows[0].Actor != "" || rows[0].UpdatedAt != "" {
			t.Fatal("two swapped heads supplied false provenance", pair)
		}
	}
	execute(t, d.a, `UPDATE positions SET stopped=false,control_id=0 WHERE entity_id='issuer' AND instrument='ETH/USDT'`)
	// A broken advisory history must never prevent new evaluations. An
	// invalid pointer must neither propagate to a new action nor be used
	// to infer a transition from the rest of the old chain.
	execute(t, d.a, `SELECT setval(pg_get_serial_sequence('risk_actions','id'),164);
	UPDATE positions SET control_id=6,stopped=false WHERE entity_id='issuer' AND instrument='BTC/USDT'`)
	requireOK(t, d.importPolicy(t, d.approval))
	in := riskCase(t, btcRisk, 1)
	in.At = orderClock(t, d.database)
	var decision risk.Decision
	apply(t.Context(), d.a, riskRun(in, nil, &decision)).check(t, nil, false)
	var marked bool
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT detail ? 'stop_origin' FROM risk_actions WHERE id=$1", decision.ControlID).Scan(&marked))
	if decision.ControlID <= 164 || decision.StopLatched || marked {
		t.Fatal("invalid legacy projection affected the next evaluation")
	}
	rows := d.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)
	if len(rows) != 1 || rows[0].Actor != "" || rows[0].UpdatedAt != "" {
		t.Fatal("invalid history acquired an owner")
	}
}

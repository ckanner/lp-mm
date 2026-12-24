package postgres

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func frameFixture(t *testing.T) (boardFrame, ops.Operator) {
	t.Helper()
	m := orderFixture(t)
	pair := m.source.Pair
	s := opAdmin()
	s.Grants = append(s.Grants, "RULE_MANAGE", "OPS_CONTEXT", "HALT", "RESUME_SENDING", "RESUME_RISK", "REGISTRY_READ", ops.ResourceID(s.Entity, "RESUME_RISK", "", "", pair))
	p := board.Runtime{Revision: 1, ChangedUS: orderUS, ImportedUS: orderUS, Actor: "lead", Approval: board.Approval{Entity: "desk", Verifier: "lead", Proof: "approved", FromUS: 1, UntilUS: nextHour,
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01", Marks: []board.Mark{{Pair: pair, BufferBPS: "500"}},
		Sources: []board.Source{{Venue: m.source.Venue, Instrument: pair, Inventory: "inventory", Account: "demo", ExternalID: "id", SpecUS: orderUS, Revision: 8, FeeRate: "0.001", FeeBasis: "QUOTE", Enabled: "true", Schedule: "all", TTLMS: "1000",
			Schedules: map[string]market.Policy{"all": {Enabled: true, Hours: catalog.Calendar{Always: true}, TTL: time.Second, MaxLevels: 5}}}},
		Limits: []board.Limit{{Instrument: pair, LongBand: "0.1", ShortBand: "0.1", LongLimit: "2", ShortLimit: "2", LongUSD: "200", ShortUSD: "200",
			Minimum: "0.01", MaxGrossUSD: "500", MaxLossUSD: "100", NormalTolerance: "0.01", ForcedTolerance: "0.02", MaxExcessMS: "3000", LongWaitMS: "0", ShortWaitMS: "0"}},
		Choices: map[string][]string{}}}
	frame := boardFrame{BankCurrencies: []string{"USD"}, at: orderUS, Entity: s.Entity, Profile: p, Running: true, Registered: true, Control: 1, Current: p.Snapshot(), Fiat: []boardFiat{{Currency: "USD", Revision: 1, Enabled: true}},
		Stops: []boardStop{{Instrument: pair, Revision: 1, Control: 5}}, Providers: []boardProvider{{ID: "id", Kind: "CEX", Provider: m.source.Venue, Alias: "demo", Enabled: true, Revision: 1, Bindings: []boardBinding{{"inventory", "VENUE", "BTC"}, {"inventory", "VENUE", "USDT"}}}},
		Quotes: []boardQuote{{"client", "client", pair, 1, 1, 0, 1}}}
	frame.Current.Routes[0].Available = true
	frame.RouteBooks = []json.RawMessage{asJSON(pricedRouteBook(p.Sources[0]))}
	frame.prices = quotePrices(frame.RouteBooks, frame.at)
	field := func(kind, party, sub, symbol, value, unit string, policy any) opResource {
		return opResource{Managed: true, Section: "prices", Kind: kind, ResourceID: ops.ResourceID(s.Entity, kind, party, sub, symbol), Party: party, Subject: sub, Symbol: symbol, Raw: value, Unit: unit, Policy: asJSON(policy), Enabled: true, Version: 1}
	}
	template := field("QUOTE_TEMPLATE", "client", "client", pair, "first", "", m.policy)
	template.Choices = asJSON(map[string][]orders.Tier{"next": {{Through: "2", ExtraBPS: "0"}}, "bad": {{Through: "6", ExtraBPS: "0"}}})
	source := field("VENUE_ENABLED", "client", "client", pair, "true", "", m.policy)
	source.Account, source.Route = "inventory", m.policy.Routes[0]
	for _, o := range []opResource{field("PAIR_ENABLED", "client", "", pair, "true", "", m.product),
		field("PAIR_BPS", "client", "client", pair, "10", "bps", m.policy),
		field("SINGLE_LIMIT", "", "", "", "500", "USD", map[string]string{"Currency": "USD", "Zone": "UTC", "Single": "500", "Day": "1000"}), template, source} {
		frame.Resources = append(frame.Resources, boardOriginal{opResource: o})
	}
	items, e := frame.fields(s)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range items {
		s.Grants = append(s.Grants, v.ResourceID)
		p.Choices[v.ResourceID] = []string{"0.2", "3", "0.02", "15", "0", "false", "true", "next", "bad", "50", "150", "10000", "1.001"}
	}
	return frame, s
}
func frameStep(b boardFrame) sqlStep { return rowOf("PolicyBoardFrame", orderUS, asJSON(b)) }
func frameSteps(b boardFrame) []sqlStep {
	return []sqlStep{rowOf("LockBoardQuote", "desk"), rowOf("LockPolicyRegistry", "desk"), countOf("FreezeBoardLimits", 1), rowOf(riskLock, int64(1)), frameStep(b)}
}
func lookupRule(t *testing.T, b boardFrame, s ops.Operator, kind string) board.Rule {
	t.Helper()
	rows, e := b.fields(s)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range rows {
		if v.Kind == kind {
			return v.Rule
		}
	}
	t.Fatal(kind)
	return board.Rule{}
}
func TestBoardProjection(t *testing.T) {
	b, s := frameFixture(t)
	if !b.active() || !b.bound(b.Profile.Sources[0]) {
		t.Fatal("invalid fixture")
	}
	ctx := t.Context()
	var page board.Page
	read := func(a ops.Operator, q ops.Query) transactionCase {
		return func(f *Facts) error { var e error; page, e = f.ReadPolicyBoard(ctx, a, q); return e }
	}
	run := func(q ops.Query) { orderRun(t, []sqlStep{frameStep(b)}, read(s, q), nil) }
	q := ops.Query{Resource: "active-pairs"}
	opSuccess(t, []sqlStep{frameStep(b)}, read(s, q))
	run(q)
	p := page.Items.([]board.Pair)[0]
	if !p.Quoting || p.Blocked || len(p.Legs) != 1 || !slices.Equal(p.Legs[0].Venues, []string{"alpha"}) {
		t.Fatal(p)
	}
	b.Stops[0].Stopped = true
	run(q)
	if !page.Items.([]board.Pair)[0].Blocked {
		t.Fatal("stop hidden")
	}
	b.Resources[0].Enabled = false
	run(q)
	if len(page.Items.([]board.Pair)) != 0 {
		t.Fatal(page)
	}
	b.Resources[0].Enabled = true
	product := orderFixture(t).product
	product.Settlement.PermitAnchor = true
	b.Fiat[0].Currency = "USDT"
	b.Resources[0].Policy = asJSON(product)
	run(q)
	b.Resources[0].Policy = asJSON("invalid")
	orderRun(t, []sqlStep{frameStep(b)}, read(s, q), ErrInvalid)
	b, s = frameFixture(t)
	run(ops.Query{Resource: "venue-status"})
	if len(page.Items.([]board.Venue)) != 1 {
		t.Fatal(page)
	}
	run(ops.Query{Resource: "venue-status", ID: "missing"})
	if len(page.Items.([]board.Venue)) != 0 {
		t.Fatal(page)
	}
	q = ops.Query{Resource: "rules", Limit: 2}
	run(q)
	current := page
	if len(page.Items.([]board.Rule)) != 2 || page.NextCursor == "" {
		t.Fatal(page)
	}
	q.Cursor = current.NextCursor
	run(q)
	if page.Revision != current.Revision || page.NextCursor == current.NextCursor {
		t.Fatal(page)
	}
	b.Profile.Revision++
	opFail(t, []sqlStep{frameStep(b)}, read(s, q), "VERSION_CONFLICT")
	b.Profile.Revision--
	cursor, _, e := pageFor(s, q)
	if e != nil {
		t.Fatal(e)
	}
	cursor.At = 3
	q.Cursor = cursor.encode()
	opFail(t, []sqlStep{frameStep(b)}, read(s, q), "INVALID_CONFIG")
	b.Resources[1].Policy = asJSON(5)
	q = ops.Query{Resource: "rules"}
	orderRun(t, []sqlStep{frameStep(b)}, read(s, q), ErrInvalid)
	orderRun(t, []sqlStep{rowOf("PolicyBoardFrame", orderUS, []byte("?"))}, read(s, q), ErrInvalid)
	limited := s
	limited.AllAccounts = false
	opFail(t, nil, read(limited, q), "FORBIDDEN")
	opFail(t, nil, read(s, ops.Query{Resource: "rules", Section: "bad"}), "INVALID_CONFIG")
	opFail(t, nil, read(s, ops.Query{Resource: "rules", Limit: 101}), "INVALID_CONFIG")
	if _, _, e = boardSlice([]int{1}, 0, 2); e != nil {
		t.Fatal(e)
	}
}
func TestBoardRouteEvidence(t *testing.T) {
	b, s := frameFixture(t)
	r := b.Profile.Sources[0]
	r.Venue = "fx"
	r.Instrument = "EUR/USD"
	r.FeeBasis = "PER_BASE"
	r.Collateral = "margin"
	r.FeePerBase = "0.1"
	p := b.Providers[0]
	p.Provider = r.Venue
	p.Kind = "BROKER"
	p.Bindings = []boardBinding{{"inventory", "BROKER_POSITION", "EUR"}, {"inventory", "BROKER_POSITION", "USD"}, {"margin", "BROKER_MARGIN", "USD"}}
	b.Providers = append(b.Providers, p)
	if !b.bound(r) {
		t.Fatal("broker binding absent")
	}
	b.Providers[1].Bindings = p.Bindings[:2]
	if b.bound(r) {
		t.Fatal("missing margin")
	}
	b.Profile.Sources = append(b.Profile.Sources, r)
	if lookupRule(t, b, s, "FX_FEE").Value != "0.1" {
		t.Fatal("fee unavailable")
	}
	b.Providers[0].Kind = "BANK"
	if b.bound(b.Profile.Sources[0]) {
		t.Fatal("wrong kind")
	}
	b.Providers = nil
	if b.routeLive(b.Resources[4].Route) {
		t.Fatal("missing binding")
	}
	b, s = frameFixture(t)
	b.Current.Routes = nil
	if b.routeLive(b.Resources[4].Route) {
		t.Fatal("missing cut")
	}
	v := lookupRule(t, b, s, "GLOBAL_BPS")
	b.Profile.Changes = map[string]board.Stamp{v.ResourceID: {Actor: "someone", AtUS: orderUS}}
	if got := lookupRule(t, b, s, "GLOBAL_BPS"); got.Actor != "" || got.UpdatedAt != "" {
		t.Fatal("stale, unbound board change used for current attribution")
	}
}

func TestBoardEncodedPageSize(t *testing.T) {
	x := strings.Repeat("<", 5000)
	rows := []string{x, x, x, "end"}
	var all []string
	var first int64
	for {
		page, next, e := boardSlice(rows, first, 100)
		if e != nil || len(page) == 0 || len(asJSON(page)) > 56<<10 {
			t.Fatal("byte cap", e)
		}
		all = append(all, page...)
		if next == 0 {
			break
		}
		if next <= first {
			t.Fatal("stale cursor")
		}
		first = next
	}
	if !slices.Equal(all, rows) {
		t.Fatal("skipped or repeated row")
	}
	if _, _, e := boardSlice([]string{strings.Repeat(">", 10000)}, 0, 10); e == nil {
		t.Fatal("oversized row")
	}
	for _, bad := range []int64{1, 3, 4, 5} {
		if _, _, e := boardSlice([]int{1, 2, 3, 4}, bad, 2); e == nil {
			t.Fatalf("invalid cursor %d", bad)
		}
	}
}

func TestBoardRecentFirst(t *testing.T) {
	b, s := frameFixture(t)
	b.RuleStamps = map[string]boardItemStamp{
		b.Resources[0].ResourceID: {Head: 1, Actor: "dealer", AtUS: orderUS - 50},
		b.Resources[2].ResourceID: {Head: 1, Actor: "manager", AtUS: orderUS - 10},
	}
	b.at = orderUS + 1
	b.Providers = append(b.Providers, boardProvider{ID: "z", Latest: orderUS}, boardProvider{ID: "a", Latest: orderUS}, boardProvider{ID: "b", Latest: orderUS + 1})
	v := b.venues("")
	var keys []string
	for _, row := range v {
		keys = append(keys, row.ExternalID)
	}
	if !slices.Equal(keys, []string{"b", "a", "z", "id"}) {
		t.Fatalf("market observations: got %v", keys)
	}
	rows, err := b.fields(s)
	if err != nil || len(rows) < 2 || rows[0].ResourceID != b.Resources[2].ResourceID || rows[1].ResourceID != b.Resources[0].ResourceID {
		t.Fatalf("changed rules must sort first: %v", err)
	}
	for i := 1; i < len(rows); i++ {
		prev, row := rows[i-1], rows[i]
		if row.UpdatedAt > prev.UpdatedAt || row.UpdatedAt == prev.UpdatedAt && row.ResourceID <= prev.ResourceID {
			t.Fatalf("unstable rules at %d", i)
		}
	}
}

func TestBoardVenueTimes(t *testing.T) {
	b, s := frameFixture(t)
	b.Providers[0].Latest = orderUS
	b.Providers[0].Healthy = orderUS - 1
	b.Providers = append(b.Providers, boardProvider{ID: "old", Enabled: false, Latest: orderUS + 1, Healthy: orderUS + 2})
	q := ops.Query{Resource: "venue-status", Limit: 1}
	page := func() board.Page {
		t.Helper()
		var p board.Page
		opSuccess(t, []sqlStep{frameStep(b)}, func(f *Facts) error {
			result, e := f.ReadPolicyBoard(t.Context(), s, q)
			if e == nil {
				p = result
			}
			return e
		})
		return p
	}
	first := page()
	v := first.Items.([]board.Venue)[0]
	if first.NextCursor == "" || v.ExternalID != "id" || v.LastMarketAt != first.AsOf || v.LastHealthyAt != boardTime(orderUS-1) {
		t.Fatal("timing fields were not projected independently", v)
	}
	q.Cursor = first.NextCursor
	next := page()
	v = next.Items.([]board.Venue)[0]
	if next.NextCursor != "" || next.Revision != first.Revision || v.ExternalID != "old" || v.LastHealthyAt != "" || v.LastMarketAt != "" {
		t.Fatal("invalid or future observations", v)
	}
	b.Providers[0].Healthy++
	opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, q), "VERSION_CONFLICT")
	for _, drop := range []string{"REGISTRY_READ", "CONFIG_READ", "OPS_CONTEXT"} {
		limited := s
		limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(grant string) bool { return grant == drop })
		opFail(t, nil, opRead(t, limited, q), "FORBIDDEN")
	}
}

func TestBoardStampIntegrity(t *testing.T) {
	b, s := frameFixture(t)
	b.Profile.Revision = 5
	b.Resources[1].Version = 7
	b.RuleStamps = map[string]boardItemStamp{}
	for _, tc := range []struct {
		kind string
		head int64
	}{{"GLOBAL_BPS", 7}, {"LONG_BAND", 5}, {"FIAT_ENABLED", 1}} {
		v := lookupRule(t, b, s, tc.kind)
		for _, bad := range []boardItemStamp{
			{Head: tc.head + 1, Actor: "other", AtUS: b.at},
			{Head: tc.head, Actor: "future", AtUS: b.at + 1},
			{Head: tc.head, Actor: "missing"},
			{Head: tc.head, Actor: "invalid actor", AtUS: b.at},
		} {
			b.RuleStamps[v.ResourceID] = bad
			got := lookupRule(t, b, s, tc.kind)
			if got.Actor != "" || got.UpdatedAt != "" || got.Value != v.Value || got.Editable != v.Editable {
				t.Fatal("untrusted origin changed field", tc.kind, bad, got)
			}
		}
		b.RuleStamps[v.ResourceID] = boardItemStamp{Head: tc.head, Actor: "lead", AtUS: b.at}
		if got := lookupRule(t, b, s, tc.kind); got.Actor != "lead" || got.UpdatedAt != boardTime(b.at) || got.Value != v.Value {
			t.Fatal("same-cut source lost", tc.kind, got)
		}
	}
}

func TestBoardStampPrivacy(t *testing.T) {
	b, s := frameFixture(t)
	v := lookupRule(t, b, s, "GLOBAL_BPS")
	for _, tc := range []struct {
		actor           string
		hidden, invalid bool
	}{
		{"lead", false, false}, {strings.Repeat("a", 64), false, false},
		{"finance/import", true, false}, {strings.Repeat("b", 65), true, false}, {strings.Repeat("b", 128), true, false},
		{"account12345678", true, false}, {"ACTOR-REF-pretend", true, false}, {"actor-ref-pretend", true, false},
		{"actor ref", false, true}, {strings.Repeat("b", 129), false, true},
	} {
		b.RuleStamps = map[string]boardItemStamp{v.ResourceID: {Head: 1, Actor: tc.actor, AtUS: b.at}}
		b.ControlActor, b.ControlUS = tc.actor, b.at
		b.Stops[0].Actor, b.Stops[0].Changed = tc.actor, b.at
		for _, kind := range []string{"GLOBAL_BPS", "HALT", "RESUME_RISK"} {
			rule := lookupRule(t, b, s, kind)
			want, at := tc.actor, boardTime(b.at)
			if tc.invalid {
				want, at = "", ""
			} else if tc.hidden {
				want = ops.ResourceID(b.Entity, "ACTOR-REF", rule.ResourceID, "", at)
				if !catalog.ValidSubject(want) || rule.Actor == tc.actor {
					t.Fatal("unsafe source identity in rules")
				}
			}
			if rule.Actor != want || rule.UpdatedAt != at {
				t.Fatal("inconsistent source references", kind)
			}
		}
	}
	b.ControlActor, b.ControlUS = "operator", b.at+1
	b.Stops[0].Actor, b.Stops[0].Changed = "operator", b.at+1
	for _, kind := range []string{"HALT", "RESUME_RISK"} {
		if row := lookupRule(t, b, s, kind); row.Actor != "" || row.UpdatedAt != "" {
			t.Fatal("future control leaked")
		}
	}
}

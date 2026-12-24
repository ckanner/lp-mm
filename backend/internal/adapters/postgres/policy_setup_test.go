package postgres

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

func setupFrame(t *testing.T) (boardFrame, ops.Operator, board.PairSetup) {
	t.Helper()
	b, s := frameFixture(t)
	m := orderFixture(t)
	m.product.Settlement.PermitAnchor = true
	m.product.Settlement.Rate, m.product.Settlement.Lower, m.product.Settlement.Upper = "1", "0.99", "1.01"
	m.policy.Valuation.From = "USD"
	m.policy.CustomerBPS = map[string]string{"alpha": "9"}
	x := board.PairSetup{ID: "approved", Party: "client", Currency: "USD", Pair: "BTC/USD", BankID: "bank-1", BankKey: "private-key", Product: m.product, Policies: []board.SetupPolicy{{Subject: "client", Policy: m.policy}, {Subject: "dealer", Policy: m.policy}}}
	b.Profile.Choices[ops.ResourceID(s.Entity, setupKind, x.Party, "", x.Pair)] = []string{x.ID}
	b.Profile.Choices[ops.ResourceID(s.Entity, "FIAT_ENABLED", "", "", x.Currency)] = []string{"false"}
	b.Profile.Marks = append(b.Profile.Marks, board.Mark{Pair: x.Pair, BufferBPS: "500"})
	b.Banks = []setupBank{{x.BankID, x.BankKey, x.Currency}}
	b.Fiat = nil
	b.Candidates = []setupCandidate{{Template: x, Accounts: true, Approved: true}}
	policy := capacity.Policy{Mode: capacity.Credit, Currency: "USD", Absolute: "2000", CreditLine: "1000", Near: "900", FromUS: orderUS - 1, UntilUS: nextHour}
	b.Resources = append(b.Resources, boardOriginal{opResource: opResource{Party: x.Party, Kind: "CREDIT_LIMIT", Version: 1, Enabled: true, Policy: asJSON(policy)}},
		boardOriginal{opResource: opResource{Party: x.Party, Kind: "LONG_LIMIT", Symbol: "BTC", Version: 1}})
	s.Grants = append(s.Grants, PairSetupGrants(s.Entity, x, true)...)
	s.Grants = append(s.Grants, "AUDIT_READ")
	return b, s, x
}

func setupSteps(b boardFrame) []sqlStep {
	return slices.Insert(frameSteps(b), 2, countOf("LockSetupBudgets", 2))
}

func TestPairSetupImportAndApply(t *testing.T) {
	b, s, x := setupFrame(t)
	if len(b.setupFields(s)) != 1 || !b.setupFields(s)[0].Editable {
		t.Fatal("valid signed setup missing")
	}
	c := boardChange(t, b, s, setupKind, x.ID)
	if c.DetailFingerprint == "" || c.ExpectedVersion != "1" || c.OldValue != "UNCONFIGURED" {
		t.Fatal(c)
	}
	a := b.Profile.Approval
	a.Expected = 1
	a.PairSetups = []board.PairSetup{x}
	importer := func(f *Facts) error { _, e := f.ApprovePolicyBoard(t.Context(), a); return e }
	save := rowOf("SaveBoardPolicy", int64(2))
	opSuccess(t, append(frameSteps(b), save), importer)
	a.PairSetups = append(a.PairSetups, x)
	orderRun(t, frameSteps(b), importer, ErrInvalid)
	a.PairSetups = make([]board.PairSetup, 17)
	orderRun(t, frameSteps(b), importer, ErrInvalid)
	a.PairSetups = []board.PairSetup{x}
	a.PairSetups[0].BankKey = "other"
	orderRun(t, frameSteps(b), importer, ErrInvalid)
	write := func(f *Facts) error { _, err := f.writeBoard(t.Context(), s, c); return err }
	for _, existing := range []bool{false, true} {
		if existing {
			b.Fiat = []boardFiat{{Currency: "USD", Revision: 3}}
			s.Grants = slices.DeleteFunc(s.Grants, func(g string) bool { return strings.HasPrefix(g, "FIAT_ENABLED-") })
			c = boardChange(t, b, s, setupKind, x.ID)
		}
		steps := append([]sqlStep{opClaim()}, setupSteps(b)...)
		if !existing {
			steps = append(steps, countOf("AppendFiat", 1))
		}
		steps = append(steps, countOf("AppendInstrument", 1))
		for range x.Policies {
			steps = policyWrite(steps, "AddTradingPolicy")
		}
		opSuccess(t, append(steps, save, opSave()), write)
	}
	opFail(t, nil, func(f *Facts) error {
		_, e := f.ApplyLegacyPolicy(t.Context(), s, ops.Change{ResourceID: c.ResourceID, OperationID: c.OperationID, Value: c.Value, Reason: c.Reason, ExpectedVersion: "1"})
		return e
	}, "FORBIDDEN")
	bad := c
	bad.Value = "not-approved"
	opFail(t, setupSteps(b), prepareBoard(t, s, bad), "INVALID_CONFIG")
	bad.ExpectedVersion = "2"
	opFail(t, setupSteps(b), prepareBoard(t, s, bad), "VERSION_CONFLICT")
	missing := c
	missing.DetailFingerprint = ""
	opFail(t, setupSteps(b), prepareBoard(t, s, missing), "VERSION_CONFLICT")
	b.Candidates[0].Accounts = false
	opFail(t, setupSteps(b), prepareBoard(t, s, c), "VERSION_CONFLICT")
	b.Candidates = nil
	opFail(t, setupSteps(b), prepareBoard(t, s, c), "VERSION_CONFLICT")
}

func TestSetupReviewFences(t *testing.T) {
	for _, tc := range []struct {
		name           string
		change         func(*boardFrame, *ops.Operator)
		hide, readOnly bool
	}{
		{"independent approver", func(b *boardFrame, s *ops.Operator) { s.Actor = b.Profile.Verifier }, false, true},
		{"other operator", func(_ *boardFrame, s *ops.Operator) { s.Actor = "other" }, false, false},
		{"identity revision", func(_ *boardFrame, s *ops.Operator) { s.Revision++ }, false, false},
		{"switch initialized", func(b *boardFrame, _ *ops.Operator) { b.Fiat = []boardFiat{{Currency: "USD", Revision: 1}} }, false, false},
		{"open", func(b *boardFrame, _ *ops.Operator) {
			b.Fiat = []boardFiat{{Currency: "USD", Revision: 1, Enabled: true}}
		}, true, false},
		{"approval absent", func(b *boardFrame, _ *ops.Operator) { b.Candidates[0].Approved = false }, true, false},
		{"other bank", func(b *boardFrame, _ *ops.Operator) { b.Banks[0].ID = "other" }, true, false},
		{"invalid origin", func(b *boardFrame, _ *ops.Operator) {
			b.Candidates[0].Template.Product.Settlement.Source = "replacement"
		}, false, false},
		{"account", func(b *boardFrame, _ *ops.Operator) {
			b.Candidates[0].Template.Policies[1].Policy.ClientAccount = "replacement"
		}, false, false},
		{"missing customer", func(b *boardFrame, _ *ops.Operator) { b.Resources = b.Resources[:5] }, false, true},
		{"direction revision", func(b *boardFrame, _ *ops.Operator) { b.Resources[6].Version++ }, false, false},
		{"disabled", func(b *boardFrame, _ *ops.Operator) { b.Resources[5].Enabled = false }, false, true},
		{"spread", func(b *boardFrame, _ *ops.Operator) { b.Candidates[0].Template.Policies[0].Policy.GlobalBPS = "4" }, false, false},
		{"wrong limit", func(b *boardFrame, _ *ops.Operator) { b.Resources[2].Raw = "1" }, false, true},
		{"source unbound", func(b *boardFrame, _ *ops.Operator) { b.Providers = nil }, false, true},
		{"open allowed", func(b *boardFrame, _ *ops.Operator) {
			b.Profile.Choices[ops.ResourceID(b.Entity, "FIAT_ENABLED", "", "", "USD")] = []string{"false", "true"}
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, s, x := setupFrame(t)
			c := boardChange(t, b, s, setupKind, x.ID)
			tc.change(&b, &s)
			items := b.setupFields(s)
			if tc.hide {
				if len(items) != 0 {
					t.Fatal("ineligible offer visible")
				}
				return
			}
			if len(items) != 1 || items[0].Editable == tc.readOnly || boardChange(t, b, s, setupKind, x.ID).DetailFingerprint == c.DetailFingerprint {
				t.Fatal("stale review remained eligible")
			}
		})
	}
	b, s, x := setupFrame(t)
	for _, grant := range append(PairSetupGrants(s.Entity, x, true), "REGISTRY_READ") {
		limited := s
		limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == grant })
		if rows := b.setupFields(limited); len(rows) != 0 && rows[0].Editable {
			t.Fatalf("accepted missing %s", grant)
		}
	}
	v := setupOffer{Template: x, Until: nextHour}
	v.Template.Product.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: orderUS, End: nextHour}}}
	for _, tc := range [][2]string{{"EUR/USD", "DIVIDE"}, {"USD/JPY", "MULTIPLY"}, {"", "NONE"}} {
		v.Template.Product.FX = tc[0]
		view := v.detail(0)
		data := string(asJSON(view))
		if strings.Contains(data, x.BankKey) || strings.Contains(data, "inventory") || strings.Contains(data, "settle\"") || view.Setup.FXOp != tc[1] || len(view.Setup.Sessions) != 1 || view.Setup.Subjects[0].Routes[0].CustomerBPS != "9" {
			t.Fatal("incorrect projection", data)
		}
	}
}

func TestSetupHistoryAndPrivateReplay(t *testing.T) {
	b, s, x := setupFrame(t)
	s.Revision = 7
	v := b.setupFields(s)[0]
	if e := v.describe(s.Entity); e != nil {
		t.Fatal(e)
	}
	cmd := boardChange(t, b, s, setupKind, x.ID)
	p, e := board.Prepare(s.Entity, cmd)
	if e != nil {
		t.Fatal(e)
	}
	m, e := opAction(s, preparedCommand{protectedIntent: p})
	if e != nil {
		t.Fatal(e)
	}
	a := ops.Audit{Kind: "RULE_MANAGE", Actor: s.Actor, OperationID: cmd.OperationID, Reason: cmd.Reason, Section: v.Section, ResourceID: v.ResourceID,
		OldValue: v.Value, NewValue: x.ID, Currency: v.Unit, Version: "2", EffectiveAt: opStamp(orderUS)}
	rec := opResult{party: x.Party, history: v.appliedRule(x.ID, 2, 1), setupGrants: PairSetupGrants(s.Entity, x, true),
		Receipt: ops.Receipt{OperationID: cmd.OperationID, Status: "APPLIED", Revision: "12", Audit: &a}}
	raw, e := rec.encode(s.Entity, m)
	if e != nil {
		t.Fatal(e)
	}
	q := ops.Query{Resource: "rule-history", Actor: s.Actor, ID: cmd.OperationID, ResourceID: v.ResourceID}
	lookup := ops.Query{Resource: "operations", ID: q.ID}
	opSuccess(t, historyRecord(rec, m, raw), func(f *Facts) error {
		h, e := f.ruleHistory(t.Context(), s, q)
		if e == nil && (h.Detail.SourceBefore != "0" || h.Detail.SourceAfter != "1" || h.Detail.Selected.Setup.Currency != "USD" || strings.Contains(string(asJSON(h)), "_setupGrants")) {
			t.Fatal("unsafe or incomplete reviewed snapshot")
		}
		return e
	})
	opSuccess(t, historyRecord(rec, m, raw), opRead(t, s, lookup))
	for _, grant := range append(slices.Clone(rec.setupGrants), "REGISTRY_READ") {
		limited := s
		limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == grant })
		opFail(t, historyRecord(rec, m, raw), opRead(t, limited, lookup), "FORBIDDEN")
		if grant == "REGISTRY_READ" {
			opFail(t, nil, opRead(t, limited, q), "FORBIDDEN")
		}
	}
	orderRun(t, historyRecord(rec, m, asJSON(rec.Receipt)), opRead(t, s, q), ErrInvalid)
	tampered := []byte(strings.Replace(string(raw), rec.setupGrants[0], "BROKEN", 1))
	opFail(t, historyRecord(rec, m, tampered), opRead(t, s, lookup), "FORBIDDEN")
	for _, until := range []string{boardTime(orderUS), boardTime(orderUS - 1), "invalid", opStamp(orderUS + 5000)} {
		rec.history.Selected.Setup.Until = until
		if rec.matchesRule(s.Entity, m) {
			t.Fatal("accepted invalid or expired setup proof", until)
		}
	}
	rec.history.Selected.Setup.Until = boardTime(orderUS + 1)
	if !rec.matchesRule(s.Entity, m) {
		t.Fatal("rejected pre-expiry operation")
	}
	rec.history.SourceAfter = "2"
	if rec.matchesRule(s.Entity, m) {
		t.Fatal("accepted non-initial source")
	}
	rec.history.SourceAfter = "1"
	rec.history.Current.Setup = rec.history.Selected.Setup
	if rec.matchesRule(s.Entity, m) {
		t.Fatal("accepted configured origin")
	}
}

func TestSetupOptionAuthority(t *testing.T) {
	b, s, x := setupFrame(t)
	cmd := boardChange(t, b, s, setupKind, x.ID)
	// A displayed option is never a write permission. The exact selected
	// scope must be checked even with a matching resource and an active board.
	limited := s
	limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return strings.HasPrefix(g, "USD_LONG-") })
	opFail(t, setupSteps(b), prepareBoard(t, limited, cmd), "FORBIDDEN")
	second := x
	second.ID = "another"
	second.Policies = slices.Clone(x.Policies)
	second.Policies[1].Subject = "other"
	b.Profile.Choices[cmd.ResourceID] = []string{x.ID, second.ID}
	b.Candidates = append(b.Candidates, setupCandidate{Template: second, Accounts: true, Approved: true})
	rules := b.setupFields(s)
	if len(rules) != 1 || !rules[0].Editable || !slices.Equal(rules[0].Options, []string{x.ID}) {
		t.Fatal("out-of-scope option selectable")
	}
	cmd.Value = second.ID
	opFail(t, setupSteps(b), prepareBoard(t, s, cmd), "INVALID_CONFIG")
	s.Grants = append(s.Grants, PairSetupGrants(b.Entity, second, true)...)
	rules = b.setupFields(s)
	if len(rules) != 1 || !slices.Equal(rules[0].Options, []string{x.ID, second.ID}) || rules[0].describe(b.Entity) != nil ||
		rules[0].Detail.Options[1].Setup.Subjects[1].Subject != "other" {
		t.Fatal("signed choices lost their scopes")
	}
	// Multiple eligible customer scopes may independently use the same alias.
	second.ID, second.Party = x.ID, "other"
	b.Profile.Choices[ops.ResourceID(s.Entity, setupKind, second.Party, "", second.Pair)] = []string{second.ID}
	b.Profile.PairSetups = []board.PairSetup{x, second}
	if !b.validSetupImport() {
		t.Fatal("independent alias rejected")
	}
}

// Reuse the same signed IDs across interleaved customers. No account is
// ready yet, so a reviewer sees every choice and the longer explanation.
func setupBudgetFrame(t *testing.T, parties, periods int) (boardFrame, ops.Operator) {
	t.Helper()
	b, s, x := setupFrame(t)
	b.Fiat = []boardFiat{{Currency: x.Currency, Revision: math.MaxInt64}}
	b.Candidates = nil
	sessions := make([]catalog.Window, 128)
	for i := range sessions {
		at := int64(i*2 + 1)
		sessions[i] = catalog.Window{Start: at, End: at + 1}
	}
	for i := range 16 {
		v := x
		count := periods / 16
		if i < periods%16 {
			count++
		}
		v.Product.Hours = catalog.Calendar{Sessions: sessions[:count]}
		v.ID, v.Party = fmt.Sprintf("a%063d", i/parties), fmt.Sprintf("client-%d", i%parties)
		v.Policies = slices.Clone(x.Policies)
		v.Policies[0].Subject = v.Party
		id := ops.ResourceID(b.Entity, setupKind, v.Party, "", v.Pair)
		b.Profile.Choices[id] = append(b.Profile.Choices[id], v.ID)
		b.Profile.PairSetups = append(b.Profile.PairSetups, v)
		b.Candidates = append(b.Candidates, setupCandidate{Template: v, Approved: true})
	}
	return b, s
}

func TestSetupDetailBudget(t *testing.T) {
	b, s := setupBudgetFrame(t, 4, 16*128)
	rows := b.setupFields(s)
	if !b.validSetupImport() || len(rows) != 4 {
		t.Fatal("separate reviews must not share a byte budget")
	}
	total := 0
	for i, f := range rows {
		if f.Party != fmt.Sprintf("client-%d", i) || f.Editable || f.describe(b.Entity) != nil ||
			len(f.Options) != 4 || len(f.Detail.Options) != 4 || len(f.Detail.Options[3].Setup.Sessions) != 128 {
			t.Fatal("lost candidates or changed review order")
		}
		total += len(asJSON(f.Rule))
	}
	if total <= boardByteLimit {
		t.Fatal("fixture did not exceed a single page")
	}

	// Increase the combined calendar one interval at a time. At the
	// crossing, the options alone and even a shorter fiat revision fit.
	// Tomorrow's closed switch can grow to a full bigint without reimport.
	crossing := sort.Search(16*127+1, func(extra int) bool {
		b, s := setupBudgetFrame(t, 1, 16+extra)
		f := b.setupFields(s)[0]
		return f.describe(b.Entity) != nil
	})
	if crossing == 0 || crossing > 16*127 {
		t.Fatal("missing detail budget boundary")
	}
	for _, extra := range []int{0, crossing - 1, crossing} {
		b, s := setupBudgetFrame(t, 1, 16+extra)
		f := b.setupFields(s)[0]
		want := extra < crossing
		if len(f.Options) != 16 || (f.describe(b.Entity) == nil) != want || len(f.Detail.Options) != 16 || b.validSetupImport() != want {
			t.Fatalf("import and full review disagree at %d periods", 16+extra)
		}
		b.Fiat[0].Revision = 0
		short := b.setupFields(s)[0]
		if short.describe(b.Entity) != nil || len(asJSON(f.Detail.Options)) >= boardByteLimit {
			t.Fatal("fixture did not isolate the full row limit")
		}
	}
}

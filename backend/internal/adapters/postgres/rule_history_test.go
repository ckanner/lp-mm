package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/jackc/pgx/v5"
)

func historyFixture(t *testing.T, kind string) (ops.Operator, ops.Query, opResult, opCommand) {
	t.Helper()
	s := staffAdmin()
	s.Actor, s.Role, s.TradingLead = "auditor", "ops-reader", false
	s.Grants = []string{"AUDIT_READ", "OPS_CONTEXT", "CONFIG_READ"}
	v := boardField{Rule: board.Rule{Kind: kind, Version: "9007199254740993", Options: []string{"hidden", "new"}, Party: "client", Value: "prior"}}
	v.original.Version = 6
	current, selected := board.Selection{Value: v.Value}, board.Selection{Value: "new"}
	var key string
	switch kind {
	case "QUOTE_TEMPLATE":
		v.Section, v.Subject, v.Pair = "prices", "user", "BTC/USDT"
		key = v.Pair
		current.Value, v.Value = "", ""
		current.Tiers = []board.Tier{{Through: "0.7", ExtraBPS: "1"}}
		selected.Tiers = []board.Tier{{Through: "2.05", ExtraBPS: "1.25"}}
	case "RATING":
		v.Section = "parties"
		current.Multiplier, selected.Multiplier = "4", "1.5"
	case "SCHEDULE":
		v.Section, v.Party, v.Venue, v.Account, v.Instrument, v.Unit = "venues", "", "alpha", "demo", "BTC/USDT", "模板"
		key = v.Instrument + "@" + v.Venue + "@" + v.Account
		current.Schedule = &board.Schedule{Always: true, Zone: "UTC", MaxLevels: 5, Sessions: []board.Window{}, Pauses: []board.Window{}}
		selected.Schedule = &board.Schedule{Zone: "UTC", MaxLevels: 12, Sessions: []board.Window{{Start: boardTime(1), End: boardTime(5)}}, Pauses: []board.Window{}}
	}
	v.ResourceID = ops.ResourceID(s.Entity, v.Kind, v.Party, v.Subject, key)
	v.Detail = &board.RuleDetail{Fingerprint: strings.Repeat("a", 64), Current: current, Options: []board.Selection{{Value: "hidden"}, selected}}
	q := ops.Query{Resource: "rule-history", Actor: "writer", ID: "issued", ResourceID: v.ResourceID}
	a := ops.Audit{Section: v.Section, OperationID: q.ID, Actor: q.Actor, EffectiveAt: opStamp(orderUS), ResourceID: v.ResourceID, Version: "9007199254740994", Kind: "RULE_MANAGE", OldValue: v.Value, NewValue: "new", Currency: v.Unit, Reason: "批准更新"}
	p, e := board.Prepare(s.Entity, board.Change{OperationID: q.ID, ResourceID: q.ResourceID, ExpectedVersion: v.Version, OldValue: a.OldValue, Value: a.NewValue, Reason: a.Reason, DetailFingerprint: v.Detail.Fingerprint})
	if e != nil {
		t.Fatal(e)
	}
	m, e := opAction(ops.Operator{Entity: s.Entity, Actor: q.Actor}, preparedCommand{protectedIntent: p})
	if e != nil {
		t.Fatal(e)
	}
	out := opResult{Receipt: ops.Receipt{Audit: &a, Status: "APPLIED", OperationID: q.ID, Revision: "11"}, history: v.appliedRule("new", 9007199254740994, 7), party: v.Party, subject: v.Subject, account: v.Account, global: v.Party == ""}
	return s, q, out, m
}

func historyRecord(r opResult, m opCommand, raw []byte) []sqlStep {
	return []sqlStep{rowOf("ReadOperation", m.action, m.digest, int64(7), r.party, r.subject, r.account, r.global, raw, false)}
}

func TestRuleHistoryAccess(t *testing.T) {
	for _, kind := range []string{"QUOTE_TEMPLATE", "RATING", "SCHEDULE"} {
		s, q, r, m := historyFixture(t, kind)
		raw, e := r.encode(s.Entity, m)
		if e != nil || !strings.Contains(string(raw), "_ruleHistory") || strings.Contains(string(raw), "hidden") {
			t.Fatal("incorrect private record", e)
		}
		read := func(expected ops.RuleHistory) transactionCase {
			return func(f *Facts) error {
				data, err := f.ReadOperations(t.Context(), s, q)
				if err == nil && !reflect.DeepEqual(expected, data) {
					t.Fatal(data, expected)
				}
				return err
			}
		}
		opSuccess(t, historyRecord(r, m, raw), read(ops.RuleHistory{Audit: *r.Audit, Status: "RECORDED", Detail: r.history}))
		opSuccess(t, historyRecord(r, m, asJSON(r.Receipt)), read(ops.RuleHistory{Audit: *r.Audit, Status: "LEGACY_UNAVAILABLE"}))
		// A grant to inspect an original is not a grant to replay it.
		lookup := ops.Query{Resource: "operations", ID: q.ID}
		opFail(t, historyRecord(r, m, raw), opRead(t, s, lookup), "FORBIDDEN")
		writer := s
		writer.Grants = append(slices.Clone(s.Grants), "RULE_MANAGE", q.ResourceID)
		writer.Actor, writer.Role, writer.TradingLead = q.Actor, "operator", true
		opFail(t, historyRecord(r, m, raw), opRead(t, writer, lookup), "FORBIDDEN")
		writer.Revision = 7
		opSuccess(t, historyRecord(r, m, raw), func(f *Facts) error {
			data, err := f.ReadOperations(t.Context(), writer, lookup)
			if err == nil && !reflect.DeepEqual(r.Receipt, data) {
				t.Fatal("private field leaked to receipt")
			}
			return err
		})
		if kind != "SCHEDULE" {
			m.action, r.Audit.Kind = q.ResourceID, kind
			opSuccess(t, historyRecord(r, m, asJSON(r.Receipt)), read(ops.RuleHistory{Audit: *r.Audit, Status: "LEGACY_UNAVAILABLE"}))
		}
	}
	s, q, _, _ := historyFixture(t, "RATING")
	for _, grant := range []string{"OPS_CONTEXT", "CONFIG_READ", "AUDIT_READ", "ALL_PARTIES", "ALL_ACCOUNTS"} {
		limited := s
		limited.AllAccounts, limited.AllParties = grant != "ALL_ACCOUNTS", grant != "ALL_PARTIES"
		limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(v string) bool { return v == grant })
		opFail(t, nil, opRead(t, limited, q), "FORBIDDEN")
	}
	for _, key := range []string{"actor", "id", "resource"} {
		invalid := q
		switch key {
		case "actor":
			invalid.Actor = ""
		case "id":
			invalid.ID = "bad id"
		case "resource":
			invalid.ResourceID = ""
		}
		opFail(t, nil, opRead(t, s, invalid), "INVALID_CONFIG")
	}
	invalid := q
	invalid.ResourceID = ops.ResourceID(s.Entity, "PAIR_BPS", "client", "user", "BTC/USDT")
	opFail(t, nil, opRead(t, s, invalid), "NOT_FOUND")
	opFail(t, []sqlStep{sqlError("ReadOperation", pgx.ErrNoRows)}, opRead(t, s, q), "NOT_FOUND")
}

func TestRuleHistoryIntegrity(t *testing.T) {
	s, q, r, m := historyFixture(t, "QUOTE_TEMPLATE")
	raw, e := r.encode(s.Entity, m)
	if e != nil {
		t.Fatal(e)
	}
	wrong := q
	wrong.ResourceID = ops.ResourceID(s.Entity, "QUOTE_TEMPLATE", "other", "user", "BTC/USDT")
	opFail(t, historyRecord(r, m, raw), opRead(t, s, wrong), "NOT_FOUND")
	reject := func(data []byte) { t.Helper(); orderRun(t, historyRecord(r, m, data), opRead(t, s, q), ErrInvalid) }
	for _, pair := range [][2]string{
		{`"status":"APPLIED"`, `"status":"FAILED"`},
		{`"actor":"writer"`, `"actor":"other"`},
		{`"version":"9007199254740994"`, `"version":"9007199254740993"`},
		{`"newValue":"new"`, `"newValue":"wrong"`},
		{`"extraBps":"1.25"`, `"extraBps":"25"`},
		{`"through":"0.7"`, `"through":"0.8"`},
		{`"sourceAfter":"7"`, `"sourceAfter":"8"`},
		{`"venue":"",`, `"unexpected":"",`},
		{`"venue":"",`, ""},
		{`"_ruleHistory":`, `"_ruleHistory":null,"junk":`},
		{`"_ruleHistory":`, `"_ruleHistory":false,"junk":`},
		{`"_ruleDigest":`, `"_ruleDigest":null,"junk":`},
	} {
		bad := strings.Replace(string(raw), pair[0], pair[1], 1)
		if bad == string(raw) || !json.Valid([]byte(bad)) {
			t.Fatal("invalid fixture", pair)
		}
		reject([]byte(bad))
	}
	for _, key := range []string{"_ruleHistory", "_ruleDigest"} {
		var fields map[string]json.RawMessage
		if e := json.Unmarshal(raw, &fields); e != nil {
			t.Fatal(e)
		}
		delete(fields, key)
		reject(asJSON(fields))
	}
	invalid := m
	invalid.action = "STAFF_ADMIN"
	orderRun(t, historyRecord(r, invalid, raw), opRead(t, s, q), ErrInvalid)
	invalid = m
	invalid.digest = strings.Repeat("0", 64)
	orderRun(t, historyRecord(r, invalid, raw), opRead(t, s, q), ErrInvalid)
	// Same reviewer and ID do not permit rebinding an archived source.
	r.party = "other"
	reject(raw)
}

func TestRuleHistoryBinding(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		change func(*opResult)
	}{
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history = nil }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.SourceBefore = "06" }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.SourceAfter = "5" }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.BoardAfter = "9007199254740995" }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.Selected.Tiers = nil }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.Selected.Tiers = make([]board.Tier, 5) }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.Current.Value = "other" }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.DetailFingerprint = "bad" }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.history.DetailFingerprint = strings.Repeat("0", 64) }},
		{"QUOTE_TEMPLATE", func(v *opResult) { v.subject, v.history.Subject = "foreign", "foreign" }},
		{"RATING", func(v *opResult) { v.history.Selected.Multiplier = "" }},
		{"RATING", func(v *opResult) { v.history.Pair = "BTC/USDT" }},
		{"SCHEDULE", func(v *opResult) { v.history.SourceBefore = "1" }},
		{"SCHEDULE", func(v *opResult) { v.history.Selected.Schedule = nil }},
		{"SCHEDULE", func(v *opResult) { v.history.Account = "other" }},
		{"SCHEDULE", func(v *opResult) { v.history.Venue = "other" }},
	} {
		s, _, r, m := historyFixture(t, tc.kind)
		tc.change(&r)
		if _, err := r.encode(s.Entity, m); !errors.Is(err, ErrInvalid) {
			t.Fatal("unbound record", tc.kind, r, err)
		}
	}
	s, q, r, m := historyFixture(t, "SCHEDULE")
	s.Actor, s.Role, s.TradingLead = q.Actor, "operator", true
	s.Grants = append(s.Grants, "RULE_MANAGE", q.ResourceID)
	p, err := board.Prepare(s.Entity, board.Change{OperationID: q.ID, ResourceID: q.ResourceID, ExpectedVersion: r.history.BoardBefore, OldValue: r.Audit.OldValue, Value: r.Audit.NewValue, Reason: r.Audit.Reason, DetailFingerprint: r.history.DetailFingerprint})
	if err != nil {
		t.Fatal(err)
	}
	command := preparedCommand{protectedIntent: p, apply: func(context.Context) (opResult, error) { return r, nil }}
	for i := int64(10); i < 1700; i += 2 {
		r.history.Selected.Sessions = append(r.history.Selected.Sessions, board.Window{Start: boardTime(i), End: boardTime(i + 1)})
	}
	if _, err = r.encode(s.Entity, m); err == nil {
		t.Fatal("accepted over budget")
	}
	var refused *ops.Failure
	if !errors.As(err, &refused) || refused.OperationID != q.ID || refused.Code != "REPORT_TOO_LARGE" {
		t.Fatal("missing exact rollback pointer", err)
	}
	opFail(t, []sqlStep{opClaim()}, opWrite(t, s, command), "REPORT_TOO_LARGE")
	r.history = nil
	orderRun(t, []sqlStep{opClaim()}, opWrite(t, s, command), ErrInvalid)
}

func TestRuleHistoryAuditBudget(t *testing.T) {
	s := staffAdmin()
	q := ops.Query{Resource: "audit-log", Limit: 100, Scope: "configuration"}
	records := make([]auditEvent, 100)
	for i := range records {
		records[i] = auditEvent{Mark: "100:1", Address: "127.0.0.1", Section: "prices", Kind: "RULE_MANAGE", RowID: "C" + opNumber(int64(i+1)), Result: "SUCCESS", Stamp: orderUS - int64(i), Reason: strings.Repeat("<", 120)}
	}
	steps := func() []sqlStep {
		return []sqlStep{rowOf("OpsContext", orderUS, int64(1), "UTC"), rowOf("OpsAuditEvents", asJSON(records))}
	}
	orderRun(t, steps(), func(f *Facts) error {
		data, e := f.ReadOperations(t.Context(), s, q)
		if e != nil {
			return e
		}
		page := data.(ops.AuditLog)
		if len(page.Items) < 1 || len(page.Items) >= len(records) || len(asJSON(page)) > 64<<10 {
			t.Fatal("no byte cut")
		}
		q.Cursor = page.NextCursor
		c, _, err := pageFor(s, q)
		last := records[len(page.Items)-1]
		if err != nil || c.Last != last.RowID || c.At != last.Stamp || c.Cut != orderUS || c.Mark != "100:1" {
			t.Fatal("cursor lost row", c, err)
		}
		return nil
	}, nil)
	opSuccess(t, steps(), opRead(t, s, q))
	original := records
	records = []auditEvent{}
	opFail(t, steps(), opRead(t, s, q), "VERSION_CONFLICT")
	records = original
	records[0].Mark = "101:2"
	opFail(t, steps(), opRead(t, s, q), "VERSION_CONFLICT")
	q.Cursor = ""
	records[0].Reason = strings.Repeat("<", 20000)
	opFail(t, steps(), opRead(t, s, q), "REPORT_TOO_LARGE")
}

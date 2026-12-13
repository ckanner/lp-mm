package postgres

import (
	"encoding/json"
	"math"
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

func TestPolicyReviewScope(t *testing.T) {
	b, s := frameFixture(t)
	o := &b.Resources[3]
	o.Raw = ""
	id := o.ResourceID
	b.Profile.Choices[id] = []string{"next", "withdrawn"}
	q := ops.Query{Resource: "rules", ID: id}
	limited := s
	limited.AllParties = false
	limited.Parties = []string{"client"}
	opFail(t, nil, opRead(t, limited, q), "FORBIDDEN")
	read := func() board.Rule {
		t.Helper()
		rows, e := b.rows(s, q)
		if e != nil {
			t.Fatal(e)
		}
		return rows.([]board.Rule)[0]
	}
	v := read()
	if !v.Editable || v.Detail == nil || v.Detail.Current.Value != "" || v.Detail.Current.Tiers[0].Through != "1" ||
		!slices.Equal(v.Options, []string{"next"}) || len(v.Detail.Options) != 1 || v.Detail.Options[0].Tiers[0].Through != "2" ||
		len(v.Detail.Fingerprint) != 64 || read().Detail.Fingerprint != v.Detail.Fingerprint {
		t.Fatal(v)
	}
	data, _ := json.Marshal(v)
	for _, hidden := range []string{"bad", "withdrawn", "ClientAccount", "Routes", "Inventory", "CustomerBPS", "Capacity", "Valuation", "TTL"} {
		if strings.Contains(string(data), `"`+hidden+`"`) {
			t.Fatal("unexpected private data", hidden)
		}
	}
	// A changed definition, revision, resource or legal entity invalidates confirmation.
	original := v.Detail.Fingerprint
	o.Choices = asJSON(map[string][]orders.Tier{"next": {{Through: "2", ExtraBPS: "0.25"}}})
	if read().Detail.Fingerprint == original {
		t.Fatal("extra bps not bound")
	}
	original = read().Detail.Fingerprint
	o.Version++
	if read().Detail.Fingerprint == original {
		t.Fatal("source revision not bound")
	}
	o.Version--
	b.Profile.Revision++
	if read().Detail.Fingerprint == original {
		t.Fatal("board revision not bound")
	}
	b.Profile.Revision--
	b.Entity = "other"
	if read().Detail.Fingerprint == original {
		t.Fatal("entity not bound")
	}
	b.Entity = s.Entity
	q.ID = "QUOTE_TEMPLATE-other"
	o.ResourceID = q.ID
	b.Profile.Choices[q.ID] = b.Profile.Choices[id]
	if read().Detail.Fingerprint == original {
		t.Fatal("resource not bound")
	}
	o.Choices = asJSON(map[string][]orders.Tier{})
	if r := read(); r.Editable || len(r.Options) != 0 || len(r.Detail.Options) != 0 || r.Detail.Options == nil {
		t.Fatal("withdrawn template shown")
	}
	for _, n := range []int{0, 5} {
		o.Choices = asJSON(map[string][]orders.Tier{"next": make([]orders.Tier, n)})
		opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, q), "INVALID_CONFIG")
	}
	o.Policy = asJSON("bad")
	opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, q), "INVALID_CONFIG")
}

func TestPolicyReviewSchedule(t *testing.T) {
	b, s := frameFixture(t)
	source := &b.Profile.Sources[0]
	id := lookupRule(t, b, s, "SCHEDULE").ResourceID
	b.Profile.Choices[id] = []string{"unknown", source.Schedule, "night"}
	night := market.Policy{Enabled: true, TTL: time.Second, MaxLevels: 3, Hours: catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 1234567}}}, Pauses: []catalog.Window{{Start: 2, End: 3}}}
	source.Schedules["night"] = night
	source.Enabled = "false"
	q := ops.Query{Resource: "rules", ID: id}
	rows, e := b.rows(s, q)
	if e != nil {
		t.Fatal(e)
	}
	v := rows.([]board.Rule)[0]
	x := v.Detail.Options[0]
	if !v.Editable || !v.Detail.Current.Always || !slices.Equal(v.Options, []string{"night"}) || x.Always || x.Zone != "UTC" || x.MaxLevels != 3 ||
		x.Sessions[0].Start != "1970-01-01T00:00:00.000001Z" || x.Sessions[0].End != "1970-01-01T00:00:01.234567Z" ||
		x.Pauses[0].End != "1970-01-01T00:00:00.000003Z" {
		t.Fatal(v.Detail)
	}
	c := boardChange(t, b, s, "SCHEDULE", "night")
	c.DetailFingerprint = ""
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "VERSION_CONFLICT")
	c.DetailFingerprint = v.Detail.Fingerprint
	source.Revision++
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "VERSION_CONFLICT")
	source.Revision--
	opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(2))), prepareBoard(t, s, c))
	unrelated := boardChange(t, b, s, "SHORT_BAND", "0.2")
	unrelated.DetailFingerprint = c.DetailFingerprint
	opFail(t, frameSteps(b), prepareBoard(t, s, unrelated), "INVALID_CONFIG")
	orphan := boardField{Rule: v}
	if orphan.describe(b.Entity) == nil {
		t.Fatal("no source")
	}
	bad := func(w []catalog.Window, want string) {
		t.Helper()
		night.Pauses = w
		source.Schedules["night"] = night
		opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, q), want)
	}
	bad([]catalog.Window{{Start: 5, End: 3}}, "INVALID_CONFIG")
	bad([]catalog.Window{{Start: 5, End: math.MaxInt64}}, "INVALID_CONFIG")
	spans := make([]catalog.Window, 900)
	for i := range spans {
		spans[i] = catalog.Window{Start: int64(2*i) + 1, End: int64(2*i) + 2}
	}
	bad(spans[:800], "REPORT_TOO_LARGE")
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "REPORT_TOO_LARGE")
	bad(spans, "REPORT_TOO_LARGE")
	opSuccess(t, []sqlStep{frameStep(b)}, opRead(t, s, ops.Query{Resource: "rules"}))
}

func TestPolicyRatingReview(t *testing.T) {
	b, s := frameFixture(t)
	item := opResource{Kind: "RATING", Section: "parties", Party: "client", Version: 7, ResourceID: "resource", Managed: true, Raw: "A", Policy: asJSON(policySample()), Choices: asJSON(map[string]string{"A": "4", "B": "1.5", "C": "6"})}
	b.Profile.Choices[item.ResourceID] = []string{"B", "unknown"}
	b.Resources = append(b.Resources, boardOriginal{opResource: item})
	query := ops.Query{Resource: "rules", ID: item.ResourceID}
	rows, e := b.rows(s, query)
	if e != nil {
		t.Fatal(e)
	}
	v := rows.([]board.Rule)[0]
	if !v.Editable || !slices.Equal(v.Options, []string{"B"}) || v.Detail.Current.Multiplier != "4" || v.Detail.Options[0].Multiplier != "1.5" {
		t.Fatal(v)
	}
	steps := []sqlStep{rowOf("ListResources", orderUS, asJSON([]opResource{item}))}
	opSuccess(t, steps, func(f *Facts) error {
		page, err := f.opCatalogue(t.Context(), s, ops.Query{Resource: "catalogue", Section: "parties"}, opCursor{}, 1)
		if err == nil && (page.Items[0].Editable || page.Items[0].Reason != "READ_ONLY" || page.Items[0].Options == nil || len(page.Items[0].Options) != 0) {
			t.Fatal("legacy rating entry editable or returning unfiltered options")
		}
		return err
	})
	change := ops.Change{OperationID: "legacy", ResourceID: item.ResourceID, Value: "B", ExpectedVersion: "7", Reason: "legacy"}
	opFail(t, frameSteps(b), func(f *Facts) error { _, err := f.ApplyLegacyPolicy(t.Context(), s, change); return err }, "FORBIDDEN")
	c := boardChange(t, b, s, "RATING", "B")
	stored := &b.Resources[len(b.Resources)-1]
	stored.Choices = asJSON(map[string]string{"A": "4", "B": "2.5"})
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "VERSION_CONFLICT")
	stored.Choices = asJSON(map[string]string{"A": "4", "B": "0"})
	opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, query), "INVALID_CONFIG")
	stored.Raw = "another"
	opFail(t, []sqlStep{frameStep(b)}, opRead(t, s, query), "INVALID_CONFIG")
}

func TestBoardStampDetailLimit(t *testing.T) {
	b, s := frameFixture(t)
	source := &b.Profile.Sources[0]
	id := lookupRule(t, b, s, "SCHEDULE").ResourceID
	b.Profile.Choices[id] = []string{source.Schedule}
	item := lookupRule(t, b, s, "SCHEDULE")
	if item.Editable || item.Options == nil || len(item.Options) != 0 {
		t.Fatal("the only active calendar is not a writable choice")
	}
	f := boardField{Rule: item, original: boardOriginal{calendar: source}}
	if err := f.describe(b.Entity); err != nil {
		t.Fatal(err)
	}
	if f.Detail.Current.Value != source.Schedule || f.Detail.Options == nil || len(f.Detail.Options) != 0 {
		t.Fatal("missing complete current schedule")
	}
	worst := f.Rule
	worst.Actor, worst.UpdatedAt = strings.Repeat("u", 64), boardTime(1)
	worst.Version, worst.Editable = "9223372036854775807", false
	row, _ := json.Marshal(worst)
	f.Name += strings.Repeat("b", boardByteLimit-len(row)-1)
	f.Editable = true
	if err := f.describe(b.Entity); err != nil {
		t.Fatal("exact budget rejected", err)
	}
	f.Name += "b"
	if err := f.describe(b.Entity); err == nil {
		t.Fatal("unattributed write accepted oversized stamped rule")
	}
}

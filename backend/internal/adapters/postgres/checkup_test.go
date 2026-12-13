package postgres

import (
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestReadCheckup(t *testing.T) {
	s := registryOperator()
	s.Grants = append(s.Grants, "OPS_CONTEXT", "CHECKS_READ")
	q := ops.Query{Resource: "checkup", Limit: 1}
	var result checkup.Report
	read := func(s ops.Operator, q ops.Query) transactionCase {
		return func(f *Facts) error { var e error; result, e = f.ReadCheckup(t.Context(), s, q); return e }
	}
	for _, grant := range []string{"OPS_CONTEXT", "CHECKS_READ", "CONFIG_READ", "REGISTRY_READ", "BENEFICIARY_READ"} {
		limited := s
		limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == grant })
		opFail(t, nil, read(limited, q), "FORBIDDEN")
	}
	limited := s
	limited.AllAccounts = false
	opFail(t, nil, read(limited, q), "FORBIDDEN")
	for _, bad := range []ops.Query{{}, {Resource: "checkup", ID: "other"}, {Resource: "checkup", Section: "ALL"}, {Resource: "checkup", Limit: 201}} {
		opFail(t, nil, read(s, bad), "INVALID_CONFIG")
	}
	row := func(x checkup.Snapshot) []sqlStep { return []sqlStep{rowOf("InspectSettings", orderUS, asJSON(x))} }
	snap := checkup.Snapshot{Entity: "desk"}
	steps := row(snap)
	// Empty settings must still surface missing anchor, missing product and
	// missing depeg threshold on three independently traversable pages.
	opSuccess(t, steps, read(s, q))
	for _, bad := range []checkup.Snapshot{{Entity: "other"}, {Entity: "desk", Profile: checkup.Profile{Venues: []checkup.Venue{{}}}}} {
		orderRun(t, row(bad), read(s, q), ErrInvalid)
	}
	orderRun(t, steps, read(s, q), nil)
	if result.Complete || result.Red != 2 || result.Yellow != 1 || len(result.Items) != 1 || result.NextCursor == "" {
		t.Fatal(result)
	}
	first := result.Items[0].ID
	q.Cursor = result.NextCursor
	cursor, _, e := pageFor(s, q)
	if e != nil {
		t.Fatal(e)
	}
	cursor.At = 1000
	bad := q
	bad.Cursor = cursor.encode()
	opFail(t, steps, read(s, bad), "INVALID_CONFIG")
	changed := snap
	changed.SettingsRevision = "another"
	opFail(t, row(changed), read(s, q), "VERSION_CONFLICT")
	orderRun(t, steps, read(s, q), nil)
	if result.NextCursor == "" || result.Items[0].ID == first {
		t.Fatal("cursor did not advance")
	}
	q.Cursor = result.NextCursor
	orderRun(t, steps, read(s, q), nil)
	if result.NextCursor != "" || result.Items[0].Severity != "YELLOW" {
		t.Fatal("unexpected final page")
	}
	q.Cursor, q.Section = "", "YELLOW"
	orderRun(t, steps, read(s, q), nil)
	if result.Complete || result.Red != 2 || len(result.Items) != 1 || result.Items[0].Severity != "YELLOW" {
		t.Fatal("filter masked overall readiness")
	}
}

func TestCheckupTimeSensitivePagination(t *testing.T) {
	s := registryOperator()
	s.Role = "ops-reader"
	s.Grants = append(s.Grants, "OPS_CONTEXT", "CHECKS_READ")
	profile := checkup.Profile{Routes: []checkup.Source{{Venue: "spot", Instrument: "BTC/USDT", Enabled: true, Available: true, SpecAt: sampleTime.Format("2006-01-02T15:04:05Z")}}}
	snap := asJSON(checkup.Snapshot{Entity: s.Entity, Profile: profile})
	timestamp := orderUS + 86400_000_000
	q := ops.Query{Resource: "checkup", Limit: 1}
	orderRun(t, []sqlStep{rowOf("InspectSettings", timestamp, snap)}, func(f *Facts) error {
		result, e := f.ReadCheckup(t.Context(), s, q)
		q.Cursor = result.NextCursor
		return e
	}, nil)
	if q.Cursor == "" {
		t.Fatal("no cursor")
	}
	opFail(t, []sqlStep{rowOf("InspectSettings", timestamp+1, snap)}, func(f *Facts) error {
		_, e := f.ReadCheckup(t.Context(), s, q)
		return e
	}, "VERSION_CONFLICT")
}

func TestReadCheckupPreview(t *testing.T) {
	s := registryOperator()
	s.Grants = append(s.Grants, "OPS_CONTEXT", "CHECKS_READ")
	q := ops.Query{Resource: "checkup", Limit: 1, Currency: "EUR"}
	var report checkup.Report
	read := func(f *Facts) error {
		var err error
		report, err = f.ReadCheckup(t.Context(), s, q)
		return err
	}
	for _, invalid := range []string{"eur", "EUR ", "USDT", "CNY"} {
		q.Currency = invalid
		opFail(t, nil, read, "INVALID_CONFIG")
	}
	q.Currency = "EUR"
	s.AllParties = false
	opFail(t, nil, read, "FORBIDDEN")
	s.AllParties = true
	snap := checkup.Snapshot{Entity: s.Entity, Fiats: []checkup.Fiat{{Currency: "EUR", Revision: 1}, {Currency: "JPY", Revision: 2}}}
	steps := func() []sqlStep { return []sqlStep{rowOf("InspectSettings", orderUS, asJSON(snap))} }
	orderRun(t, steps(), read, nil)
	if report.SimulatedCurrency != "EUR" || report.NextCursor == "" || report.Complete {
		t.Fatal("missing preview", report)
	}
	q.Cursor = report.NextCursor
	snap.Fiats[0].Enabled = true
	opFail(t, steps(), read, "VERSION_CONFLICT")
	q.Cursor = ""
	opFail(t, steps(), read, "INVALID_CONFIG")
}

package postgres

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/monitor"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type monitorTx struct{ *scriptTx }

func (tx *monitorTx) BeginTx(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx.begin++
	if opts.IsoLevel != pgx.RepeatableRead || opts.AccessMode != pgx.ReadOnly {
		tx.t.Fatal("live authorization, financial facts and control state must share a read-only snapshot")
	}
	return tx, tx.beginErr
}
func (tx *monitorTx) Rollback(context.Context) error {
	tx.rollback++
	return nil
}

func TestReadMonitor(t *testing.T) {
	p := identity.Profile{Organization: "issuer", Principal: "observer", Role: identity.OpsReader, Grants: []string{
		"OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "OPS_CONTEXT", "AUDIT_READ", "STAFF_READ", "CASH_READ", "SETTLEMENT_READ", "RISK_READ",
	}}
	who := ops.Scope(identity.Session{Profile: p, Revision: 7})
	check := func(actor ops.Operator, since int64, steps []sqlStep, commitErr, want error) monitor.Frame {
		t.Helper()
		tx := &monitorTx{&scriptTx{fakeTx: &fakeTx{t: t, commitErr: commitErr}, script: steps}}
		for _, step := range steps {
			tx.steps = append(tx.steps, step.step)
		}
		data, err := New(tx).ReadMonitor(t.Context(), actor, since)
		if !reflect.DeepEqual(err, want) || len(tx.script) != 0 || (tx.begin == 1) != (len(steps) > 0) || (tx.commit == 1) != (want == nil || commitErr != nil) {
			t.Fatalf("monitor: want %v, got %v, %d unread queries, %d commits", want, err, len(tx.script), tx.commit)
		}
		if err != nil && !reflect.DeepEqual(data, monitor.Frame{}) {
			t.Fatal("partial frame escaped")
		}
		return data
	}
	for i := range who.Grants {
		less := who
		less.Grants = slices.Delete(slices.Clone(who.Grants), i, i+1)
		check(less, 0, nil, nil, opForbidden())
		impaired := p
		impaired.Grants = less.Grants
		check(who, 0, []sqlStep{rowOf("MonitorAccess", asJSON(impaired), orderUS)}, nil, opForbidden())
	}
	for _, role := range []string{"customer", "platform-reader", "dealer"} {
		less := who
		less.Role = role
		check(less, 0, nil, nil, opForbidden())
	}
	notWide := who
	notWide.AllAccounts = false
	check(notWide, 0, nil, nil, opForbidden())
	check(who, 0, []sqlStep{sqlError("MonitorAccess", pgx.ErrNoRows)}, nil, opForbidden())
	check(who, 0, []sqlStep{rowOf("MonitorAccess", []byte("null"), orderUS)}, nil, opForbidden())
	wrongRole := who
	wrongRole.Role = "operator"
	access := rowOf("MonitorAccess", asJSON(p), orderUS)
	check(wrongRole, 0, []sqlStep{access}, nil, opForbidden())
	for _, since := range []int64{-1, orderUS + 1} {
		check(who, since, []sqlStep{access}, nil, ErrInvalid)
	}
	check(who, 0, []sqlStep{rowOf("MonitorAccess", asJSON(p), int64(0))}, nil, ErrInvalid)
	empty := []byte("[]")
	source := rowOf("MonitorFacts", empty, empty, empty, []byte("[1]"), []byte(`[{"id":1,"at_us":123}]`), int64(2))
	risk := rowOf("RiskFrame", orderUS, orderUS+1, true, []byte("{}"), empty, empty, empty)
	full := []sqlStep{access, source, risk}
	for i, step := range full {
		check(who, 0, append(slices.Clone(full[:i]), sqlError(step.name, io.EOF)), nil, io.EOF)
	}
	check(who, 0, full, io.EOF, io.EOF)
	warn := rowOf("RiskFrame", orderUS, orderUS+1, true, []byte(`{"USDLimits":[{}]}`), empty, empty, empty)
	check(who, 0, []sqlStep{access, source, warn}, nil, ErrInvalid)
	frame := check(who, 123, full, nil, nil)
	if len(frame.Active) != 2 || frame.Active[1].Code != "HALTED" || frame.AtUS != orderUS || len(frame.Locks) != 1 || frame.Locks[0].AtUS != 123 ||
		frame.Active[0].Reference != frame.Locks[0].Reference || frame.Active[0].Code != "LOGIN_LOCK" || frame.Active[0].AtUS != orderUS {
		t.Fatal("lock occurrence changed", frame)
	}
}

func TestMonitorAmounts(t *testing.T) {
	deposit := capacity.Policy{Mode: capacity.Deposit, Currency: "USD", Absolute: "50", Near: "40", Rating: "A", Multiplier: "2",
		Conversions: map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}, FromUS: 1, UntilUS: orderUS + 1}
	credit := capacity.Policy{Mode: capacity.Credit, Currency: "USD", CreditLine: "45", Absolute: "50", Near: "40", FromUS: 1, UntilUS: orderUS + 1}
	frozen := credit
	frozen.Frozen = true
	rows := db.MonitorFactsRow{
		Parties: asJSON([]monitorParty{
			{"credit", "40", credit}, {"eligible", "34", deposit}, {"deficit", "34.01", deposit},
			{"empty", "0", deposit}, {"frozen", "39.99", frozen}, {"missing", "2", deposit},
		}),
		Lots: asJSON([]monitorLot{
			{"eligible", capacity.Lot{Reference: "2", Currency: "USD", Principal: "20", Paid: "2", Frozen: "1", Verified: true}},
			{"deficit", capacity.Lot{Reference: "3", Currency: "USD", Principal: "20", Paid: "2", Frozen: "1", Verified: true}},
		}),
		Overdue: asJSON([]monitorDue{{2, true, false}, {4, false, true}, {9, true, true}}),
		Locked:  []byte("[5,7]"), History: []byte("[]"), Control: 6,
	}
	risk := ops.Risk{Halted: true, Alerts: []ops.Alert{{ID: "FX-1"}, {ID: "USD-SHORT"}}}
	frame := monitor.Frame{Entity: "opaque", AtUS: orderUS}
	if err := projectMonitor(&frame, rows, risk); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"NEAR_LIMIT", "credit"}, {"NEAR_LIMIT", "eligible"}, {"DOWNGRADE_GAP", "deficit"}, {"DOWNGRADE_GAP", "missing"},
		{"LATE_RECEIVE", "2"}, {"LATE_DELIVER", "4"}, {"LATE_RECEIVE", "9"}, {"LATE_DELIVER", "9"},
		{"LOGIN_LOCK", "5"}, {"LOGIN_LOCK", "7"}, {"HALTED", "6"}, {"USD_LIMIT", "USD-SHORT"}}
	if len(frame.Active) != len(want) {
		t.Fatal("wrong capacity or side", frame)
	}
	seen := map[string]bool{}
	for i, f := range frame.Active {
		code, source := want[i][0], want[i][1]
		if f.Code != code || f.AtUS != orderUS || f.Reference != monitorKey(frame.Entity, code, source) ||
			f.Reference == monitorKey("neighbor", code, source) || seen[f.Reference] {
			t.Fatal("wrong source or ambiguous key", f)
		}
		seen[f.Reference] = true
	}
}

func TestMonitorIncomplete(t *testing.T) {
	empty := []byte("[]")
	normal := db.MonitorFactsRow{Parties: empty, Lots: empty, Overdue: empty, Locked: empty, History: empty}
	validate := func(source db.MonitorFactsRow, alerts ...ops.Alert) error {
		return projectMonitor(&monitor.Frame{AtUS: orderUS}, source, ops.Risk{Alerts: alerts})
	}
	if err := validate(normal); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"USD-NET", "USD-RULES"} {
		if validate(normal, ops.Alert{ID: id}) != ErrInvalid {
			t.Fatal("missing USD input treated as recovery")
		}
	}
	for _, change := range []func(*db.MonitorFactsRow){
		func(s *db.MonitorFactsRow) { s.Parties = []byte(`[{"party":"firm","used":"1"}]`) },
		func(s *db.MonitorFactsRow) { s.Lots = []byte("null") },
		func(s *db.MonitorFactsRow) { s.Overdue = []byte("[{}]") },
		func(s *db.MonitorFactsRow) { s.Locked = []byte("[null]") },
		func(s *db.MonitorFactsRow) { s.History = []byte("[{}]") },
		func(s *db.MonitorFactsRow) { s.History = []byte("broken") },
		func(s *db.MonitorFactsRow) { s.History = asJSON([]monitorEvent{{17, orderUS + 1}}) },
	} {
		broken := normal
		change(&broken)
		if !errors.Is(validate(broken), ErrInvalid) {
			t.Fatal("missing data accepted")
		}
	}
	var ids []int64
	for i := 1; i <= 501; i++ {
		ids = append(ids, int64(i))
	}
	normal.Locked = asJSON(ids[:500])
	if validate(normal) != nil {
		t.Fatal("refused a complete frame")
	}
	normal.Locked = asJSON(ids)
	if validate(normal) != ErrInvalid {
		t.Fatal("truncated frame treated as recovery")
	}
}

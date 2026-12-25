package postgres

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func staffAdmin() ops.Operator {
	s := opAdmin()
	s.Grants = append(s.Grants, "STAFF_READ", "STAFF_ADMIN", "AUDIT_READ", "HEALTH_READ", "OPS_CONTEXT")
	s.Entity = authReq.Organization
	return s
}

func TestOpsStaffAdmin(t *testing.T) {
	s := staffAdmin()
	r := authReq
	r.Surface = id.Operations
	p := id.Profile{Organization: s.Entity, Principal: "reader", Role: id.Operator, Grants: []string{"CASH_REGISTER"}}
	c := ops.StaffChange{OperationID: "new", Principal: p.Principal, ExpectedVersion: "1", Role: "ops-reader", Enabled: true, Unlock: true, Reason: "checked"}
	invoke := func(f *Facts) error { _, e := f.operations(t.Context(), r, s, ops.Request{Command: c}); return e }
	lock := rowOf("LockOpsStaff", asJSON(p), int64(1), false, true)
	start := []sqlStep{opClaim(), lock}
	steps := append(start, rowOf("ChangeIdentity", int64(2)), countOf("DropPrincipalSessions", 1), countOf("SaveIdentityHistory", 1), auditSQL, opSave())
	opSuccess(t, steps, invoke)
	opFail(t, nil, opWrite(t, s, c), "FORBIDDEN")
	c.ExpectedVersion = "2"
	opFail(t, start, invoke, "VERSION_CONFLICT")
	c.ExpectedVersion = "1"
	c.Role = "dealer"
	opFail(t, start, invoke, "FORBIDDEN")
	c.Role = "customer"
	opFail(t, start[:1], invoke, "INVALID_CONFIG")
	c.Role = "operator"
	opFail(t, []sqlStep{opClaim(), rowOf("LockOpsStaff", asJSON(p), int64(1), true, false)}, invoke, "INVALID_CONFIG")
	c.Principal = s.Actor
	opFail(t, start[:1], invoke, "FORBIDDEN")
	prior := []sqlStep{rowOf("ReadOperation", "STAFF_ADMIN", "ok", int64(1), "", "", "", true, asJSON(ops.Receipt{OperationID: "new", Audit: &ops.Audit{}}), false)}
	q := ops.Query{Resource: "operations", ID: "new"}
	opSuccess(t, prior, opRead(t, s, q))
	s.AllAccounts = false
	opFail(t, prior, opRead(t, s, q), "FORBIDDEN")
}

// What is not shown and what is gone are two numbers for two different troubles.
func TestOpsKycTroubles(t *testing.T) {
	context := rowOf("OpsContext", orderUS, int64(1), "Asia/Hong_Kong")
	at := stamp(time.UnixMicro(orderUS))
	orderRun(t, []sqlStep{context, rowOf("OpsKycHealth", "ONLINE", "", at, at, int64(2), int64(3))}, func(f *Facts) error {
		got, err := f.ReadOperations(t.Context(), staffAdmin(), ops.Query{Resource: "health"})
		if said := fmt.Sprint(got); !strings.Contains(said, "不显示 2 份") || !strings.Contains(said, "查无 3 份") {
			t.Error(said)
		}
		return err
	}, nil)
}

func TestOpsSystemReads(t *testing.T) {
	s := staffAdmin()
	context := rowOf("OpsContext", orderUS, int64(1), "Asia/Hong_Kong")
	for _, resource := range []string{"context", "health", "staff", "audit-log"} {
		q := ops.Query{Resource: resource}
		opFail(t, nil, opRead(t, opAdmin(), q), "FORBIDDEN")
		if resource == "context" {
			opSuccess(t, []sqlStep{context}, opRead(t, s, q))
		}
	}
	for _, look := range []sqlStep{sqlError("OpsKycHealth", pgx.ErrNoRows), rowOf("OpsKycHealth", "UNKNOWN", "NOT_CONFIGURED", stamp(time.UnixMicro(orderUS)), pgtype.Timestamptz{}, int64(0), int64(0))} {
		opSuccess(t, []sqlStep{context, look}, opRead(t, s, ops.Query{Resource: "health"}))
	}
	orderRun(t, []sqlStep{context, sqlError("OpsKycHealth", io.EOF)}, opRead(t, s, ops.Query{Resource: "health"}), io.EOF)
	q := ops.Query{Resource: "context"}
	orderRun(t, []sqlStep{rowOf("OpsContext", orderUS, int64(1), "Local")}, opRead(t, s, q), ErrInvalid)
	c, _, _ := pageFor(s, q)
	c.Last = "bad"
	q.Cursor = c.encode()
	opFail(t, []sqlStep{context}, opRead(t, s, q), "INVALID_CONFIG")
	p := id.Profile{Principal: "admin", Role: id.Operator, Organization: s.Entity}
	staff := staffInfo{Revision: 1, Stamp: orderUS, Principal: p.Principal, Profile: asJSON(p)}
	list := ops.Query{Resource: "staff", Limit: 1}
	opSuccess(t, []sqlStep{context, rowOf("OpsStaff", asJSON([]staffInfo{staff, staff}))}, opRead(t, s, list))
	for _, bad := range [][]byte{asJSON([]staffInfo{{}}), []byte("null")} {
		orderRun(t, []sqlStep{context, rowOf("OpsStaff", bad)}, opRead(t, s, list), ErrInvalid)
	}
	log := auditEvent{Mark: "2:3", Address: "127.0.0.1", Section: "access", RowID: "A1", Stamp: orderUS, Kind: "LOGIN", Result: "SUCCESS"}
	query := ops.Query{Resource: "audit-log", Limit: 1, Scope: "operations", From: "2026-01-01T00:00:00.000Z"}
	opSuccess(t, []sqlStep{context, rowOf("OpsAuditEvents", asJSON([]auditEvent{log, log}))}, opRead(t, s, query))
	for _, bad := range [][]byte{asJSON([]auditEvent{{}}), []byte("null")} {
		orderRun(t, []sqlStep{context, rowOf("OpsAuditEvents", bad)}, opRead(t, s, query), ErrInvalid)
	}
	query.From = "2026-01-01"
	opFail(t, []sqlStep{context}, opRead(t, s, query), "INVALID_CONFIG")
	at := time.UnixMicro(orderUS)
	if !new(Store).ObserveSystem("issuer", "broker", ops.Signal{State: "ONLINE", At: at, Until: at.Add(time.Second)}) {
		t.Fatal("missing observation")
	}
	named := new(Store)
	if named.LabelTestnet(); !named.signals.Testnet {
		t.Fatal("testnet not labelled")
	}
}

package postgres

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestOpsSessionBoundary(t *testing.T) {
	r := authReq
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, Grants: []string{"USER_ADMIN"}, Accounts: []id.Account{{ID: "ac", Name: "client"}}}
	in := ops.Request{Query: ops.Query{Resource: "customer-users", ID: "ac", Limit: 1}}
	ticket := authn.Issue()
	call := func(s *Store) error {
		data, e := s.RunOperations(t.Context(), r, authPolicy, ticket, in)
		if e != nil && data != nil {
			t.Fatal("provisional data leaked")
		}
		if e == nil {
			p := data.(ops.CustomerPage)
			if p.AsOf != opStamp(1700000000123456) || p.NextCursor == "" || len(p.Items) != 1 {
				t.Fatal(p)
			}
		}
		return e
	}
	runAccess(t, nil, call, id.ErrDenied, 0)
	r.Surface = id.Operations
	in.Command = ops.Change{}
	runAccess(t, nil, call, id.ErrInvalid, 0)
	in.Command = nil
	a := sessionSQL("LockSession", profile, 320000)
	b := sessionSQL("ReadSession", profile, 320000)
	check := []sqlStep{a, clockSQL, limitSQL, limitSQL, countOf("SlideSession", 1), auditSQL}
	page := rowOf("OpsCustomers", asJSON([]ops.Customer{{Principal: "one"}, {Principal: "two"}}), int64(1700000000123456), int64(1700000000000000))
	runAccess(t, append(check, b, clockSQL, page, clockSQL, auditSQL), call, nil, 2)
	runAccess(t, append(check, b, clockSQL, page, rowOf("IdentityTime", int64(320000)), auditSQL), call, id.ErrLogin, 2)
	s := ops.Scope(id.Session{Profile: profile, Revision: 1})
	invoke := func(f *Facts) error { _, e := f.operations(t.Context(), r, s, in); return e }
	opSuccess(t, []sqlStep{page}, invoke)
	orderRun(t, []sqlStep{rowOf("OpsCustomers", []byte("null"), int64(1700000000123456), int64(0))}, invoke, ErrInvalid)
	in.Query.Limit = 200
	opFail(t, nil, invoke, "INVALID_CONFIG")
	in.Query.ID = "ungranted"
	opFail(t, nil, invoke, "FORBIDDEN")
	in.Query = ops.Query{Resource: "cash-events"}
	opFail(t, nil, invoke, "FORBIDDEN")
	in = ops.Request{Command: ops.Reversal{OperationID: "op", Reason: "r"}}
	opFail(t, nil, invoke, "FORBIDDEN")
}
func TestOpsUserEnrollmentBoundary(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	s := opAdmin()
	s.Entity = r.Organization
	s.Customers = []string{"ac"}
	c := ops.UserChange{Party: "ac", Principal: "alice", OperationID: "op", ExpectedVersion: "1", Enabled: true, Unlock: true, Role: "platform-reader", Reason: "authorized"}
	invoke := func(f *Facts) error {
		_, e := f.operations(t.Context(), r, s, ops.Request{Command: c})
		return e
	}
	lock := rowOf("LockOpsCustomer", asJSON(accessProfile), int64(1), false, true)
	start := []sqlStep{opClaim(), lock}
	steps := append(start, rowOf("ChangeIdentity", int64(2)), countOf("DropPrincipalSessions", 1), countOf("SaveIdentityHistory", 1), auditSQL, opSave())
	opSuccess(t, steps, invoke)
	c.ExpectedVersion = "2"
	opFail(t, start, invoke, "VERSION_CONFLICT")
	c.ExpectedVersion = "1"
	opFail(t, []sqlStep{opClaim(), rowOf("LockOpsCustomer", []byte("{}"), int64(1), true, false)}, invoke, "FORBIDDEN")
	opFail(t, []sqlStep{opClaim(), rowOf("LockOpsCustomer", asJSON(accessProfile), int64(1), true, false)}, invoke, "INVALID_CONFIG")
	c.Role = "dealer"
	opFail(t, start[:1], invoke, "INVALID_CONFIG")
	c.Principal = s.Actor
	opFail(t, start[:1], invoke, "FORBIDDEN")
}

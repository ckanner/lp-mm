package postgres

import (
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
	"testing"
)

func TestBoardConsoleAccess(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, TradingLead: true, Grants: []string{"OPS_CONTEXT", "CONFIG_READ", "HALT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}, Accounts: []id.Account{{ID: "ac", Name: "client"}}}
	cmd := board.Halt{OperationID: "stop", Reason: "emergency"}
	tk := authn.Issue()
	call := func(s *Store) error {
		data, e := s.RunOperations(t.Context(), r, authPolicy, tk, ops.Request{Command: cmd})
		if e == nil {
			a := data.(ops.Receipt).Audit
			if a == nil || a.Kind != "HALT" || a.ResourceID != "HALT" || a.Version != "2" || a.Actor != "admin" || a.NewValue != "HALTED" {
				t.Fatalf("audit %v", a)
			}
		}
		return e
	}
	steps := []sqlStep{sessionSQL("ReadSession", profile, 320000), auditSQL, sessionSQL("ReadSession", profile, 320000), opClaim(),
		countOf("EnsureExecutionLock", 1), rowOf("LockExecution", r.Organization), sqlError("ExecutionCommand", pgx.ErrNoRows), rowOf("AppendExecution", int64(2), orderUS), rowOf("PriorBoardSwitch", true), opSave(), activeSQL}
	runAccess(t, steps, call, nil, 2)
	b, s := frameFixture(t)
	write := func(c ops.Command) transactionCase {
		return func(f *Facts) error { _, e := f.writeBoard(t.Context(), s, c); return e }
	}
	opFail(t, nil, write(board.Halt{}), "INVALID_CONFIG")
	// A silent market does not hold back a lower dollar limit. The receipt says
	// what that does to the band.
	quiet, lead := frameFixture(t)
	quiet.RouteBooks = nil
	lower := boardChange(t, quiet, lead, "LONG_USD", "50")
	steps = append(append([]sqlStep{opClaim()}, frameSteps(quiet)...), rowOf("SaveBoardPolicy", int64(2)), opSave())
	opSuccess(t, steps, func(f *Facts) error {
		r, e := f.writeBoard(t.Context(), lead, lower)
		if e == nil && (r.Notice != board.BandTightened || r.Audit.NewValue != "50") {
			t.Error("missing notice", r)
		}
		return e
	})
	s.TradingLead = false
	opFail(t, []sqlStep{opClaim()}, write(cmd), "FORBIDDEN")
	opSuccess(t, []sqlStep{frameStep(b)}, opRead(t, s, ops.Query{Resource: "rules"}))
	opFail(t, nil, opRead(t, s, ops.Query{Resource: "checkup"}), "FORBIDDEN")
}

func TestBoardReceiptRevocation(t *testing.T) {
	_, s := frameFixture(t)
	step := func(action, resource string, revision int64) []sqlStep {
		return []sqlStep{rowOf("ReadOperation", action, "abc", revision, "", "", "", true, asJSON(ops.Receipt{OperationID: "cmd", Audit: &ops.Audit{Actor: s.Actor, ResourceID: resource}}), false)}
	}
	read := opRead(t, s, ops.Query{Resource: "operations", ID: "cmd"})
	for _, action := range []string{"RULE_MANAGE", "RESUME_RISK"} {
		opFail(t, step(action, "other", s.Revision), read, "FORBIDDEN")
		opSuccess(t, step(action, "resource", s.Revision), read)
	}
	for _, action := range []string{"HALT", "RESUME_SENDING"} {
		opSuccess(t, step(action, "HALT", s.Revision), read)
		opFail(t, step(action, "resource", s.Revision), read, "FORBIDDEN")
	}
	opFail(t, step("HALT", "HALT", s.Revision-1), read, "FORBIDDEN")
	s.TradingLead = false
	opFail(t, step("HALT", "HALT", s.Revision), opRead(t, s, ops.Query{Resource: "operations", ID: "cmd"}), "FORBIDDEN")
}

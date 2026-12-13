package postgres

import (
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
)

func movementAdmin() ops.Operator {
	s := movementActor()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	return s
}

func TestOpsMovementCommands(t *testing.T) {
	s := movementAdmin()
	claim := rowOf("ClaimOperation", int64(12), orderUS, true)
	opFail(t, []sqlStep{claim}, opWrite(t, s, ops.CashEvent{OperationID: "new", Reason: "legacy"}), "MOVEMENT_REQUIRED")
	request := ops.Query{Resource: "movements", Limit: 1}
	opFail(t, nil, opRead(t, movementActor(), request), "FORBIDDEN")
	opSuccess(t, []sqlStep{rowOf("MovementPage", orderUS, int64(0), []byte("[]"))}, opRead(t, s, request))
	pending := ops.Query{Resource: "pending-movements", Limit: 200}
	opFail(t, nil, opRead(t, movementActor(), pending), "FORBIDDEN")
	opSuccess(t, []sqlStep{rowOf("PendingMovementPage", orderUS, strings.Repeat("a", 64), []byte("[]"))}, opRead(t, s, pending))
	var c mv.Command
	command := func(f *Facts) error {
		_, e := f.movementCommand(t.Context(), s, "session", c)
		return e
	}
	opFail(t, nil, command, "INVALID_CONFIG")
	p, steps := paymentSteps(t, "RECEIPT")
	c = p.Request()
	s = movementActor()
	opFail(t, nil, command, "FORBIDDEN")
	s = movementAdmin()
	s.AllAccounts = false
	opFail(t, nil, command, "FORBIDDEN")
	s = movementAdmin()
	opSuccess(t, slices.Concat([]sqlStep{claim}, steps, []sqlStep{opSave()}), command)
	c.Snapshot = ""
	opFail(t, []sqlStep{sqlError("MovementProofs", pgx.ErrNoRows)}, command, "NOT_FOUND")
}

func TestOpsMovementReverseGate(t *testing.T) {
	s := movementAdmin()
	claim := rowOf("ClaimOperation", int64(12), orderUS, true)
	c := ops.Reversal{OperationID: "undo", JournalID: "J-CASH-12", Proof: "c", ExpectedVersion: "1", Reason: "corrected"}
	opFail(t, []sqlStep{claim}, opWrite(t, movementActor(), c), "FORBIDDEN")
	bad := c
	bad.Proof = "12345678"
	opFail(t, []sqlStep{claim}, opWrite(t, s, bad), "INVALID_CONFIG")
	bad = c
	bad.JournalID = "invalid"
	opFail(t, []sqlStep{claim}, opWrite(t, s, bad), "INVALID_CONFIG")
	steps := []sqlStep{claim, rowOf("IsMovementJournal", true), rowOf("LockOriginalMovement", ""), rowOf("OriginalMovement", "TRANSFER", "", false, false, false, "c", "reviewer", "USD"), rowOf("ClaimReversal", int64(13)), countOf("ReverseEntries", 2), countOf("AuditJournal", 1), countOf("SaveMovementReversal", 1), opSave()}
	opSuccess(t, steps, opWrite(t, s, c))
}

func TestOpsMovementReceiptGrants(t *testing.T) {
	s := movementAdmin()
	q := ops.Query{Resource: "operations", ID: "op"}
	replay := func(action string, rev int64, journal string) sqlStep {
		return rowOf("ReadOperation", action, "digest", rev, "client", "", "bank", true, asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{}, Current: mv.Current{JournalID: journal}}), true)
	}
	old := func(action string) sqlStep {
		return rowOf("ReadOperation", action, "old", int64(9), "client", "", "bank", false, asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{}}), true)
	}
	opSuccess(t, []sqlStep{old("CASH_REGISTER")}, opRead(t, s, q))
	opFail(t, []sqlStep{old("CASH_REGISTER")}, opRead(t, movementActor(), q), "FORBIDDEN")
	opFail(t, []sqlStep{old("CASH_REVERSE")}, opRead(t, movementActor(), q), "FORBIDDEN")
	original := replay("CASH_REGISTER", 9, "J-CASH-8")
	check := rowOf("MayReadMovementReceipt", true)
	opSuccess(t, []sqlStep{original, check}, opRead(t, s, q))
	opFail(t, []sqlStep{original, rowOf("MayReadMovementReceipt", false)}, opRead(t, s, q), "FORBIDDEN")
	opFail(t, []sqlStep{replay("CASH_REGISTER", 8, "J-CASH-8")}, opRead(t, s, q), "FORBIDDEN")
	opFail(t, []sqlStep{original}, opRead(t, movementActor(), q), "FORBIDDEN")
	orderRun(t, []sqlStep{replay("CASH_REGISTER", 9, "x")}, opRead(t, s, q), ErrInvalid)
	reverse := replay("CASH_REVERSE", 9, "J-CASH-9")
	opSuccess(t, []sqlStep{reverse}, opRead(t, s, q))
	i := slices.Index(s.Grants, "JOURNAL_READ")
	s.Grants = slices.Delete(s.Grants, i, i+1)
	opFail(t, []sqlStep{reverse}, opRead(t, s, q), "FORBIDDEN")
}

func TestOpsMovementAuthorization(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "CASH_READ", "CASH_REGISTER", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}
	tk := authn.Issue()
	cmd := mv.Command{OperationID: "b", Reason: "preview", Kind: "BROKER_CLOSE", Legs: []mv.Leg{}, Broker: &mv.Broker{ExternalID: "fx", ExternalVersion: "1", Pair: "EUR/USD", Quantity: "1", Price: "1.02", Fee: "0", Currency: "USD", PnL: "-1", Reference: "statement"}}
	call := func(s *Store) error {
		data, e := s.RunOperations(t.Context(), r, authPolicy, tk, ops.Request{Command: cmd})
		if e == nil && (data.(mv.Preview).CanSubmit || data.(mv.Preview).Snapshot != "") {
			t.Fatal("broker preview escaped")
		}
		return e
	}
	a := sessionSQL("LockSession", profile, 320000)
	b := sessionSQL("ReadSession", profile, 320000)
	steps := []sqlStep{a, clockSQL, limitSQL, countOf("SlideSession", 1), auditSQL, b, clockSQL, rowOf("MovementBroker", orderUS), clockSQL, auditSQL}
	runAccess(t, steps, call, nil, 2)
}

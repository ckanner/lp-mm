package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/jackc/pgx/v5"
)

func opAdmin() ops.Operator {
	return ops.Operator{TradingLead: true, Entity: "desk", Actor: "operator", Role: "operator", Revision: 9, AllParties: true, AllAccounts: true, Customers: []string{"client"}, Grants: []string{"CONFIG_READ", "RISK_READ", "CASH_REGISTER", "CASH_REVERSE", "CASH_READ", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE", "EXTERNAL_READ", "EXTERNAL_REVIEW", "RECON_READ", "RECON_FOLLOWUP", "USER_ADMIN", "resource", "DEPOSIT_ALLOCATE"}}
}
func opRead(t *testing.T, s ops.Operator, q ops.Query) transactionCase {
	t.Helper()
	return func(f *Facts) error { _, e := f.ReadOperations(t.Context(), s, q); return e }
}
func opWrite(t *testing.T, s ops.Operator, x ops.Command) transactionCase {
	t.Helper()
	return func(f *Facts) error { _, e := f.WriteOperations(t.Context(), s, x); return e }
}
func opFail(t *testing.T, steps []sqlStep, fn transactionCase, code string) {
	t.Helper()
	want := errors.New("matched " + code)
	orderRun(t, steps, func(f *Facts) error {
		err := fn(f)
		var failure *ops.Failure
		if errors.As(err, &failure) && failure.Code == code {
			return want
		}
		return err
	}, want)
}
func opSuccess(t *testing.T, steps []sqlStep, fn transactionCase) {
	t.Helper()
	orderRun(t, steps, fn, nil)
	orderInterrupt(t, steps, fn)
}
func opClaim() sqlStep { return rowOf("ClaimOperation", int64(12), orderUS, false) }
func opSave() sqlStep  { return countOf("SaveOperation", 1) }

type opUnknown struct{}

func (opUnknown) CommandID() string { return "op" }

type opUser struct {
	Party string
	Extra any
}

func (opUser) CommandID() string              { return "op" }
func (x opUser) UserAction() (string, string) { return x.Party, "updated" }
func TestOpsGuards(t *testing.T) {
	s := opAdmin()
	s.Grants = append(s.Grants, "OPS_CONTEXT", "RULE_MANAGE")
	for _, x := range []ops.Command{opUnknown{}, opUser{}, opUser{Party: "client", Extra: make(chan int)}, ops.Change{}, ops.CashEvent{OperationID: "op", Reason: "line\nbreak"}, ops.Allocation{OperationID: "!", Reason: "ok"}} {
		opFail(t, nil, opWrite(t, s, x), "INVALID_CONFIG")
	}
	for _, id := range []string{"abc", "0", "-1", "01", "9223372036854775807", "x1"} {
		if opID(id, "") != 0 {
			t.Fatal(id)
		}
	}
	q := ops.Query{Resource: "operations", ID: "op"}
	opFail(t, nil, opRead(t, ops.Operator{}, q), "FORBIDDEN")
	opFail(t, nil, opRead(t, s, ops.Query{Limit: 101}), "INVALID_CONFIG")
	opFail(t, nil, opRead(t, s, ops.Query{Cursor: "broken!"}), "INVALID_CONFIG")
	opFail(t, nil, opRead(t, s, ops.Query{Resource: "invalid"}), "NOT_FOUND")
	opFail(t, nil, opRead(t, s, ops.Query{Resource: "catalogue"}), "INVALID_CONFIG")
	r := s
	r.Grants = []string{"CONFIG_READ"}
	opFail(t, nil, opRead(t, r, ops.Query{Resource: "catalogue", Section: "positions"}), "FORBIDDEN")
	r.Grants = nil
	for _, kind := range []string{"catalogue", "reconciliations", "risk", "review", "cash-events", "capacity"} {
		opFail(t, nil, opRead(t, r, ops.Query{Resource: kind}), "FORBIDDEN")
	}
	opFail(t, nil, opWrite(t, r, ops.Change{ResourceID: "resource", OperationID: "op", Reason: "r"}), "FORBIDDEN")
	opFail(t, []sqlStep{sqlError("ReadOperation", pgx.ErrNoRows)}, opRead(t, s, q), "NOT_FOUND")
	row := func(action, digest string, data []byte) sqlStep {
		return rowOf("ReadOperation", action, digest, int64(9), "client", "client", "bank", false, data, false)
	}
	payload := asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{Actor: s.Actor}})
	for _, current := range []any{false, map[string]any{"clientId": "order"}, map[string]any{"preview": nil}} {
		bad := asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{Actor: s.Actor}, Current: current})
		orderRun(t, []sqlStep{row("EXTERNAL_REVIEW", "abc", bad)}, opRead(t, s, q), ErrInvalid)
	}
	for _, current := range []any{map[string]any{"externalId": "H-1"}, map[string]any{"clientId": "order", "preview": nil}} {
		ok := asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{Actor: s.Actor}, Current: current})
		opSuccess(t, []sqlStep{row("EXTERNAL_REVIEW", "abc", ok)}, opRead(t, s, q))
	}
	for _, action := range []string{"USER_ADMIN", "resource", "CASH_REGISTER", "RECON_FOLLOWUP", "EXTERNAL_REVIEW", "SETTLEMENT_ALLOCATE"} {
		step := row(action, "abc", payload)
		if action == "SETTLEMENT_ALLOCATE" {
			step = row(action, "abc", asJSON(ops.Receipt{OperationID: "op", Audit: &ops.Audit{Actor: s.Actor, Kind: action,
				OperationID: "op", Version: "2", ResourceID: "S-1"}, Current: ops.Obligation{ID: "S-1", Party: "client",
				Version: "2", AllocationOnly: true, Sources: []ops.Source{{ID: "one"}}, Allocations: []ops.Assigned{{OperationID: "op", Source: "one"}}}}))
		}
		opSuccess(t, []sqlStep{step}, opRead(t, s, q))
		opFail(t, []sqlStep{step}, opRead(t, r, q), "FORBIDDEN")
	}
	q.Resource = "audit"
	opSuccess(t, []sqlStep{row("resource", "abc", payload)}, opRead(t, s, q))
	orderRun(t, []sqlStep{row("resource", "abc", []byte("{}"))}, opRead(t, s, q), ErrInvalid)
	c := ops.Change{ResourceID: "resource", OperationID: "op", Reason: "r"}
	replay := []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), row("resource", "abc", payload)}
	opFail(t, replay, opWrite(t, s, c), "OPERATION_MISMATCH")
	opFail(t, []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), sqlError("ReadOperation", pgx.ErrNoRows)}, opWrite(t, s, c), "OPERATION_MISMATCH")
	m, _ := opAction(s, c)
	other := s
	other.Actor = "another"
	m2, _ := opAction(other, c)
	if m.digest == m2.digest {
		t.Fatal("operation digest did not bind the actor")
	}
	replay[1] = row("resource", m.digest, payload)
	opSuccess(t, replay, opWrite(t, s, c))
	u := opUser{Party: "client"}
	audit := ops.Audit{Section: "users", Kind: "USER_ADMIN", Version: "1", ResourceID: "user"}
	apply := func(f *Facts) error {
		_, e := f.WriteUserOperation(t.Context(), s, u, func(context.Context) (ops.Audit, error) { return audit, nil })
		return e
	}
	opSuccess(t, []sqlStep{opClaim(), opSave()}, apply)
	audit.Version = ""
	opFail(t, []sqlStep{opClaim()}, apply, "INVALID_CONFIG")
	opFail(t, nil, opWrite(t, s, u), "FORBIDDEN")
}
func TestOpsResources(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "catalogue", Section: "parties", Limit: 1}
	o := opResource{Latest: &ops.Audit{Version: "1"}, ResourceID: "resource", Party: "client", Kind: "CREDIT_LIMIT", Unit: "USD", Version: 1}
	list := []sqlStep{rowOf("ListResources", orderUS, asJSON([]opResource{o, o}))}
	opSuccess(t, list, opRead(t, s, q))
	orderRun(t, []sqlStep{rowOf("ListResources", orderUS, []byte("bad"))}, opRead(t, s, q), ErrInvalid)
	for _, kind := range []string{"POSITION", "DEPOSIT_LIMIT"} {
		if v := (opResource{ResourceID: "resource", Kind: kind}).view(s); v.Editable || v.DisplayName != "desk" {
			t.Fatal(v)
		}
	}
	c := ops.Change{ResourceID: o.ResourceID, OperationID: "op", ExpectedVersion: "1", Value: "20", Reason: "r"}
	write := func(f *Facts) error { return opWrite(t, s, c)(f) }
	budget := policySample()
	budget.Mode, budget.Multiplier, budget.CreditLine, budget.Rating, budget.Conversions = capacity.Credit, "", "100", "", nil
	o.Policy = asJSON(budget)
	lookup := func() []sqlStep { return []sqlStep{opClaim(), rowOf("OperationResource", asJSON(o))} }
	a := budgets()
	opSuccess(t, slices.Concat(lookup(), []sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 1)}, a[:3], a[5:], []sqlStep{countOf("UpdateCeiling", 1), opSave()}), write)
	opFail(t, append(lookup(), countOf("SetBudget", 0)), write, "VERSION_CONFLICT")
	orderRun(t, []sqlStep{opClaim(), rowOf("OperationResource", []byte("{}"))}, write, ErrInvalid)
	c.ExpectedVersion = "9"
	opFail(t, lookup(), write, "VERSION_CONFLICT")
	c.ExpectedVersion = "1"
	c.Value = "-1"
	opFail(t, lookup(), write, "INVALID_CONFIG")
	c.Value = "0"
	opFail(t, lookup(), write, "INVALID_CONFIG")
	o.Kind = "POSITION"
	opFail(t, lookup(), write, "FORBIDDEN")
	o.Kind = "UNKNOWN"
	opFail(t, lookup(), write, "FORBIDDEN")
	m := orderFixture(t)
	for _, x := range []struct {
		kind, value, symbol, query string
		policy                     any
	}{
		{"SINGLE_LIMIT", "10", "", "SetBudget", capacity.Global{Zone: "UTC", Currency: "USD", Day: "80", Single: "1"}},
		{"DAILY_LIMIT", "100", "", "SetBudget", capacity.Global{Zone: "UTC", Currency: "USD", Day: "80", Single: "1"}},
		{"LONG_LIMIT", "3", "BTC", "SetBudget", capacity.Direction{Asset: "BTC", Long: "1", Short: "2", Threshold: "1"}},
		{"SHORT_LIMIT", "3", "BTC", "SetBudget", capacity.Direction{Asset: "BTC", Long: "1", Short: "2", Threshold: "1"}},
		{"QUANTITY_THRESHOLD", "3", "BTC", "SetBudget", capacity.Direction{Asset: "BTC", Long: "1", Short: "2", Threshold: "1"}},
		{"PAIR_BPS", "3", m.source.Pair, "AddTradingPolicy", m.policy},
		{"PAIR_ENABLED", "true", m.source.Pair, "AppendInstrument", m.product},
		{"PAIR_ENABLED", "false", m.source.Pair, "AppendInstrument", m.product},
	} {
		t.Run(x.kind+x.value, func(t *testing.T) {
			o.Kind, o.Symbol, o.Policy, o.Subject = x.kind, x.symbol, asJSON(x.policy), "client"
			o.Party = "client"
			if x.symbol == "" {
				o.Party = ""
			}
			c.Value = x.value
			opSuccess(t, append(policyWrite(lookup(), x.query), opSave()), write)
		})
	}
	c.Value = "invalid"
	opFail(t, lookup(), write, "INVALID_CONFIG")
	for _, kind := range []string{"CREDIT_LIMIT", "SINGLE_LIMIT", "LONG_LIMIT", "PAIR_BPS", "PAIR_ENABLED"} {
		o.Kind = kind
		c.Value = "1"
		if kind == "PAIR_ENABLED" {
			c.Value = "true"
		}
		opFail(t, []sqlStep{opClaim(), rowOf("OperationResource", asJSON(map[string]any{"resource_id": "resource", "kind": kind, "version": 1, "policy": "broken"}))}, write, "INVALID_CONFIG")
	}
}

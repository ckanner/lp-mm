package postgres

import (
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
)

func openingInputs() (ops.Operator, ClientOpening) {
	s := registryOperator()
	s.Grants = append(s.Grants, "OPS_CONTEXT", "RULE_MANAGE", ops.ResourceID("desk", "DEPOSIT_LIMIT", "client", "", ""))
	x := ClientOpening{Entity: s.Entity, Proof: "import-a", Party: "client", Verifier: "independent", Assets: []string{"USD", "BTC"}, Policy: policySample()}
	return s, x
}

func openingRun(t *testing.T, s ops.Operator, x ClientOpening, replay bool) transactionCase {
	t.Helper()
	return func(f *Facts) error {
		r, e := f.OpenClient(t.Context(), s, x)
		if e == nil && r != (ClientAccounts{Settlement: "ledger-a", Unallocated: "ledger-b", Replay: replay}) {
			t.Fatalf("wrong keys or replay %v", r)
		}
		if e != nil && r != (ClientAccounts{}) {
			t.Fatal("exposed provisional accounts")
		}
		return e
	}
}

func TestClientOpening(t *testing.T) {
	s, x := openingInputs()
	write := openingRun(t, s, x, false)
	edit, ready := countOf("EditRegistry", 1), rowOf("RegistryDependencies", true)
	first := []sqlStep{edit, rowOf("ClientOpeningDigest", ""), ready}
	rules := budgets()
	initial := slices.Concat(first, []sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 1)}, rules[:3], rules[5:], []sqlStep{countOf("UpdateCeiling", 1)})
	a := rowOf("RegistryLedger", "ledger-a", true, "0", int64(1), orderUS)
	b := rowOf("RegistryLedger", "ledger-b", true, "0", int64(1), orderUS)
	accounts := []sqlStep{edit, ready, a, b, a, b}
	state := func(us int64, ok bool) sqlStep { return rowOf("ClientOpeningState", us, ok) }
	collateral := rowOf("RegistryLedger", "ledger-c", true, "0", int64(1), orderUS)
	before := slices.Concat(initial, accounts, []sqlStep{collateral})
	all := slices.Concat(before, []sqlStep{state(x.Policy.FromUS, true), countOf("SaveRegistryEvent", 1)})
	runSQL(t, all, write, nil)
	interruptSQL(t, all, write)
	disabled := rowOf("RegistryLedger", "ledger-c", false, "0", int64(2), orderUS)
	opFail(t, slices.Concat(initial, accounts, []sqlStep{disabled}), write, "VERSION_CONFLICT")
	for _, us := range []int64{x.Policy.FromUS - 1, x.Policy.UntilUS} {
		runSQL(t, append(slices.Clone(before), state(us, true)), write, ErrInvalid)
	}
	opFail(t, append(slices.Clone(before), state(100, false)), write, "VERSION_CONFLICT")
	for _, mismatch := range [][]sqlStep{{edit, ready, a, b, b}, {edit, ready, a, b, a, a}} {
		opFail(t, slices.Concat(initial, mismatch), write, "VERSION_CONFLICT")
	}
	opFail(t, []sqlStep{edit, rowOf("ClientOpeningDigest", "another")}, write, "VERSION_CONFLICT")
	original := x.fingerprint(s.Actor)
	if original == x.fingerprint("someone-else") || x.Assets[0] != "USD" {
		t.Fatal("unbound actor or mutated input")
	}
	slices.Reverse(x.Assets)
	replay := slices.Concat([]sqlStep{edit, rowOf("ClientOpeningDigest", original), ready}, accounts, []sqlStep{state(x.Policy.UntilUS, true)})
	runSQL(t, replay, openingRun(t, s, x, true), nil)
}

func TestClientOpeningAuthority(t *testing.T) {
	for _, change := range []func(*ops.Operator, *ClientOpening){
		func(_ *ops.Operator, x *ClientOpening) { x.Entity = "other" },
		func(s *ops.Operator, _ *ClientOpening) { s.TradingLead = false },
		func(s *ops.Operator, _ *ClientOpening) { s.AllAccounts = false },
		func(s *ops.Operator, _ *ClientOpening) { s.AllParties = false },
		func(s *ops.Operator, _ *ClientOpening) { s.Role = "ops-reader" },
		func(_ *ops.Operator, x *ClientOpening) { x.Party = "other" },
		func(_ *ops.Operator, x *ClientOpening) { x.Policy.Mode = capacity.Credit },
	} {
		s, x := openingInputs()
		change(&s, &x)
		opFail(t, nil, openingRun(t, s, x, false), "FORBIDDEN")
	}
	for _, grant := range []string{"REGISTRY_READ", "ACCOUNT_MANAGE", "CONFIG_READ", "OPS_CONTEXT", "RULE_MANAGE", ops.ResourceID("desk", "DEPOSIT_LIMIT", "client", "", "")} {
		s, x := openingInputs()
		s.Grants = slices.DeleteFunc(s.Grants, func(g string) bool { return g == grant })
		opFail(t, nil, openingRun(t, s, x, false), "FORBIDDEN")
	}
	for _, change := range []func(*ClientOpening){
		func(x *ClientOpening) { x.Proof = "" },
		func(x *ClientOpening) { x.Proof = "customer-12345678" },
		func(x *ClientOpening) { x.Verifier = "" },
		func(x *ClientOpening) { x.Verifier = "operator" },
		func(x *ClientOpening) { x.Policy.Frozen = true },
		func(x *ClientOpening) { x.Policy.Near = "101" },
		func(x *ClientOpening) { x.Assets = nil },
		func(x *ClientOpening) { x.Assets = []string{"USD", "USD"} },
		func(x *ClientOpening) { x.Assets = []string{"BTC"} },
	} {
		s, x := openingInputs()
		change(&x)
		runSQL(t, nil, openingRun(t, s, x, false), ErrInvalid)
	}
}

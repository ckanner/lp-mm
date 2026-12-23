package postgres

import (
	"io"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

// With institution credit switched off, an institution on a credit line can
// neither quote nor trade. Deposits, original orders and reads are unaffected.
func TestCreditSwitchedOff(t *testing.T) {
	m := orderFixture(t)
	m.scope.DepositOnly = true
	quote := func(f *Facts) error { _, e := f.RequestQuote(t.Context(), m.scope, m.req); return e }
	place := func(f *Facts) error { _, e := f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	refused := m.gates()[:8]
	if refused[7].name != "ReadBusinessDay" {
		t.Fatal(refused[7].name)
	}
	orderRun(t, refused, quote, orders.ErrLimit)
	orderRun(t, slices.Concat([]sqlStep{rowOf("ClaimOrderIntent", int64(1))}, m.terms(), refused), place, orders.ErrLimit)
	// The original receipt is returned before any capacity rule is read.
	orderRun(t, []sqlStep{sqlError("ClaimOrderIntent", pgx.ErrNoRows), rowOf("FindReceipt", sampleReceipt())}, place, nil)
	deposit := policySample()
	deposit.UntilUS = nextHour
	budget := budgets()
	budget[0] = rowOf("LockBudget", int64(2), asJSON(deposit), "0")
	budget[5] = rowOf("ReadBusinessDay", orderUS, "2026-12-12", "0")
	next := orderPosition()[0].name
	orderRun(t, slices.Concat(refused[:3], budget, []sqlStep{sqlError(next, io.EOF)}), quote, io.EOF)
	if deposit.Mode != capacity.Deposit {
		t.Fatal("the counterexample must hold a deposit")
	}
}

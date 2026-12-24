package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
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
	// The order takes a second look at the market after its intent is claimed.
	// Both that look and the dealer's ladder must keep the mark.
	open := m.scope
	open.DepositOnly = false
	again := func(marked bool) func(*Facts) error {
		return func(f *Facts) error {
			_, e := f.placeOrder(t.Context(), open, m.intent, func() desk.Inputs {
				return desk.Inputs{Live: open.Live, Observations: open.Observations, Controls: open.Controls, BrokerLimits: open.BrokerLimits, DepositOnly: marked}
			})
			return e
		}
	}
	claimed := slices.Concat([]sqlStep{rowOf("ClaimOrderIntent", int64(1))}, m.terms(), refused)
	orderRun(t, claimed, again(true), orders.ErrLimit)
	orderRun(t, append(claimed, sqlError(m.gates()[8].name, io.EOF)), again(false), io.EOF)
	dealer := m.scope
	dealer.Channel, dealer.CanAdjust = orders.Trader, true
	orderRun(t, slices.Concat(refused, refused), func(f *Facts) error {
		_, e := f.runDesk(t.Context(), Grant{}, dealer, desk.Input{Task: desk.LadderView, Quote: m.req})
		return e
	}, orders.ErrLimit)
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

// Nothing is priced, reserved or matched on a balance nobody reported. The
// refusal has its own code and an order that already went through is replayed.
func TestInventoryUnknown(t *testing.T) {
	m := orderFixture(t)
	m.scope.InventoryUnknown = true
	refused := m.gates()[:8]
	run := func(steps []sqlStep, fn func(*Facts) error) {
		t.Helper()
		orderRun(t, steps, func(f *Facts) error {
			err := fn(f)
			if desk.Rejection(err) != "INVENTORY_UNKNOWN" || !errors.Is(err, orders.ErrUnavailable) {
				t.Fatal(err)
			}
			return err
		}, orders.ErrInventory)
	}
	run(refused, func(f *Facts) error { _, e := f.RequestQuote(t.Context(), m.scope, m.req); return e })
	run(slices.Concat([]sqlStep{rowOf("ClaimOrderIntent", int64(1))}, m.terms(), refused), func(f *Facts) error {
		_, e := f.PlaceOrder(t.Context(), m.scope, m.intent)
		return e
	})
}

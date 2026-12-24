package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/jackc/pgx/v5"
)

func policySample() capacity.Policy {
	return capacity.Policy{Mode: capacity.Deposit, Currency: "USD", Multiplier: "4", Rating: "A", Conversions: map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}, Near: "80", Absolute: "100", FromUS: 1, UntilUS: 10000}
}
func budgets() []sqlStep {
	return []sqlStep{
		rowOf("LockBudget", int64(2), asJSON(policySample()), "0"),
		rowOf("LockCapacity", "79", "USD", "100"),
		rowOf("ReadEligible", asJSON([]capacity.Lot{{Reference: "33", Currency: "USD", Paid: "0", Frozen: "0", Principal: "25", Verified: true}})),
		rowOf("LockBudget", int64(3), asJSON(capacity.Direction{Asset: "BTC", Short: "3", Long: "3", Threshold: "1"}), "-1"),
		rowOf("LockBudget", int64(4), asJSON(capacity.Global{Currency: "USD", Zone: "UTC", Single: "10", Day: "100"}), "0"),
		rowOf("ReadBusinessDay", int64(100), "2026-12-12", "99"),
	}
}
func TestConfigureBudgets(t *testing.T) {
	ctx := t.Context()
	put := func(org string, p any) transactionCase {
		return func(f *Facts) error {
			_, e := f.PutBudget(ctx, BudgetEdit{Entity: "issuer", Institution: org, Expected: 1, Actor: "risk"}, p)
			return e
		}
	}
	start := budgets()
	full := slices.Concat([]sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 1)}, start[:3], start[5:], []sqlStep{countOf("UpdateCeiling", 1)})
	fn := put("client", policySample())
	runSQL(t, full, fn, nil)
	interruptSQL(t, full, fn)
	runSQL(t, []sqlStep{countOf("SetBudget", 0)}, fn, ErrConflict)
	runSQL(t, []sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 0)}, fn, ErrConflict)
	runSQL(t, nil, func(f *Facts) error { _, err := f.PutBudget(ctx, BudgetEdit{}, policySample()); return err }, ErrInvalid)
	for _, bad := range []any{true, capacity.Global{}, capacity.Global{Currency: "USD", Single: "1", Day: "2", Zone: "Local"}, capacity.Direction{}, capacity.Policy{}} {
		runSQL(t, nil, put("client", bad), ErrInvalid)
	}
	runSQL(t, full[:1], put("", capacity.Global{Currency: "USD", Zone: "UTC", Single: "1", Day: "2"}), nil)
	runSQL(t, full[:1], put("client", capacity.Direction{Asset: "BTC", Long: "1", Short: "0", Threshold: "0.1"}), nil)
	p := policySample()
	p.Frozen = true
	full[2] = rowOf("LockBudget", int64(2), asJSON(p), "0")
	runSQL(t, full, put("client", p), nil)
}
func TestBudgetMissingFacts(t *testing.T) {
	ctx := t.Context()
	read := func(owner, symbol string) transactionCase {
		return func(f *Facts) error {
			_, e := f.QuoteBudget(ctx, "issuer", owner, symbol)
			return e
		}
	}
	q := read("client", "BTC")
	runSQL(t, nil, read("", "BTC"), ErrInvalid)
	runSQL(t, nil, read("client", ""), ErrInvalid)
	runSQL(t, []sqlStep{sqlError("LockBudget", pgx.ErrNoRows)}, q, ErrCapacity)
	for _, tc := range []struct {
		index int
		k     sqlStep
	}{
		{0, rowOf("LockBudget", int64(1), []byte("{"), "0")},
		{1, rowOf("LockCapacity", "79", "JPY", "100")}, {2, rowOf("ReadEligible", []byte("{}"))},
		{4, rowOf("LockBudget", int64(1), asJSON(capacity.Global{}), "0")},
	} {
		runSQL(t, append(budgets()[:tc.index], tc.k), q, ErrInvalid)
	}
	start := budgets()
	revalue := func(f *Facts) error { _, err := f.RevalueCapacity(ctx, "issuer", "client"); return err }
	runSQL(t, slices.Concat(start[:3], start[5:], []sqlStep{countOf("UpdateCeiling", 0)}), revalue, ErrConflict)
	p := policySample()
	p.Mode, p.CreditLine, p.Rating, p.Multiplier, p.Conversions = capacity.Credit, "100", "", "", nil
	start[0] = rowOf("LockBudget", int64(3), asJSON(p), "0")
	runSQL(t, slices.Concat(start[:2], start[3:]), q, nil)
}
func TestAdmitAtomic(t *testing.T) {
	ctx := t.Context()
	a := Admission{Entity: "issuer", Institution: "client", Actor: "user", ClientOrderID: "original", ExpiresAt: time.UnixMicro(101),
		Demand: capacity.Demand{Pair: "BTC/USD", Side: capacity.Sell, Quantity: decimalValue(t, "1"), Cash: decimalValue(t, "1"),
			Valuation: capacity.Valuation{From: "USD", Into: "USD", Rate: "1", Source: "USD", FromUS: 1, UntilUS: 200, Revision: 7}}}
	attempt := func(f *Facts) error { _, err := f.Admit(ctx, a); return err }
	first := []sqlStep{rowOf("BeginBudget", int64(2))}
	ready := slices.Concat(first, budgets())
	full := slices.Concat(ready, []sqlStep{countOf("UpdateCeiling", 1), rowOf("ClaimHold", int64(5)), countOf("AuditHold", 1), rowOf("RecordLimit", int64(2), "issuer", "client", int64(5), int64(100))})
	runSQL(t, full, attempt, nil)
	interruptSQL(t, full, attempt)
	runSQL(t, []sqlStep{sqlError("BeginBudget", pgx.ErrNoRows), rowOf("ExistingBudget", int64(33))}, attempt, nil)
	runSQL(t, slices.Concat(full[:8], []sqlStep{sqlError("ClaimHold", pgx.ErrNoRows), rowOf("MatchHold", int64(22))}), attempt, ErrConflict)
	runSQL(t, slices.Concat(full[:10], []sqlStep{sqlError("RecordLimit", pgx.ErrNoRows)}), attempt, ErrConflict)
	a.Demand.Cash = decimalValue(t, "2")
	runSQL(t, ready, attempt, capacity.ErrLimit)
	ready[len(ready)-1] = rowOf("ReadBusinessDay", int64(100), "2026-12-12", "90")
	runSQL(t, ready, attempt, capacity.ErrNear)
	a.ExpiresAt = time.UnixMicro(100)
	runSQL(t, ready, attempt, ErrExpired)
	a.Actor = ""
	runSQL(t, nil, attempt, ErrInvalid)
}

// The query must be a single transaction; a swallowed error invalidates commit.
func TestBudgetPoison(t *testing.T) {
	runSQL(t, nil, func(f *Facts) error {
		_, _ = f.Admit(context.Background(), Admission{})
		return nil
	}, ErrInvalid)
}

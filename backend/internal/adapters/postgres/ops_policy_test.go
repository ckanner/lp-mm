package postgres

import (
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

func TestOpsChoices(t *testing.T) {
	m := orderFixture(t)
	x := PolicyChoices{Entity: "desk", Party: "client", Actor: "authorized", Expected: 2, Proof: "approval"}
	submit := func(f *Facts) error {
		_, e := f.ApprovePolicyChoices(t.Context(), x)
		return e
	}
	orderRun(t, nil, submit, ErrInvalid)
	x.Ratings = map[string]string{"A": "4", "B": "1"}
	x.Templates = map[string][]orders.Tier{}
	orderRun(t, nil, submit, ErrInvalid)
	x.Templates = nil
	x.Expected = 0
	orderRun(t, nil, submit, ErrInvalid)
	x.Expected = 2
	claim := rowOf("ClaimChoices", int64(3))
	match := []sqlStep{sqlError("ClaimChoices", pgx.ErrNoRows), rowOf("MatchingChoices", int64(3))}
	opSuccess(t, match, submit)
	match[1] = sqlError("MatchingChoices", pgx.ErrNoRows)
	orderRun(t, match, submit, ErrConflict)
	checks := []sqlStep{claim, budgets()[0]}
	save := slices.Concat([]sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 1)}, fundingValuation())
	opSuccess(t, slices.Concat(checks, save), submit)
	x.Expected = 1
	orderRun(t, checks, submit, ErrConflict)
	x.Expected = 2
	for _, ratings := range []map[string]string{{"A": "3"}, {"B": "2"}, {"A": "4", "B": "0"}, {"A": "4", "!": "2"}} {
		x.Ratings = ratings
		orderRun(t, checks, submit, ErrInvalid)
	}
	x.Ratings = map[string]string{}
	opSuccess(t, slices.Concat(checks, save), submit)
	x.Ratings = nil
	x.Subject, x.Pair = "client", m.source.Pair
	x.Templates = map[string][]orders.Tier{"standard": m.policy.Tiers}
	trading := []sqlStep{claim, rowOf("TradingPolicy", int64(2), asJSON(m.policy))}
	opSuccess(t, append(trading, countOf("AddTradingPolicy", 1)), submit)
	orderRun(t, []sqlStep{claim, rowOf("TradingPolicy", int64(2), []byte("invalid"))}, submit, ErrInvalid)
	x.Expected = 1
	orderRun(t, trading, submit, ErrConflict)
	x.Expected = 2
	for _, templates := range []map[string][]orders.Tier{
		{"!": m.policy.Tiers}, {"standard": nil}, {"X": {{Through: "0", ExtraBPS: "0"}}},
		{"X": m.policy.Tiers, "Y": {{Through: "1.0", ExtraBPS: "0.0"}}},
	} {
		x.Templates = templates
		orderRun(t, trading, submit, ErrInvalid)
	}
}
func TestOpsEditPolicy(t *testing.T) {
	m, s := orderFixture(t), opAdmin()
	o := opResource{ResourceID: "resource", Party: "client", Unit: "USD", Version: 1, Kind: "NEAR_LIMIT", Policy: asJSON(policySample())}
	c := ops.Change{ResourceID: o.ResourceID, OperationID: "setting", ExpectedVersion: "1", Value: "90", Reason: "requested"}
	change := func(f *Facts) error { return opWrite(t, s, c)(f) }
	steps := func() []sqlStep { return []sqlStep{opClaim(), rowOf("OperationResource", asJSON(o))} }
	reject := func() { t.Helper(); opFail(t, steps(), change, "INVALID_CONFIG") }
	budget := func() {
		t.Helper()
		opSuccess(t, slices.Concat(steps(), []sqlStep{countOf("SetBudget", 1), countOf("InitCapacity", 1)}, fundingValuation(), []sqlStep{opSave()}), change)
	}
	trade := func() {
		t.Helper()
		opSuccess(t, append(steps(), countOf("AddTradingPolicy", 1), opSave()), change)
	}
	if v := o.view(s); v.Maximum != "100" || v.Scale != 2 {
		t.Fatal(v)
	}
	budget()
	o.Policy = asJSON("invalid")
	reject()
	o.Policy = asJSON(policySample())
	o.Kind, c.Value = "RATING", "B"
	opFail(t, steps(), change, "FORBIDDEN")
	o.Choices = asJSON(map[string]string{"A": "4", "B": "1"})
	if v := o.view(s); !slices.Equal(v.Options, []string{"A", "B"}) || !v.Editable {
		t.Fatal(v)
	}
	budget()
	c.Value = "4"
	reject()
	c.Value = "B"
	o.Choices = asJSON(map[string]string{"A": "1", "B": "5"})
	reject()
	o.Kind, o.Subject, o.Symbol, o.Policy = "QUOTE_TEMPLATE", "client", m.source.Pair, asJSON(m.policy)
	reject()
	o.Choices = asJSON(map[string][]orders.Tier{"B": m.policy.Tiers})
	trade()
	o.Policy = asJSON("invalid")
	reject()
	o.Kind, o.Route, o.Policy, c.Value = "VENUE_ENABLED", m.policy.Routes[0], asJSON(m.policy), "false"
	reject()
	o.Account = o.Route.Inventory
	trade()
	o.Route.Venue = "wrong"
	reject()
	o.Route = m.policy.Routes[0]
	o.Account = "another"
	reject()
	o.Account = o.Route.Inventory
	s.AllAccounts = false
	opFail(t, steps(), change, "FORBIDDEN")
}

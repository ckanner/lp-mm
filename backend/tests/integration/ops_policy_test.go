//go:build integration

package integration

import (
	"context"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func approveOptions(x postgres.PolicyChoices) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ApprovePolicyChoices(ctx, x)
	}
}
func policyOperator() ops.Operator {
	s := opsAdmin()
	s.Grants = append(s.Grants, ops.VenueResourceID("issuer", "client", "client", "BTC/USDT", "alpha", "BTC/USDT", "demo", "inventory"),
		ops.ResourceID("issuer", "QUOTE_TEMPLATE", "client", "client", "BTC/USDT"),
		ops.ResourceID("issuer", "RATING", "client", "", ""), ops.ResourceID("issuer", "NEAR_LIMIT", "client", "", ""))
	return s
}
func opsChoice(t *testing.T, d *database, s ops.Operator, section, kind string) ops.Resource {
	t.Helper()
	rows := opsGet(t, d, s, ops.Query{Resource: "catalogue", Section: section}, "").(ops.Catalogue)
	for _, v := range rows.Items {
		if v.Kind == kind {
			return v
		}
	}
	t.Fatalf("missing %s in %+v", kind, rows)
	return ops.Resource{}
}
func pick(v ops.Resource, id, value string) ops.Change {
	return ops.Change{OperationID: id, ResourceID: v.ResourceID, ExpectedVersion: v.Version, Value: value, Reason: "verified change"}
}

func TestOpsPolicyChannel(t *testing.T) {
	d, downs := opsSchema(t)
	scope, _ := configureOrders(t, d)
	s, ctx := policyOperator(), t.Context()
	v := opsChoice(t, d, s, "settings", "VENUE_ENABLED")
	if v.Value != "true" || !v.Editable || !slices.Equal(v.Options, []string{"true", "false"}) || v.DisplayName != "client / alpha / demo / BTC/USDT" {
		t.Fatal(v)
	}
	disabled := pick(v, "close", "false")
	restricted := s
	restricted.AllAccounts = false
	restricted.Accounts = []string{"demo"}
	rows := opsGet(t, d, restricted, ops.Query{Resource: "catalogue", Section: "settings"}, "").(ops.Catalogue)
	for _, r := range rows.Items {
		if r.Kind == v.Kind {
			t.Fatal("inventory account leaked", rows)
		}
	}
	opsDo(t, d, restricted, disabled, "FORBIDDEN")
	opsDo(t, d, s, pick(v, "tamper", "another-account"), "INVALID_CONFIG")
	req := orders.Request{Pair: v.Pair, Side: "BUY"}
	q := orderQuote(t, d, scope, req, nil)
	old := orders.Intent{ClientOrderID: "before-disable", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	// Even an accepted incoming request queued behind the operator must
	// repeat routing under the lock and cannot use the old venue.
	_, r := d.contend(t, opsWrite(s, disabled, nil), executeOrder(scope, old, &orders.Receipt{}), false)
	r.check(t, orders.ErrUnavailable, false)
	// The current board requires full scope on replay. Test the receipt's
	// inventory binding independently so that restriction cannot mask a lost key.
	expect(t, d.a, `(SELECT r.account_key='inventory' FROM ops_receipts r JOIN ops_commands c
 ON c.entity_id=r.entity_id AND c.id=r.command_id WHERE c.entity_id='issuer' AND c.operation_id='close')`)
	opsGet(t, d, restricted, ops.Query{Resource: "operations", ID: "close"}, "FORBIDDEN")
	orderQuote(t, d, scope, req, orders.ErrUnavailable)
	if latest := readQuote(t, d.a, scope, q.QuoteID, nil); latest.UsedQuantity != "0" {
		t.Fatal(latest)
	}
	v = opsChoice(t, d, s, "settings", "VENUE_ENABLED")
	if v.Value != "false" || v.Enabled || v.Version != "2" {
		t.Fatal(v)
	}
	restricted.Accounts = []string{"inventory"}
	opsDo(t, d, restricted, pick(v, "reopen", "true"), "")
	orderQuote(t, d, scope, req, nil)
	code(t, d.migrate(ctx, downs[4]), "LP007")
}

func TestOpsPolicyTemplates(t *testing.T) {
	d, downs := opsSchema(t)
	scope, p := configureOrders(t, d)
	s, ctx := policyOperator(), t.Context()
	template := func() ops.Resource { return opsChoice(t, d, s, "prices", "QUOTE_TEMPLATE") }
	v := template()
	if v.Editable || v.Value != "" || len(v.Options) != 0 {
		t.Fatal(v)
	}
	opsDo(t, d, s, pick(v, "unknown", "small"), "FORBIDDEN")
	x := postgres.PolicyChoices{Entity: s.Entity, Party: "client", Subject: "client", Pair: "BTC/USDT", Expected: 1, Actor: "reviewer", Proof: "template-approval",
		Templates: map[string][]orders.Tier{"standard": p.Tiers, "small": {{Through: "0.02", ExtraBPS: "1"}}}}
	oversized := x
	oversized.Templates = map[string][]orders.Tier{"too-large": {
		{Through: "0.01", ExtraBPS: "0"}, {Through: "0.02", ExtraBPS: "0"}, {Through: "0.03", ExtraBPS: "0"},
		{Through: "0.04", ExtraBPS: "0"}, {Through: "0.05", ExtraBPS: "0"},
	}}
	apply(ctx, d.a, approveOptions(oversized)).check(t, postgres.ErrInvalid, false)
	_, r := d.contend(t, approveOptions(x), approveOptions(x), false)
	if r.check(t, nil, true) != 2 {
		t.Fatal(r)
	}
	other := x
	other.Templates = map[string][]orders.Tier{}
	apply(ctx, d.a, approveOptions(other)).check(t, postgres.ErrConflict, false)
	v = template()
	if !v.Editable || v.Value != "standard" || v.Version != "2" || !slices.Equal(v.Options, []string{"small", "standard"}) {
		t.Fatal(v)
	}
	opsDo(t, d, s, pick(v, "user-ladder", "0.02"), "INVALID_CONFIG")
	set := pick(v, "template", "small")
	next := x
	next.Expected, next.Proof, next.Templates = 2, "withdraw", map[string][]orders.Tier{}
	_, r = d.contend(t, approveOptions(next), opsWrite(s, set, nil), true)
	r.check(t, nil, false)
	req := orders.Request{Pair: x.Pair, Side: "BUY"}
	q := orderQuote(t, d, scope, req, nil)
	if q.MaxQuantity != "0.02" || len(q.Levels) != 1 || q.Levels[0].Price != "70077" {
		t.Fatal(q)
	}
	if latest := template(); latest.Value != "small" || latest.Version != "3" {
		t.Fatal(latest)
	}
	apply(ctx, d.a, approveOptions(next)).check(t, postgres.ErrConflict, false)
	next.Expected = 3
	_, r = d.contend(t, approveOptions(next), opsWrite(s, pick(template(), "stale", "standard"), nil), false)
	opsWant(t, r.err, "VERSION_CONFLICT")
	if latest := template(); latest.Editable || latest.Version != "4" || len(latest.Options) != 0 {
		t.Fatal(latest)
	}
	// Revocation removes the picker, not the currently effective terms.
	if q = orderQuote(t, d, scope, req, nil); q.MaxQuantity != "0.02" {
		t.Fatal(q)
	}
	_, err := d.a.Exec(ctx, "DELETE FROM ops_choice_sets WHERE proof='withdraw'")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, downs[4]), "LP007")
}

func TestOpsPolicyRatings(t *testing.T) {
	d, _ := opsSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	s, ctx := policyOperator(), t.Context()
	near := opsChoice(t, d, s, "parties", "NEAR_LIMIT")
	if !near.Editable || near.Scale != 2 || near.Currency != "USD" || near.Maximum != "200000" {
		t.Fatal(near)
	}
	for _, value := range []string{"200000.01", "0", "0.123"} {
		opsDo(t, d, s, pick(near, "bad-near", value), "INVALID_CONFIG")
	}
	opsDo(t, d, s, pick(near, "near", "3500.50"), "")
	if line := opsLine(t, d, s).Capacity; line.Used != "3503.5" || line.Line != "3500.5" || line.Status != "NEAR" {
		t.Fatal(line)
	}
	p := depositPolicy()
	p.Conversions["USDT"] = capacity.Discount{Rate: "1", Factor: "1"}
	apply(ctx, d.a, limitsFor("client", 2, p)).check(t, nil, false)
	opsRegister(t, d, s, opsVerified("deposit", "USDT", "1000", "DEPOSIT"))
	rating := func() ops.Resource { return opsChoice(t, d, s, "parties", "RATING") }
	if v := rating(); v.Editable || v.Value != "A" {
		t.Fatal(v)
	}
	x := postgres.PolicyChoices{Entity: s.Entity, Party: "client", Actor: "reviewer", Expected: 3, Proof: "credit-rating", Ratings: map[string]string{"A": "3", "B": "1"}}
	apply(ctx, d.a, approveOptions(x)).check(t, postgres.ErrInvalid, false)
	x.Ratings["A"] = "4"
	apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	if line := opsLine(t, d, s).Capacity; line.Limit != "4000" || line.Deposit.Multiple != "4" || line.Used != "3503.5" {
		t.Fatal(line)
	}
	v := rating()
	if !v.Editable || v.Version != "4" || !slices.Equal(v.Options, []string{"A", "B"}) {
		t.Fatal(v)
	}
	opsDo(t, d, s, pick(v, "tamper", "100"), "INVALID_CONFIG")
	a := opsDo(t, d, s, pick(v, "downgrade", "B"), "")
	if a.Audit.OldValue != "A" || a.Audit.NewValue != "B" {
		t.Fatal(a.Audit)
	}
	if line := opsLine(t, d, s).Capacity; line.Used != "3503.5" || line.Limit != "1000" || line.Deposit.Multiple != "1" || line.Gap != "2503.5" || line.Status != "GAP" {
		t.Fatal(line)
	}
	opsDo(t, d, s, pick(v, "upgrade", "A"), "VERSION_CONFLICT")
	opsDo(t, d, s, pick(rating(), "upgrade", "A"), "")
	if line := opsLine(t, d, s).Capacity; line.Used != "3503.5" || line.Limit != "4000" || line.Gap != "0" {
		t.Fatal(line)
	}
}

//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
)

func capacitySchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d, _, _ := marketSchema(t)
	up, down := extendSchema(t, d, "00006_capacity")
	return d, up, down
}

func limitsFor(owner string, rev int64, rule any) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutBudget(ctx, postgres.BudgetEdit{Entity: "issuer", Institution: owner, Actor: "treasury", Expected: rev}, rule)
	}
}
func credit(limit string) capacity.Policy {
	return capacity.Policy{Mode: capacity.Credit, Currency: "USD", CreditLine: limit, Absolute: limit, Near: limit, FromUS: 1, UntilUS: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()}
}
func dailyRule(limit string) capacity.Global {
	return capacity.Global{Currency: "USD", Zone: "Asia/Hong_Kong", Single: limit, Day: limit}
}
func grant(symbol string) capacity.Direction {
	return capacity.Direction{Asset: symbol, Long: "3", Short: "2", Threshold: "1"}
}
func admission(t *testing.T, owner, id, base, cash string) postgres.Admission {
	t.Helper()
	deadline := time.Date(2098, 1, 1, 0, 0, 0, 0, time.UTC)
	return postgres.Admission{Entity: "issuer", Institution: owner, ClientOrderID: id, Actor: "trader", ExpiresAt: deadline,
		Demand: capacity.Demand{Pair: base + "/USD", Side: capacity.Buy, Quantity: units(t, "1"), Cash: units(t, cash), Valuation: capacity.Valuation{From: "USD", Into: "USD", Rate: "1", Source: "USD", Revision: 7, FromUS: 1, UntilUS: deadline.UnixMicro()}}}
}

func charge(a postgres.Admission) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.Admit(ctx, a) }
}

func TestBudgetCrossDay(t *testing.T) {
	d, up, down := capacitySchema(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	buy := admission(t, "client", "a", "BTC", "80")
	apply(ctx, d.a, charge(buy)).check(t, postgres.ErrCapacity, false)
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("1000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, postgres.ErrConflict, false)
	wrong := dailyRule("120")
	wrong.Zone = "UTC"
	apply(ctx, d.b, limitsFor("", 1, wrong)).check(t, postgres.ErrConflict, false)
	code(t, d.migrate(ctx, down), "LP007")
	apply(ctx, d.b, reserve("legacy-path", "1")).check(t, postgres.ErrCapacity, false)
	expect(t, d.b, "NOT EXISTS(SELECT FROM capacity_holds) AND (SELECT used=0 FROM capacity_usage)")
	// Only this test schema's owner can substitute the authoritative instant.
	execute(t, d.a, `CREATE TABLE fixed_clock(instant timestamptz NOT NULL);
 INSERT INTO fixed_clock VALUES ('2026-12-12T15:59:59.999999Z');
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT instant FROM fixed_clock; $$;`)
	first, again := d.contend(t, charge(buy), charge(buy), false)
	if again.check(t, nil, true) != first {
		t.Fatal("lost idempotency")
	}
	expect(t, d.a, "(SELECT consumed FROM daily_limits WHERE business_day='2026-12-12')=80 AND (SELECT used FROM capacity_usage)=80")
	next := admission(t, "client", "b", "BTC", "21")
	apply(ctx, d.b, charge(next)).check(t, capacity.ErrLimit, false)
	expect(t, d.b, "(SELECT count(*) FROM budget_claims)=1 AND (SELECT count(*) FROM capacity_holds)=1")
	execute(t, d.a, `UPDATE fixed_clock SET instant='2026-12-12T16:00:00Z'`)
	next.ExpiresAt = time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)
	apply(ctx, d.b, charge(next)).check(t, postgres.ErrExpired, false)
	next.ExpiresAt = buy.ExpiresAt
	apply(ctx, d.b, charge(next)).check(t, nil, false)
	buy.ExpiresAt = time.Time{}
	buy.Demand.Cash = units(t, "99")
	if got := apply(ctx, d.a, charge(buy)).check(t, nil, true); got != first {
		t.Fatal(got)
	}
	expect(t, d.b, `(SELECT count(*) FROM budget_decisions)=2
 AND (SELECT consumed FROM daily_limits WHERE business_day='2026-12-13')=21
 AND (SELECT consumed FROM daily_limits WHERE business_day='2026-12-12')=80
 AND (SELECT used FROM capacity_usage)=101 AND (SELECT count(*) FROM capacity_holds)=2
 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=2
 AND (SELECT evidence->>'Cash' FROM budget_decisions WHERE id=$1)='80'`, first)
}

func TestIndependentCustomersCompete(t *testing.T) {
	d, _, _ := capacitySchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100"))).check(t, nil, false)
	for _, o := range []string{"one", "two"} {
		apply(ctx, d.a, limitsFor(o, 0, credit("1000"))).check(t, nil, false)
		apply(ctx, d.a, limitsFor(o, 0, grant("BTC"))).check(t, nil, false)
	}
	apply(ctx, d.b, charge(admission(t, "one", "seed", "BTC", "80"))).check(t, nil, false)
	a := admission(t, "one", "trade", "BTC", "15")
	b := admission(t, "two", "trade", "BTC", "15")
	_, loser := d.contend(t, charge(a), charge(b), false)
	loser.check(t, capacity.ErrLimit, false)
	expect(t, d.a, `(SELECT sum(consumed) FROM daily_limits)=95 AND (SELECT sum(used) FROM capacity_usage)=95
 AND (SELECT sum(net_qty) FROM budget_heads)=2 AND (SELECT count(*) FROM budget_claims)=2`)
	apply(ctx, d.b, limitsFor("", 1, dailyRule("200"))).check(t, nil, false)
	_, loser = d.contend(t, charge(aWithID(a, "rollback")), charge(b), true)
	loser.check(t, nil, false)
	expect(t, d.b, "(SELECT sum(consumed) FROM daily_limits)=110 AND (SELECT count(*) FROM budget_claims)=3 AND NOT EXISTS(SELECT FROM budget_claims WHERE client_order_id='rollback')")
}
func aWithID(a postgres.Admission, id string) postgres.Admission { a.ClientOrderID = id; return a }

func TestSharedPolicy(t *testing.T) {
	d, _, _ := capacitySchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("100"))).check(t, nil, false)
	for _, symbol := range []string{"BTC", "ETH"} {
		apply(ctx, d.a, limitsFor("client", 0, grant(symbol))).check(t, nil, false)
	}
	apply(ctx, d.a, charge(admission(t, "client", "seed", "BTC", "80"))).check(t, nil, false)
	a, b := admission(t, "client", "a", "BTC", "15"), admission(t, "client", "b", "ETH", "15")
	_, loser := d.contend(t, charge(a), charge(b), false)
	loser.check(t, capacity.ErrOver, false)
	expect(t, d.b, "(SELECT used FROM capacity_usage)=95 AND (SELECT net_qty FROM budget_heads WHERE asset='ETH')=0")
	p := credit("2500000")
	p.Mode, p.Rating, p.Multiplier, p.CreditLine = capacity.Deposit, "A", "4", ""
	p.Conversions = map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}
	apply(ctx, d.a, limitsFor("client", 1, p)).check(t, nil, false)
	expect(t, d.b, "(SELECT used=95 AND ceiling=0 FROM capacity_usage)")
	apply(ctx, d.b, charge(b)).check(t, capacity.ErrOver, false)
	for _, acc := range []postgres.Account{
		{Entity: "issuer", Key: "cash", Owner: "bank", Category: "BANK", Subaccount: "one", Currency: "USD"},
		{Entity: "issuer", Key: "collateral", Owner: "client", Category: "MARGIN", Subaccount: "one", Currency: "USD"},
	} {
		apply(ctx, d.a, openAccount(acc)).check(t, nil, false)
	}
	j := postgres.Journal{Entity: "issuer", Actor: "finance", Kind: "DEPOSIT", Purpose: "verified", Reference: "primary", Lines: []postgres.Entry{
		{Account: "cash", Currency: "USD", Side: "D", Amount: "500000"}, {Account: "collateral", Currency: "USD", Side: "C", Amount: "500000"},
	}}
	id := apply(ctx, d.a, post(j)).check(t, nil, false)
	// A posting alone is not eligible without the verified lot allocation.
	apply(ctx, d.b, charge(b)).check(t, capacity.ErrOver, false)
	execute(t, d.a, "INSERT INTO deposit_lots(entity_id,institution_id,journal_id,line_no) VALUES ('issuer','client',$1,2)", id)
	b.Demand.Cash = units(t, "1199905")
	apply(ctx, d.b, charge(b)).check(t, nil, false)
	expect(t, d.a, `(SELECT used=1200000 AND ceiling=2000000 FROM capacity_usage)
 AND (SELECT evidence->>'Eligible' FROM budget_decisions ORDER BY id DESC LIMIT 1)='500000'
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash')=500000`)
	p.Multiplier = "1"
	_, declined := d.contend(t, limitsFor("client", 2, p), charge(aWithID(a, "late")), false)
	declined.check(t, capacity.ErrOver, false)
	expect(t, d.b, "(SELECT used-ceiling FROM capacity_usage)=700000 AND (SELECT count(*) FROM budget_decisions)=3")
	execute(t, d.a, "UPDATE deposit_lots SET frozen=100000,paid=50000")
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		s, err := f.RevalueCapacity(ctx, "issuer", "client")
		if s.Eligible.String() != "350000" || s.Deficit.String() != "850000" {
			return errors.New("paid or frozen cash reused")
		}
		return err
	}))
	apply(ctx, d.b, reverse("issuer", "correction", id)).check(t, nil, false)
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		s, err := f.RevalueCapacity(ctx, "issuer", "client")
		if s.Ceiling.Sign() != 0 || s.Used.String() != "1200000" {
			return errors.New("reversed cash reused")
		}
		return err
	}))
	expect(t, d.b, "(SELECT balance FROM ledger_accounts WHERE account_key='cash')=0 AND (SELECT sum(consumed) FROM daily_limits)=1200000")
}

func TestBudgetRecheckAfterWait(t *testing.T) {
	d, _, _ := capacitySchema(t)
	ctx := t.Context()
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, credit("1000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	execute(t, d.a, `CREATE TABLE fixed_clock(instant timestamptz NOT NULL);
 INSERT INTO fixed_clock VALUES ('2026-12-12T15:59:59.999999Z');
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT instant FROM fixed_clock; $$;`)
	apply(ctx, d.a, charge(admission(t, "client", "yesterday", "BTC", "95"))).check(t, nil, false)
	// The holder changes only the global rule and the clock, both invisible
	// to the waiter until commit. A pre-lock timestamp would reject this order.
	holder := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		r, err := limitsFor("", 1, dailyRule("100"))(ctx, f)
		if err != nil {
			return r, err
		}
		_, err = d.a.Exec(ctx, `UPDATE fixed_clock SET instant='2026-12-12T16:00:00Z'`)
		return r, err
	}
	_, out := d.contend(t, holder, charge(admission(t, "client", "today", "BTC", "20")), false)
	out.check(t, nil, false)
	expect(t, d.b, `(SELECT consumed FROM daily_limits WHERE business_day='2026-12-13')=20
 AND (SELECT consumed FROM daily_limits WHERE business_day='2026-12-12')=95
 AND (SELECT evidence->>'Global' FROM budget_decisions WHERE business_day='2026-12-13')='2'
 AND (SELECT used FROM capacity_usage)=115`)
	short := admission(t, "client", "sell", "BTC", "1")
	short.Demand.Side = capacity.Sell
	short.Demand.Quantity = units(t, "4")
	apply(ctx, d.a, charge(short)).check(t, capacity.ErrMarket, false)
	short.Demand.VenueAvailable = true
	apply(ctx, d.a, charge(short)).check(t, nil, false)
	expect(t, d.b, "(SELECT net_qty FROM budget_heads WHERE asset='BTC')=-2")
	apply(ctx, d.a, charge(aWithID(short, "over"))).check(t, capacity.ErrLimit, false)
}

func TestBudgetDenomination(t *testing.T) {
	for _, globalFirst := range []bool{true, false} {
		d, _, _ := capacitySchema(t)
		ctx := t.Context()
		mismatch := credit("500")
		mismatch.Currency = "HKD"
		gh := dailyRule("500")
		gh.Currency = "HKD"
		a, b, retry := limitsFor("", 0, dailyRule("500")), limitsFor("client", 0, mismatch), limitsFor("client", 0, credit("500"))
		if !globalFirst {
			a, b, retry = b, a, limitsFor("", 0, gh)
		}
		_, second := d.contend(t, a, b, false)
		second.check(t, postgres.ErrConflict, false)
		apply(ctx, d.b, b).check(t, postgres.ErrConflict, false)
		expect(t, d.b, "(SELECT count(*) FROM budget_versions)=1 AND (SELECT count(*) FROM budget_heads)=1")
		apply(ctx, d.b, retry).check(t, nil, false)
		expect(t, d.a, `(SELECT count(*) FROM budget_heads)=2
   AND NOT EXISTS(SELECT FROM budget_heads h JOIN budget_currencies c USING(entity_id)
                   WHERE h.policy->>'Currency'<>c.currency)`)
	}
}

func budgetCollateral(t *testing.T) (*database, int64) {
	t.Helper()
	d, _, _ := capacitySchema(t)
	ctx := t.Context()
	p := credit("200")
	p.Mode, p.CreditLine, p.Rating, p.Multiplier = capacity.Deposit, "", "B", "1"
	p.Conversions = map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}
	apply(ctx, d.a, limitsFor("", 0, dailyRule("200"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, p)).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	for _, acc := range []postgres.Account{
		{Entity: "issuer", Key: "cash", Owner: "bank", Category: "BANK", Subaccount: "one", Currency: "USD"},
		{Entity: "issuer", Key: "margin", Owner: "client", Category: "MARGIN", Subaccount: "one", Currency: "USD"},
	} {
		apply(ctx, d.a, openAccount(acc)).check(t, nil, false)
	}
	j := postgres.Journal{Entity: "issuer", Actor: "finance", Kind: "DEPOSIT", Purpose: "verified", Reference: "receipt", Lines: []postgres.Entry{
		{Account: "cash", Currency: "USD", Side: "D", Amount: "100"}, {Account: "margin", Currency: "USD", Side: "C", Amount: "100"},
	}}
	id := apply(ctx, d.a, post(j)).check(t, nil, false)
	return d, id
}

const lotForBudget = "INSERT INTO deposit_lots(entity_id,institution_id,journal_id,line_no) VALUES ('issuer','client',$1,2)"

func TestBudgetReversalAndAdmission(t *testing.T) {
	for _, firstReversal := range []bool{true, false} {
		for _, rollback := range []bool{true, false} {
			d, id := budgetCollateral(t)
			execute(t, d.a, lotForBudget, id)
			a := charge(admission(t, "client", "before", "BTC", "50"))
			r := reverse("issuer", "reverse", id)
			if firstReversal {
				_, next := d.contend(t, r, a, rollback)
				if rollback {
					next.check(t, nil, false)
					expect(t, d.b, "(SELECT used=50 AND ceiling=100 FROM capacity_usage)")
					continue
				}
				next.check(t, capacity.ErrOver, false)
				expect(t, d.b, "(SELECT used=0 AND ceiling=0 FROM capacity_usage) AND NOT EXISTS(SELECT FROM budget_decisions)")
			} else {
				_, next := d.contend(t, a, r, rollback)
				next.check(t, nil, false)
				if rollback {
					expect(t, d.a, "(SELECT used=0 AND ceiling=0 FROM capacity_usage)")
				} else {
					expect(t, d.a, "(SELECT used=50 AND ceiling=0 FROM capacity_usage) AND (SELECT count(*) FROM budget_decisions)=1")
				}
			}
			apply(t.Context(), d.b, charge(admission(t, "client", "after", "BTC", "1"))).check(t, capacity.ErrOver, false)
			expect(t, d.a, "(SELECT count(*) FROM journals WHERE event_kind='REVERSAL')=1 AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='cash')")
		}
	}
}
func TestBudgetCollateralIdentity(t *testing.T) {
	d, id := budgetCollateral(t)
	ctx := t.Context()
	_, err := d.a.Exec(ctx, "INSERT INTO deposit_lots VALUES ('issuer','client',$1,1,0,0)", id)
	code(t, err, "LP005")
	execute(t, d.a, lotForBudget, id)
	for _, bad := range []string{"UPDATE deposit_lots SET institution_id='other'", "UPDATE deposit_lots SET line_no=1", "DELETE FROM deposit_lots"} {
		_, err := d.a.Exec(ctx, bad)
		code(t, err, "LP003")
	}
	_, err = d.a.Exec(ctx, "UPDATE deposit_lots SET paid=80,frozen=21")
	code(t, err, "LP005")
	newDB, second := budgetCollateral(t)
	apply(ctx, newDB.a, reverse("issuer", "correct", second)).check(t, nil, false)
	_, err = newDB.b.Exec(ctx, lotForBudget, second)
	code(t, err, "LP005")
}

func TestBudgetDepositRace(t *testing.T) {
	for _, reverseFirst := range []bool{true, false} {
		d, id := budgetCollateral(t)
		register := func(ctx context.Context, _ *postgres.Facts) (postgres.Result, error) {
			c := d.a
			if reverseFirst {
				c = d.b
			}
			_, err := c.Exec(ctx, lotForBudget, id)
			return postgres.Result{ID: id}, err
		}
		original := reverse("issuer", "void", id)
		if reverseFirst {
			_, out := d.contend(t, original, register, false)
			code(t, out.err, "LP005")
		} else {
			_, out := d.contend(t, register, original, false)
			out.check(t, nil, false)
		}
		apply(t.Context(), d.a, charge(admission(t, "client", "new", "BTC", "1"))).check(t, capacity.ErrOver, false)
	}
	d, id := budgetCollateral(t)
	execute(t, d.a, lotForBudget, id)
	freeze := func(ctx context.Context, _ *postgres.Facts) (postgres.Result, error) {
		_, err := d.a.Exec(ctx, "UPDATE deposit_lots SET frozen=95")
		return postgres.Result{ID: id}, err
	}
	_, out := d.contend(t, freeze, charge(admission(t, "client", "frozen", "BTC", "10")), false)
	out.check(t, capacity.ErrOver, false)
}

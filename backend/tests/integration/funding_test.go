//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
)

func fundingSchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d, _, _ := capacitySchema(t)
	up, down := extendSchema(t, d, "00013_funding")
	return d, up, down
}
func cashAccounts(t *testing.T, d *database, owner, currency string) {
	t.Helper()
	for _, x := range [][4]string{
		{"cash", "BANK", "bank", "main"}, {"margin", "MARGIN", owner, "cash"}, {"suspense", "CLIENT", owner, "UNALLOCATED"}, {"settle", "CLIENT", owner, "main"},
		{"exchange", "VENUE", "venue", "main"}, {"broker", "BROKER", "broker", "main"}, {"trading", "TRADING", "desk", "main"}, {"equity", "EQUITY", "desk", "main"},
	} {
		a := postgres.Account{Entity: "issuer", Key: x[0], Category: x[1], Owner: x[2], Subaccount: x[3], Currency: currency}
		apply(t.Context(), d.a, openAccount(a)).check(t, nil, false)
	}
}
func receiptProof(t *testing.T, name, currency, qty string) funding.Proof {
	return funding.Proof{Entity: "issuer", Institution: "client", Operation: name, Actor: "finance", Kind: funding.Receipt, Statement: "statement", Detail: name, At: time.Unix(100, 0), Verified: true,
		Leg: funding.Leg{Account: "cash", Counter: "suspense", Currency: currency, Amount: units(t, qty)}}
}
func registerCash(p funding.Proof) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.RecordCash(ctx, p) }
}
func cashCorrection(c funding.Correction) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.CorrectCash(ctx, c) }
}
func collateralLock(x funding.Freeze) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.FreezeDeposit(ctx, x) }
}
func depositPolicy() capacity.Policy {
	p := credit("2000000")
	p.Mode, p.CreditLine, p.Rating, p.Multiplier = capacity.Deposit, "", "A", "4"
	p.Conversions = map[string]capacity.Discount{"USD": {Rate: "1", Factor: "1"}}
	return p
}
func TestCashIdentityAndCorrections(t *testing.T) {
	d, up, down := fundingSchema(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('cash_evidence') IS NULL AND to_regclass('budget_claims') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	cashAccounts(t, d, "client", "USD")
	p := receiptProof(t, "a", "USD", "100")
	p.Verified = false
	apply(ctx, d.a, registerCash(p)).check(t, funding.ErrInvalid, false)
	p.Verified = true
	p.Institution = "other"
	apply(ctx, d.a, registerCash(p)).check(t, postgres.ErrInvalid, false)
	p.Institution = "client"
	second := p
	second.Operation = "renamed"
	id, wait := d.contend(t, registerCash(p), registerCash(second), false)
	if wait.check(t, nil, true) != id {
		t.Fatal("same statement posted twice")
	}
	second.Amount = units(t, "99.99")
	apply(ctx, d.b, registerCash(second)).check(t, postgres.ErrConflict, false)
	second.Amount = p.Amount
	second.Kind, second.Counter = funding.Deposit, "margin"
	apply(ctx, d.a, registerCash(second)).check(t, postgres.ErrConflict, false)
	second = p
	second.At = p.At.Add(time.Microsecond)
	apply(ctx, d.b, registerCash(second)).check(t, postgres.ErrConflict, false)
	second = p
	second.Detail = "b"
	apply(ctx, d.b, registerCash(second)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT count(*) FROM cash_evidence)=1 AND (SELECT count(*) FROM journals)=1 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash')=100`)
	var journal int64
	requireOK(t, d.a.QueryRow(ctx, "SELECT journal_id FROM cash_evidence WHERE id=$1", id).Scan(&journal))
	apply(ctx, d.a, reverse("issuer", "bypass", journal)).check(t, postgres.ErrConflict, false)
	x := funding.Correction{Entity: "issuer", Institution: "client", Operation: "return", Actor: "lead", EvidenceID: id, Reason: "RETURNED"}
	y := x
	y.Operation = "another"
	win, wait := d.contend(t, cashCorrection(x), cashCorrection(y), false)
	wait.check(t, postgres.ErrConflict, false)
	if apply(ctx, d.a, cashCorrection(x)).check(t, nil, true) != win {
		t.Fatal("lost correction")
	}
	x.Reason = "OTHER"
	apply(ctx, d.a, cashCorrection(x)).check(t, postgres.ErrConflict, false)
	expect(t, d.a, `(SELECT count(*) FROM journals)=2 AND (SELECT count(*) FROM cash_corrections)=1 AND
 (SELECT count(*) FROM audit_events)=2 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE balance<>0)`)
	_, err := d.a.Exec(ctx, "UPDATE cash_evidence SET amount=12")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
}

func TestCashDepositLocksAndEligibility(t *testing.T) {
	d, _, _ := fundingSchema(t)
	ctx := t.Context()
	cashAccounts(t, d, "client", "USD")
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, depositPolicy())).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	p := receiptProof(t, "a", "USD", "500000")
	p.Kind, p.Counter = funding.Deposit, "margin"
	id := apply(ctx, d.a, registerCash(p)).check(t, nil, false)
	expect(t, d.a, "(SELECT ceiling FROM capacity_usage)=2000000 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash')=500000")
	freeze := funding.Freeze{Entity: "issuer", Institution: "client", Operation: "a", Actor: "finance", EvidenceID: id, Delta: units(t, "250000")}
	winner, second := d.contend(t, collateralLock(freeze), charge(admission(t, "client", "order", "BTC", "1200000")), false)
	second.check(t, capacity.ErrOver, false)
	if apply(ctx, d.b, collateralLock(freeze)).check(t, nil, true) != winner {
		t.Fatal("freeze replay")
	}
	freeze.Operation, freeze.Delta = "excess", units(t, "250000.01")
	apply(ctx, d.b, collateralLock(freeze)).check(t, postgres.ErrConflict, false)
	expect(t, d.a, "(SELECT frozen FROM deposit_lots)=250000 AND (SELECT ceiling FROM capacity_usage)=1000000 AND (SELECT count(*) FROM deposit_freezes)=1")
	freeze.Operation, freeze.Delta = "release", units(t, "250000").Neg()
	apply(ctx, d.a, collateralLock(freeze)).check(t, nil, false)
	apply(ctx, d.a, charge(admission(t, "client", "order", "BTC", "1200000"))).check(t, nil, false)
	c := funding.Correction{Entity: "issuer", Institution: "client", Operation: "chargeback", Actor: "lead", EvidenceID: id, Reason: "RETURNED"}
	_, second = d.contend(t, cashCorrection(c), charge(admission(t, "client", "next", "BTC", "1")), false)
	second.check(t, capacity.ErrOver, false)
	expect(t, d.b, `(SELECT used=1200000 AND ceiling=0 FROM capacity_usage)
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash')=0 AND (SELECT count(*) FROM deposit_freezes)=2`)
	freeze.Operation, freeze.Delta = "blocked", units(t, "1")
	apply(ctx, d.b, collateralLock(freeze)).check(t, postgres.ErrConflict, false)
}
func TestCashManualFXAndVenue(t *testing.T) {
	d, _, _ := fundingSchema(t)
	ctx := t.Context()
	cashAccounts(t, d, "client", "USD")
	cashAccounts(t, d, "client", "EUR")
	for _, tc := range []struct {
		kind         funding.Kind
		counter, qty string
	}{
		{funding.CapitalIn, "equity", "200"}, {funding.CapitalOut, "equity", "10"}, {funding.BrokerIn, "broker", "20"},
		{funding.BrokerOut, "broker", "5"}, {funding.TopUp, "exchange", "35"}, {funding.Exchange, "trading", "100"},
	} {
		p := receiptProof(t, string(tc.kind), "USD", tc.qty)
		p.Kind, p.Counter, p.Institution = tc.kind, tc.counter, ""
		if tc.kind == funding.Exchange {
			p.Received = funding.Leg{Account: "cash", Counter: "trading", Currency: "EUR", Amount: units(t, "90")}
		}
		apply(ctx, d.a, registerCash(p)).check(t, nil, false)
	}
	expect(t, d.a, `(SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='USD')=70 AND
 (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='EUR')=90 AND
 (SELECT balance FROM ledger_accounts WHERE account_key='exchange' AND currency='USD')=35 AND
 (SELECT count(*) FROM entries)=14 AND (SELECT count(*) FROM journals)=6`)
	trial, err := postgres.New(d.b).TrialBalance(ctx, "issuer")
	if err != nil || !trial.Balanced {
		t.Fatal(trial, err)
	}
}

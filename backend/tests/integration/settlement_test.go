//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
)

func settlementSchema(t *testing.T, policy capacity.Policy) (*database, string, string) {
	t.Helper()
	d, _, _ := fundingSchema(t)
	up, down := extendSchema(t, d, "00014_settlement")
	for _, currency := range []string{"USD", "BTC", "HKD"} {
		cashAccounts(t, d, "client", currency)
	}
	for owner, r := range map[string]any{"": dailyRule("5000000"), "client": policy} {
		apply(t.Context(), d.a, limitsFor(owner, 0, r)).check(t, nil, false)
	}
	apply(t.Context(), d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	return d, up, down
}
func obligationWrite(o postgres.Obligation) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.OpenObligation(ctx, o) }
}

// Build the lower-level facts that T12 supplies. Never bypass admission,
// double-entry posting or the deferred trade/position/task constraints.
func dueTrade(t *testing.T, d *database, order, side, currency, qty, cash string) (postgres.Obligation, settlement.Key) {
	t.Helper()
	ctx := t.Context()
	a := admission(t, "client", order, "BTC", cash)
	a.Demand.Pair = "BTC/" + currency
	a.Demand.Valuation.From = currency
	a.Demand.Side = side
	a.Demand.Quantity = units(t, qty)
	if currency == "HKD" {
		a.Demand.Valuation.Rate = "0.128205128205128205"
	}
	o := postgres.Obligation{Entity: "issuer", Institution: "client", ClientOrderID: order, Actor: "trader", ReceivableAccount: "settle", PayableAccount: "settle", DueAt: time.Date(2097, 1, 1, 0, 0, 0, 0, time.UTC),
		Receivable: legs.Cash{Currency: currency, Amount: a.Demand.Cash}, Payable: legs.Cash{Currency: "BTC", Amount: a.Demand.Quantity}}
	signed := a.Demand.Quantity.Neg()
	if side == capacity.Sell {
		o.Receivable, o.Payable = o.Payable, o.Receivable
		signed = signed.Neg()
	}
	price, err := a.Demand.Cash.Div(a.Demand.Quantity, 18, 0)
	requireOK(t, err)
	id := apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		var trade int64
		err := d.a.QueryRow(ctx, `INSERT INTO customer_trades(entity_id,institution_id,client_order_id,quote_id,pair,side,quantity,price)
 VALUES('issuer','client',$1,'approved',$2,$3,$4::text::numeric,$5::text::numeric) RETURNING id`, order, a.Demand.Pair, side, qty, price.String()).Scan(&trade)
		if err != nil {
			return postgres.Result{}, err
		}
		b, err := f.Admit(ctx, a)
		if err != nil {
			return postgres.Result{}, err
		}
		lines := []postgres.Entry{
			{Account: "settle", Currency: o.Receivable.Currency, Amount: o.Receivable.Amount.String(), Side: "D"},
			{Account: "trading", Currency: o.Receivable.Currency, Amount: o.Receivable.Amount.String(), Side: "C"},
			{Account: "trading", Currency: o.Payable.Currency, Amount: o.Payable.Amount.String(), Side: "D"},
			{Account: "settle", Currency: o.Payable.Currency, Amount: o.Payable.Amount.String(), Side: "C"},
		}
		j, err := f.Post(ctx, postgres.Journal{Entity: a.Entity, Reference: order, Kind: "CUSTOMER", Purpose: "trade", Actor: o.Actor, Lines: lines})
		if err != nil {
			return postgres.Result{}, err
		}
		o.JournalID = j.ID
		_, err = d.a.Exec(ctx, `WITH event AS (
 INSERT INTO position_events(entity_id,asset,delta,customer_trade_id,journal_id,hold_id)
 SELECT 'issuer','BTC',$1::text::numeric,$2,$3,hold_id FROM budget_decisions WHERE id=$4 RETURNING id)
 INSERT INTO hedge_tasks(entity_id,asset,position_id) SELECT 'issuer','BTC',id FROM event`, signed.String(), trade, j.ID, b.ID)
		if err != nil {
			return postgres.Result{}, err
		}
		return f.OpenObligation(ctx, o)
	}).check(t, nil, false)
	return o, settlement.Key{Entity: "issuer", Institution: "client", ObligationID: id}
}

func settledState(t *testing.T, d *database, k settlement.Key, rev int64, stage, unpaid, undelivered string) settlement.Status {
	t.Helper()
	var s settlement.Status
	err := postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var err error
		s, err = f.ReadObligation(t.Context(), k)
		return err
	})
	if err != nil || s.Stage != stage || s.Revision != rev || s.Uncollected != riskUnits(t, unpaid) || s.Undelivered != riskUnits(t, undelivered) {
		t.Fatal(s, err)
	}
	return s
}
func assignCash(a settlement.Allocation) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.Allocate(ctx, a) }
}
func allocateProof(t *testing.T, d *database, k settlement.Key, reference string, rev int64, kind funding.Kind, currency, qty string) settlement.Allocation {
	t.Helper()
	p := receiptProof(t, reference, currency, qty)
	p.Kind = kind
	if kind == funding.Deposit {
		p.Counter = "margin"
	}
	id := apply(t.Context(), d.a, registerCash(p)).check(t, nil, false)
	return settlement.Allocation{Command: settlement.Command{Key: k, Operation: "apply:" + reference, Actor: "finance", Expected: rev}, EvidenceID: id, Quantity: p.Amount}
}
func correctPayment(x funding.Correction) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.CorrectPayment(ctx, x) }
}
func reviewDebt(x settlement.Review) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ReviewObligation(ctx, x)
	}
}
func TestSettlementHKDTwoReceiptsAndReturn(t *testing.T) {
	d, up, down := settlementSchema(t, credit("10000"))
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.a, "to_regclass('obligations') IS NULL AND to_regclass('cash_evidence') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	o, k := dueTrade(t, d, "order", capacity.Buy, "HKD", "0.1", "54670.2")
	if apply(ctx, d.b, obligationWrite(o)).check(t, nil, true) != k.ObligationID {
		t.Fatal("duplicate obligation")
	}
	o.Receivable.Amount = units(t, "54670.19")
	apply(ctx, d.b, obligationWrite(o)).check(t, postgres.ErrConflict, false)
	code(t, d.migrate(ctx, down), "LP007")
	s := settledState(t, d, k, 0, "WAIT_RECEIPT", "54670.2", "0.1")
	if s.OriginalNotional != "7009" || s.CapacityCurrency != "USD" {
		t.Fatal(s)
	}
	a := allocateProof(t, d, k, "one", 0, funding.Receipt, "HKD", "30000")
	id, again := d.contend(t, assignCash(a), assignCash(a), false)
	if again.check(t, nil, true) != id {
		t.Fatal("duplicate allocation")
	}
	settledState(t, d, k, 1, "PART_RECEIVED", "24670.2", "0.1")
	b := allocateProof(t, d, k, "two", 1, funding.Receipt, "HKD", "24670.2")
	apply(ctx, d.a, assignCash(b)).check(t, nil, false)
	s = settledState(t, d, k, 2, "WAIT_DELIVERY", "0", "0.1")
	if !s.Ready || s.Released {
		t.Fatal(s)
	}
	expect(t, d.b, "(SELECT used FROM capacity_usage)=7009 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=0.1")
	delivery := allocateProof(t, d, k, "delivery", 2, funding.Delivery, "BTC", "0.1")
	winner, again := d.contend(t, assignCash(delivery), assignCash(delivery), false)
	if again.check(t, nil, true) != winner {
		t.Fatal("duplicate release")
	}
	settledState(t, d, k, 3, "SETTLED", "0", "0")
	expect(t, d.a, `(SELECT used FROM capacity_usage)=0 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=0
 AND (SELECT count(*) FROM settlement_actions WHERE effect='RELEASE')=1 AND (SELECT consumed FROM daily_limits)=7009
 AND NOT EXISTS (SELECT FROM ledger_accounts WHERE category='CLIENT' AND balance<>0)`)
	x := funding.Correction{Entity: "issuer", Institution: "client", Operation: "returned", Actor: "lead", EvidenceID: b.EvidenceID, Reason: "BANK_RETURN"}
	apply(ctx, d.a, cashCorrection(x)).check(t, postgres.ErrConflict, false)
	apply(ctx, d.a, correctPayment(x)).check(t, nil, false)
	apply(ctx, d.b, correctPayment(x)).check(t, nil, true)
	x.Operation = "again"
	apply(ctx, d.a, correctPayment(x)).check(t, postgres.ErrConflict, false)
	settledState(t, d, k, 4, "REVIEW", "24670.2", "0")
	expect(t, d.b, `(SELECT used FROM capacity_usage)=7009 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=0.1
 AND (SELECT count(*) FROM settlement_actions WHERE effect='RESTORE')=1 AND (SELECT consumed FROM daily_limits)=7009
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='BTC')=-0.1
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='HKD')=30000`)
	apply(ctx, d.a, charge(admission(t, "client", "blocked", "BTC", "1"))).check(t, postgres.ErrCapacity, false)
	replacement := allocateProof(t, d, k, "replacement", 4, funding.Receipt, "HKD", "24670.2")
	apply(ctx, d.a, assignCash(replacement)).check(t, nil, false)
	settledState(t, d, k, 5, "REVIEW", "0", "0")
	review := settlement.Review{Command: settlement.Command{Key: k, Actor: "manager", Operation: "resolve", Expected: 5}, Resolve: true, Reason: "VALIDATED"}
	apply(ctx, d.a, reviewDebt(review)).check(t, postgres.ErrInvalid, false)
	review.Authorized = true
	apply(ctx, d.a, reviewDebt(review)).check(t, nil, false)
	settledState(t, d, k, 6, "SETTLED", "0", "0")
	expect(t, d.b, `(SELECT used FROM capacity_usage)=0 AND (SELECT count(*) FROM settlement_actions WHERE effect='RELEASE')=2
 AND (SELECT count(*) FROM cash_evidence WHERE kind='DELIVERY')=1 AND (SELECT consumed FROM daily_limits)=7009`)
}

func TestSettlementReverseSideAndEarlyDelivery(t *testing.T) {
	d, _, _ := settlementSchema(t, credit("1000"))
	ctx := t.Context()
	_, k := dueTrade(t, d, "reverse", capacity.Sell, "USD", "0.1", "100")
	pay := allocateProof(t, d, k, "pay", 0, funding.Delivery, "USD", "100")
	apply(ctx, d.a, assignCash(pay)).check(t, nil, false)
	s := settledState(t, d, k, 1, "REVIEW", "0.1", "0")
	if s.Review != "EARLY_DELIVERY" || s.Ready {
		t.Fatal(s)
	}
	incoming := allocateProof(t, d, k, "in", 1, funding.Receipt, "BTC", "0.1")
	apply(ctx, d.b, assignCash(incoming)).check(t, nil, false)
	expect(t, d.b, "(SELECT used FROM capacity_usage)=100 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=-0.1")
	review := settlement.Review{Command: settlement.Command{Key: k, Actor: "manager", Operation: "resolve", Expected: 2}, Resolve: true, Authorized: true, Reason: "VALIDATED"}
	apply(ctx, d.a, reviewDebt(review)).check(t, nil, false)
	settledState(t, d, k, 3, "SETTLED", "0", "0")
	expect(t, d.b, "(SELECT used FROM capacity_usage)=0 AND (SELECT net_qty FROM budget_heads WHERE asset='BTC')=0 AND (SELECT consumed FROM daily_limits)=100")
}

func TestSettlementConcurrency(t *testing.T) {
	d, _, _ := settlementSchema(t, credit("1000"))
	ctx := t.Context()
	_, k := dueTrade(t, d, "order", capacity.Buy, "USD", "0.1", "100")
	_, k2 := dueTrade(t, d, "order2", capacity.Buy, "USD", "0.1", "100")
	a := allocateProof(t, d, k, "shared", 0, funding.Receipt, "USD", "100")
	a.Quantity = units(t, "60")
	b := a
	b.Key = k2
	b.Operation = "other"
	_, waiter := d.contend(t, assignCash(a), assignCash(b), false)
	waiter.check(t, postgres.ErrConflict, false)
	settledState(t, d, k, 1, "PART_RECEIVED", "40", "0.1")
	settledState(t, d, k2, 0, "WAIT_RECEIPT", "100", "0.1")
	left := allocateProof(t, d, k, "left", 1, funding.Receipt, "USD", "40")
	right := allocateProof(t, d, k, "right", 1, funding.Receipt, "USD", "40")
	_, waiter = d.contend(t, assignCash(left), assignCash(right), false)
	waiter.check(t, postgres.ErrConflict, false)
	right.Expected = 2
	apply(ctx, d.a, assignCash(right)).check(t, settlement.ErrInvalid, false)
	expect(t, d.b, `(SELECT sum(delta) FROM settlement_actions)=100 AND (SELECT balance FROM ledger_accounts WHERE account_key='suspense' AND currency='USD')=-80
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='USD')=180 AND (SELECT used FROM capacity_usage)=200`)
	wrong := allocateProof(t, d, k2, "bad", 0, funding.Receipt, "HKD", "25")
	apply(ctx, d.a, assignCash(wrong)).check(t, postgres.ErrInvalid, false)
	b.Quantity = units(t, "40")
	apply(ctx, d.a, assignCash(b)).check(t, nil, false)
	correction := funding.Correction{Entity: "issuer", Institution: "client", Operation: "back", Actor: "lead", EvidenceID: a.EvidenceID, Reason: "RETURNED"}
	apply(ctx, d.a, correctPayment(correction)).check(t, nil, false)
	settledState(t, d, k, 3, "REVIEW", "60", "0.1")
	settledState(t, d, k2, 2, "REVIEW", "100", "0.1")
}
func TestSettlementDepositNotCashTwice(t *testing.T) {
	d, _, _ := settlementSchema(t, depositPolicy())
	ctx := t.Context()
	p := receiptProof(t, "seed", "USD", "100")
	p.Kind, p.Counter = funding.Deposit, "margin"
	id := apply(ctx, d.a, registerCash(p)).check(t, nil, false)
	_, k := dueTrade(t, d, "debit", capacity.Buy, "USD", "0.1", "90")
	x := settlement.Allocation{Command: settlement.Command{Key: k, Operation: "offset", Actor: "finance"}, Quantity: units(t, "90"), EvidenceID: id}
	apply(ctx, d.a, assignCash(x)).check(t, postgres.ErrInvalid, false)
	x.DepositApproved = true
	freeze := funding.Freeze{Entity: "issuer", Institution: "client", EvidenceID: id, Operation: "locked", Actor: "finance", Delta: units(t, "20")}
	_, wait := d.contend(t, collateralLock(freeze), assignCash(x), false)
	wait.check(t, postgres.ErrConflict, false)
	freeze.Operation, freeze.Delta = "unlocked", freeze.Delta.Neg()
	apply(ctx, d.a, collateralLock(freeze)).check(t, nil, false)
	allocation := apply(ctx, d.a, assignCash(x)).check(t, nil, false)
	expect(t, d.a, `(SELECT used=90 AND ceiling=40 FROM capacity_usage) AND (SELECT paid FROM deposit_lots)=90
 AND (SELECT count(*) FROM cash_evidence)=1 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='USD')=100`)
	apply(ctx, d.b, charge(admission(t, "client", "blocked", "BTC", "1"))).check(t, capacity.ErrOver, false)
	correction := settlement.Correction{Command: settlement.Command{Key: k, Operation: "return", Actor: "lead", Expected: 1}, AllocationID: allocation, EvidenceID: id, Reason: "CORRECT"}
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.CorrectAllocation(ctx, correction)
	}).check(t, nil, false)
	expect(t, d.b, `(SELECT used=90 AND ceiling=400 FROM capacity_usage) AND (SELECT paid FROM deposit_lots)=0
 AND (SELECT balance FROM ledger_accounts WHERE account_key='cash' AND currency='USD')=100 AND (SELECT consumed FROM daily_limits)=90`)
}

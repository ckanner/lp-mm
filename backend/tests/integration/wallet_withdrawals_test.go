//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
)

// withdrawals is this process with a provider for some of the rails.
func (c *customers) withdrawals(rails ...string) withdrawals.Service {
	targets := c.payees()
	out := withdrawals.Service{Store: c.store, Rails: map[string]bool{}, Funds: c.Service, Target: targets.Entry, Gate: targets.Gate}
	for _, rail := range rails {
		out.Rails[rail] = true
	}
	return out
}

func customer(uid string) walletauth.Session { return walletauth.Session{UID: uid, Verified: true} }

func refusedWith(err error, code string) bool {
	refusal, ok := errors.AsType[walletauth.Refusal](err)
	return ok && refusal.Code == code
}

func TestWithdrawalPreview(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	d.cashflows(t)
	c := openCustomers(t, d.b, walletKey(1))
	desk, who := c.withdrawals("TRC20", "SOL", "USD_SWIFT"), customer("u1")
	d.run(t, "SELECT test_publish('fees-3','WITHDRAW_FEES','USD_SWIFT/OUR',"+policyFees("40.5", "0.0015", "200", "50000")+")")
	ask := func(rail, bearer, amount string) withdrawals.Ask {
		return withdrawals.Ask{Rail: rail, Bearer: bearer, Amount: amount}
	}
	costs := func(name string, a withdrawals.Ask, want string) {
		t.Helper()
		got, err := desk.Preview(t.Context(), who, a)
		if answered(t, err, ""); got.Requested.String()+" "+got.Fee.String()+" "+got.Net.String()+" "+got.Least.String()+" "+got.Most.String() != want {
			t.Error(name, got.Requested, got.Fee, got.Net, got.Least, got.Most)
		}
	}
	refuses := func(name, want string, a withdrawals.Ask) {
		t.Helper()
		if _, err := desk.Preview(t.Context(), who, a); !refusedWith(err, want) {
			t.Error(name, err)
		}
	}
	chain := ask("TRC20", "", "100")
	facts := d.facts(t)
	costs("a chain", chain, "100 1.1 98.9 10 50000")
	costs("shared charges", ask("USD_SWIFT", "SHA", "1000"), "1000 25 975 100 50000")
	costs("our charges", ask("USD_SWIFT", "OUR", "1000"), "1000 42 958 200 50000")
	refuses("nobody has said what it costs", "WITHDRAWALS_HALTED", ask("SOL", "", "100"))
	refuses("nobody pays on it", "WITHDRAWALS_HALTED", ask("ERC20", "", "100"))
	refuses("too little", "AMOUNT_BELOW_MINIMUM", ask("TRC20", "", "9.99"))
	refuses("too much", "AMOUNT_ABOVE_MAXIMUM", ask("TRC20", "", "50000.01"))
	if d.facts(t) != facts {
		t.Error("a preview leaves something behind")
	}

	// The newest fee counts at once, and that of somebody else never does.
	d.run(t, "SELECT test_publish('fees-4','WITHDRAW_FEES','TRC20',"+policyFees("2", "0", "20", "60000")+")")
	d.past(t, "INSERT INTO withdraw_fee_policies SELECT (jsonb_populate_record(f,'{\"entity_id\":\"other\",\"revision\":9,\"fixed_fee\":7}')).* FROM withdraw_fee_policies f WHERE f.rail='TRC20' AND f.revision=1")
	costs("a new fee", chain, "100 2 98 20 60000")

	// What stops the request stops the preview too.
	d.past(t, "INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x','w2','USDT','OWED',5)")
	costs("another customer owes", chain, "100 2 98 20 60000")
	d.past(t, "UPDATE wallet_overpayments SET wallet_account_id='w1'")
	refuses("owing", "OUTSTANDING_DUE", chain)
	d.past(t, "DELETE FROM wallet_overpayments")
	d.run(t, "SELECT test_stop('stop-1','WALLET_CONTROL','WITHDRAWAL',jsonb_build_object('halted','true'))")
	d.past(t, "INSERT INTO wallet_controls SELECT (jsonb_populate_record(c,'{\"entity_id\":\"other\",\"halted\":false}')).* FROM wallet_controls c WHERE c.control='WITHDRAWAL'")
	refuses("stopped", "WITHDRAWALS_HALTED", chain)
	d.run(t, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
	refuses("suspended", "ACCOUNT_SUSPENDED", chain)
	who = customer("u2")
	d.past(t, "DELETE FROM wallet_accounts WHERE uid='u2'")
	refuses("no account", "KYC_REQUIRED", chain)
}

func TestWithdrawalReads(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	d.cashflows(t)
	c := openCustomers(t, d.b, walletKey(1))
	desk, mine := c.withdrawals(), customer("u1")
	d.run(t, byItself("W-x1"), walletRequest("W-x2", "client-x2")+walletManual("W-x2"))
	one, err := desk.Read(t.Context(), mine, "W-x1")
	if requireOK(t, err); one.ID != "W-x1" || one.Number != "client-W-x1" || one.Rail != "TRC20" || one.Bearer != "" || one.Currency != "USDT" || one.Shown != tronAddress ||
		one.Requested.String() != "1000" || one.Fee.String() != "2" || one.Net.String() != "998" || one.Settled.String() != "0" || one.Detail() != "PENDING_PAYOUT" || one.Failure != "" ||
		time.Since(one.CreatedAt) > time.Minute || !one.CompletedAt.IsZero() {
		t.Error("wrong order", one.Net, one.Status)
	}
	if again, err := desk.Lookup(t.Context(), mine, "client-W-x1"); err != nil || again != one {
		t.Error("another order under the number", err)
	}
	if two, err := desk.Lookup(t.Context(), mine, "client-x2"); err != nil || two.ID != "W-x2" || two.Detail() != "PENDING_REVIEW" {
		t.Error("the second one", err)
	}
	other := func(table, change string) string {
		return "INSERT INTO " + table + " SELECT (jsonb_populate_record(x,'{\"entity_id\":\"other\"" + change + "}')).* FROM " + table + " x WHERE x.wallet_account_id='w1'"
	}
	d.past(t, other("wallet_accounts", "")+";"+other("wallet_beneficiaries", "")+";"+other("wallet_withdrawals", `,"withdrawal_id":"W-x9"`)+" AND x.withdrawal_id='W-x2'")
	// Neither number stands for the other one, and nobody else finds it.
	for name, find := range map[string]func() (withdrawals.Order, error){
		"by the wrong number":     func() (withdrawals.Order, error) { return desk.Read(t.Context(), mine, "client-W-x1") },
		"by the other number":     func() (withdrawals.Order, error) { return desk.Lookup(t.Context(), mine, "W-x1") },
		"of another organization": func() (withdrawals.Order, error) { return desk.Read(t.Context(), mine, "W-x9") },
		"of another customer":     func() (withdrawals.Order, error) { return desk.Read(t.Context(), customer("u2"), "W-x1") },
		"number of somebody else": func() (withdrawals.Order, error) { return desk.Lookup(t.Context(), customer("u2"), "client-W-x1") },
	} {
		if _, err := find(); !refusedWith(err, "NOT_FOUND") {
			t.Error(name, err)
		}
	}
	d.past(t, "UPDATE wallet_withdrawals SET status='PARTIAL_REFUNDED',settled=598,charged_fee=1.2,released=400.8,remaining_frozen=0,returned=98,failure_reason='NETWORK_REJECTED',completed_at='2026-01-02T03:04:05Z' WHERE withdrawal_id='W-x1';"+
		"UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='b1'")
	one, err = desk.Read(t.Context(), mine, "W-x1")
	if requireOK(t, err); one.Settled.String()+" "+one.Charged.String()+" "+one.Refunded.String()+" "+one.Returned.String() != "598 1.2 400.8 98" || one.Detail() != "PARTIAL_REFUNDED" || one.Failure != "NETWORK_REJECTED" ||
		!one.CompletedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) || one.Shown != tronAddress {
		t.Error("paid in part", one.Settled, one.Charged, one.Refunded, one.Returned, one.CompletedAt)
	}
}

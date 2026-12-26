//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// submitters are two customers who can do everything. Each has 10000 USDT, w1 has 5000
// USD as well, and nobody has published limits for USD.
func (d *walletTables) submitters(t *testing.T) (one, two *client) {
	t.Helper()
	d.quotas(t)
	d.run(t, walletArrival("w1", "t30", "USD", "USD_ABA", "tx30", "5000", "DEPOSIT")+walletDeposit("d30", "t30", "'w1'", "USD", "USD_ABA", "5000"), walletStep("deposit", "d30", "KYT_PENDING", walletFinal("USD")),
		postWallet("WALLET_DEPOSIT", "d30", "credit", "USD", "D wallet:bank 5000", "C wallet:w1 5000")+walletStep("deposit", "d30", "AVAILABLE", "kyt_result='PASSED',name_result='MATCHED',journal_id="+journalOf("WALLET_DEPOSIT", "d30", "credit")),
		"SELECT test_publish('fees-5','WITHDRAW_FEES','USD_SWIFT/OUR',"+policyFees("40", "0", "200", "50000")+"),test_publish('fees-6','WITHDRAW_FEES','ERC20',"+policyFees("5", "0", "10", "50000")+")")
	c := openCustomers(t, d.b, walletKey(1))
	one, two = c.payer(t, d, 3, "one@example.test"), c.payer(t, d, 4, "two@example.test")
	d.past(t, "DELETE FROM wallet_beneficiaries;DELETE FROM wallet_accounts WHERE wallet_account_id IN ('w3','w4');UPDATE wallet_accounts SET uid='"+one.pass.Session.UID+"' WHERE wallet_account_id='w1';UPDATE wallet_accounts SET uid='"+two.pass.Session.UID+"' WHERE wallet_account_id='w2'")
	return one, two
}

var everyRail = []string{"USD_ABA", "USD_SWIFT", "TRC20", "ERC20", "SOL"}

// trusts saves a target that somebody has verified long ago.
func (c *client) trusts(t *testing.T, number string, to payees.Target) string {
	t.Helper()
	id := c.saves(t, number, to).ID
	c.d.past(t, "UPDATE wallet_beneficiaries SET verified_at=now()-interval '25 hours',verified_by='reviewer' WHERE beneficiary_id='"+id+"'")
	return id
}

// wants asks for a payment to a saved target.
func (c *client) wants(t *testing.T, number, amount, payee string) withdrawals.Request {
	t.Helper()
	return withdrawals.Request{Number: number, Amount: amount, FeeRevision: 1, Payee: payee, Contact: "ann@example.test", FundPassword: ports.NewSecret(fundPassword), Code: c.code(t)}
}

// fees is the number of the terms that a rail has now.
func (d *walletTables) fees(t *testing.T, rail, bearer string) (revision int64) {
	t.Helper()
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT coalesce(max(revision),0) FROM withdraw_fee_policies WHERE entity_id='issuer' AND rail=$1 AND coalesce(charge_bearer,'')=$2", rail, bearer).Scan(&revision))
	return revision
}

// typed asks for a payment to a target that is written into the request.
func (c *client) typed(t *testing.T, number, amount string, to payees.Target) withdrawals.Request {
	t.Helper()
	out := c.wants(t, number, amount, "")
	out.Target, out.FeeRevision = to, c.d.fees(t, to.Rail, "")
	return out
}

func (c *client) submit(t *testing.T, in withdrawals.Request) (withdrawals.Order, error) {
	t.Helper()
	return c.withdrawals(everyRail...).Submit(t.Context(), from(c.n), c.pass.Session, in)
}

func (c *client) accepted(t *testing.T, in withdrawals.Request) withdrawals.Order {
	t.Helper()
	out, err := c.submit(t, in)
	answered(t, err, "")
	return out
}

// judgement is the last event of an order.
func (d *walletTables) judgement(t *testing.T, id string) (out string) {
	t.Helper()
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT to_status||' '||array_to_string(reasons,',')||' '||coalesce(policy_version,0) FROM wallet_withdrawal_events WHERE withdrawal_id=$1 ORDER BY revision DESC LIMIT 1", id).Scan(&out))
	return out
}

func TestWithdrawalSubmit(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, _ := d.submitters(t)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	in := one.wants(t, "N1", "1000.00", b1)
	first := one.accepted(t, in)
	if !strings.HasPrefix(first.ID, "W-") || first.Number != "N1" || first.Requested.String() != "1000" || first.Fee.String() != "2" || first.Net.String() != "998" || first.Currency != "USDT" || first.Rail != "TRC20" || first.Bearer != "" ||
		first.Shown != payeeTron || first.Status != "PENDING_PAYOUT" || first.Settled.Sign() != 0 || time.Since(first.CreatedAt) > time.Minute {
		t.Error("another order", first.ID, first.Status, first.Net)
	}
	// Everything of it is there at once: the money, both events and the share of the limits.
	expect(t, d.a, "(SELECT (remaining_frozen,contact_email_masked,beneficiary_id,fee_revision,revision)=(1000,'a***@example.test',$2,1,2) FROM wallet_withdrawals WHERE withdrawal_id=$1)", first.ID, b1)
	expect(t, d.a, "(SELECT array_agg(concat_ws('/',revision,from_status,to_status,actor) ORDER BY revision)=ARRAY['1/FROZEN_EVALUATING/wallet-withdrawals','2/FROZEN_EVALUATING/PENDING_PAYOUT/wallet-withdrawals'] FROM wallet_withdrawal_events WHERE withdrawal_id=$1)", first.ID)
	expect(t, d.a, "(SELECT (wallet_account_id,currency,amount,policy_version,released_at IS NULL)=('w1','USDT',1000,1,true) FROM withdraw_quota_reservations WHERE withdrawal_id=$1)", first.ID)
	expect(t, d.a, "(SELECT array_agg(side||' '||account_key||' '||trim_scale(amount) ORDER BY side)=ARRAY['C wallet:w1:frozen 1000','D wallet:w1 1000'] FROM entries WHERE journal_id=(SELECT id FROM journals WHERE event_kind='WALLET_WITHDRAW_FREEZE' AND reference=$1 AND purpose='freeze'))", first.ID)
	expect(t, d.a, "(SELECT array_agg(-balance ORDER BY account_key)=ARRAY[9000,1000]::numeric[] FROM ledger_accounts WHERE owner_key='w1' AND currency='USDT' AND subaccount IN ('wallet_available','wallet_withdraw_frozen'))")
	expect(t, d.a, "(SELECT (kind,succeeded,reason_code)=('WITHDRAWAL_REQUEST',true,'') FROM wallet_security_events ORDER BY event_id DESC LIMIT 1) AND (SELECT count(*)=0 FROM wallet_payouts)")
	// The same request gives the same order, with a code that is used and whatever else is wrong now.
	in.FundPassword, in.Amount = ports.NewSecret(customerPassword), "1000"
	d.past(t, "UPDATE wallet_accounts SET status='SUSPENDED'")
	if again := one.accepted(t, in); again != first {
		t.Error("another order for the same request")
	}
	if found, err := one.withdrawals().Lookup(t.Context(), one.pass.Session, "N1"); err != nil || found != first {
		t.Error("the lookup finds another order", err)
	}
	d.past(t, "UPDATE wallet_accounts SET status='ACTIVE'")

	// Typed for once: a person looks, and it is of no list.
	once := one.accepted(t, one.typed(t, "N2", "100", payeeChain("TRC20", payeeTron)))
	if got := d.judgement(t, once.ID); got != "PENDING_REVIEW TARGET_UNVERIFIED 1" || once.Status != "PENDING_REVIEW" || once.Shown != first.Shown {
		t.Error("typed for once", got, once.Shown)
	}
	expect(t, d.a, "(SELECT NOT saved AND client_beneficiary_id IS NULL AND b.intent_hmac IS NULL FROM wallet_beneficiaries b JOIN wallet_withdrawals w USING(entity_id,beneficiary_id) WHERE withdrawal_id=$1) AND (SELECT count(*)=1 FROM withdraw_quota_reservations)", once.ID)

	var unsaved string
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT beneficiary_id FROM wallet_withdrawals WHERE withdrawal_id=$1", once.ID).Scan(&unsaved))
	_, err := one.submit(t, one.wants(t, "N3", "100", unsaved))
	answered(t, err, "NOT_FOUND")

	// Typed and saved with the link of its letter, which is good for this once.
	saves := func(number string, to payees.Target) withdrawals.Request {
		t.Helper()
		link := one.confirmed(t, to)
		out := one.typed(t, number, "300", to)
		out.Save, out.Label, out.Token = true, "mine", link
		if to.Rail == "USD_SWIFT" {
			out.Bearer, out.FeeRevision = "OUR", d.fees(t, to.Rail, "OUR")
		}
		return out
	}
	wire := saves("N3", payeeWire)
	saved := one.accepted(t, wire)
	if got := d.judgement(t, saved.ID); got != "PENDING_REVIEW NO_LIMITS,GLOBAL_NOT_ASSESSED,TARGET_UNVERIFIED 0" || saved.Bearer != "OUR" || saved.Fee.String() != "40" || saved.Shown != "****F00D" {
		t.Error("typed and saved", got, saved.Fee, saved.Shown)
	}
	expect(t, d.a, "(SELECT consumed_at IS NOT NULL FROM wallet_email_tokens WHERE purpose='VERIFY_BENEFICIARY' ORDER BY created_at DESC LIMIT 1)")
	list, err := one.payees().List(t.Context(), one.pass.Session, "", 0)
	if requireOK(t, err); len(list.Items) != 2 || list.Items[0].Label != "mine" || list.Items[0].Number != "" || list.Items[0].Shown != "****F00D" || list.Items[1].ID != b1 {
		t.Error("the saved target is of no list", len(list.Items))
	}
	wire.Number, wire.Code = "N4", one.code(t)
	_, err = one.submit(t, wire)
	answered(t, err, "TOKEN_INVALID")

	// The same place once more: the old record stays as it is, and a person looks all the same.
	d.past(t, "UPDATE wallet_beneficiaries SET verified_at=now()-interval '25 hours',verified_by='reviewer'")
	next := saves("N4", payeeWire)
	next.Label = "another label" // It is no part of the link.
	reused := one.accepted(t, next)
	if got := d.judgement(t, reused.ID); got != "PENDING_REVIEW NO_LIMITS,GLOBAL_NOT_ASSESSED,TARGET_UNVERIFIED 0" {
		t.Error("saved once more", got)
	}
	expect(t, d.a, "(SELECT count(DISTINCT beneficiary_id)=1 FROM wallet_withdrawals WHERE rail='USD_SWIFT') AND (SELECT count(*)=2 FROM wallet_beneficiaries WHERE saved AND wallet_account_id='w1')")
	other := payeeWire
	other.Holder = "Eve Example"
	_, err = one.submit(t, saves("N5", other))
	answered(t, err, "BENEFICIARY_EXISTS")

	// The staff open what was asked for with the key of the reviews, and nobody else does.
	expect(t, d.a, "(SELECT count(*)=0 FROM wallet_withdrawals WHERE encode(request_cipher,'escape') ~ 'example|"+payeeTron+"|F00D')")
	expect(t, d.a, "(SELECT count(DISTINCT intent_hmac)=4 FROM wallet_withdrawals)")
}

// Whatever is missing, a refusal leaves the number free, the money where it is, and
// both proofs unused.
func TestWithdrawalRefused(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, two := d.submitters(t)
	b1, b2 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron)), one.trusts(t, "T2", payeeWire)
	theirs := two.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	link := one.confirmed(t, payeeChain("ERC20", payeeEther))
	kept := func() (out string) {
		t.Helper()
		requireOK(t, d.a.QueryRow(t.Context(), "SELECT concat_ws('|',(SELECT count(*) FROM journals),(SELECT string_agg(account_key||currency||balance,',' ORDER BY account_key,currency) FROM ledger_accounts),(SELECT count(*) FROM wallet_withdrawals),(SELECT count(*) FROM wallet_withdrawal_events),"+
			"(SELECT count(*) FROM withdraw_quota_reservations),(SELECT count(*) FROM wallet_beneficiaries),(SELECT count(*) FROM wallet_email_tokens WHERE consumed_at IS NOT NULL),(SELECT string_agg(last_step::text,',') FROM wallet_totp_factors WHERE status='ACTIVE'))").Scan(&out))
		return out
	}
	refuse := func(name, want, reason string, in withdrawals.Request) {
		t.Helper()
		before := kept()
		_, err := one.submit(t, in)
		answered(t, err, want)
		if kept() != before {
			t.Fatal(name, "left something behind")
		}
		_, err = one.withdrawals().Lookup(t.Context(), one.pass.Session, in.Number)
		answered(t, err, "NOT_FOUND")
		if reason != "" {
			expect(t, d.a, "(SELECT kind='WITHDRAWAL_REQUEST' AND NOT succeeded AND reason_code='"+reason+"' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
		}
		d.past(t, "DELETE FROM wallet_login_guards")
	}
	asks := func(change func(*withdrawals.Request)) withdrawals.Request {
		t.Helper()
		in := one.wants(t, "N1", "100", b1)
		change(&in)
		return in
	}
	secret := ports.NewSecret
	refuse("wrong password", "FUND_PASSWORD_INVALID", "BAD_FUND_PASSWORD", asks(func(in *withdrawals.Request) { in.FundPassword = secret(customerPassword) }))
	refuse("wrong code", "OTP_INVALID", "BAD_CODE", asks(func(in *withdrawals.Request) { in.Code = secret("000000") }))
	refuse("no such target", "NOT_FOUND", "NOT_FOUND", asks(func(in *withdrawals.Request) { in.Payee = "nothing" }))
	refuse("the target of somebody else", "NOT_FOUND", "NOT_FOUND", asks(func(in *withdrawals.Request) { in.Payee = theirs }))
	refuse("a bearer for a chain", "INVALID_REQUEST", "INVALID_REQUEST", asks(func(in *withdrawals.Request) { in.Bearer = "SHA" }))
	refuse("a wire without a bearer", "INVALID_REQUEST", "INVALID_REQUEST", asks(func(in *withdrawals.Request) { in.Payee = b2 }))
	refuse("fees of another day", "FEE_CHANGED", "FEE_CHANGED", asks(func(in *withdrawals.Request) { in.FeeRevision = 2 }))
	refuse("too little", "AMOUNT_BELOW_MINIMUM", "AMOUNT_BELOW_MINIMUM", asks(func(in *withdrawals.Request) { in.Amount = "9.999999" }))
	refuse("too much", "AMOUNT_ABOVE_MAXIMUM", "AMOUNT_ABOVE_MAXIMUM", asks(func(in *withdrawals.Request) { in.Amount = "50000.000001" }))
	refuse("more than there is", "INSUFFICIENT_BALANCE", "INSUFFICIENT_BALANCE", asks(func(in *withdrawals.Request) { in.Amount = "10000.000001" }))
	refuse("no such address", "TARGET_INVALID", "TARGET_INVALID", asks(func(in *withdrawals.Request) { in.Payee, in.Target = "", payeeChain("TRC20", contracts["TRC20"]) }))
	typed := func(change func(*withdrawals.Request)) withdrawals.Request {
		t.Helper()
		in := one.typed(t, "N1", "100", payeeChain("ERC20", payeeEther))
		in.Save, in.Label, in.Token = true, "mine", link
		change(&in)
		return in
	}
	refuse("no link", "TOKEN_INVALID", "BAD_TOKEN", typed(func(in *withdrawals.Request) { in.Token = secret("nothing") }))
	refuse("the link of another target", "TOKEN_INVALID", "BAD_TOKEN", typed(func(in *withdrawals.Request) { in.Target = payeeACH }))
	// What the customer, the target or everybody lacks.
	for _, k := range []struct{ name, want, reason, on, off string }{
		{"suspended", "ACCOUNT_SUSPENDED", "", "UPDATE wallet_accounts SET status='SUSPENDED'", "UPDATE wallet_accounts SET status='ACTIVE'"},
		{"cooling", "SECURITY_COOLDOWN", "", "UPDATE wallet_security_cooldowns SET created_at=created_at+interval '40 hours'", "UPDATE wallet_security_cooldowns SET created_at=created_at-interval '40 hours'"},
		{"no address", "EMAIL_UNVERIFIED", "", "UPDATE wallet_users SET email_verified_at=NULL", "UPDATE wallet_users SET email_verified_at=now()"},
		{"owing", "OUTSTANDING_DUE", "OUTSTANDING_DUE", "INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x','w1','USD','OWED',5)", "DELETE FROM wallet_overpayments"},
		{"stopped", "WITHDRAWALS_HALTED", "WITHDRAWALS_HALTED", "UPDATE wallet_controls SET halted=true WHERE control='WITHDRAWAL'", "UPDATE wallet_controls SET halted=false WHERE control='WITHDRAWAL'"},
		{"nothing booked in this currency yet", "INSUFFICIENT_BALANCE", "INSUFFICIENT_BALANCE", "UPDATE ledger_accounts SET owner_key='w9' WHERE account_key='wallet:w1:frozen' AND currency='USDT'", "UPDATE ledger_accounts SET owner_key='w1' WHERE account_key='wallet:w1:frozen' AND currency='USDT'"},
		{"deleted", "NOT_FOUND", "NOT_FOUND", "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='" + b1 + "'", "UPDATE wallet_beneficiaries SET deleted_at=NULL WHERE beneficiary_id='" + b1 + "'"},
		{"closed by the staff", "TARGET_INVALID", "TARGET_REVOKED", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE beneficiary_id='" + b1 + "'", ""},
	} {
		d.past(t, k.on)
		refuse(k.name, k.want, k.reason, asks(func(*withdrawals.Request) {}))
		d.past(t, k.off)
	}
	// Nor may the customer type or save the closed place again, also once it is deleted.
	refuse("typed again", "TARGET_INVALID", "TARGET_REVOKED", asks(func(in *withdrawals.Request) { in.Payee, in.Target = "", payeeChain("TRC20", payeeTron) }))
	d.past(t, "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='"+b1+"'")
	tron := one.confirmed(t, payeeChain("TRC20", payeeTron))
	_, err := one.payees().Add(t.Context(), from(one.n), one.pass.Session, one.asks(t, "T9", payeeChain("TRC20", payeeTron), tron))
	answered(t, err, "TARGET_INVALID")
	d.past(t, "UPDATE wallet_beneficiaries SET deleted_at=NULL WHERE beneficiary_id='"+b1+"'")
	list, err := one.payees().List(t.Context(), one.pass.Session, "", 0)
	if requireOK(t, err); len(list.Items) != 1 || list.Items[0].ID != b2 {
		t.Error("a closed target is offered", len(list.Items))
	}
	// Nobody else goes there either, and nobody is told more than that.
	_, err = two.submit(t, two.wants(t, "N1", "100", theirs))
	answered(t, err, "TARGET_INVALID")

	// Whatever takes a write back takes everything back with it.
	for _, table := range []string{"wallet_beneficiaries", "journals", "entries", "wallet_withdrawals", "wallet_withdrawal_events", "wallet_security_events"} {
		_, err := d.a.Exec(t.Context(), "CREATE FUNCTION no_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no' USING ERRCODE='LP003'; END $$;CREATE TRIGGER no_order AFTER INSERT ON "+table+" FOR EACH ROW EXECUTE FUNCTION no_order()")
		requireOK(t, err)
		refuse(table, "UNAVAILABLE", "", typed(func(*withdrawals.Request) {}))
		_, err = d.a.Exec(t.Context(), "DROP FUNCTION no_order() CASCADE")
		requireOK(t, err)
	}
	// After all of this the very same request is still good.
	one.accepted(t, typed(func(*withdrawals.Request) {}))
}

// Every rail takes an order. A saved target is the same one in whichever way its names are
// written, and without limits somebody hears of it.
func TestWithdrawalRails(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, _ := d.submitters(t)
	d.run(t, "SELECT test_publish('fees-7','WITHDRAW_FEES','USD_ABA',"+policyFees("1", "0", "10", "50000")+"),test_publish('fees-8','WITHDRAW_FEES','SOL',"+policyFees("1", "0", "10", "50000")+")")
	out := logs(t)
	for i, to := range []payees.Target{payeeACH, payeeWire, payeeChain("ERC20", payeeEther), payeeChain("TRC20", payeeTron), payeeChain("SOL", payeeSol)} {
		in := one.wants(t, fmt.Sprint("N", i), "200", one.trusts(t, fmt.Sprint("T", i), to))
		want := "PENDING_PAYOUT  1"
		if in.FeeRevision = d.fees(t, to.Rail, ""); to.Currency() == "USD" {
			want = "PENDING_REVIEW NO_LIMITS,GLOBAL_NOT_ASSESSED 0"
		}
		if to.Rail == "USD_SWIFT" {
			in.Bearer, in.FeeRevision = "OUR", d.fees(t, to.Rail, "OUR")
		}
		got := one.accepted(t, in)
		if judged := d.judgement(t, got.ID); judged != want || got.Rail != to.Rail || got.Currency != to.Currency() {
			t.Error(to.Rail, judged)
		}
	}
	if n := strings.Count(out.String(), "没有发布自动放行额度"); n != 2 {
		t.Error("nobody hears that USD has no limits", n)
	}
	jose := payeeACH
	jose.Holder, jose.Number = "Jos\u00e9 Example", "00987654321"
	old := one.trusts(t, "T9", jose)
	for i, name := range []string{"Jose\u0301 Example", "Jos\u00e9  Example"} {
		jose.Holder = name
		link := one.confirmed(t, jose)
		in := one.typed(t, fmt.Sprint("J", i), "200", jose)
		in.Save, in.Label, in.Token = true, "mine", link
		expect(t, d.a, "(SELECT beneficiary_id=$2 FROM wallet_withdrawals WHERE withdrawal_id=$1)", one.accepted(t, in).ID, old)
	}
}

// The staff close a place for everybody, by whichever record they have found it, and under
// whichever key. Until it can be compared nobody is paid.
func TestWithdrawalClosedPlace(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one, two := d.submitters(t)
	tron := payeeChain("TRC20", payeeTron)
	// Both have saved it, and neither has heard of the other.
	one.saves(t, "T0", payeeACH)
	two.saves(t, "T0", payeeACH)
	b1, b2 := one.trusts(t, "T1", tron), two.trusts(t, "T1", tron)
	expect(t, d.a, "(SELECT count(*)=2 AND count(DISTINCT target_hmac)=1 AND count(DISTINCT intent_hmac)=2 FROM wallet_beneficiaries WHERE rail='TRC20')")
	// The first of a list, and whether there are more.
	first := func(who *client) (string, error) {
		page, err := who.payees().List(ctx, who.pass.Session, "", 1)
		if err != nil || len(page.Items) != 1 {
			return "", err
		}
		return page.Items[0].Number + map[bool]string{true: "", false: " and more"}[page.Next == ""], nil
	}
	for _, who := range []*client{one, two} {
		if got, err := first(who); err != nil || got != "T1 and more" {
			t.Error("the list before", got, err)
		}
	}
	mine, theirs := one.accepted(t, one.wants(t, "N1", "100", b1)).ID, two.accepted(t, two.wants(t, "N1", "100", b2)).ID
	once := one.accepted(t, one.typed(t, "N2", "100", tron)).ID
	blocks := func(id string) (string, error) {
		var got []string
		err := postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) (err error) {
			got, err = f.WithdrawalBlocks(ctx, "issuer", id, withdrawals.ToSend)
			return err
		})
		return strings.Join(got, " "), err
	}
	// The one that was typed for once.
	d.past(t, "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE beneficiary_id=(SELECT beneficiary_id FROM wallet_withdrawals WHERE withdrawal_id='"+once+"')")
	closed := func(name string) {
		t.Helper()
		for payee, who := range map[string]*client{b1: one, b2: two} {
			for _, in := range []withdrawals.Request{who.wants(t, "C1", "100", payee), who.typed(t, "C1", "100", tron)} {
				_, err := who.submit(t, in)
				answered(t, err, "TARGET_INVALID")
				expect(t, d.a, "(SELECT kind='WITHDRAWAL_REQUEST' AND reason_code='TARGET_REVOKED' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
			}
			_, err := who.payees().Add(ctx, from(who.n), who.pass.Session, who.asks(t, "C1", tron, who.confirmed(t, tron)))
			answered(t, err, "TARGET_INVALID")
			// Its own record was never closed, and the customer sees no difference.
			if got, err := first(who); err != nil || got != "T0" {
				t.Error(name, "the list", got, err)
			}
			if got, err := who.payees().Lookup(ctx, who.pass.Session, "T1"); err != nil || got.ID != payee || !got.DeletedAt.IsZero() {
				t.Error(name, "the number", got, err)
			}
		}
		for _, id := range []string{mine, theirs, once} {
			if got, err := blocks(id); err != nil || got != "TARGET_REVOKED" {
				t.Error(name, got, err)
			}
		}
	}
	closed("the same key")

	// The next key makes other digests, and the older ones still count.
	both := openCustomers(t, d.b, walletKey(2), walletKey(1))
	one.customers, two.customers = both, both
	closed("two keys")
	fresh := two.accepted(t, two.typed(t, "N2", "100", payeeChain("ERC20", payeeEther))).ID
	expect(t, d.a, "(SELECT target_hmac_key_version=2 FROM wallet_beneficiaries WHERE rail='ERC20')")
	out := logs(t)
	if got, err := blocks(fresh); err == nil || got != "" || !strings.Contains(out.String(), "无法核对，须先完成换密钥") {
		t.Error("it goes out although a closed target cannot be compared", got, err)
	}
	// Whoever lacks the key of a closed one cannot tell, and says so.
	change := func(sql string) {
		t.Helper()
		d.past(t, "UPDATE wallet_beneficiaries SET "+sql+" WHERE rail='ERC20'")
	}
	change("revoked_at=now(),revoked_by='lead',revoke_reference='case-2'")
	two.customers = openCustomers(t, d.b, walletKey(1))
	sol := payeeChain("SOL", payeeSol)
	d.run(t, "SELECT test_publish('fees-7','WITHDRAW_FEES','SOL',"+policyFees("1", "0", "10", "50000")+"),test_publish('fees-8','WITHDRAW_FEES','USD_ABA',"+policyFees("1", "0", "10", "50000")+")")
	_, err := two.submit(t, two.typed(t, "N3", "100", sol))
	answered(t, err, "UNAVAILABLE")
	if text := out.String(); !strings.Contains(text, "what=\"closed targets\"") || !strings.Contains(text, "version=2") || strings.Contains(text, payeeSol) {
		t.Error("nobody hears of the key", text)
	}
	_, err = two.payees().Add(ctx, from(two.n), two.pass.Session, two.asks(t, "N3", sol, two.confirmed(t, sol)))
	answered(t, err, "UNAVAILABLE")
	_, err = first(two)
	answered(t, err, "UNAVAILABLE")
	change("revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL")

	d.past(t, "DELETE FROM wallet_users WHERE uid NOT IN (SELECT uid FROM wallet_totp_factors);DELETE FROM wallet_virtual_accounts") // Theirs never opened.
	_, err = both.store.Rekey(ctx, postgres.New(d.a), "owner", "case-1")
	requireOK(t, err)
	alone := openCustomers(t, d.b, walletKey(2))
	one.customers, two.customers = alone, alone
	closed("the keys are changed")
	if got, err := blocks(fresh); err != nil || got != "" {
		t.Error("another place is closed too", got, err)
	}
	two.accepted(t, two.typed(t, "N3", "100", sol))

	// Another name than that of the saved one does not come before what is closed.
	d.past(t, "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-3' WHERE rail='USD_ABA' AND wallet_account_id='w1'")
	renamed := payeeACH
	renamed.Holder = "A. Example"
	for payee, who := range map[string]*client{b1: one, b2: two} {
		link := who.confirmed(t, renamed)
		in := who.typed(t, "C2", "100", renamed)
		in.Save, in.Label, in.Token = true, "mine", link
		_, err := who.submit(t, in)
		answered(t, err, "TARGET_INVALID")
		if got, err := first(who); err != nil || got != "" {
			t.Error("nothing is left to show", got, err)
		}
		requireOK(t, who.payees().Delete(ctx, from(who.n), who.pass.Session, payee))
	}
}

// An order that hangs holds the switch for three seconds at most. Whoever stops the
// withdrawals gets through, and nothing of the order is left.
func TestWithdrawalHangs(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx := t.Context()
	one, _ := d.submitters(t)
	guard := d.staff(t, postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "duty", id.Operator, id.WalletStops)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	old, wait := one.accepted(t, one.wants(t, "N0", "100", b1)).ID, one.wants(t, "N1", "100", b1)
	in := wait
	other := one.process(t)
	store := postgres.New(other.d.another(t))
	for name, do := range map[string]func() error{"an order": func() error {
		_, err := other.sends(wait, ctx)
		answered(t, err, "UNAVAILABLE")
		return err
	}, "a look at one": func() error {
		return store.WithinFacts(ctx, func(f *postgres.Facts) error {
			_, err := f.WithdrawalBlocks(ctx, "issuer", old, withdrawals.ToSend)
			return err
		})
	}} {
		requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR NO KEY UPDATE")
			start := time.Now()
			if do() == nil || time.Since(start) > 2500*time.Millisecond {
				t.Error(name, "waits for one lock", time.Since(start))
			}
			return err
		}))
	}
	// Whoever looks at an order and then hangs loses the transaction as well.
	start := time.Now()
	if err := store.WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := f.WithdrawalBlocks(ctx, "issuer", old, withdrawals.ToSend)
		requireOK(t, err)
		d.gone(t, 5*time.Second)
		return nil
	}); err == nil || time.Since(start) < 2*time.Second {
		t.Error("a look holds the switch for", time.Since(start), err)
	}
	_, err := d.a.Exec(ctx, "CREATE FUNCTION slow_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(7),pg_sleep(12); RETURN NULL; END $$;CREATE TRIGGER slow_order AFTER INSERT ON wallet_withdrawals FOR EACH ROW EXECUTE FUNCTION slow_order()")
	requireOK(t, err)
	slow, done := one.process(t), make(chan error, 1)
	start = time.Now()
	go func() {
		_, err := slow.sends(in, ctx)
		done <- err
	}()
	d.taken(t, 7)
	guard.does(t, stopOf(controlKind, "WITHDRAWAL"), ops.PolicyPublished)
	answered(t, <-done, "UNAVAILABLE")
	if took := time.Since(start); took < 2*time.Second || took > 6*time.Second {
		t.Error("the order holds the switch for", took)
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM wallet_withdrawals) AND (SELECT -balance=9900 FROM ledger_accounts WHERE account_key='wallet:w1' AND currency='USDT')")
}

// gone waits until nobody holds the switch for sending any more.
func (d *walletTables) gone(t *testing.T, most time.Duration) {
	t.Helper()
	_, err := d.a.Exec(t.Context(), fmt.Sprintf("SET lock_timeout=%d", most.Milliseconds()))
	requireOK(t, err)
	_, err = d.a.Exec(t.Context(), policyRung("WALLET_CONTROL", "PAYOUT").alone)
	if err != nil {
		t.Error("the switch is still held", err)
	}
	_, err = d.a.Exec(t.Context(), "RESET lock_timeout")
	requireOK(t, err)
}

// limited publishes the limits of USDT, with a day for a target to settle.
func (d *walletTables) limited(t *testing.T, number, single, client, hour, day string) {
	t.Helper()
	d.run(t, "SELECT test_publish('"+number+"','WITHDRAW_LIMITS','USDT',"+policyLimits(single, client, hour, day, "24", "NULL")+")")
}

// What is exactly at a limit goes out by itself. Every limit that is passed is named, and
// so is everything about the target.
func TestWithdrawalReasons(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, two := d.submitters(t)
	b1, b2 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron)), two.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	n := 0
	judged := func(name, want string, c *client, amount, payee string) string {
		t.Helper()
		n++
		out := c.accepted(t, c.wants(t, fmt.Sprint("N", n), amount, payee))
		if got := d.judgement(t, out.ID); got != want {
			t.Errorf("%s: want %s, got %s", name, want, got)
		}
		return out.ID
	}
	d.limited(t, "limits-2", "100", "250", "300", "400")
	judged("the first", "PENDING_PAYOUT  2", one, "100", b1)
	judged("a step beyond one", "PENDING_REVIEW SINGLE_LIMIT 2", one, "100.000001", b1)
	// What waits for a person counts for the customer, and not for everybody.
	judged("a step beyond the day of the customer", "PENDING_REVIEW CLIENT_DAY_LIMIT 2", one, "50", b1)
	judged("another customer", "PENDING_PAYOUT  2", two, "100", b2)
	last := judged("up to the hour", "PENDING_PAYOUT  2", two, "100", b2)
	judged("beyond the hour", "PENDING_REVIEW GLOBAL_HOUR_LIMIT 2", two, "10", b2)
	d.past(t, "UPDATE wallet_withdrawals SET status='COMPLETED',settled=requested-fee,charged_fee=fee,remaining_frozen=0,completed_at=now()-interval '2 hours' WHERE withdrawal_id='"+last+"'")
	d.limited(t, "limits-3", "100", "300", "300", "309.999999")
	judged("beyond the day", "PENDING_REVIEW GLOBAL_DAY_LIMIT 3", two, "10", b2)
	d.limited(t, "limits-4", "10", "10", "10", "10")
	judged("beyond all of them", "PENDING_REVIEW SINGLE_LIMIT,CLIENT_DAY_LIMIT,GLOBAL_HOUR_LIMIT,GLOBAL_DAY_LIMIT 4", one, "11", b1)

	d.limited(t, "limits-5", "1000", "20000", "20000", "50000")
	d.past(t, "UPDATE wallet_beneficiaries SET verified_at=now()-interval '23:59:50' WHERE beneficiary_id='"+b1+"'")
	judged("verified today", "PENDING_REVIEW TARGET_COOLDOWN 5", one, "10", b1)
	d.past(t, "UPDATE wallet_beneficiaries SET verified_at=NULL,verified_by=NULL WHERE beneficiary_id='"+b1+"'")
	judged("verified by nobody", "PENDING_REVIEW TARGET_UNVERIFIED 5", one, "10", b1)
	// Money that would come back as a deposit, to a customer or to ourselves.
	d.past(t, "UPDATE wallet_crypto_addresses SET address='"+payeeTron+"' WHERE wallet_account_id='w1' AND network='TRC20'")
	judged("to another customer", "PENDING_REVIEW TARGET_IS_OURS 5", two, "10", b2)
	d.past(t, "UPDATE wallet_crypto_addresses SET entity_id='other' WHERE wallet_account_id='w1' AND network='TRC20'")
	judged("the customer of somebody else", "PENDING_PAYOUT  5", two, "10", b2)
	d.past(t, "UPDATE wallet_crypto_addresses SET entity_id='issuer',address='"+payeeTron[:31]+strings.ToUpper(payeeTron[31:])+"' WHERE wallet_account_id='w1' AND network='TRC20'")
	judged("an address in other letters", "PENDING_PAYOUT  5", two, "10", b2)
	d.run(t, ownPlace+"'R1','TRC20','"+payeeTron+"','USDT','HOT','wallet:vault')")
	judged("to ourselves", "PENDING_REVIEW TARGET_IS_OURS 5", two, "10", b2)
	d.past(t, "UPDATE channel_own_receivers SET entity_id='other'")
	judged("to another company of ours", "PENDING_REVIEW TARGET_IS_OURS 5", two, "10", b2)
	d.past(t, "UPDATE wallet_crypto_addresses SET address='0x"+strings.ToUpper(payeeEther[2:])+"' WHERE wallet_account_id='w1' AND network='ERC20'")
	ether := one.accepted(t, one.typed(t, "E1", "10", payeeChain("ERC20", payeeEther)))
	if got := d.judgement(t, ether.ID); got != "PENDING_REVIEW TARGET_UNVERIFIED,TARGET_IS_OURS 5" {
		t.Error("the letters of ERC20 count", got)
	}
	// A bank account is found where the provider names one by its number.
	d.run(t, "SELECT test_publish('fees-7','WITHDRAW_FEES','USD_ABA',"+policyFees("1", "0", "10", "50000")+")")
	bank := one.trusts(t, "T2", payeeACH)
	wired := func(name, want string) {
		t.Helper()
		n++
		in := one.wants(t, fmt.Sprint("N", n), "10", bank)
		in.FeeRevision = d.fees(t, "USD_ABA", "")
		if got := d.judgement(t, one.accepted(t, in).ID); got != "PENDING_REVIEW NO_LIMITS,GLOBAL_NOT_ASSESSED"+want+" 0" {
			t.Error(name, got)
		}
	}
	wired("a bank account", "")
	d.past(t, "UPDATE wallet_virtual_accounts SET provider_reference='"+payeeACH.Number+"' WHERE wallet_account_id='w1'")
	wired("the bank account of a customer", ",TARGET_IS_OURS")
	d.past(t, "UPDATE wallet_virtual_accounts SET entity_id='other' WHERE wallet_account_id='w1'")
	wired("of a customer of somebody else", "")
	d.past(t, "DELETE FROM wallet_virtual_accounts WHERE entity_id='other'")
	d.run(t, ownBank+"'R2','"+payeeACH.Number+"','USD','BANK','wallet:bank')")
	wired("our bank account", ",TARGET_IS_OURS")
}

// One number means one request, and a mistake with it counts apart from those with the
// numbers of the targets.
func TestWithdrawalNumbers(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, _ := d.submitters(t)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	in := one.wants(t, "N1", "100", b1)
	first := one.accepted(t, in)
	d.past(t, "DELETE FROM wallet_login_guards")
	changes := []func(*withdrawals.Request){func(r *withdrawals.Request) { r.Amount = "101" }, func(r *withdrawals.Request) { r.Contact = "bob@example.test" }, func(r *withdrawals.Request) { r.FeeRevision = 2 },
		func(r *withdrawals.Request) { r.Bearer = "SHA" }, func(r *withdrawals.Request) { r.Payee, r.Target = "", payeeChain("TRC20", payeeTron) }}
	for i, change := range changes {
		other := in
		change(&other)
		_, err := one.submit(t, other)
		answered(t, err, "CONFLICT")
		if i < 4 && one.accepted(t, in) != first {
			t.Error("a repeat is not the first one")
		}
	}
	expect(t, d.a, "(SELECT string_agg(kind||failures,' ' ORDER BY kind)='WITHDRAWAL_NUMBER5 WITHDRAWAL_NUMBER_DAY5' FROM wallet_login_guards WHERE kind LIKE '%NUMBER%')")
	// From here on an old number tells nothing. New ones work, and so do those of the targets.
	_, err := one.submit(t, in)
	answered(t, err, "RATE_LIMITED")
	one.saves(t, "T2", payeeACH)
	if found, err := one.withdrawals().Lookup(t.Context(), one.pass.Session, "N1"); err != nil || found != first {
		t.Error("the lookup is limited", err)
	}
	one.accepted(t, one.wants(t, "N2", "100", b1))
	expect(t, d.a, "(SELECT count(*)=2 FROM wallet_withdrawals)")

	// A process without the key of the record knows that it knows nothing.
	d.past(t, "DELETE FROM wallet_login_guards")
	next := openCustomers(t, d.another(t), walletKey(2), walletKey(1))
	old := one.customers
	one.customers = next
	in = one.typed(t, "N3", "100", payeeChain("ERC20", payeeEther))
	third := one.accepted(t, in)
	expect(t, d.a, "(SELECT (intent_hmac_key_version,request_key_version)=(2,2) FROM wallet_withdrawals WHERE withdrawal_id=$1)", third.ID)
	if one.accepted(t, in) != third {
		t.Error("the next key finds another order")
	}
	one.customers = old
	out := logs(t)
	_, err = one.submit(t, in)
	answered(t, err, "RESULT_UNKNOWN")
	if text := out.String(); !strings.Contains(text, "提现单所用的密钥版本读不到") || strings.Contains(text, payeeEther) {
		t.Error("nobody hears of the key", text)
	}
	expect(t, d.a, "(SELECT reason_code='KEY_UNREADABLE' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1) AND (SELECT count(*)=0 FROM wallet_login_guards WHERE kind LIKE '%NUMBER%' AND failures>0)")
	// Nor does it send money to a saved target that it cannot read, or compare a typed one with it.
	d.past(t, "UPDATE wallet_beneficiaries SET target_key_version=2,target_hmac_key_version=2 WHERE beneficiary_id='"+b1+"'")
	_, err = one.submit(t, one.wants(t, "N4", "100", b1))
	answered(t, err, "UNAVAILABLE")
	link := one.confirmed(t, payeeWire)
	wire := one.typed(t, "N4", "300", payeeWire)
	wire.Save, wire.Label, wire.Token, wire.Bearer, wire.FeeRevision = true, "mine", link, "OUR", d.fees(t, "USD_SWIFT", "OUR")
	_, err = one.submit(t, wire)
	answered(t, err, "UNAVAILABLE")
	expect(t, d.a, "(SELECT count(*)=3 FROM wallet_withdrawals)")
}

// together has every process do the same at the same moment.
func together(t *testing.T, processes []*client, do func(n int, c *client) (withdrawals.Order, error)) (ids map[string]string, codes map[string]int) {
	t.Helper()
	ids, codes = map[string]string{}, map[string]int{}
	var group sync.WaitGroup
	var lock sync.Mutex
	for n, c := range processes {
		group.Go(func() {
			got, err := do(n, c)
			lock.Lock()
			defer lock.Unlock()
			var r walletauth.Refusal
			if errors.As(err, &r) {
				codes[r.Code]++
			} else if err != nil {
				t.Error(err)
			} else {
				ids[got.ID] = got.Status
			}
		})
	}
	group.Wait()
	return ids, codes
}

// anyCode lets one code be good for every request, so that nothing but the limits and the
// balance is in their way.
func (d *walletTables) anyCode(t *testing.T) {
	t.Helper()
	_, err := d.a.Exec(t.Context(), "DROP TRIGGER wallet_totp_factors_step ON wallet_totp_factors;CREATE FUNCTION any_step() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.last_step:=1; RETURN NEW; END $$;CREATE TRIGGER any_step BEFORE UPDATE ON wallet_totp_factors FOR EACH ROW EXECUTE FUNCTION any_step()")
	requireOK(t, err)
}

// process is the same customer at another process of the wallet.
func (c *client) process(t *testing.T) *client {
	t.Helper()
	out := *c
	out.customers = openCustomers(t, c.d.another(t), walletKey(1))
	return &out
}

func (c *client) sends(in withdrawals.Request, ctx context.Context) (withdrawals.Order, error) {
	return c.withdrawals(everyRail...).Submit(ctx, from(c.n), c.pass.Session, in)
}

// Several processes try at the same moment. Together they freeze no more than there is, and
// let no more out than everybody may have.
func TestWithdrawalRaces(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one, two := d.submitters(t)
	b1, b2 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron)), two.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	mine := []*client{one.process(t), one.process(t), one.process(t), one.process(t)}
	in := one.wants(t, "N1", "100", b1)
	ids, codes := together(t, mine, func(_ int, c *client) (withdrawals.Order, error) { return c.sends(in, ctx) })
	if len(ids) != 1 || len(codes) != 0 {
		t.Error("one request froze more than once", ids, codes)
	}
	// One code is good for one of four numbers.
	in = one.wants(t, "M", "100", b1)
	ids, codes = together(t, mine, func(n int, c *client) (withdrawals.Order, error) {
		own := in
		own.Number = fmt.Sprint("M", n)
		return c.sends(own, ctx)
	})
	if len(ids) != 1 || codes["OTP_INVALID"] != 3 {
		t.Error("one code was used more than once", ids, codes)
	}
	// Two orders that the balance cannot both pay, as if each code were good for two.
	d.past(t, "DELETE FROM wallet_login_guards")
	d.anyCode(t)
	in = one.wants(t, "B", "6000", b1)
	ids, codes = together(t, mine, func(n int, c *client) (withdrawals.Order, error) {
		own := in
		own.Number = fmt.Sprint("B", n)
		return c.sends(own, ctx)
	})
	if len(ids) != 1 || codes["INSUFFICIENT_BALANCE"] != 3 {
		t.Error("more is frozen than there is", ids, codes)
	}
	expect(t, d.a, "(SELECT -balance=3800 FROM ledger_accounts WHERE account_key='wallet:w1' AND currency='USDT')")

	// Two customers at two processes each want the last share for everybody.
	d.limited(t, "limits-2", "1000", "1200", "1200", "1200")
	one.d.past(t, "DELETE FROM wallet_login_guards")
	asks := []withdrawals.Request{one.wants(t, "G", "1000", b1), two.wants(t, "G", "1000", b2)}
	processes := []*client{one.process(t), two.process(t), one.process(t), two.process(t)}
	ids, codes = together(t, processes, func(n int, c *client) (withdrawals.Order, error) {
		own := asks[n%2]
		own.Number = fmt.Sprint("G", n)
		return c.sends(own, ctx)
	})
	states := map[string]int{}
	for _, state := range ids {
		states[state]++
	}
	if states["PENDING_PAYOUT"] != 1 || states["PENDING_REVIEW"] != 3 || len(codes) != 0 {
		t.Error("everybody got more than the limit", states, codes)
	}
	expect(t, d.a, "(SELECT sum(amount)=1200 FROM withdraw_quota_reservations)")
	expect(t, d.a, "(SELECT count(*)=0 FROM (SELECT currency FROM entries GROUP BY currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0) x)")
}

// Whoever publishes, stops or closes something while an order waits has gone first, and the
// order goes by it.
func TestWithdrawalOvertaken(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one, two := d.submitters(t)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	slow := one.process(t)
	n := 0
	overtaken := func(name, want, hold, change string) string {
		t.Helper()
		n++
		in := one.wants(t, fmt.Sprint("N", n), "100", b1)
		var got withdrawals.Order
		err := d.overtakes(t, hold, change, func() (err error) {
			got, err = slow.sends(in, ctx)
			return err
		})
		if answered(t, err, want); want != "" {
			return ""
		}
		return d.judgement(t, got.ID)
	}
	overtaken("the fees", "FEE_CHANGED", "SELECT wallet_policy_lock('WITHDRAW_FEES','issuer','',true)", "SELECT test_publish('fees-7','WITHDRAW_FEES','TRC20',"+policyFees("2", "0", "10", "50000")+")")
	d.past(t, "DELETE FROM withdraw_fee_policies WHERE rail='TRC20' AND revision<>1")
	if got := overtaken("the limits", "", "SELECT wallet_policy_lock('WITHDRAW_LIMITS','issuer','USDT',true)", "SELECT test_publish('limits-7','WITHDRAW_LIMITS','USDT',"+policyLimits("99", "20000", "20000", "50000", "24", "NULL")+")"); got != "PENDING_REVIEW SINGLE_LIMIT 2" {
		t.Error("judged by the limits before", got)
	}
	account := "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR NO KEY UPDATE"
	overtaken("the account", "ACCOUNT_SUSPENDED", account, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
	d.run(t, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")
	overtaken("a debt", "OUTSTANDING_DUE", account, "SET LOCAL session_replication_role=replica;INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x','w1','USDT','OWED',5)")
	d.past(t, "DELETE FROM wallet_overpayments")
	overtaken("the balance", "INSUFFICIENT_BALANCE", "SELECT FROM ledger_accounts WHERE account_key='wallet:w1' FOR NO KEY UPDATE", "SET LOCAL session_replication_role=replica;UPDATE ledger_accounts SET balance=-99 WHERE account_key='wallet:w1' AND currency='USDT'")
	d.past(t, "UPDATE ledger_accounts SET balance=-10000 WHERE account_key='wallet:w1' AND currency='USDT'")
	overtaken("the target", "TARGET_INVALID", "SELECT FROM wallet_beneficiaries WHERE beneficiary_id='"+b1+"' FOR NO KEY UPDATE", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE beneficiary_id='"+b1+"'")
	d.past(t, "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL")
	theirs := two.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	overtaken("the same place of somebody else", "TARGET_INVALID", "SELECT FROM wallet_beneficiaries WHERE beneficiary_id='"+theirs+"' FOR NO KEY UPDATE", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE beneficiary_id='"+theirs+"'")
	d.past(t, "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL")
	overtaken("the switch", "WITHDRAWALS_HALTED", "SELECT wallet_policy_lock('WALLET_CONTROL','issuer','WITHDRAWAL',true)", halted("stop-7", "WITHDRAWAL"))
}

// Orders come without a pause while somebody stops them. The stop does not wait for ever, and
// nothing is accepted after it.
func TestWithdrawalStop(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	one, two := d.submitters(t)
	guard := d.staff(t, postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "duty", id.Operator, id.WalletStops)
	d.anyCode(t)
	var group sync.WaitGroup
	var lock sync.Mutex
	accepted, refused := 0, 0
	begun := make(chan bool, 100)
	for _, c := range []*client{one, two} {
		payee := c.trusts(t, "T1", payeeChain("TRC20", payeeTron))
		in, own := c.wants(t, "N", "10", payee), c.process(t)
		group.Go(func() {
			for i := range 1000 {
				next := in
				next.Number = fmt.Sprint("N", i)
				_, err := own.sends(next, t.Context())
				lock.Lock()
				if refusedWith(err, "WITHDRAWALS_HALTED") {
					refused++
					lock.Unlock()
					return
				}
				if err != nil {
					t.Error(err)
					lock.Unlock()
					return
				}
				accepted++
				lock.Unlock()
				select {
				case begun <- true:
				default:
				}
			}
		})
	}
	for range 6 {
		<-begun
	}
	start := time.Now()
	guard.does(t, stopOf(controlKind, "WITHDRAWAL"), ops.PolicyPublished)
	if time.Since(start) > 5*time.Second {
		t.Error("the stop waits", time.Since(start))
	}
	group.Wait()
	if refused != 2 || accepted < 6 {
		t.Error("orders after the stop", accepted, refused)
	}
	expect(t, d.a, "(SELECT count(*)=$1 AND max(w.created_at)<(SELECT changed_at FROM wallet_controls WHERE entity_id='issuer' AND control='WITHDRAWAL') FROM wallet_withdrawals w)", accepted)
}

// The first request holds the customer for two seconds. Whoever comes with the same number
// waits for it and finds the order.
func TestWithdrawalWaits(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one, _ := d.submitters(t)
	in := one.wants(t, "N1", "100", one.trusts(t, "T1", payeeChain("TRC20", payeeTron)))
	_, err := d.a.Exec(ctx, "CREATE FUNCTION slow_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(7),pg_sleep(2); RETURN NULL; END $$;CREATE TRIGGER slow_order AFTER INSERT ON wallet_withdrawals FOR EACH ROW EXECUTE FUNCTION slow_order()")
	requireOK(t, err)
	slow, fast := one.process(t), one.process(t)
	type answer struct {
		withdrawals.Order
		err error
	}
	done := make(chan answer, 1)
	go func() {
		got, err := slow.sends(in, ctx)
		done <- answer{got, err}
	}()
	d.taken(t, 7)
	again, err := fast.sends(in, ctx)
	first := <-done
	answered(t, first.err, "")
	if answered(t, err, ""); again != first.Order {
		t.Error("another order")
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM wallet_withdrawals)")
}

// taken waits until somebody else has this lock.
func (d *walletTables) taken(t *testing.T, name int) {
	t.Helper()
	for free := true; free; {
		requireOK(t, d.a.QueryRow(t.Context(), "SELECT pg_try_advisory_lock($1)", name).Scan(&free))
		if free {
			_, err := d.a.Exec(t.Context(), "SELECT pg_advisory_unlock($1)", name)
			requireOK(t, err)
		}
	}
}

const orderVictim = "LPMM_ORDER_VICTIM"

// lastWish is what a process has to do before it is killed.
type lastWish struct {
	Schema, UID, Email, Payee, Code string
	Revision                        int64
	Answers                         bool // It gets as far as the answer.
}

// TestWithdrawalVictim is the process that TestWithdrawalCrash kills.
func TestWithdrawalVictim(t *testing.T) {
	if os.Getenv(orderVictim) == "" {
		return // Only its parent gives it something to do.
	}
	var v lastWish
	requireOK(t, json.Unmarshal([]byte(os.Getenv(orderVictim)), &v))
	cfg, err := pgx.ParseConfig(os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	cfg.RuntimeParams["search_path"] = v.Schema
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	requireOK(t, err)
	_, err = openCustomers(t, conn, walletKey(1)).withdrawals(everyRail...).Submit(t.Context(), from(3), walletauth.Session{UID: v.UID, Email: ports.NewSecret(v.Email), Revision: v.Revision},
		withdrawals.Request{Number: "N1", Amount: "100", FeeRevision: 1, Payee: v.Payee, Contact: "ann@example.test", FundPassword: ports.NewSecret(fundPassword), Code: ports.NewSecret(v.Code)})
	requireOK(t, err)
	if v.Answers {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	t.Fatal("still alive")
}

// The process is killed while the money is frozen but not committed, or after that and
// before it could answer. The customer asks again with the same number, and there is one order.
func TestWithdrawalCrash(t *testing.T) {
	for name, answers := range map[string]bool{"before the commit": false, "before the answer": true} {
		t.Run(name, func(t *testing.T) {
			d := openTables(t, "00043_wallet_recon")
			one, _ := d.submitters(t)
			b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
			in := one.wants(t, "N1", "100", b1)
			who := one.pass.Session
			wish, err := json.Marshal(lastWish{d.cfg.RuntimeParams["search_path"], who.UID, one.email, b1, in.Code.Reveal(), who.Revision, answers})
			requireOK(t, err)
			if !answers {
				_, err = d.a.Exec(t.Context(), "CREATE FUNCTION slow_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(7),pg_sleep(60); RETURN NULL; END $$;CREATE TRIGGER slow_order AFTER UPDATE ON wallet_withdrawals FOR EACH ROW EXECUTE FUNCTION slow_order()")
				requireOK(t, err)
			}
			self := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWithdrawalVictim$")
			self.Env = append(os.Environ(), orderVictim+"="+string(wish), "TMPDIR="+t.TempDir())
			var out strings.Builder
			self.Stdout, self.Stderr = &out, &out
			requireOK(t, self.Start())
			if !answers {
				d.taken(t, 7)
				requireOK(t, self.Process.Signal(syscall.SIGKILL))
			}
			var exit *exec.ExitError
			if err = self.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the process was not killed: %v\n%s", err, out.String())
			}
			if !answers {
				// The database ends what the dead process has begun, once it notices.
				d.run(t, "SELECT pg_terminate_backend(l.pid) FROM pg_locks l WHERE l.locktype='advisory' AND l.classid=0 AND l.objid=7 AND l.granted")
				_, err = d.a.Exec(t.Context(), "SELECT pg_advisory_lock(7),pg_advisory_unlock(7);DROP FUNCTION slow_order() CASCADE")
				requireOK(t, err)
			}
			left := map[bool]int{true: 1}[answers]
			expect(t, d.a, "(SELECT count(*)=$1 FROM wallet_withdrawals) AND (SELECT count(*)=$1 FROM withdraw_quota_reservations) AND (SELECT -balance=100*$1 FROM ledger_accounts WHERE account_key='wallet:w1:frozen' AND currency='USDT')", left)
			_, err = one.withdrawals().Lookup(t.Context(), who, "N1")
			answered(t, err, map[bool]string{false: "NOT_FOUND"}[answers])
			one.accepted(t, in)
			expect(t, d.a, "(SELECT count(*)=1 FROM wallet_withdrawals) AND (SELECT -balance=100 FROM ledger_accounts WHERE account_key='wallet:w1:frozen' AND currency='USDT')")
		})
	}
}

// A connection that ends with the commit leaves the outcome open.
func TestWithdrawalCommitLost(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, _ := d.submitters(t)
	in := one.wants(t, "N1", "100", one.trusts(t, "T1", payeeChain("TRC20", payeeTron)))
	_, err := d.a.Exec(t.Context(), "CREATE FUNCTION lost_order() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NULL; END $$;CREATE CONSTRAINT TRIGGER lost_order AFTER INSERT ON wallet_withdrawals DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION lost_order()")
	requireOK(t, err)
	_, err = one.process(t).sends(in, t.Context())
	answered(t, err, "RESULT_UNKNOWN")
	_, err = d.a.Exec(t.Context(), "DROP FUNCTION lost_order() CASCADE")
	requireOK(t, err)
	_, err = one.withdrawals().Lookup(t.Context(), one.pass.Session, "N1")
	answered(t, err, "NOT_FOUND")
	one.accepted(t, in)
}

// rung is a lock on the way. Taking it alone fails while anybody has it.
type rung struct{ name, alone string }

func policyRung(kind, key string) rung {
	return rung{kind + "/" + key, "SELECT wallet_policy_lock('" + kind + "','issuer','" + key + "',true)"}
}

// climbs stops do at every lock in turn. What comes before it is held by then, and nothing
// that comes after it.
func (d *walletTables) climbs(t *testing.T, ladder []rung, do func(n int) error) {
	t.Helper()
	probe := d.another(t)
	_, err := probe.Exec(t.Context(), "SET lock_timeout='50ms'")
	requireOK(t, err)
	free := func(r rung) bool {
		t.Helper()
		_, err := probe.Exec(t.Context(), r.alone)
		if err != nil && !refusedBy(err, "55P03 ") {
			t.Fatal(r.name, err)
		}
		return err == nil
	}
	for i, at := range ladder {
		result := make(chan error, 1)
		requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), at.alone); err != nil {
				return err
			}
			go func() { result <- do(i) }()
			if err := waitsFor(t, tx, result, someoneWaits); err != nil {
				return fmt.Errorf("%s: %w", at.name, err)
			}
			for j, other := range ladder {
				if j != i && free(other) != (j > i) {
					t.Errorf("waiting for %s: %s is taken too %s", at.name, other.name, map[bool]string{true: "early", false: "late"}[j > i])
				}
			}
			return nil
		}))
		answered(t, <-result, "")
	}
	for _, r := range ladder {
		if !free(r) {
			t.Error("still held", r.name)
		}
	}
}

func TestWithdrawalLockOrder(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, two := d.submitters(t)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	row := func(table, where, strength string) rung {
		return rung{table, "SELECT FROM " + table + " WHERE " + where + " FOR " + strength}
	}
	control, account := policyRung("WALLET_CONTROL", "WITHDRAWAL"), row("wallet_accounts", "wallet_account_id='w1'", "NO KEY UPDATE")
	// The same place of two customers, in the order of the numbers.
	places := []string{b1, two.trusts(t, "T1", payeeChain("TRC20", payeeTron))}
	slices.Sort(places)
	low, high := row("wallet_beneficiaries", "beneficiary_id='"+places[0]+"'", "NO KEY UPDATE"), row("wallet_beneficiaries", "beneficiary_id='"+places[1]+"'", "NO KEY UPDATE")
	var asks []withdrawals.Request
	for i := range 9 {
		asks = append(asks, one.wants(t, fmt.Sprint("N", i), "10", b1))
	}
	d.anyCode(t)
	slow := one.process(t)
	d.climbs(t, []rung{row("wallet_users", "uid='"+one.pass.Session.UID+"'", "NO KEY UPDATE"), control, policyRung("WITHDRAW_FEES", ""), policyRung("WITHDRAW_LIMITS", "USDT"), policyRung("WITHDRAW_CLIENT", "w1/USDT"),
		low, high, account, row("ledger_accounts", "account_key='wallet:w1' AND currency='USDT'", "NO KEY UPDATE")}, func(n int) error {
		_, err := slow.sends(asks[n], t.Context())
		return err
	})
	// What approves or sends an order goes the same way, as far as it goes.
	id := one.accepted(t, one.wants(t, "last", "10", b1)).ID
	order, payout := row("wallet_withdrawals", "withdrawal_id='"+id+"'", "NO KEY UPDATE"), policyRung("WALLET_CONTROL", "PAYOUT")
	store := postgres.New(slow.d.another(t))
	for use, ladder := range map[withdrawals.Use][]rung{withdrawals.ToApprove: {control, payout, low, high, order, account}, withdrawals.ToSend: {payout, low, high, order, account}} {
		d.climbs(t, ladder, func(int) error {
			return store.WithinFacts(t.Context(), func(f *postgres.Facts) error {
				_, err := f.WithdrawalBlocks(t.Context(), "issuer", id, use)
				return err
			})
		})
	}
}

// Nobody can approve away what these say, and each says so by itself.
func TestWithdrawalBlocks(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	one, two := d.submitters(t)
	b1 := one.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	id := one.accepted(t, one.wants(t, "N1", "100", b1)).ID
	two.trusts(t, "T1", payeeChain("TRC20", payeeTron))
	two.trusts(t, "T2", payeeChain("ERC20", payeeEther))
	store := postgres.New(d.b)
	blocks := func(name, approve, send string) {
		t.Helper()
		for use, want := range map[withdrawals.Use]string{withdrawals.ToApprove: approve, withdrawals.ToSend: send} {
			var got []string
			requireOK(t, store.WithinFacts(t.Context(), func(f *postgres.Facts) (err error) {
				got, err = f.WithdrawalBlocks(t.Context(), "issuer", id, use)
				return err
			}))
			if strings.Join(got, " ") != want {
				t.Errorf("%s: want %q to %s, got %q", name, want, use, got)
			}
		}
	}
	blocks("nothing", "", "")
	for _, k := range []struct{ name, on, off, approve, send string }{
		{"no new orders", "UPDATE wallet_controls SET halted=true WHERE control='WITHDRAWAL'", "UPDATE wallet_controls SET halted=false", "HALTED", ""},
		{"no payments", "UPDATE wallet_controls SET halted=true WHERE control='PAYOUT'", "UPDATE wallet_controls SET halted=false", "HALTED", "HALTED"},
		{"stopped somewhere else", "UPDATE wallet_controls SET entity_id='other' WHERE control='PAYOUT'", "UPDATE wallet_controls SET entity_id='issuer'", "HALTED", "HALTED"},
		{"closed by the staff", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1'", "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL", "TARGET_REVOKED", "TARGET_REVOKED"},
		{"closed for somebody else", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE wallet_account_id='w2'", "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL", "TARGET_REVOKED", "TARGET_REVOKED"},
		{"another place closed", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1' WHERE rail='ERC20'", "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL", "", ""},
		{"suspended", "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'", "UPDATE wallet_accounts SET status='ACTIVE'", "ACCOUNT_SUSPENDED", "ACCOUNT_SUSPENDED"},
		{"owing", "INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x','w1','USD','OWED',5)", "DELETE FROM wallet_overpayments", "OUTSTANDING_DUE", "OUTSTANDING_DUE"},
		{"somebody else owes", "INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x','w2','USD','OWED',5)", "DELETE FROM wallet_overpayments", "", ""},
		{"a new password", "UPDATE wallet_security_cooldowns SET created_at=now()-interval '23:59:50' WHERE uid='" + one.pass.Session.UID + "'", "UPDATE wallet_security_cooldowns SET created_at=now()-interval '24 hours'", "SECURITY_COOLDOWN", "SECURITY_COOLDOWN"},
		{"the password of somebody else", "UPDATE wallet_security_cooldowns SET created_at=now() WHERE uid='" + two.pass.Session.UID + "'", "UPDATE wallet_security_cooldowns SET created_at=now()-interval '24 hours'", "", ""},
		// The order was accepted with it, and with these fees.
		{"deleted by the customer", "UPDATE wallet_beneficiaries SET deleted_at=now();DELETE FROM withdraw_fee_policies", "UPDATE wallet_beneficiaries SET deleted_at=NULL", "", ""},
	} {
		d.past(t, k.on)
		blocks(k.name, k.approve, k.send)
		d.past(t, k.off)
	}
	d.past(t, "UPDATE wallet_controls SET halted=true;UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='lead',revoke_reference='case-1';UPDATE wallet_accounts SET status='SUSPENDED'")
	blocks("several", "HALTED TARGET_REVOKED ACCOUNT_SUSPENDED", "HALTED TARGET_REVOKED ACCOUNT_SUSPENDED")
	d.past(t, "DELETE FROM wallet_controls")
	blocks("no switch at all", "HALTED TARGET_REVOKED ACCOUNT_SUSPENDED", "HALTED TARGET_REVOKED ACCOUNT_SUSPENDED")

	// The target gets its next key while somebody waits for it. What was compared before
	// says nothing then, although nothing is closed.
	d.past(t, "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL")
	result := make(chan error, 1)
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "SET LOCAL session_replication_role=replica;UPDATE wallet_beneficiaries SET target_hmac=sha256(target_hmac),target_hmac_key_version=2"); err != nil {
			return err
		}
		go func() {
			result <- store.WithinFacts(t.Context(), func(f *postgres.Facts) error {
				_, err := f.WithdrawalBlocks(t.Context(), "issuer", id, withdrawals.ToSend)
				return err
			})
		}()
		return waitsFor(t, tx, result, someoneWaits)
	}))
	if err := <-result; err == nil || !strings.Contains(err.Error(), "a closed target is under another key") {
		t.Error("an old digest was compared", err)
	}
	// It is held by its number too, whatever digest it has by now.
	other := d.another(t)
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		if err := db.New(tx).HoldWalletPlace(t.Context(), db.HoldWalletPlaceParams{EntityID: "issuer", Digests: [][]byte{[]byte("before")}, Own: b1}); err != nil {
			return err
		}
		if _, err := other.Exec(t.Context(), "SELECT FROM wallet_beneficiaries WHERE beneficiary_id='"+b1+"' FOR NO KEY UPDATE NOWAIT"); !refusedBy(err, "55P03 ") {
			t.Error("the target of the order is not held", err)
		}
		return nil
	}))
}

// The command moves what was asked for and its digest, also of an order that is over, and
// the next key alone is enough.
func TestWithdrawalNewKey(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one, _ := d.submitters(t)
	in := one.wants(t, "N1", "100", one.trusts(t, "T1", payeeChain("TRC20", payeeTron)))
	first := one.accepted(t, in)
	typed := one.typed(t, "N2", "100", payeeChain("ERC20", payeeEther))
	second := one.accepted(t, typed)
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	one.customers = service
	last := one.wants(t, "N3", "100", in.Payee)
	third := one.accepted(t, last)
	d.past(t, "UPDATE wallet_withdrawals SET status='COMPLETED',settled=requested-fee,charged_fee=fee,remaining_frozen=0,completed_at=now(),revision=3 WHERE withdrawal_id='"+first.ID+"';"+
		"INSERT INTO wallet_withdrawal_events(entity_id,withdrawal_id,revision,from_status,to_status,actor,settled,charged_fee,journal_id) SELECT entity_id,withdrawal_id,3,'SENT_PROCESSING','COMPLETED','cobo',settled,charged_fee,freeze_journal_id FROM wallet_withdrawals WHERE withdrawal_id='"+first.ID+"'")
	facts := "(SELECT string_agg((to_jsonb(w)-'{intent_hmac,intent_hmac_key_version,request_cipher,request_key_version}'::text[])::text,';' ORDER BY withdrawal_id) FROM wallet_withdrawals w)"
	var before string
	requireOK(t, d.a.QueryRow(ctx, "SELECT "+facts).Scan(&before))
	d.past(t, "DELETE FROM wallet_users WHERE uid NOT IN (SELECT uid FROM wallet_totp_factors);DELETE FROM wallet_virtual_accounts") // Theirs never opened.
	d.past(t, "CREATE TABLE old_orders AS SELECT withdrawal_id,intent_hmac,request_cipher FROM wallet_withdrawals")
	change := "UPDATE wallet_withdrawals SET request_cipher=set_byte(request_cipher,20,get_byte(request_cipher,20)#1) WHERE withdrawal_id='" + second.ID + "'"
	d.past(t, change)
	got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyLeft) || len(got) != 15 {
		t.Fatal("replaced what does not open", got, err)
	}
	rekeyed(t, got[14:], "wallet_withdrawals 1 1 0;")
	d.past(t, change)
	got, err = service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[14:], "wallet_withdrawals 1 0 0;wallet_convert_orders 0 0 0;")
	// Of a row one half may have moved already.
	d.past(t, "UPDATE wallet_withdrawals w SET request_cipher=o.request_cipher,request_key_version=1 FROM old_orders o WHERE w.withdrawal_id=o.withdrawal_id AND o.withdrawal_id='"+first.ID+"';"+
		"UPDATE wallet_withdrawals w SET intent_hmac=o.intent_hmac,intent_hmac_key_version=1 FROM old_orders o WHERE w.withdrawal_id=o.withdrawal_id AND o.withdrawal_id='"+second.ID+"';DELETE FROM wallet_rekeys;DELETE FROM wallet_key_versions")
	broken := change[:strings.Index(change, second.ID)] + first.ID + "';UPDATE wallet_withdrawals SET intent_hmac=set_byte(intent_hmac,0,get_byte(intent_hmac,0)#1) WHERE withdrawal_id='" + second.ID + "'"
	d.past(t, broken)
	if got, err = service.store.Rekey(ctx, owner, "owner", "case-1"); !errors.Is(err, postgres.ErrRekeyLeft) {
		t.Fatal("replaced half of a row", got, err)
	}
	rekeyed(t, got[14:], "wallet_withdrawals 0 2 0;")
	d.past(t, broken)
	got, err = service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[14:], "wallet_withdrawals 2 0 0;wallet_convert_orders 0 0 0;")
	expect(t, d.a, "$1="+facts, before) // Nothing else of an order has changed.

	one.customers = openCustomers(t, d.b, walletKey(2))
	for _, c := range []struct {
		in   withdrawals.Request
		want withdrawals.Order
	}{{in, first}, {typed, second}, {last, third}} {
		if again := one.accepted(t, c.in); again.ID != c.want.ID {
			t.Error("another order after the change", c.in.Number)
		}
		c.in.Amount = "101"
		_, err = one.submit(t, c.in)
		answered(t, err, "CONFLICT")
	}
	var sealed []byte
	requireOK(t, d.a.QueryRow(ctx, "SELECT request_cipher FROM wallet_withdrawals WHERE withdrawal_id=$1", first.ID).Scan(&sealed))
	text, err := labelSeal(t, 2, "octoport-payout-review/v1").Open(nil, sealed[:12], sealed[12:], []byte(ports.Canonical("wallet", "withdrawal", "issuer", "w1", first.ID).Reveal()))
	if requireOK(t, err); !strings.Contains(string(text), in.Payee) || !strings.Contains(string(text), payeeTron) || !strings.Contains(string(text), "ann@example.test") {
		t.Error("the request does not say what was asked for")
	}
}

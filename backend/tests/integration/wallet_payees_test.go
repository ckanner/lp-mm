//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	codec "github.com/ckanner/lp-mm/backend/internal/adapters/wire"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// The addresses are samples: those of EIP-55, and accounts that nobody uses here.
const (
	payeeEther = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	payeeTron  = "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"
	payeeSol   = "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi"
)

var (
	payeeACH   = payees.Target{Rail: "USD_ABA", Holder: "Ann Example", Bank: "First Example Bank", Number: "00123456789", Code: "021000021"}
	payeeWire  = payees.Target{Rail: "USD_SWIFT", Holder: "Ann Example", Bank: "Example Bank", Number: "DE00500123F00D", Code: "BANKDEFFXXX"}
	contracts  = map[string]string{"ERC20": "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359", "TRC20": "TZJozAg1ruapycCicgz31GxvYJ1FraLjZa", "SOL": "8mPivtqM4qrHPdTRfGBQTpxwqp1utW1jm22yzSuyAAcN"}
	payeeChain = func(rail, address string) payees.Target { return payees.Target{Rail: rail, Number: address} }
)

func comparePayee(t payees.Target) (full, place ports.Secret, err error) {
	var bank *wallet.BankTarget
	var chain *wallet.ChainTarget
	if t.Currency() == "USD" {
		bank = &wallet.BankTarget{Rail: t.Rail, HolderName: t.Holder, BankName: t.Bank, AccountNumber: t.Number, RoutingNumber: &t.Code, SwiftCode: &t.Code}
	} else {
		chain = &wallet.ChainTarget{Network: t.Rail, Address: t.Number}
	}
	full, one := codec.FullTarget(bank, chain)
	place, two := codec.Destination(bank, chain)
	return full, place, errors.Join(one, two)
}

// payees is this process as the customers use it for their payout targets.
func (c *customers) payees() payees.Service {
	return payees.Service{Store: c.store, Funds: c.Service, Checks: payees.Checks{Country: codec.Country, Contracts: contracts}, Compare: comparePayee, Letters: c.Letters,
		Life: walletRules().Link, Gate: walletauth.NewGate(3), Page: 20}
}

// payer has everything that a payout target needs. The cooldowns are over.
func (c *customers) payer(t *testing.T, d *walletTables, n int, email string) *client {
	t.Helper()
	out := c.client(t, d, n, email)
	out.bind(t)
	out.fund(t)
	uid := out.pass.Session.UID
	d.run(t, fmt.Sprintf("INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w%d','%s','party%d')", n, uid, n), "UPDATE wallet_accounts SET status='ACTIVE' WHERE uid='"+uid+"'")
	d.warm(t)
	return out
}

func (d *walletTables) warm(t *testing.T) {
	t.Helper()
	d.past(t, "UPDATE wallet_security_cooldowns SET created_at=created_at-interval '25 hours'")
}

// confirmed asks for the letter about a target and reads its link.
func (c *client) confirmed(t *testing.T, to payees.Target) ports.Secret {
	t.Helper()
	c.d.past(t, "DELETE FROM wallet_login_guards WHERE kind LIKE 'TARGET_MAIL%'")
	_, err := c.payees().Mail(t.Context(), from(c.n), c.pass.Session, "mine", to)
	answered(t, err, "")
	return tokenIn(t, c.letter(t), "mail.verifyBeneficiary", c.email, "/recipients")
}

func (c *client) asks(t *testing.T, number string, to payees.Target, token ports.Secret) payees.Request {
	t.Helper()
	return payees.Request{Number: number, Label: "mine", Target: to, FundPassword: ports.NewSecret(fundPassword), Code: c.code(t), Token: token}
}

func (c *client) saves(t *testing.T, number string, to payees.Target) payees.Payee {
	t.Helper()
	out, err := c.payees().Add(t.Context(), from(c.n), c.pass.Session, c.asks(t, number, to, c.confirmed(t, to)))
	answered(t, err, "")
	return out
}

func TestWalletPayees(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.b, walletKey(1))
	one, two, ctx := c.payer(t, d, 1, "one@example.test"), c.payer(t, d, 2, "two@example.test"), t.Context()
	mine, desk := one.pass.Session, c.payees()
	var all []payees.Payee
	for i, k := range []struct {
		to       payees.Target
		currency string
		shown    string
	}{{payeeACH, "USD", "****6789"}, {payeeWire, "USD", "****F00D"}, {payeeChain("ERC20", payeeEther), "USDT", payeeEther}, {payeeChain("TRC20", payeeTron), "USDT", payeeTron}, {payeeChain("SOL", payeeSol), "USDT", payeeSol}} {
		got := one.saves(t, fmt.Sprint("N", i), k.to)
		if got.ID == "" || got.Number != fmt.Sprint("N", i) || got.Label != "mine" || got.Rail != k.to.Rail || got.Currency != k.currency || got.Holder != k.to.Holder || got.Bank != k.to.Bank || got.Shown != k.shown || got.Verified || !got.DeletedAt.IsZero() || time.Since(got.CreatedAt) > time.Minute {
			t.Error("wrong record", k.to.Rail)
		}
		if again, err := desk.Lookup(ctx, mine, got.Number); err != nil || again != got {
			t.Error("another record under the number", k.to.Rail, err)
		}
		all = append(all, got)
	}
	expect(t, d.a, "(SELECT count(*)=5 AND bool_and(saved AND verified_at IS NULL) FROM wallet_beneficiaries) AND (SELECT count(*)=5 FROM wallet_security_events WHERE kind='BENEFICIARY_ADD' AND succeeded) AND (SELECT count(*)=5 AND count(consumed_at)=5 FROM wallet_email_tokens WHERE purpose='VERIFY_BENEFICIARY') AND "+nobodyPaid)
	// Nobody reads a bank account out of the tables, and every wrong guess was given back.
	facts := d.facts(t)
	for _, text := range []string{"Ann Example", "First Example", "00123456789", "00500123", "021000021"} {
		if strings.Contains(facts, text) || strings.Contains(facts, fmt.Sprintf("%x", text)) {
			t.Error("stored in the clear", text)
		}
	}
	expect(t, d.a, "(SELECT coalesce(max(failures),0)=0 FROM wallet_login_guards WHERE kind IN ('PROOF','FUND','FUND_DAY','CODE','CODE_DAY','NUMBER','NUMBER_DAY','TARGET_TOKEN','TARGET_TOKEN_DAY'))")

	page, err := desk.List(ctx, mine, "", 2)
	requireOK(t, err)
	if len(page.Items) != 2 || page.Items[0] != all[4] || page.Items[1] != all[3] || page.Next != all[3].ID {
		t.Fatal("wrong page", page.Next)
	}
	// The one that the page ended with may be deleted meanwhile.
	requireOK(t, desk.Delete(ctx, from(1), mine, all[3].ID))
	page, err = desk.List(ctx, mine, page.Next, 2)
	requireOK(t, err)
	if len(page.Items) != 2 || page.Items[0] != all[2] || page.Items[1] != all[1] || page.Next != all[1].ID {
		t.Fatal("wrong second page", page.Next)
	}
	if page, err = desk.List(ctx, mine, page.Next, 2); err != nil || len(page.Items) != 1 || page.Items[0] != all[0] || page.Next != "" {
		t.Fatal("wrong last page", err, page.Next)
	}

	// It is of nobody else, whatever they ask with.
	theirs := two.pass.Session
	if page, err = desk.List(ctx, theirs, all[4].ID, 0); err != nil || len(page.Items) != 0 {
		t.Error("the targets of another customer", err)
	}
	_, err = desk.Lookup(ctx, theirs, "N0")
	answered(t, err, "NOT_FOUND")
	answered(t, desk.Delete(ctx, from(2), theirs, all[0].ID), "NOT_FOUND")
	answered(t, desk.Delete(ctx, from(1), mine, "none"), "NOT_FOUND")

	// A deleted one stays for whoever knows its number. Added again it is a new one,
	// that nobody has verified.
	d.run(t, "UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE client_beneficiary_id='N2'")
	for range 2 {
		requireOK(t, desk.Delete(ctx, from(1), mine, all[2].ID))
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM wallet_security_events WHERE kind='BENEFICIARY_DELETE')")
	old, err := desk.Lookup(ctx, mine, "N2")
	if answered(t, err, ""); old.DeletedAt.IsZero() || !old.Verified || old.ID != all[2].ID {
		t.Error("the deleted one", old.DeletedAt)
	}
	repeat, err := desk.Add(ctx, from(1), mine, payees.Request{Number: "N2", Label: "mine", Target: payeeChain("ERC20", payeeEther)})
	if answered(t, err, ""); repeat != old {
		t.Error("the repeat of a deleted one")
	}
	// The letter case of the address is its checksum.
	_, err = desk.Mail(ctx, from(1), mine, "mine", payeeChain("ERC20", strings.ToLower(payeeEther)))
	answered(t, err, "TARGET_INVALID")
	if fresh := one.saves(t, "N9", payeeChain("ERC20", payeeEther)); fresh.Verified || fresh.ID == old.ID || fresh.Shown != payeeEther {
		t.Error("the new one has something of the old one")
	}
	// One that was typed for a single withdrawal is of no list, nobody deletes it, and
	// it does not keep its place from a saved one.
	d.past(t, "INSERT INTO wallet_beneficiaries(entity_id,saved,beneficiary_id,wallet_account_id,currency,rail,target_cipher,target_key_version,target_hmac,target_hmac_key_version,display_target)"+
		" SELECT entity_id,false,'typed',wallet_account_id,currency,rail,target_cipher,1,target_hmac,1,display_target FROM wallet_beneficiaries WHERE client_beneficiary_id='N4'")
	if page, err = desk.List(ctx, mine, "", 0); err != nil || len(page.Items) != 4 || page.Items[1] != all[4] {
		t.Error("wrong list", err, len(page.Items))
	}
	answered(t, desk.Delete(ctx, from(1), mine, "typed"), "NOT_FOUND")
	requireOK(t, desk.Delete(ctx, from(1), mine, all[4].ID))
	one.saves(t, "N5", payeeChain("SOL", payeeSol))
	// Another customer may be paid there as well.
	two.saves(t, "N2", payeeChain("ERC20", payeeEther))
	expect(t, d.a, "(SELECT count(*)=9 FROM wallet_beneficiaries) AND "+nobodyPaid)
}

// Whatever is missing, a refusal leaves the number free and both proofs unused.
func TestWalletPayeeRefused(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.b, walletKey(1))
	one, ctx := c.payer(t, d, 1, "one@example.test"), t.Context()
	one.saves(t, "old", payeeACH)
	desk, link := c.payees(), one.confirmed(t, payeeWire)
	kept := "SELECT concat((SELECT count(*) FROM wallet_beneficiaries),' ',(SELECT string_agg(token_hash::text||coalesce(consumed_at::text,''),',' ORDER BY token_hash) FROM wallet_email_tokens))"
	state := func() (out string) {
		t.Helper()
		requireOK(t, d.a.QueryRow(ctx, kept).Scan(&out))
		return out
	}
	before := state()
	refuse := func(name, want, reason string, change func(*payees.Request)) {
		t.Helper()
		in := one.asks(t, "N1", payeeWire, link)
		if change != nil {
			change(&in)
		}
		_, err := desk.Add(ctx, from(1), one.pass.Session, in)
		answered(t, err, want)
		_, err = desk.Lookup(ctx, one.pass.Session, "N1")
		answered(t, err, "NOT_FOUND")
		if state() != before {
			t.Fatal(name, "left something behind")
		}
		expect(t, d.a, "(SELECT last_step=1 FROM wallet_totp_factors WHERE status='ACTIVE')")
		if reason != "" {
			expect(t, d.a, "(SELECT kind='BENEFICIARY_ADD' AND NOT succeeded AND reason_code='"+reason+"' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
		}
		d.past(t, "DELETE FROM wallet_login_guards")
	}
	secret := ports.NewSecret
	refuse("wrong password", "FUND_PASSWORD_INVALID", "BAD_FUND_PASSWORD", func(in *payees.Request) { in.FundPassword = secret(customerPassword) })
	refuse("wrong code", "OTP_INVALID", "BAD_CODE", func(in *payees.Request) { in.Code = secret("000000") })
	refuse("no link", "TOKEN_INVALID", "BAD_TOKEN", func(in *payees.Request) { in.Token = secret("nothing") })
	// The link names one target: every part of it, and nothing but it.
	for name, change := range map[string]func(*payees.Target){"number": func(t *payees.Target) { t.Number = "DE00500123F00E" }, "holder": func(t *payees.Target) { t.Holder = "Eve Example" }, "bank": func(t *payees.Target) { t.Bank = "Other Bank" }, "code": func(t *payees.Target) { t.Code = "BANKFRPPXXX" }} {
		refuse("another "+name, "TOKEN_INVALID", "BAD_TOKEN", func(in *payees.Request) { change(&in.Target) })
	}
	// Whether a target is saved already is for those only who have proved everything.
	saved := one.confirmed(t, payeeACH)
	before = state()
	refuse("saved, wrong password", "FUND_PASSWORD_INVALID", "BAD_FUND_PASSWORD", func(in *payees.Request) {
		in.Target, in.Token, in.FundPassword = payeeACH, saved, secret(customerPassword)
	})
	refuse("saved, wrong code", "OTP_INVALID", "BAD_CODE", func(in *payees.Request) { in.Target, in.Token, in.Code = payeeACH, saved, secret("000000") })
	refuse("saved, wrong link", "TOKEN_INVALID", "BAD_TOKEN", func(in *payees.Request) { in.Target = payeeACH })
	refuse("saved", "BENEFICIARY_EXISTS", "SAVED_BEFORE", func(in *payees.Request) { in.Target, in.Token = payeeACH, saved })
	// The place counts, not the names.
	renamed := payeeACH
	renamed.Holder = "A. Example"
	other := one.confirmed(t, renamed)
	before = state()
	refuse("saved under another name", "BENEFICIARY_EXISTS", "SAVED_BEFORE", func(in *payees.Request) { in.Target, in.Token = renamed, other })
	for name, to := range map[string]payees.Target{"routing number": {Rail: "USD_ABA", Holder: "Ann Example", Bank: "First Example Bank", Number: "00123456789", Code: "021000022"}, "contract": payeeChain("TRC20", contracts["TRC20"])} {
		_, err := desk.Mail(ctx, from(1), one.pass.Session, "mine", to)
		answered(t, err, "TARGET_INVALID")
		// Nor does anybody save it who has got a link for it somehow.
		lenient := desk
		lenient.Checks.Contracts = map[string]string{"TRC20": "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"}
		if to.Rail == "TRC20" {
			_, err = lenient.Mail(ctx, from(1), one.pass.Session, "mine", to)
			answered(t, err, "")
			token := tokenIn(t, one.letter(t), "mail.verifyBeneficiary", one.email, "/recipients")
			before = state()
			refuse(name, "TARGET_INVALID", "TARGET_INVALID", func(in *payees.Request) { in.Target, in.Token = to, token })
		}
	}
	// What the customer lacks comes before the secrets.
	for _, k := range []struct{ name, want, on, off string }{
		{"suspended", "ACCOUNT_SUSPENDED", "UPDATE wallet_accounts SET status='SUSPENDED'", "UPDATE wallet_accounts SET status='ACTIVE'"},
		{"not open yet", "KYC_REQUIRED", "UPDATE wallet_accounts SET status='PROVISIONING'", "UPDATE wallet_accounts SET status='ACTIVE'"},
		{"cooling", "SECURITY_COOLDOWN", "UPDATE wallet_security_cooldowns SET created_at=created_at+interval '2 hours'", "UPDATE wallet_security_cooldowns SET created_at=created_at-interval '2 hours'"},
		{"no address", "EMAIL_UNVERIFIED", "UPDATE wallet_users SET email_verified_at=NULL", "UPDATE wallet_users SET email_verified_at=now()"},
		{"another identity", "UNAUTHENTICATED", "UPDATE wallet_users SET identity_revision=identity_revision+1", "UPDATE wallet_users SET identity_revision=identity_revision-1"},
		{"no fund password", "FUND_PASSWORD_REQUIRED", "UPDATE wallet_users SET login_revision=login_revision+1000,fund_revision=NULL", "UPDATE wallet_users SET login_revision=login_revision-1000,fund_revision=(SELECT max(revision) FROM wallet_fund_passwords)"},
	} {
		d.past(t, k.on)
		refuse(k.name, k.want, "", nil)
		d.past(t, k.off)
	}
	// A database that takes the record back takes everything back with it.
	_, err := d.a.Exec(ctx, "CREATE FUNCTION no_payee() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no' USING ERRCODE='LP003'; END $$;CREATE TRIGGER no_payee AFTER INSERT ON wallet_beneficiaries FOR EACH ROW EXECUTE FUNCTION no_payee()")
	requireOK(t, err)
	refuse("taken back", "UNAVAILABLE", "", nil)
	_, err = d.a.Exec(ctx, "DROP FUNCTION no_payee() CASCADE")
	requireOK(t, err)
	// The same link is still good, and good once.
	in := one.asks(t, "N1", payeeWire, link)
	got, err := desk.Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "")
	requireOK(t, desk.Delete(ctx, from(1), one.pass.Session, got.ID))
	in = one.asks(t, "N2", payeeWire, link)
	_, err = desk.Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "TOKEN_INVALID")
	expect(t, d.a, "(SELECT reason_code='BAD_TOKEN' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
	in = one.asks(t, "N2", payeeWire, one.confirmed(t, payeeWire))
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'")
	_, err = desk.Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "TOKEN_INVALID")
	expect(t, d.a, "(SELECT reason_code='BAD_TOKEN' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
	// So is a code.
	in = one.asks(t, "N3", payeeWire, one.confirmed(t, payeeWire))
	d.past(t, "UPDATE wallet_totp_factors SET last_step=extract(epoch FROM now())::bigint/30+1")
	_, err = desk.Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "OTP_INVALID")
	expect(t, d.a, "(SELECT reason_code='CODE_USED' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
}

// One number means one request. While that is in doubt, nothing says it is free.
func TestWalletPayeeNumbers(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.b, walletKey(1))
	one, ctx := c.payer(t, d, 1, "one@example.test"), t.Context()
	desk, mine := c.payees(), one.pass.Session
	in := one.asks(t, "N1", payeeACH, one.confirmed(t, payeeACH))
	first, err := desk.Add(ctx, from(1), mine, in)
	answered(t, err, "")
	counters := func(want string) {
		t.Helper()
		expect(t, d.a, "(SELECT coalesce(string_agg(kind||failures,' ' ORDER BY kind),'')='"+want+"' FROM wallet_login_guards WHERE failures>0 AND kind NOT LIKE 'TARGET_MAIL%' AND kind NOT IN ('MAIL','SIGNUP','PAIR','IP','EMAIL'))")
	}
	counters("")
	// The code is used, and the second time even the password is wrong. The state of
	// the account does not matter any more either.
	in.FundPassword = ports.NewSecret(customerPassword)
	d.past(t, "UPDATE wallet_accounts SET status='SUSPENDED'")
	if again, err := desk.Add(ctx, from(1), mine, in); err != nil || again != first {
		t.Error("a repeat is not the first one", err)
	}
	d.past(t, "UPDATE wallet_accounts SET status='ACTIVE'")
	counters("")
	// Another content is a mistake that counts, although it is refused.
	for i := range 4 {
		other := in
		if other.Label = "another"; i > 1 {
			other = in
			other.Target.Number = fmt.Sprint(1234, i)
		}
		_, err = desk.Add(ctx, from(1), mine, other)
		answered(t, err, "CONFLICT")
	}
	counters("NUMBER4 NUMBER_DAY4")
	expect(t, d.a, "(SELECT count(*)=4 FROM wallet_security_events WHERE reason_code='NUMBER_REUSED')")
	if again, err := desk.Add(ctx, from(1), mine, in); err != nil || again != first {
		t.Error("a repeat before the lock", err)
	}
	counters("NUMBER4 NUMBER_DAY4")
	wrong := in
	wrong.Target.Number = "99999"
	_, err = desk.Add(ctx, from(1), mine, wrong)
	answered(t, err, "CONFLICT")
	// From here on an old number tells nothing. New ones work, and so does the lookup.
	for _, k := range []payees.Request{in, wrong} {
		_, err = desk.Add(ctx, from(1), mine, k)
		answered(t, err, "RATE_LIMITED")
	}
	// The log says when a lock has begun, and nothing for each request that it stops.
	began := func(reused, tokens, locks int) {
		t.Helper()
		expect(t, d.a, fmt.Sprintf("(SELECT (count(*) FILTER (WHERE reason_code='NUMBER_REUSED'),count(*) FILTER (WHERE reason_code='BAD_TOKEN'),count(*) FILTER (WHERE kind='LOCK' AND uid IS NOT NULL AND reason_code IN ('NUMBER','TARGET_TOKEN')),count(*) FILTER (WHERE reason_code LIKE '%%LOCKED'))=(%d,%d,%d,0) FROM wallet_security_events)", reused, tokens, locks))
	}
	began(5, 0, 1)
	if again, err := desk.Lookup(ctx, mine, "N1"); err != nil || again != first {
		t.Error("the lookup is limited", err)
	}
	one.saves(t, "N2", payeeWire)
	_, err = c.enter(t, 1, one.email, customerPassword)
	answered(t, err, "OTP_REQUIRED") // Not locked: the counters are others.
	// Links of other targets have counters of their own.
	in = one.asks(t, "N3", payeeChain("SOL", payeeSol), ports.NewSecret("nothing"))
	for i := range 6 {
		in.Code = one.code(t)
		_, err = desk.Add(ctx, from(1), mine, in)
		answered(t, err, map[bool]string{true: "TOKEN_INVALID", false: "RATE_LIMITED"}[i < 5])
	}
	counters("NUMBER5 NUMBER_DAY5 TARGET_TOKEN5 TARGET_TOKEN_DAY5")
	began(5, 5, 2)
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '16 minutes',locked_until=NULL WHERE kind IN ('NUMBER','TARGET_TOKEN')")
	if again, err := desk.Add(ctx, from(1), mine, payees.Request{Number: "N1", Label: "mine", Target: payeeACH}); err != nil || again != first {
		t.Error("the lock does not end", err)
	}
}

func TestWalletPayeeMail(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.b, walletKey(1))
	one, two, ctx := c.payer(t, d, 1, "one@example.test"), c.payer(t, d, 2, "two@example.test"), t.Context()
	one.saves(t, "N1", payeeACH)
	d.past(t, "DELETE FROM wallet_login_guards;UPDATE wallet_security_cooldowns SET created_at=created_at+interval '2 hours'")
	desk := c.payees()
	mail := func(who *client, to payees.Target, want string) {
		t.Helper()
		again, err := desk.Mail(ctx, from(who.n), who.pass.Session, "mine", to)
		if answered(t, err, want); err == nil && (time.Until(again) < 50*time.Second || time.Until(again) > time.Minute) {
			t.Fatal("wrong time", again)
		}
	}
	// Saved or not, the answer is the same. Nobody asks for a secret here.
	mail(one, payeeACH, "")
	mail(one, payeeWire, "RATE_LIMITED")
	one.letter(t)
	// The letter names the target in the language of the customer: an address in full,
	// of a bank account no more than its end.
	letters := *desk.Letters
	letters.Text = func(locale, key string) string {
		raw, err := os.ReadFile("../../../contracts/i18n/" + locale + ".json")
		requireOK(t, err)
		texts := map[string]string{}
		requireOK(t, json.Unmarshal(raw, &texts))
		return texts[key]
	}
	desk.Letters = &letters
	for locale, k := range map[string]struct {
		to    payees.Target
		wants []string
	}{"zh-CN": {payeeWire, []string{"您的账户申请添加收款方式", "：Ann Example\n", "：Example Bank\n", "账号尾号：F00D\n"}}, "en-US": {payeeChain("ERC20", payeeEther), []string{"Your account asked to add a payout method", "Wallet address: " + payeeEther + "\n"}}} {
		d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='TARGET_MAIL'")
		two.pass.Session.Locale = locale
		mail(two, k.to, "")
		body := two.letter(t).Message.Body.Reveal()
		for _, want := range append(k.wants, "mine\n", "https://wallet.example.test/app#/recipients?token=") {
			if !strings.Contains(body, want) {
				t.Error("the letter does not say", want, body)
			}
		}
		if strings.Contains(body, payeeWire.Number) || strings.Contains(body, "{") {
			t.Error("the letter says too much", body)
		}
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM wallet_email_tokens WHERE purpose='VERIFY_BENEFICIARY' AND consumed_at IS NULL AND subject_id ~ '^1:[0-9a-f]{64}$' AND uid='"+one.pass.Session.UID+"')")
	// The letters of the login have turns of their own.
	_, err := c.ForgotPassword(ctx, from(1), ports.NewSecret(one.email), ports.Secret{})
	answered(t, err, "")
	for range 9 {
		d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='TARGET_MAIL'")
		mail(one, payeeWire, "")
	}
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='TARGET_MAIL'")
	mail(one, payeeWire, "RATE_LIMITED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '24 hours',locked_until=NULL WHERE kind='TARGET_MAIL_DAY'")
	mail(one, payeeWire, "")
	for state, want := range map[string]string{"PROVISIONING": "KYC_REQUIRED", "SUSPENDED": "ACCOUNT_SUSPENDED"} {
		d.past(t, "UPDATE wallet_accounts SET status='"+state+"'")
		mail(two, payeeWire, want)
	}
	expect(t, d.a, nobodyPaid)
}

// listening collects what the operators would read.
type listening struct {
	sync.Mutex
	strings.Builder
}

func (l *listening) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.Builder.Write(p)
}

func logs(t *testing.T) *listening {
	t.Helper()
	out, before := new(listening), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return out
}

// Two processes with different keys meet the same customer while the keys change.
func TestWalletPayeeKeys(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	old := openCustomers(t, d.b, walletKey(1))
	one := old.payer(t, d, 1, "one@example.test")
	mine := one.pass.Session
	requireOK(t, old.payees().Delete(ctx, from(1), mine, one.saves(t, "N0", payeeACH).ID))
	one.saves(t, "N1", payeeACH)
	before := one.confirmed(t, payeeWire)
	next := openCustomers(t, d.b, walletKey(2), walletKey(1))
	add := func(c *customers, number string, to payees.Target, token ports.Secret, want string) payees.Payee {
		t.Helper()
		got, err := c.payees().Add(ctx, from(1), mine, one.asks(t, number, to, token))
		answered(t, err, want)
		return got
	}
	// The next process knows both keys, so it finds what the older one has written.
	first, err := next.payees().Lookup(ctx, mine, "N1")
	answered(t, err, "")
	if add(next, "N1", payeeACH, ports.Secret{}, "") != first {
		t.Error("another record under the next key")
	}
	add(next, "N2", payeeWire, before, "")
	one.customers = next
	again := one.confirmed(t, payeeACH)
	add(next, "N3", payeeACH, again, "BENEFICIARY_EXISTS")
	sol := one.confirmed(t, payeeChain("SOL", payeeSol))
	expect(t, d.a, "(SELECT array_agg(target_hmac_key_version ORDER BY created_at)='{1,1,2}' FROM wallet_beneficiaries) AND (SELECT count(*)=2 FROM wallet_email_tokens WHERE consumed_at IS NULL AND subject_id LIKE '2:%')")

	// The older process has not got the next key. It knows that it knows nothing.
	out := logs(t)
	one.customers = old
	unread := func(what, reason string) {
		t.Helper()
		if text := out.String(); !strings.Contains(text, "what="+what) || !strings.Contains(text, "version=2") || strings.Contains(text, "Ann") {
			t.Error("nobody hears of", what)
		}
		expect(t, d.a, "(SELECT reason_code='"+reason+"' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
	}
	add(old, "N2", payeeWire, ports.Secret{}, "RESULT_UNKNOWN")
	unread("number", "KEY_UNREADABLE")
	_, err = old.payees().Lookup(ctx, mine, "N2")
	answered(t, err, "UNAVAILABLE")
	add(old, "N4", payeeChain("SOL", payeeSol), sol, "TOKEN_INVALID")
	unread("link", "KEY_UNREADABLE")
	tron := one.confirmed(t, payeeChain("TRC20", payeeTron))
	add(old, "N4", payeeChain("TRC20", payeeTron), tron, "UNAVAILABLE")
	unread("\"saved targets\"", "KEY_UNREADABLE")
	expect(t, d.a, "(SELECT coalesce(max(failures),0)=0 FROM wallet_login_guards WHERE kind LIKE 'NUMBER%' OR kind LIKE 'TARGET_TOKEN%') AND (SELECT count(*)=3 FROM wallet_beneficiaries) AND (SELECT count(*)=3 FROM wallet_email_tokens WHERE purpose='VERIFY_BENEFICIARY' AND consumed_at IS NULL)")

	// The command moves both digests and the text, so the next key alone is enough.
	owner := postgres.New(d.a)
	saved := "INSERT INTO wallet_beneficiaries(entity_id,saved,beneficiary_id,wallet_account_id,currency,rail,target_cipher,target_key_version,target_hmac,target_hmac_key_version,display_target)" +
		" SELECT entity_id,false,'typed',wallet_account_id,currency,rail,~closed~,1,target_hmac,1,display_target FROM wallet_beneficiaries WHERE client_beneficiary_id='N1'"
	d.past(t, saved)
	got, err := next.store.Rekey(ctx, owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyLeft) {
		t.Fatal("replaced what does not open", err)
	}
	rekeyed(t, got[13:], "wallet_beneficiaries 2 1 0;")
	d.past(t, "DELETE FROM wallet_beneficiaries WHERE beneficiary_id='typed'")
	got, err = next.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[13:], "wallet_beneficiaries 0 0 0;wallet_withdrawals 0 0 0;wallet_convert_orders 0 0 0;")
	alone := openCustomers(t, d.b, walletKey(2))
	if moved := add(alone, "N1", payeeACH, ports.Secret{}, ""); moved != first {
		t.Error("another record after the change")
	}
	if gone, err := alone.payees().Lookup(ctx, mine, "N0"); err != nil || gone.DeletedAt.IsZero() || gone.Shown != "****6789" {
		t.Error("the deleted one after the change", err)
	}
	if page, err := alone.payees().List(ctx, mine, "", 0); err != nil || len(page.Items) != 2 || page.Items[1] != first {
		t.Error("the list after the change", err)
	}
	add(alone, "N3", payeeACH, again, "BENEFICIARY_EXISTS")
	add(alone, "N4", payeeChain("TRC20", payeeTron), tron, "TOKEN_INVALID")
	unread("link", "KEY_UNREADABLE")
}

func (d *walletTables) another(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgx.ConnectConfig(t.Context(), d.a.Config())
	requireOK(t, err)
	t.Cleanup(func() { _ = c.Close(context.WithoutCancel(t.Context())) })
	_, err = c.Exec(t.Context(), "SET lock_timeout='5s'") // As the wallet has it.
	requireOK(t, err)
	return c
}

// The first request holds the customer for six seconds and is then stored. Whoever
// comes with the same number has waited for nothing, and must not call it free.
func TestWalletPayeeWaits(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one := openCustomers(t, d.b, walletKey(1)).payer(t, d, 1, "one@example.test")
	in := one.asks(t, "N1", payeeACH, one.confirmed(t, payeeACH))
	_, err := d.a.Exec(ctx, "CREATE FUNCTION slow_payee() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(7),pg_sleep(6); RETURN NULL; END $$;CREATE TRIGGER slow_payee AFTER INSERT ON wallet_beneficiaries FOR EACH ROW EXECUTE FUNCTION slow_payee()")
	requireOK(t, err)
	slow, fast := openCustomers(t, d.another(t), walletKey(1)), openCustomers(t, d.another(t), walletKey(1))
	type answer struct {
		payees.Payee
		err error
	}
	done := make(chan answer, 1)
	go func() {
		got, err := slow.payees().Add(ctx, from(1), one.pass.Session, in)
		done <- answer{got, err}
	}()
	for free := true; free; {
		requireOK(t, d.a.QueryRow(ctx, "SELECT pg_try_advisory_lock(7)").Scan(&free))
		if free {
			_, err = d.a.Exec(ctx, "SELECT pg_advisory_unlock(7)")
			requireOK(t, err)
		}
	}
	_, err = fast.payees().Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "RESULT_UNKNOWN")
	first := <-done
	answered(t, first.err, "")
	found, err := fast.payees().Lookup(ctx, one.pass.Session, "N1")
	answered(t, err, "")
	again, err := fast.payees().Add(ctx, from(1), one.pass.Session, in)
	if answered(t, err, ""); found != first.Payee || again != first.Payee {
		t.Error("another record")
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM wallet_beneficiaries)")
}

// A connection that ends with the commit leaves the outcome open.
func TestWalletPayeeCommitLost(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one := openCustomers(t, d.b, walletKey(1)).payer(t, d, 1, "one@example.test")
	in := one.asks(t, "N1", payeeACH, one.confirmed(t, payeeACH))
	_, err := d.a.Exec(ctx, "CREATE FUNCTION lost_payee() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NULL; END $$;CREATE CONSTRAINT TRIGGER lost_payee AFTER INSERT ON wallet_beneficiaries DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION lost_payee()")
	requireOK(t, err)
	_, err = openCustomers(t, d.another(t), walletKey(1)).payees().Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "RESULT_UNKNOWN")
	_, err = d.a.Exec(ctx, "DROP FUNCTION lost_payee() CASCADE")
	requireOK(t, err)
	// It was not stored. The same request may simply come again.
	_, err = one.payees().Lookup(ctx, one.pass.Session, "N1")
	answered(t, err, "NOT_FOUND")
	_, err = one.payees().Add(ctx, from(1), one.pass.Session, in)
	answered(t, err, "")
}

// Four processes try at the same moment. Together they get no more than one.
func TestWalletPayeeRaces(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one := openCustomers(t, d.b, walletKey(1)).payer(t, d, 1, "one@example.test")
	mine := one.pass.Session
	var processes []payees.Service
	for range 4 {
		processes = append(processes, openCustomers(t, d.another(t), walletKey(1)).payees())
	}
	together := func(do func(n int, desk payees.Service) (payees.Payee, error)) (ids map[string]int, codes map[string]int) {
		t.Helper()
		ids, codes = map[string]int{}, map[string]int{}
		var group sync.WaitGroup
		var lock sync.Mutex
		for n, desk := range processes {
			group.Go(func() {
				got, err := do(n, desk)
				lock.Lock()
				defer lock.Unlock()
				var r walletauth.Refusal
				if errors.As(err, &r) {
					codes[r.Code]++
				} else if err != nil {
					t.Error(err)
				} else {
					ids[got.ID]++
				}
			})
		}
		group.Wait()
		return ids, codes
	}
	in := one.asks(t, "N1", payeeACH, one.confirmed(t, payeeACH))
	ids, codes := together(func(_ int, desk payees.Service) (payees.Payee, error) { return desk.Add(ctx, from(1), mine, in) })
	if len(ids) != 1 || len(codes) != 0 {
		t.Error("one request has more than one record", ids, codes)
	}
	// One place under four numbers: the code and the link are good for one of them.
	in = one.asks(t, "M", payeeWire, one.confirmed(t, payeeWire))
	ids, codes = together(func(n int, desk payees.Service) (payees.Payee, error) {
		own := in
		own.Number = fmt.Sprint("M", n)
		return desk.Add(ctx, from(1), mine, own)
	})
	if len(ids) != 1 || codes["OTP_INVALID"] != 3 {
		t.Error("one place was saved more than once", ids, codes)
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM wallet_beneficiaries)")
	// The looks at the fund password are counted before anybody looks.
	d.past(t, "DELETE FROM wallet_login_guards")
	in = one.asks(t, "P", payeeChain("SOL", payeeSol), ports.NewSecret("nothing"))
	in.FundPassword = ports.NewSecret(customerPassword)
	judged, limited := 0, 0
	for range 4 {
		ids, codes = together(func(_ int, desk payees.Service) (payees.Payee, error) { return desk.Add(ctx, from(1), mine, in) })
		judged, limited = judged+codes["FUND_PASSWORD_INVALID"], limited+codes["ACCOUNT_LOCKED"]
		if len(ids) != 0 {
			t.Fatal("saved with a wrong password")
		}
	}
	if judged != walletRules().Guess.Window || judged+limited != 16 {
		t.Error("looks beyond the limit", judged, limited)
	}
}

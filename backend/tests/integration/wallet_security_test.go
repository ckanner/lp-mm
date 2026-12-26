//go:build integration

package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238 as every authenticator implements it.
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	nextPassword = "a second good password"
	fundPassword = "the secret for the money"
)

// authenticator shows what a telephone shows at that time.
func authenticator(t *testing.T, seed ports.Secret, at time.Time) ports.Secret {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(seed.Reveal())
	requireOK(t, err)
	mac := hmac.New(sha1.New, key)
	requireOK(t, binary.Write(mac, binary.BigEndian, at.Unix()/30))
	sum := mac.Sum(nil)
	n := binary.BigEndian.Uint32(sum[sum[19]&15:]) & 0x7fffffff
	return ports.NewSecret(fmt.Sprintf("%06d", n%1000000))
}

// client is a verified customer in one browser.
type client struct {
	*customers
	d     *walletTables
	n     int
	email string
	pass  walletauth.Pass
	seed  ports.Secret
}

func (c *customers) client(t *testing.T, d *walletTables, n int, email string) *client {
	t.Helper()
	answered(t, c.register(t, n, email), "")
	link := linkIn(t, c.letter(t))
	out := &client{customers: c, d: d, n: n, email: email}
	out.signIn(t, customerPassword)
	answered(t, c.VerifyEmail(t.Context(), from(n), out.pass.Session, link), "")
	out.read(t)
	return out
}

func (c *client) signIn(t *testing.T, password string) {
	t.Helper()
	in := login(c.email, password)
	if c.seed != (ports.Secret{}) {
		in.Code = c.code(t)
	}
	pass, err := c.SignIn(t.Context(), from(c.n), in)
	answered(t, err, "")
	c.pass = pass
}

func (c *client) read(t *testing.T) {
	t.Helper()
	session, err := c.Read(t.Context(), c.pass.Ticket)
	answered(t, err, "")
	c.pass.Session = session
}

// code belongs to this moment. No window counts as used before.
func (c *client) code(t *testing.T) ports.Secret {
	t.Helper()
	c.d.past(t, "UPDATE wallet_totp_factors SET last_step=1 WHERE status='ACTIVE'")
	return authenticator(t, c.seed, time.Now())
}

func (c *client) bind(t *testing.T) {
	t.Helper()
	in, code := ports.NewSecret(customerPassword), ports.Secret{}
	if c.seed != (ports.Secret{}) {
		code = c.code(t)
	}
	e, err := c.EnrollTotp(t.Context(), from(c.n), c.pass.Session, in, code)
	answered(t, err, "")
	pass, err := c.ConfirmTotp(t.Context(), from(c.n), c.pass.Session, e.ID, authenticator(t, e.Secret, time.Now()))
	answered(t, err, "")
	c.pass, c.seed = pass, e.Secret
}

func (c *client) fund(t *testing.T) {
	t.Helper()
	in := walletauth.FundPasswordChange{Login: ports.NewSecret(customerPassword), Next: ports.NewSecret(fundPassword)}
	if c.seed != (ports.Secret{}) {
		in.Code = c.code(t)
	}
	pass, err := c.SetFundPassword(t.Context(), from(c.n), c.pass.Session, in)
	answered(t, err, "")
	c.pass = pass
}

func (c *client) gone(t *testing.T) {
	t.Helper()
	_, err := c.Read(t.Context(), c.pass.Ticket)
	answered(t, err, "UNAUTHENTICATED")
}

// tokenIn reads the link of a letter to one page.
func tokenIn(t *testing.T, job walletauth.Job, template, to, page string) ports.Secret {
	t.Helper()
	_, rest, ok := strings.Cut(job.Message.Body.Reveal(), "https://wallet.example.test/app#"+page+"?token=")
	token, _, _ := strings.Cut(rest, " ")
	if !ok || len(token) != 43 || job.Message.Template != template || job.Message.To.Reveal() != to {
		t.Fatal("wrong letter", job.Message.Template)
	}
	return ports.NewSecret(token)
}

// nobodyPaid holds after everything here: proving who one is moves no money.
const nobodyPaid = "(SELECT count(*)=0 FROM ledger_accounts) AND (SELECT count(*)=0 FROM journals) AND (SELECT count(*)=0 FROM entries)"

// letters lets the next one pass.
func (d *walletTables) letters(t *testing.T) {
	t.Helper()
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind IN ('MAIL','SIGNUP','FORGOT')")
}

// both runs one call in two processes at the same moment and returns the two
// answers, the good one first.
func both(one, two func() error) (error, error) {
	var group sync.WaitGroup
	results := make([]error, 2)
	for i, call := range []func() error{one, two} {
		group.Go(func() { results[i] = call() })
	}
	group.Wait()
	if results[0] != nil {
		return results[1], results[0]
	}
	return results[0], results[1]
}

func TestWalletReset(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	other := openCustomers(t, d.b, walletKey(1))
	const email = "person@example.test"
	// A stranger has registered the address and sits in the account.
	answered(t, c.register(t, 1, email), "")
	verify := linkIn(t, c.letter(t))
	thief, err := c.enter(t, 1, email, customerPassword)
	answered(t, err, "")

	forgot := func(n int, address, want string) {
		t.Helper()
		again, err := c.ForgotPassword(ctx, from(n), ports.NewSecret(address), ports.Secret{})
		if answered(t, err, want); err == nil && (time.Until(again) < 50*time.Second || time.Until(again) > time.Minute) {
			t.Fatal("wrong time", again)
		}
	}
	reset := func(c *customers, token ports.Secret, next string) error {
		_, err := c.ResetPassword(ctx, from(2), token, ports.NewSecret(next))
		return err
	}
	// Known or not, the answer and the limit are the same. Only one gets a letter.
	for _, address := range []string{email, "nobody@example.test"} {
		forgot(2, address, "")
		forgot(3, address, "RATE_LIMITED")
	}
	expect(t, d.b, "(SELECT count(*)=2 FROM wallet_mail_outbox) AND (SELECT array_agg(reason_code ORDER BY event_id)='{\"\",NO_USER}' FROM wallet_security_events WHERE kind='FORGOT')")
	first := tokenIn(t, c.letter(t), "mail.resetPassword", email, "/reset-password")
	d.letters(t)
	forgot(2, email, "")
	second := tokenIn(t, c.letter(t), "mail.resetPassword", email, "/reset-password")
	answered(t, reset(c, verify, nextPassword), "TOKEN_INVALID")
	answered(t, c.VerifyEmail(ctx, from(1), thief.Session, first), "TOKEN_INVALID")
	answered(t, reset(c, first, "1234567"), "PASSWORD_WEAK")
	answered(t, reset(c, first, customerPassword), "PASSWORD_REUSED")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'")
	answered(t, reset(c, first, nextPassword), "TOKEN_INVALID")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at+interval '1 hour',expires_at=expires_at+interval '1 hour'")

	// Two good links at once: one of them decides, the other one is over.
	one, two := both(func() error { return reset(c, first, nextPassword) }, func() error { return reset(other, second, nextPassword) })
	answered(t, one, "")
	answered(t, two, "TOKEN_INVALID")
	answered(t, reset(c, first, "a third good password"), "TOKEN_INVALID")
	answered(t, reset(c, second, "a third good password"), "TOKEN_INVALID")
	// The mailbox has proved its owner. The stranger is out, with everything.
	_, err = c.Read(ctx, thief.Ticket)
	answered(t, err, "UNAUTHENTICATED")
	_, err = c.enter(t, 1, email, customerPassword)
	answered(t, err, "INVALID_CREDENTIALS")
	owner, err := c.enter(t, 2, email, nextPassword)
	if answered(t, err, ""); !owner.Session.Verified || owner.Session.Revision != 2 {
		t.Fatal("the address is not verified")
	}
	expect(t, d.b, "(SELECT count(*)=3 AND count(consumed_at)=1 AND count(voided_at)=2 FROM wallet_email_tokens) AND (SELECT count(*)=2 AND max(revision)=2 FROM wallet_login_credentials)")
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and(reason='LOGIN_PASSWORD_RESET' AND hours=24) FROM wallet_security_cooldowns) AND (SELECT count(*)=1 FROM wallet_security_events WHERE kind='PASSWORD_RESET' AND succeeded)")

	// While others keep the address locked, this is the way back in.
	d.letters(t)
	forgot(2, email, "")
	d.past(t, "UPDATE wallet_login_guards SET failures=50 WHERE kind='EMAIL'")
	_, err = c.enter(t, 4, email, nextPassword)
	answered(t, err, "ACCOUNT_LOCKED")
	pass, err := c.ResetPassword(ctx, from(4), tokenIn(t, c.letter(t), "mail.resetPassword", email, "/reset-password"), ports.NewSecret("a third good password"))
	answered(t, err, "")
	in := login(email, "a third good password")
	_, err = c.SignIn(ctx, from(4), in)
	answered(t, err, "ACCOUNT_LOCKED")
	in.Device = pass.Device
	_, err = c.SignIn(ctx, from(4), in)
	answered(t, err, "")

	// A disabled customer looks like everybody else, and gets no letter.
	d.letters(t)
	d.run(t, "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1")
	forgot(2, email, "")
	expect(t, d.b, "(SELECT count(*)=4 FROM wallet_mail_outbox) AND "+nobodyPaid)
}

func TestWalletPasswordChange(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	other := openCustomers(t, d.b, walletKey(1))
	p := c.client(t, d, 1, "person@example.test")
	elsewhere, err := c.enter(t, 2, p.email, customerPassword)
	answered(t, err, "")
	answered(t, func() error {
		_, err := c.ForgotPassword(ctx, from(1), ports.NewSecret(p.email), ports.Secret{})
		return err
	}(), "")
	reset := tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	change := func(c *customers, current, next string) error {
		_, err := c.ChangePassword(ctx, from(1), p.pass.Session, walletauth.PasswordChange{Current: ports.NewSecret(current), Next: ports.NewSecret(next)})
		return err
	}
	answered(t, change(c, "wrong horse battery", nextPassword), "INVALID_CREDENTIALS")
	answered(t, change(c, customerPassword, customerPassword), "PASSWORD_REUSED")
	one, two := both(func() error { return change(c, customerPassword, nextPassword) }, func() error { return change(other, customerPassword, "another good password") })
	answered(t, one, "")
	// Who comes second is refused, whether before or after its own proof.
	if text := fmt.Sprint(two); !strings.Contains(text, "CONFLICT") && !strings.Contains(text, "UNAUTHENTICATED") {
		t.Fatal("both changes were accepted", two)
	}
	expect(t, d.b, "(SELECT login_revision=2 AND identity_revision=2 FROM wallet_users) AND (SELECT count(*)=2 FROM wallet_login_credentials) AND (SELECT count(*)=1 FROM wallet_security_cooldowns)")
	p.gone(t)
	_, err = c.Read(ctx, elsewhere.Ticket)
	answered(t, err, "UNAUTHENTICATED")
	_, err = c.ResetPassword(ctx, from(1), reset, ports.NewSecret("a third good password"))
	answered(t, err, "TOKEN_INVALID")
	_, err = c.enter(t, 1, p.email, customerPassword)
	answered(t, err, "INVALID_CREDENTIALS")

	// The other change waits for the first one inside of its last transaction.
	q := c.client(t, d, 3, "other@example.test")
	proved, err := c.store.Examine(ctx, from(3), q.pass.Session.UID)
	answered(t, err, "")
	secret := walletauth.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), MemoryKiB: 19456, Iterations: 2, Parallelism: 1}
	apply := func(c *customers, next string) func() error {
		return func() error {
			_, err := c.store.Apply(ctx, from(3), proved, walletauth.Change{Kind: "PASSWORD_CHANGE", Cooldown: "LOGIN_PASSWORD_CHANGED", Login: &secret, Next: walletauth.Entry{Device: []byte(strings.Repeat(next, 32))}})
			return err
		}
	}
	one, two = both(apply(c, "a"), apply(other, "b"))
	answered(t, one, "")
	answered(t, two, "CONFLICT")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_security_events WHERE kind='PASSWORD_CHANGE' AND reason_code='CHANGED' AND uid='"+proved.UID+"') AND "+nobodyPaid)
}

func TestWalletTotp(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	other := openCustomers(t, d.b, walletKey(1))
	p := c.client(t, d, 1, "person@example.test")
	password := ports.NewSecret(customerPassword)

	// It binds once its first code was right, within ten minutes.
	e, err := c.EnrollTotp(ctx, from(1), p.pass.Session, password, ports.Secret{})
	answered(t, err, "")
	if wait := time.Until(e.ExpiresAt); wait > 10*time.Minute || wait < 9*time.Minute || strings.Contains(e.URI.Reveal(), "@") {
		t.Fatal("wrong enrolment", wait)
	}
	expect(t, d.b, "(SELECT position('"+e.Secret.Reveal()+"' in encode(secret_cipher,'escape'))=0 AND status='ENROLLING' FROM wallet_totp_factors)")
	confirm := func(id string, code ports.Secret) error {
		_, err := c.ConfirmTotp(ctx, from(1), p.pass.Session, id, code)
		return err
	}
	answered(t, confirm(e.ID, authenticator(t, e.Secret, time.Now().Add(-2*time.Minute))), "OTP_INVALID")
	d.past(t, "UPDATE wallet_totp_factors SET created_at=created_at-interval '10 minutes'")
	answered(t, confirm(e.ID, authenticator(t, e.Secret, time.Now())), "CONFLICT")
	old := e
	e, err = c.EnrollTotp(ctx, from(1), p.pass.Session, password, ports.Secret{})
	answered(t, err, "")
	answered(t, confirm(old.ID, authenticator(t, old.Secret, time.Now())), "CONFLICT")
	first := p.pass
	code := authenticator(t, e.Secret, time.Now())
	pass, err := c.ConfirmTotp(ctx, from(1), p.pass.Session, e.ID, code)
	answered(t, err, "")
	if _, err = c.Read(ctx, first.Ticket); !pass.Session.TwoFactor || pass.Session.CooldownUntil.IsZero() {
		t.Fatal("not bound")
	}
	answered(t, err, "UNAUTHENTICATED")
	p.pass, p.seed = pass, e.Secret

	// The code that bound it is spent. So is each other one, for everybody.
	in := login(p.email, customerPassword)
	enter := func(c *customers, code ports.Secret) error {
		in := in
		in.Code = code
		_, err := c.SignIn(ctx, from(1), in)
		return err
	}
	answered(t, enter(c, ports.Secret{}), "OTP_REQUIRED")
	answered(t, enter(c, code), "OTP_INVALID")
	expect(t, d.b, "(SELECT reason_code='CODE_USED' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1) AND (SELECT failures=0 FROM wallet_login_guards WHERE kind='PROOF' ORDER BY updated_at DESC LIMIT 1)")
	d.past(t, "UPDATE wallet_login_guards SET failures=0")
	code = p.code(t)
	one, two := both(func() error { return enter(c, code) }, func() error { return enter(other, code) })
	answered(t, one, "")
	answered(t, two, "OTP_INVALID")
	// A session proves nothing by itself, and the code of a sign-in does not serve twice.
	change := walletauth.PasswordChange{Current: password, Next: ports.NewSecret(nextPassword), Code: code}
	_, err = c.ChangePassword(ctx, from(1), p.pass.Session, change)
	answered(t, err, "OTP_INVALID")
	change.Code = ports.Secret{}
	_, err = c.ChangePassword(ctx, from(1), p.pass.Session, change)
	answered(t, err, "OTP_REQUIRED")

	// Another authenticator needs a code of this one, which works until the end.
	_, err = c.EnrollTotp(ctx, from(1), p.pass.Session, password, ports.Secret{})
	answered(t, err, "OTP_REQUIRED")
	former := p.seed
	p.bind(t)
	d.past(t, "UPDATE wallet_totp_factors SET last_step=1 WHERE status='ACTIVE'")
	answered(t, enter(c, authenticator(t, former, time.Now())), "OTP_INVALID")
	answered(t, enter(c, p.code(t)), "")
	expect(t, d.b, "(SELECT array_agg(status ORDER BY created_at)='{RETIRED,RETIRED,ACTIVE}' FROM wallet_totp_factors)")

	// Guesses at one moment in two processes have five places together. The right
	// code is locked with them, and one that was used up does not open it later.
	d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL")
	var group sync.WaitGroup
	results := make(chan string, 12)
	for _, process := range []*customers{c, other} {
		group.Go(func() {
			for range 6 {
				_, err := process.EnrollTotp(context.Background(), from(1), p.pass.Session, password, ports.NewSecret("000000x"))
				results <- fmt.Sprint(err)
			}
		})
	}
	group.Wait()
	close(results)
	var answers []string
	for text := range results {
		answers = append(answers, text[strings.LastIndex(text, " ")+1:])
	}
	slices.Sort(answers)
	if want := slices.Concat(slices.Repeat([]string{"ACCOUNT_LOCKED"}, 7), slices.Repeat([]string{"OTP_INVALID"}, 5)); !slices.Equal(answers, want) {
		t.Fatal("guesses beyond the limit", answers)
	}
	d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL WHERE kind<>'PROOF'")
	answered(t, enter(c, p.code(t)), "ACCOUNT_LOCKED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '16 minutes',locked_until=locked_until-interval '16 minutes'")
	answered(t, enter(c, p.code(t)), "")
	expect(t, d.b, nobodyPaid)
}

func TestWalletFundPassword(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	answered(t, c.register(t, 9, "new@example.test"), "")
	fresh, err := c.enter(t, 9, "new@example.test", customerPassword)
	answered(t, err, "")
	set := func(who walletauth.Session, current, next string) error {
		_, err := c.SetFundPassword(ctx, from(1), who, walletauth.FundPasswordChange{Login: ports.NewSecret(customerPassword), Current: ports.NewSecret(current), Next: ports.NewSecret(next)})
		return err
	}
	answered(t, set(fresh.Session, "", fundPassword), "EMAIL_UNVERIFIED")
	answered(t, fresh.Session.MayMoveFunds(false), "EMAIL_UNVERIFIED")
	_ = c.letter(t)

	p := c.client(t, d, 1, "person@example.test")
	answered(t, p.pass.Session.MayMoveFunds(false), "")
	answered(t, p.pass.Session.MayMoveFunds(true), "FUND_PASSWORD_REQUIRED")
	answered(t, set(p.pass.Session, "", customerPassword), "PASSWORD_REUSED")
	first := p.pass
	p.fund(t)
	if _, err = c.Read(ctx, first.Ticket); !p.pass.Session.FundPassword || p.pass.Session.Revision != 2 {
		t.Fatal("not set")
	}
	answered(t, err, "UNAUTHENTICATED")
	answered(t, p.pass.Session.MayMoveFunds(true), "TOTP_REQUIRED")
	answered(t, set(p.pass.Session, "", nextPassword), "FUND_PASSWORD_REQUIRED")
	answered(t, set(p.pass.Session, customerPassword, nextPassword), "FUND_PASSWORD_INVALID")
	answered(t, set(p.pass.Session, fundPassword, fundPassword), "PASSWORD_REUSED")
	p.bind(t)

	// The clock of the database ends the cooldown, a day after the last change and
	// not after the first one.
	ends := p.pass.Session.CooldownUntil
	answered(t, p.pass.Session.MayMoveFunds(true), "SECURITY_COOLDOWN")
	expect(t, d.b, "(SELECT max(created_at)+interval '24 hours'='"+ends.Format(time.RFC3339Nano)+"' AND count(*)=2 FROM wallet_security_cooldowns)")
	d.past(t, "UPDATE wallet_sessions SET expires_at=expires_at+interval '48 hours'")
	d.past(t, "UPDATE wallet_security_cooldowns SET created_at=created_at-interval '24 hours' WHERE reason='FUND_PASSWORD_CHANGED'")
	d.past(t, "UPDATE wallet_security_cooldowns SET created_at=clock_timestamp()-interval '24 hours'+interval '20 seconds' WHERE reason='TOTP_CHANGED'")
	p.read(t)
	answered(t, p.pass.Session.MayMoveFunds(true), "SECURITY_COOLDOWN")
	if wait := time.Until(p.pass.Session.CooldownUntil); wait > 21*time.Second {
		t.Fatal("wrong end", wait)
	}
	answered(t, p.pass.Session.MayMoveFunds(false), "")
	d.past(t, "UPDATE wallet_security_cooldowns SET created_at=clock_timestamp()-interval '24 hours' WHERE reason='TOTP_CHANGED'")
	p.read(t)
	answered(t, p.pass.Session.MayMoveFunds(true), "")

	// Whoever finds an open session cannot try fund passwords for long. A new
	// identity takes these guesses along.
	guess := walletauth.FundPasswordChange{Login: ports.NewSecret(customerPassword), Current: ports.NewSecret("a wrong fund password"), Next: ports.NewSecret(nextPassword)}
	for range 4 { // The first of the five was the wrong one above.
		_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, guess)
		answered(t, err, "FUND_PASSWORD_INVALID")
	}
	guess.Current, guess.Code = ports.NewSecret(fundPassword), p.code(t)
	_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, guess)
	answered(t, err, "ACCOUNT_LOCKED")
	_, err = c.ForgotPassword(ctx, from(1), ports.NewSecret(p.email), ports.Secret{})
	answered(t, err, "")
	reset := tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	_, err = c.ResetPassword(ctx, from(1), reset, ports.NewSecret(fundPassword))
	answered(t, err, "PASSWORD_REUSED")
	_, err = c.ResetPassword(ctx, from(1), reset, ports.NewSecret(nextPassword))
	answered(t, err, "")
	p.signIn(t, nextPassword)
	guess.Login, guess.Next, guess.Code = ports.NewSecret(nextPassword), ports.NewSecret("another secret for the money"), p.code(t)
	_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, guess)
	answered(t, err, "ACCOUNT_LOCKED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '16 minutes',locked_until=locked_until-interval '16 minutes' WHERE kind='FUND'")
	_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, guess)
	answered(t, err, "")
	expect(t, d.b, "(SELECT fund_revision=2 FROM wallet_users WHERE uid='"+p.pass.Session.UID+"') AND "+nobodyPaid)
}

func TestWalletEmailChange(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	q := c.client(t, d, 2, "other@example.test")
	propose := func(p *client, to string) (walletauth.EmailChange, error) {
		return c.ChangeEmail(ctx, from(p.n), p.pass.Session, walletauth.EmailRequest{Password: ports.NewSecret(customerPassword), Email: ports.NewSecret(to)})
	}
	confirm := func(p *client, token ports.Secret) (walletauth.EmailChange, error) {
		change, pass, err := c.ConfirmEmailChange(ctx, from(p.n), p.pass.Session, token)
		if (pass.Device != (ports.Secret{})) != (change.Status == "COMPLETED") {
			t.Fatal("wrong end of a change")
		}
		return change, err
	}
	links := func(old, next string) (ports.Secret, ports.Secret) {
		t.Helper()
		return tokenIn(t, c.letter(t), "mail.changeEmailOld", old, "/change-email"), tokenIn(t, c.letter(t), "mail.changeEmailNew", next, "/change-email")
	}
	_, err := c.ReadEmailChange(ctx, p.pass.Session)
	answered(t, err, "NOT_FOUND")
	_, err = propose(p, "PERSON@example.test")
	answered(t, err, "INVALID_REQUEST")

	// The first links end with the second change, those with the cancellation.
	d.letters(t)
	_, err = propose(p, "first@example.test")
	answered(t, err, "")
	_, err = propose(p, "second@example.test")
	answered(t, err, "RATE_LIMITED")
	leave, enter := links(p.email, "first@example.test")
	d.letters(t)
	change, err := propose(p, "Next@example.test")
	if answered(t, err, ""); change.Status != "PENDING" || !change.OldRequired || change.OldConfirmed || change.NewConfirmed || change.Email.Reveal() != "Next@example.test" ||
		time.Until(change.ExpiresAt) > 30*time.Minute || time.Until(change.ResendAt) > time.Minute {
		t.Fatal("wrong change")
	}
	for _, link := range []ports.Secret{leave, enter} {
		_, err = confirm(p, link)
		answered(t, err, "TOKEN_INVALID")
	}
	_, enter = links(p.email, "Next@example.test")
	change, err = c.CancelEmailChange(ctx, from(1), p.pass.Session)
	if answered(t, err, ""); change.Status != "CANCELLED" {
		t.Fatal("not cancelled")
	}
	_, err = confirm(p, enter)
	answered(t, err, "TOKEN_INVALID")

	// Each side needs the session of the same customer. Either comes first.
	d.letters(t)
	_, err = c.ForgotPassword(ctx, from(1), ports.NewSecret(p.email), ports.Secret{})
	answered(t, err, "")
	reset := tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	_, err = propose(p, "Next@example.test")
	answered(t, err, "")
	leave, enter = links(p.email, "Next@example.test")
	_, err = confirm(q, enter)
	answered(t, err, "UNAUTHENTICATED")
	change, err = confirm(p, enter)
	if answered(t, err, ""); change.Status != "PENDING" || !change.NewConfirmed || change.OldConfirmed {
		t.Fatal("one side is enough")
	}
	_, err = confirm(p, enter)
	answered(t, err, "TOKEN_INVALID")
	expect(t, d.b, "(SELECT identity_revision=1 FROM wallet_users WHERE uid='"+p.pass.Session.UID+"')")
	change, err = confirm(p, leave)
	if answered(t, err, ""); change.Status != "COMPLETED" {
		t.Fatal("not completed")
	}
	p.gone(t)
	for _, address := range []string{p.email, "nobody@example.test"} {
		_, err = c.enter(t, 1, address, customerPassword)
		answered(t, err, "INVALID_CREDENTIALS")
	}
	_, err = c.ResetPassword(ctx, from(1), reset, ports.NewSecret(nextPassword))
	answered(t, err, "TOKEN_INVALID")
	p.email = "next@example.test"
	p.signIn(t, customerPassword)
	if s := p.pass.Session; !s.Verified || s.Email.Reveal() != "Next@example.test" || s.CooldownUntil.IsZero() || s.Revision != 2 {
		t.Fatal("wrong customer")
	}
	expect(t, d.b, "(SELECT reason='EMAIL_CHANGED' AND count(*) OVER ()=1 FROM wallet_security_cooldowns)")

	// A taken address: the same answer, and its owner reads what happened. The old
	// address alone completes nothing.
	d.letters(t)
	change, err = propose(q, "NEXT@example.test")
	if answered(t, err, ""); change.Status != "PENDING" {
		t.Fatal("the answer tells")
	}
	leave = tokenIn(t, c.letter(t), "mail.changeEmailOld", q.email, "/change-email")
	if n := c.letter(t).Message; n.Template != "mail.accountExists" || n.To.Reveal() != "Next@example.test" {
		t.Fatal("wrong notice", n.Template)
	}
	if change, err = confirm(q, leave); change.Status != "PENDING" {
		t.Fatal("moved to the address of somebody else", err)
	}
	// Registered in the middle: whoever was there first keeps it.
	d.letters(t)
	_, err = propose(q, "late@example.test")
	answered(t, err, "")
	leave, enter = links(q.email, "late@example.test")
	d.letters(t)
	answered(t, c.register(t, 3, "late@example.test"), "")
	_, err = confirm(q, leave)
	answered(t, err, "")
	_, err = confirm(q, enter)
	answered(t, err, "EMAIL_TAKEN")
	change, err = c.ReadEmailChange(ctx, q.pass.Session)
	if answered(t, err, ""); change.Status != "CANCELLED" {
		t.Fatal("still open", change.Status)
	}
	_ = c.letter(t)

	// Too late. Nobody has to clean up for that.
	d.letters(t)
	_, err = propose(q, "last@example.test")
	answered(t, err, "")
	_, enter = links(q.email, "last@example.test")
	d.past(t, "UPDATE wallet_email_changes SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour';UPDATE wallet_email_tokens SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'")
	_, err = confirm(q, enter)
	answered(t, err, "TOKEN_INVALID")
	change, err = c.ReadEmailChange(ctx, q.pass.Session)
	if answered(t, err, ""); change.Status != "EXPIRED" {
		t.Fatal("still open", change.Status)
	}
	expect(t, d.b, nobodyPaid)
}

// The digest of the old address may still be under the older key.
func TestWalletEmailChangeKeys(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	old := openCustomers(t, d.a, walletKey(1)).client(t, d, 1, "person@example.test")
	answered(t, openCustomers(t, d.a, walletKey(1)).register(t, 2, "other@example.test"), "")
	c := openCustomers(t, d.b, walletKey(2), walletKey(1))
	_ = c.letter(t)
	in := walletauth.EmailRequest{Password: ports.NewSecret(customerPassword), Email: ports.NewSecret("next@example.test")}
	d.letters(t)
	_, err := openCustomers(t, d.b, walletKey(1), walletKey(3)).ChangeEmail(ctx, from(1), old.pass.Session, in)
	answered(t, err, "")
	d.letters(t)
	_, err = c.ChangeEmail(ctx, from(1), old.pass.Session, in)
	answered(t, err, "")
	expect(t, d.a, "(SELECT array_agg(new_email_hmac_key_version ORDER BY created_at)='{1,1}' AND array_agg(new_email_key_version ORDER BY created_at)='{1,2}' FROM wallet_email_changes)")
	for range 2 {
		if _, found, err := c.store.Outbox(time.Minute).Claim(ctx); found != walletauth.Ended || err != nil {
			t.Fatal("a letter of the first change", err)
		}
	}
	leave, enter := tokenIn(t, c.letter(t), "mail.changeEmailOld", old.email, "/change-email"), tokenIn(t, c.letter(t), "mail.changeEmailNew", "next@example.test", "/change-email")
	for _, link := range []ports.Secret{leave, enter} {
		_, _, err = c.ConfirmEmailChange(ctx, from(1), old.pass.Session, link)
		answered(t, err, "")
	}
	_, err = c.enter(t, 1, "next@example.test", customerPassword)
	answered(t, err, "")
	// Nobody may take the address of somebody whom this process cannot see.
	d.letters(t)
	next, err := c.enter(t, 1, "next@example.test", customerPassword)
	answered(t, err, "")
	answered(t, c.register(t, 5, "unseen@example.test"), "")
	d.past(t, "UPDATE wallet_users SET email_hmac_key_version=7 WHERE identity_revision=1 AND email_hmac_key_version=2")
	d.letters(t)
	in.Email = ports.NewSecret("third@example.test")
	for range 2 {
		_, err = c.ChangeEmail(ctx, from(1), next.Session, in)
		answered(t, err, "UNAVAILABLE")
	}
}

func TestWalletRecovery(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	p.fund(t)
	p.bind(t)
	document := func(uid, id, slot string) {
		t.Helper()
		d.run(t, "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version,detached_at) VALUES('issuer',@"+id+"@,'"+uid+"','"+slot+"','image/png',10,#"+id+"#,'"+id+"',~"+id+"~,1,CASE WHEN '"+id+"'='a4' THEN now() END)")
	}
	uid := p.pass.Session.UID
	// Of another kind, refused by the scanner, and replaced by the customer.
	document(uid, "a2", "addressProof")
	document(uid, "a3", "recoveryIdentity")
	document(uid, "a4", "recoveryIdentity")
	d.run(t, "UPDATE kyc_attachments SET scan_status='REJECTED',scan_report='x',scanned_at=now() WHERE attachment_id=@a3@")
	in := login(p.email, customerPassword)
	in.Recovery = true
	rescue, err := c.SignIn(ctx, from(1), in)
	if answered(t, err, ""); rescue.Session.Scope != "RECOVERY" || rescue.Device != (ports.Secret{}) {
		t.Fatal("wrong recovery session")
	}
	answered(t, rescue.Session.MayMoveFunds(false), "FORBIDDEN")
	_, err = c.ReadRecovery(ctx, rescue.Session)
	answered(t, err, "NOT_FOUND")
	mailed := func() ports.Secret {
		t.Helper()
		d.letters(t)
		_, err := c.SendRecoveryMail(ctx, from(1), rescue.Session)
		answered(t, err, "")
		return tokenIn(t, c.letter(t), "mail.recovery", p.email, "/recovery")
	}
	start := func(who walletauth.Session, r walletauth.RecoveryRequest) error {
		r.Password = ports.NewSecret(customerPassword)
		_, err := c.StartRecovery(ctx, from(1), who, r)
		return err
	}
	link := mailed()
	lost := walletauth.RecoveryRequest{Kind: "LOST_TOTP", Attachment: numbered("a1"), Token: link}
	forgot := walletauth.RecoveryRequest{Kind: "LOST_FUND_PASSWORD", Fund: ports.NewSecret("another secret for the money"), Token: link}
	answered(t, start(rescue.Session, forgot), "FORBIDDEN")
	for _, id := range []string{"a2", "a3", "a4", "a9"} {
		bad := lost
		bad.Attachment = numbered(id)
		answered(t, start(rescue.Session, bad), "ATTACHMENT_INVALID")
	}
	d.run(t, "UPDATE kyc_attachments SET detached_at=now() WHERE attachment_id=@a3@")
	document(uid, "a1", "recoveryIdentity")
	answered(t, start(rescue.Session, lost), "")
	answered(t, start(rescue.Session, lost), "CONFLICT")
	expect(t, d.b, "(SELECT status='ACTIVE' FROM wallet_totp_factors) AND (SELECT count(*)=2 FROM wallet_security_cooldowns)")

	// Two different people release the account, and nothing happens before that.
	seen, err := c.ReadRecovery(ctx, rescue.Session)
	if answered(t, err, ""); seen.Status != "PENDING_REVIEW" || !seen.DecidedAt.IsZero() {
		t.Fatal("wrong request")
	}
	one, two := d.reviewers(t)
	review := func(id string, by *staff, consent, want string, seen ...string) {
		t.Helper()
		by.says(t, verdict(id, consent, "checked by "+by.user.Principal, seen...), want)
	}
	review("nothing", one, "AGREE", "NOT_FOUND")
	d.enrolled(t, "app1", uid, "APPROVED_INTERNAL")
	// Nobody has seen a document that the scanner has not let through. Another
	// customer may use the same number.
	other := c.client(t, d, 2, "other@example.test").pass.Session.UID
	d.run(t, "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version) VALUES('issuer',@a1@,'"+other+"','recoveryIdentity','image/png',10,#a1#,'other',~a1~,1)")
	const passed = "UPDATE kyc_attachments SET scan_status='CLEAN',scan_report='x',scanned_at=now() WHERE attachment_id=@a1@ AND uid"
	d.run(t, passed+"='"+other+"'")
	review(seen.ID, one, "AGREE", "ATTACHMENT_NOT_READY")
	d.run(t, passed+"='"+uid+"'")
	review(seen.ID, one, "AGREE", "DOCUMENTS_NOT_VIEWED")
	d.seen(t)
	review(seen.ID, one, "AGREE", "")
	review(seen.ID, one, "AGREE", "SAME_PERSON")
	p.read(t)
	review(seen.ID, two, "AGREE", "RECOVERY_STALE")
	review(seen.ID, two, "AGREE", "", "2")
	review(seen.ID, two, "AGREE", "CONFLICT", "2")
	expect(t, d.b, "(SELECT (reviewed_by,review_reason,decided_by,reason)=('compliance-a','checked by compliance-a','compliance-b','checked by compliance-b') FROM wallet_recoveries)")
	// The customer has done none of this, and his log does not say where the staff are.
	expect(t, d.b, "(SELECT array_agg(kind||':'||reason_code ORDER BY event_id)=ARRAY['RECOVERY_REVIEW:','RECOVERY:'] AND bool_and(num_nonnulls(ip_hmac,ip_hmac_key_version,email_hmac,email_hmac_key_version)=0) FROM wallet_security_events WHERE kind IN ('RECOVERY_REVIEW','RECOVERY'))")
	p.gone(t)
	_, err = c.Read(ctx, rescue.Ticket)
	answered(t, err, "UNAUTHENTICATED")
	p.seed = ports.Secret{}
	p.signIn(t, customerPassword)
	if s := p.pass.Session; s.TwoFactor || !s.FundPassword || s.CooldownUntil.IsZero() {
		t.Fatal("wrong customer")
	}
	expect(t, d.b, "(SELECT status='RETIRED' FROM wallet_totp_factors) AND (SELECT count(*)=1 FROM wallet_security_cooldowns WHERE reason='RECOVERY')")
	answered(t, start(p.pass.Session, lost), "CONFLICT")

	// The new fund password waits for the approval. Any change before it ends the
	// request, and with it the password.
	rescue = p.pass
	forgot.Token = link
	answered(t, start(p.pass.Session, forgot), "TOKEN_INVALID")
	forgot.Token = mailed()
	answered(t, start(p.pass.Session, forgot), "")
	seen, err = c.ReadRecovery(ctx, p.pass.Session)
	answered(t, err, "")
	review(seen.ID, one, "AGREE", "")
	set := walletauth.FundPasswordChange{Login: ports.NewSecret(customerPassword), Current: forgot.Fund, Next: ports.NewSecret("the third secret for the money")}
	_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, set)
	answered(t, err, "FUND_PASSWORD_INVALID")
	set.Current = ports.NewSecret(fundPassword)
	p.pass, err = c.SetFundPassword(ctx, from(1), p.pass.Session, set)
	answered(t, err, "")
	review(seen.ID, two, "AGREE", "CONFLICT")
	expect(t, d.b, "(SELECT status='REJECTED' AND decided_by='system:identity-change' FROM wallet_recoveries WHERE kind='LOST_FUND_PASSWORD')")

	rescue = p.pass
	forgot.Token = mailed()
	answered(t, start(p.pass.Session, forgot), "")
	seen, err = c.ReadRecovery(ctx, p.pass.Session)
	answered(t, err, "")
	review(seen.ID, one, "REFUSE", "")

	// A request is good for a week, up to the last moment of it.
	ask := func() {
		t.Helper()
		forgot.Token = mailed()
		answered(t, start(p.pass.Session, forgot), "")
		seen, err = c.ReadRecovery(ctx, p.pass.Session)
		answered(t, err, "")
		review(seen.ID, one, "AGREE", "")
	}
	old := func(age string) {
		t.Helper()
		// Those before it stay before it.
		d.past(t, "UPDATE wallet_recoveries SET created_at=created_at-interval '400 hours',decided_at=decided_at-interval '400 hours' WHERE status<>'PENDING_REVIEW'")
		d.past(t, "UPDATE wallet_recoveries SET created_at=clock_timestamp()-interval '168 hours'+interval '"+age+"',reviewed_at=reviewed_at-interval '168 hours' WHERE status='PENDING_REVIEW'")
	}
	ask()
	old("0")
	late, err := c.ReadRecovery(ctx, p.pass.Session)
	if answered(t, err, ""); late.ID != seen.ID || late.Status != "REJECTED" || !late.DecidedAt.Equal(late.SubmittedAt.Add(168*time.Hour)) {
		t.Fatal("still open", late)
	}
	if got := two.says(t, verdict(seen.ID, "AGREE", "too late"), ""); got.Status != "SECOND_REVIEW_EXPIRED" {
		t.Fatal(got.Status)
	}
	expect(t, d.b, "(SELECT status='REJECTED' AND decided_by='system:expired' AND reviewed_by='compliance-a' FROM wallet_recoveries WHERE recovery_id='"+seen.ID+"') AND (SELECT count(*)=1 FROM wallet_security_events WHERE kind='RECOVERY_REVIEW' AND reason_code='EXPIRED')")
	ask()
	old("0")
	ask() // The one before is no obstacle, though nobody has closed it.
	d.past(t, "UPDATE wallet_login_guards SET failures=0 WHERE kind LIKE 'FUND%'")
	old("20 seconds")
	review(seen.ID, two, "AGREE", "", "2")
	p.gone(t)
	p.signIn(t, customerPassword)
	set.Current, set.Next = forgot.Fund, ports.NewSecret("the fourth secret for the money")
	_, err = c.SetFundPassword(ctx, from(1), p.pass.Session, set)
	answered(t, err, "")
	expect(t, d.b, nobodyPaid)
}

// Every answer about the fund password costs a look, whoever asks and by which
// way, and a new identity does not bring one back.
func TestWalletFundGuesses(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	p.fund(t)
	password := customerPassword
	looks := func(kind string, n int) {
		t.Helper()
		expect(t, d.b, fmt.Sprintf("(SELECT coalesce(max(failures),0)=%d FROM wallet_login_guards WHERE kind='%s' AND updated_at=(SELECT max(updated_at) FROM wallet_login_guards WHERE kind='%[2]s'))", n, kind))
	}
	later := func(age string) {
		t.Helper()
		d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '"+age+"',locked_until=locked_until-interval '"+age+"'")
	}
	recover := func(token ports.Secret, guess string) error {
		_, err := c.StartRecovery(ctx, from(1), p.pass.Session, walletauth.RecoveryRequest{Kind: "LOST_FUND_PASSWORD", Password: ports.NewSecret(password), Token: token, Fund: ports.NewSecret(guess)})
		return err
	}
	// Without the letter right and wrong look the same, and it is on record.
	for range 6 {
		for _, guess := range []string{fundPassword, "a wrong fund password"} {
			answered(t, recover(ports.NewSecret("no such link"), guess), "TOKEN_INVALID")
		}
	}
	looks("FUND", 0)
	expect(t, d.b, "(SELECT count(*)=12 FROM wallet_security_events WHERE kind='RECOVERY_REQUEST' AND reason_code='TOKEN_INVALID')")
	// Nor does the letter of another customer help.
	q := c.client(t, d, 2, "other@example.test")
	d.letters(t)
	_, err := c.SendRecoveryMail(ctx, from(2), q.pass.Session)
	answered(t, err, "")
	answered(t, recover(tokenIn(t, c.letter(t), "mail.recovery", q.email, "/recovery"), fundPassword), "TOKEN_INVALID")

	// With it there are five, and ten in a day.
	d.letters(t)
	_, err = c.SendRecoveryMail(ctx, from(1), p.pass.Session)
	answered(t, err, "")
	link := tokenIn(t, c.letter(t), "mail.recovery", p.email, "/recovery")
	for n := range 5 {
		answered(t, recover(link, fundPassword), "PASSWORD_REUSED")
		looks("FUND", n+1)
	}
	answered(t, recover(link, fundPassword), "ACCOUNT_LOCKED")
	expect(t, d.b, "(SELECT count(*)=5 FROM wallet_security_events WHERE kind='RECOVERY_REQUEST' AND reason_code='REUSED')")

	// The change of the password asks the same question. A wrong guess changes it,
	// ends the session and is still counted, but not among the looks of the fund
	// password: an honest customer guesses wrong each time.
	change := func(next string) error {
		pass, err := c.ChangePassword(ctx, from(1), p.pass.Session, walletauth.PasswordChange{Current: ports.NewSecret(password), Next: ports.NewSecret(next)})
		if err == nil {
			password = next
			in := login(p.email, password)
			in.Device = pass.Device
			p.pass, err = c.SignIn(ctx, from(1), in)
		}
		return err
	}
	for n := range 5 {
		if n%2 == 0 {
			answered(t, change(fmt.Sprintf("a guess with number %d", n)), "")
		} else {
			answered(t, change(fundPassword), "PASSWORD_REUSED")
		}
		looks("FUND", n+1)
	}
	expect(t, d.b, "(SELECT identity_revision=5 FROM wallet_users WHERE email_verified_at IS NOT NULL AND fund_revision=1)")
	answered(t, change(fundPassword), "ACCOUNT_LOCKED")
	answered(t, change("a guess with number 9"), "ACCOUNT_LOCKED")
	set := walletauth.FundPasswordChange{Login: ports.NewSecret(password), Current: ports.NewSecret(fundPassword), Next: ports.NewSecret("another secret for the money")}
	pass, err := c.SetFundPassword(ctx, from(1), p.pass.Session, set)
	answered(t, err, "")
	p.pass, set.Current, set.Next = pass, set.Next, set.Current
	pass, err = c.SetFundPassword(ctx, from(1), p.pass.Session, set)
	answered(t, err, "")
	p.pass = pass

	// A reset asks it too. Its looks are those of the letters, and five are left
	// after one window: ten in a day.
	later("16 minutes")
	reset := func(next string) error {
		d.letters(t)
		_, err := c.ForgotPassword(ctx, from(1), ports.NewSecret(p.email), p.pass.Device)
		answered(t, err, "")
		pass, err := c.ResetPassword(ctx, from(1), tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password"), ports.NewSecret(next))
		if err == nil {
			password, p.pass.Device = next, pass.Device
		}
		return err
	}
	for n := range 5 {
		if n%2 == 0 {
			answered(t, reset(fmt.Sprintf("a reset with number %d", n)), "")
		} else {
			answered(t, reset(fundPassword), "PASSWORD_REUSED")
		}
	}
	looks("FUND_DAY", 10)
	answered(t, reset(fundPassword), "ACCOUNT_LOCKED")
	later("16 minutes")
	answered(t, reset(fundPassword), "ACCOUNT_LOCKED")
	later("23 hours")
	answered(t, reset(fundPassword), "ACCOUNT_LOCKED")
	later("1 hour")
	answered(t, reset(fundPassword), "PASSWORD_REUSED")
	expect(t, d.b, "(SELECT count(*)=0 FROM wallet_recoveries) AND "+nobodyPaid)
}

// Whoever has only the mailbox can reset the password every minute. The codes of
// the authenticator stay out of reach: five looks, ten in a day, for everybody.
func TestWalletCodeGuesses(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	p.bind(t)
	later := func(age string) {
		t.Helper()
		d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '"+age+"',locked_until=locked_until-interval '"+age+"'")
	}
	n := 0
	steal := func(source int) walletauth.SignIn {
		t.Helper()
		n++
		d.letters(t)
		_, err := c.ForgotPassword(ctx, from(source), ports.NewSecret(p.email), ports.Secret{})
		answered(t, err, "")
		next := fmt.Sprintf("a stolen password %d", n)
		pass, err := c.ResetPassword(ctx, from(source), tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password"), ports.NewSecret(next))
		answered(t, err, "")
		in := login(p.email, next)
		in.Device, in.Code = pass.Device, ports.NewSecret("000000x")
		return in
	}
	// An old password never gets as far as a look, so it locks nobody out.
	in := login(p.email, "an older password")
	in.Device, in.Code = p.pass.Device, ports.NewSecret("000000x")
	for range 5 {
		_, err := c.SignIn(ctx, from(1), in)
		answered(t, err, "INVALID_CREDENTIALS")
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_login_guards WHERE kind='CODE' AND failures>0)")

	judged := 0
	for source := range 4 {
		in = steal(100 + source)
		for range 5 {
			_, err := c.SignIn(ctx, from(100+source), in)
			if text := fmt.Sprint(err); strings.Contains(text, "OTP_INVALID") {
				judged++
			} else if !strings.Contains(text, "ACCOUNT_LOCKED") {
				t.Fatal(text)
			}
		}
	}
	if judged != 5 {
		t.Fatal("codes judged in one window", judged)
	}
	later("16 minutes")
	in = steal(104)
	for range 5 {
		_, err := c.SignIn(ctx, from(104), in)
		answered(t, err, "OTP_INVALID")
	}
	// Five of this window and ten of this day are used up at once. The answer
	// names the end of the day that began with the first code, at every moment.
	in = steal(105)
	in.Code = p.code(t)
	var r walletauth.Refusal
	refused := func(want time.Duration) {
		t.Helper()
		_, err := c.SignIn(ctx, from(105), in)
		answered(t, err, "ACCOUNT_LOCKED")
		if errors.As(err, &r); time.Until(r.RetryAt) > want || time.Until(r.RetryAt) < want-2*time.Minute {
			t.Fatal("wrong end", time.Until(r.RetryAt))
		}
	}
	refused(24*time.Hour - 16*time.Minute)
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '16 minutes',locked_until=locked_until-interval '16 minutes'")
	refused(24*time.Hour - 32*time.Minute)
	// Whoever tries for the whole day does not make it longer.
	for range 6 {
		later("3 hours")
		_, err := c.SignIn(ctx, from(105), in)
		answered(t, err, "ACCOUNT_LOCKED")
	}
	later("5 hours 20 minutes")
	// The password was right each time, so nothing else is locked now that would
	// last longer.
	for range 6 {
		refused(8 * time.Minute)
	}
	expect(t, d.b, "(SELECT coalesce(max(failures),0)=0 FROM wallet_login_guards WHERE kind='PAIR' AND window_from>now()-interval '15 minutes')")
	// Somebody who has lost the authenticator is not kept from asking for help.
	in.Recovery = true
	_, err := c.SignIn(ctx, from(105), in)
	answered(t, err, "")
	in.Recovery = false
	// That moment is no earlier and no later.
	in.Code = p.code(t)
	later(fmt.Sprintf("%d milliseconds", time.Until(r.RetryAt).Milliseconds()+1))
	in.Code = p.code(t)
	pass, err := c.SignIn(ctx, from(105), in)
	answered(t, err, "")
	// The customer gets each look back, and no more than that.
	for range 12 {
		d.past(t, "UPDATE wallet_totp_factors SET last_step=1 WHERE status='ACTIVE'")
		in.Device, in.Code = pass.Device, p.code(t)
		pass, err = c.SignIn(ctx, from(105), in)
		answered(t, err, "")
	}
	expect(t, d.b, "(SELECT count(*)=2 AND max(failures)=0 FROM wallet_login_guards WHERE kind IN ('CODE','CODE_DAY')) AND "+nobodyPaid)
}

// Anybody may ask for a letter to any address. One network gets ten a day. All of
// them together are slowed down, and never keep the customer out.
func TestWalletLettersOfADay(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	sent := func(template string, n int) {
		t.Helper()
		expect(t, d.b, fmt.Sprintf("(SELECT count(*)=%d FROM wallet_mail_outbox WHERE template='%s')", n, template))
	}
	later := func(age time.Duration) {
		t.Helper()
		d.past(t, fmt.Sprintf("UPDATE wallet_login_guards SET window_from=window_from-%d*interval '1 millisecond',locked_until=locked_until-%[1]d*interval '1 millisecond'", age.Milliseconds()))
	}
	// Both addresses hear the same, and the time that is named is the right one.
	forgot := func(n int, want string, wait time.Duration) {
		t.Helper()
		d.past(t, "UPDATE wallet_login_guards SET failures=0 WHERE kind='IP'")
		for _, email := range []string{p.email, "nobody@example.test"} {
			ends, err := c.ForgotPassword(ctx, from(n), ports.NewSecret(email), ports.Secret{})
			answered(t, err, want)
			var r walletauth.Refusal
			if errors.As(err, &r) {
				ends = r.RetryAt
			}
			if got := time.Until(ends); got > wait || got < wait-20*time.Second {
				t.Fatal("wrong time", email, got, wait)
			}
		}
	}
	for n := range 10 {
		wait := time.Minute
		if n == 9 {
			wait = 30 * time.Minute // This network has had all of its own.
		}
		forgot(9, "", wait)
		if n < 9 {
			forgot(9, "RATE_LIMITED", wait)
			later(wait)
		}
	}
	first := tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	sent("mail.resetPassword", 10)
	forgot(9, "RATE_LIMITED", 30*time.Minute)
	later(time.Minute)
	forgot(9, "RATE_LIMITED", 29*time.Minute)

	// The customer has another network and gets a letter at once. Only then the
	// address is slower, for this network and for those that come back.
	forgot(10, "", 4*time.Minute)
	sent("mail.resetPassword", 11)
	forgot(10, "RATE_LIMITED", 4*time.Minute)
	later(2 * time.Minute)
	forgot(10, "RATE_LIMITED", 2*time.Minute)
	// A new network is not. Nor is the browser that the customer has used.
	forgot(11, "", 8*time.Minute)
	later(time.Minute)
	_, err := c.ForgotPassword(ctx, from(9), ports.NewSecret(p.email), p.pass.Device)
	answered(t, err, "")
	sent("mail.resetPassword", 13)
	later(8 * time.Minute)
	forgot(10, "", 15*time.Minute)

	// Forty networks are as slow as one, but nobody waits longer than half the life
	// of the last letter.
	later(time.Minute)
	for n := range 27 {
		_, err = c.ForgotPassword(ctx, from(20+n), ports.NewSecret(p.email), ports.Secret{})
		answered(t, err, "")
		later(time.Minute)
	}
	for n := range 14 {
		_, err = c.ForgotPassword(ctx, from(50+n), ports.NewSecret(p.email), ports.Secret{})
		answered(t, err, "RATE_LIMITED")
		var r walletauth.Refusal
		if errors.As(err, &r); time.Until(r.RetryAt) > time.Duration(14-n)*time.Minute || time.Until(r.RetryAt) < time.Duration(13-n)*time.Minute {
			t.Fatal("wrong time", n, time.Until(r.RetryAt))
		}
		later(time.Minute)
	}
	sent("mail.resetPassword", 41)
	_, err = c.ForgotPassword(ctx, from(50), ports.NewSecret(p.email), ports.Secret{})
	answered(t, err, "")

	// No letter has ended the one before. The first is as good as the last.
	pass, err := c.ResetPassword(ctx, from(10), first, ports.NewSecret(nextPassword))
	answered(t, err, "")
	in := login(p.email, nextPassword)
	in.Device = pass.Device
	_, err = c.SignIn(ctx, from(10), in)
	answered(t, err, "")

	// The answer to a registration does not say that no letter went out.
	for range 12 {
		d.letters(t)
		d.past(t, "UPDATE wallet_login_guards SET failures=0 WHERE kind='IP'")
		answered(t, c.register(t, 9, p.email), "")
	}
	sent("mail.accountExists", 10)
	expect(t, d.b, nobodyPaid)
}

// A stranger uses up the letters of the network that the customer is in, and the
// links expire. The customer asks from there and comes back, on the same day.
func TestWalletResetInSharedNetwork(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	other := openCustomers(t, d.b, walletKey(1))
	p := c.client(t, d, 1, "person@example.test")
	later := func(minutes int) {
		t.Helper()
		d.past(t, fmt.Sprintf("UPDATE wallet_login_guards SET window_from=window_from-%d*interval '1 minute',locked_until=locked_until-%[1]d*interval '1 minute'", minutes))
		d.past(t, fmt.Sprintf("UPDATE wallet_email_tokens SET created_at=created_at-%d*interval '1 minute',expires_at=expires_at-%[1]d*interval '1 minute'", minutes))
	}
	forgot := func(want string, wait time.Duration) {
		t.Helper()
		ends, err := c.ForgotPassword(ctx, from(9), ports.NewSecret(p.email), ports.Secret{})
		answered(t, err, want)
		var r walletauth.Refusal
		if errors.As(err, &r) {
			ends = r.RetryAt
		}
		if got := time.Until(ends); got > wait || got < wait-20*time.Second {
			t.Fatal("wrong time", got, wait)
		}
	}
	letter := func() ports.Secret {
		t.Helper()
		return tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	}
	var link ports.Secret
	for n := range 10 {
		later(1)
		if n == 9 {
			forgot("", 30*time.Minute)
		} else {
			forgot("", time.Minute)
		}
		link = letter()
	}
	// While that link works there is no other one.
	later(29)
	forgot("RATE_LIMITED", time.Minute)
	later(1)
	_, err := c.ResetPassword(ctx, from(9), link, ports.NewSecret(nextPassword))
	answered(t, err, "TOKEN_INVALID")
	// Both ask two processes at one moment. One letter goes out, whoever is first.
	ask := func(c *customers, address string) func() error {
		return func() error {
			_, err := c.ForgotPassword(ctx, at(address), ports.NewSecret(p.email), ports.Secret{})
			return err
		}
	}
	one, two := both(ask(c, "10.0.9.1"), ask(other, "10.0.9.2"))
	answered(t, one, "")
	answered(t, two, "RATE_LIMITED")
	// The stranger is no faster. A refusal costs nobody anything.
	forgot("RATE_LIMITED", 30*time.Minute)
	expect(t, d.b, "(SELECT count(*)=11 FROM wallet_mail_outbox WHERE template='mail.resetPassword') AND (SELECT failures=11 FROM wallet_login_guards WHERE kind='FORGOT_DAY')")
	pass, err := c.ResetPassword(ctx, from(9), letter(), ports.NewSecret(nextPassword))
	answered(t, err, "")
	in := login(p.email, nextPassword)
	in.Device = pass.Device
	_, err = c.SignIn(ctx, from(9), in)
	answered(t, err, "")
	expect(t, d.b, nobodyPaid)
}

// Strangers use up what they can, and lock the address as well. The customer
// comes back from a network and a browser that nobody has seen before.
func TestWalletResetUnderAttack(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	p := c.client(t, d, 1, "person@example.test")
	for range 10 {
		_, err := c.ForgotPassword(ctx, from(9), ports.NewSecret(p.email), ports.Secret{})
		answered(t, err, "")
		d.letters(t)
	}
	for n := range 10 {
		for range 5 {
			_, err := c.enter(t, 100+n, p.email, "a wrong password")
			answered(t, err, "INVALID_CREDENTIALS")
		}
	}
	_, err := c.enter(t, 50, p.email, customerPassword)
	answered(t, err, "ACCOUNT_LOCKED")
	_, err = c.ForgotPassword(ctx, from(9), ports.NewSecret(p.email), ports.Secret{})
	answered(t, err, "RATE_LIMITED")
	_, err = c.ForgotPassword(ctx, from(50), ports.NewSecret(p.email), ports.Secret{})
	answered(t, err, "")
	expect(t, d.b, "(SELECT count(*)=11 FROM wallet_mail_outbox WHERE template='mail.resetPassword')")
	var link ports.Secret
	for range 11 {
		link = tokenIn(t, c.letter(t), "mail.resetPassword", p.email, "/reset-password")
	}
	pass, err := c.ResetPassword(ctx, from(50), link, ports.NewSecret(nextPassword))
	answered(t, err, "")
	in := login(p.email, nextPassword)
	in.Device = pass.Device
	_, err = c.SignIn(ctx, from(50), in)
	answered(t, err, "")
}

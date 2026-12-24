//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const customerPassword = "correct horse battery"

func walletKey(version int32) postgres.VaultKey {
	return postgres.VaultKey{Version: version, Secret: ports.NewSecret(strings.Repeat(fmt.Sprint(version), 32))}
}

func walletRules() walletauth.Rules { return walletauth.Standard() }

// customers is one process of the wallet on its own connection.
type customers struct {
	walletauth.Service
	store *postgres.WalletAuth
}

func openCustomers(t *testing.T, c *pgx.Conn, current postgres.VaultKey, others ...postgres.VaultKey) *customers {
	t.Helper()
	vault, err := postgres.NewWalletVault(current, others...)
	requireOK(t, err)
	store, err := postgres.NewWalletAuth(postgres.New(c), "issuer", vault, walletRules())
	requireOK(t, err)
	return &customers{store: store, Service: walletauth.Service{Store: store, Hasher: password.NewHasher(1, 8, 10*time.Second), Rules: walletRules(),
		Letters: &walletauth.Letters{Origin: "https://wallet.example.test", Brand: "Sample", Support: "help@example.test", Text: func(_, key string) string { return key + " {link}." }},
		Floor:   time.Nanosecond, Wait: walletauth.Pause, Now: time.Now}}
}

func from(n int) walletauth.Origin {
	return walletauth.Origin{Address: fmt.Sprintf("192.0.2.%d", n), RequestID: "R1"}
}

func (c *customers) register(t *testing.T, n int, email string) error {
	t.Helper()
	_, err := c.Register(t.Context(), from(n), walletauth.Registration{Email: ports.NewSecret(email), Password: ports.NewSecret(customerPassword), Locale: "en-US"})
	return err
}

func (c *customers) enter(t *testing.T, n int, email, secret string) (walletauth.Entry, error) {
	t.Helper()
	ticket, _, err := c.SignIn(t.Context(), from(n), walletauth.SignIn{Email: ports.NewSecret(email), Password: ports.NewSecret(secret)})
	return walletauth.Entry{Digest: ticket.Digest()}, err
}

func answered(t *testing.T, err error, want string) {
	t.Helper()
	var r walletauth.Refusal
	if want == "" && err != nil || want != "" && (!errors.As(err, &r) || r.Code != want) {
		t.Fatalf("want %q, got %v", want, err)
	}
}

// past moves stored times back. Only a test can: the triggers are off.
func (d *walletTables) past(t *testing.T, sql string) {
	t.Helper()
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "SET LOCAL session_replication_role=replica;"+walletSQL(sql))
		return err
	}))
}

// linkIn reads the token of a letter, as its customer would.
func linkIn(t *testing.T, job walletauth.Job) ports.Secret {
	t.Helper()
	_, rest, ok := strings.Cut(job.Message.Body.Reveal(), "https://wallet.example.test/app#/verify-email?token=")
	token, _, end := strings.Cut(rest, " ")
	if !ok || !end || len(token) != 43 {
		t.Fatal("the letter has no link")
	}
	return ports.NewSecret(token)
}

func (c *customers) letter(t *testing.T) walletauth.Job {
	t.Helper()
	job, found, err := c.store.Outbox(time.Minute).Claim(t.Context())
	if err != nil || !found {
		t.Fatal("no letter", err)
	}
	return job
}

func TestWalletSignIn(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	money := "(SELECT count(*)=0 FROM ledger_accounts) AND (SELECT count(*)=0 FROM journals) AND (SELECT count(*)=0 FROM entries)"

	// The same answer for a free and a taken address, and the same limit.
	answered(t, c.register(t, 1, "Person@example.test"), "")
	answered(t, c.register(t, 1, "person@example.test"), "RATE_LIMITED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='SIGNUP'")
	answered(t, c.register(t, 1, "PERSON@example.test"), "")
	answered(t, c.register(t, 1, "person@example.test"), "RATE_LIMITED")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_users) AND (SELECT count(*)=1 FROM wallet_mail_outbox) AND (SELECT count(*)=1 FROM wallet_email_tokens) AND "+
		"(SELECT count(*)=1 FROM wallet_security_events WHERE kind='REGISTER' AND reason_code='EMAIL_TAKEN' AND NOT succeeded)")
	expect(t, d.b, "(SELECT position('person' in lower(encode(email_cipher,'escape')))=0 FROM wallet_users) AND (SELECT position('token' in encode(payload_cipher,'escape'))=0 FROM wallet_mail_outbox)")

	for _, bad := range [][2]string{{"person@example.test", "wrong horse battery"}, {"nobody@example.test", customerPassword}} {
		_, err := c.enter(t, 1, bad[0], bad[1])
		answered(t, err, "INVALID_CREDENTIALS")
	}
	expect(t, d.b, "(SELECT array_agg(reason_code ORDER BY event_id)='{BAD_PASSWORD,NO_USER}' AND bool_and(ip_hmac IS NOT NULL AND email_hmac IS NOT NULL) FROM wallet_security_events WHERE kind='SIGN_IN')")
	ticket, seen, err := c.SignIn(ctx, from(1), walletauth.SignIn{Email: ports.NewSecret("person@example.test"), Password: ports.NewSecret(customerPassword)})
	answered(t, err, "")
	if seen.Email.Reveal() != "Person@example.test" || seen.Verified || seen.KYC != "UNSUBMITTED" || seen.Scope != "FULL" || seen.Revision != 1 || !seen.CooldownUntil.IsZero() ||
		time.Until(seen.ExpiresAt) < 11*time.Hour || time.Until(seen.ExpiresAt) > 12*time.Hour {
		t.Fatal("wrong session")
	}
	expect(t, d.b, "(SELECT session_hash<>csrf_hash FROM wallet_sessions) AND (SELECT bool_and(failures=0) FROM wallet_login_guards WHERE kind='PAIR' AND subject_hmac IN (SELECT subject_hmac FROM wallet_login_guards WHERE kind='PAIR' ORDER BY updated_at DESC LIMIT 1))")

	// One link, one use, and the next letter only after a minute.
	first := linkIn(t, c.letter(t))
	_, err = c.SendVerification(ctx, from(1), seen)
	answered(t, err, "RATE_LIMITED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='MAIL'")
	again, err := c.SendVerification(ctx, from(1), seen)
	answered(t, err, "")
	if wait := time.Until(again); wait < 50*time.Second || wait > time.Minute {
		t.Fatal("wrong time for the next letter", wait)
	}
	second := linkIn(t, c.letter(t))
	answered(t, c.VerifyEmail(ctx, from(1), ports.NewSecret(strings.Repeat("a", 43))), "TOKEN_INVALID")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'")
	answered(t, c.VerifyEmail(ctx, from(1), first), "TOKEN_INVALID")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at+interval '1 hour',expires_at=expires_at+interval '1 hour'")
	answered(t, c.VerifyEmail(ctx, from(1), second), "")
	for _, link := range []ports.Secret{second, first} {
		answered(t, c.VerifyEmail(ctx, from(1), link), "TOKEN_INVALID")
	}
	expect(t, d.b, "(SELECT count(*)=2 AND count(consumed_at)=1 AND count(voided_at)=1 FROM wallet_email_tokens)")
	if seen, err = c.Read(ctx, ticket); err != nil || !seen.Verified {
		t.Fatal("the address is not verified", err)
	}
	_, err = c.SendVerification(ctx, from(1), seen)
	answered(t, err, "CONFLICT")

	// Renewing replaces the secret and nothing else. A session ends once.
	next, renewed, err := c.Renew(ctx, from(1), ticket)
	answered(t, err, "")
	if !renewed.ExpiresAt.Equal(seen.ExpiresAt) || next.Cookie() == ticket.Cookie() {
		t.Fatal("the session lives longer")
	}
	_, err = c.Read(ctx, ticket)
	answered(t, err, "UNAUTHENTICATED")
	_, _, err = c.Renew(ctx, from(1), ticket)
	answered(t, err, "UNAUTHENTICATED")
	d.past(t, "UPDATE wallet_sessions SET created_at=created_at-interval '12 hours',expires_at=expires_at-interval '12 hours'")
	_, err = c.Read(ctx, next)
	answered(t, err, "UNAUTHENTICATED")
	d.past(t, "UPDATE wallet_sessions SET created_at=created_at+interval '12 hours',expires_at=expires_at+interval '12 hours'")
	d.past(t, "UPDATE wallet_sessions SET seen_at=seen_at-interval '29 minutes'")
	_, err = c.Read(ctx, next)
	answered(t, err, "")
	expect(t, d.b, "(SELECT seen_at>now()-interval '1 minute' FROM wallet_sessions WHERE revoked_at IS NULL)")
	d.past(t, "UPDATE wallet_sessions SET seen_at=seen_at-interval '31 minutes'")
	_, err = c.Read(ctx, next)
	answered(t, err, "UNAUTHENTICATED")
	d.past(t, "UPDATE wallet_sessions SET seen_at=now()")
	answered(t, c.SignOut(ctx, from(1), next), "")
	answered(t, c.SignOut(ctx, from(1), next), "")
	_, err = c.Read(ctx, next)
	answered(t, err, "UNAUTHENTICATED")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_security_events WHERE kind='SIGN_OUT')")

	// A recovery session is short. Whatever ends the identity ends each session.
	ticket, seen, err = c.SignIn(ctx, from(1), walletauth.SignIn{Email: ports.NewSecret("person@example.test"), Password: ports.NewSecret(customerPassword), Recovery: true})
	if err != nil || seen.Scope != "RECOVERY" || time.Until(seen.ExpiresAt) > 30*time.Minute {
		t.Fatal("wrong recovery session", err)
	}
	d.run(t, "UPDATE wallet_users SET identity_revision=identity_revision+1")
	_, err = c.Read(ctx, ticket)
	answered(t, err, "UNAUTHENTICATED")
	ticket, _, err = c.SignIn(ctx, from(1), walletauth.SignIn{Email: ports.NewSecret("person@example.test"), Password: ports.NewSecret(customerPassword)})
	answered(t, err, "")
	d.run(t, "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1")
	_, err = c.Read(ctx, ticket)
	answered(t, err, "UNAUTHENTICATED")
	_, err = c.enter(t, 1, "person@example.test", customerPassword)
	answered(t, err, "INVALID_CREDENTIALS")
	expect(t, d.b, "(SELECT reason_code='DISABLED' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1) AND "+money)
}

// The password was right when it was checked. Before the session is written the
// customer has another one.
func TestWalletSignInRace(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	email := ports.NewSecret("person@example.test")
	answered(t, c.register(t, 1, email.Reveal()), "")
	found, err := c.store.Challenge(ctx, from(1), email)
	answered(t, err, "")
	entry := walletauth.Entry{Digest: []byte(strings.Repeat("s", 32)), CSRF: []byte(strings.Repeat("c", 32)), Scope: "FULL"}
	tx, err := d.b.Begin(ctx)
	requireOK(t, err)
	_, err = tx.Exec(ctx, walletSQL("INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash) SELECT entity_id,uid,2,'ARGON2ID',19456,2,1,#salt#,#login2# FROM wallet_users;"+
		"UPDATE wallet_users SET login_revision=2,identity_revision=2"))
	requireOK(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := c.store.Open(ctx, from(1), email, found, entry)
		done <- err
	}()
	select {
	case err = <-done:
		t.Fatal("did not wait for the change", err)
	case <-time.After(200 * time.Millisecond):
	}
	requireOK(t, tx.Commit(ctx))
	answered(t, <-done, "INVALID_CREDENTIALS")
	expect(t, d.b, "(SELECT count(*)=0 FROM wallet_sessions) AND (SELECT reason_code='CHANGED' FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")

	// Two tabs renew one session. The second one finds it gone.
	answered(t, c.register(t, 2, "other@example.test"), "")
	ticket, _, err := c.SignIn(ctx, from(2), walletauth.SignIn{Email: ports.NewSecret("other@example.test"), Password: ports.NewSecret(customerPassword)})
	answered(t, err, "")
	other := openCustomers(t, d.b, walletKey(1))
	results := make(chan error, 2)
	for _, tab := range []*customers{c, other} {
		go func() {
			_, _, err := tab.Renew(ctx, from(2), ticket)
			results <- err
		}()
	}
	one, two := <-results, <-results
	if one != nil {
		one, two = two, one
	}
	answered(t, one, "")
	answered(t, two, "UNAUTHENTICATED")
	expect(t, d.b, "(SELECT count(*)=2 AND count(revoked_at)=1 FROM wallet_sessions)")
}

func TestWalletLocks(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.a, walletKey(1))
	const email = "person@example.test"
	answered(t, c.register(t, 1, email), "")
	try := func(n int, address, secret, want string) {
		t.Helper()
		_, err := c.enter(t, n, address, secret)
		answered(t, err, want)
	}
	try(1, email, customerPassword, "")
	for range 5 {
		try(2, email, "wrong horse battery", "INVALID_CREDENTIALS")
		try(3, "nobody@example.test", customerPassword, "INVALID_CREDENTIALS")
	}
	// The sixth attempt of the pair finds the lock, known address or not, and the
	// right password does not open it. The customer elsewhere notices nothing.
	try(2, email, customerPassword, "ACCOUNT_LOCKED")
	try(3, "nobody@example.test", customerPassword, "ACCOUNT_LOCKED")
	try(2, email, customerPassword, "ACCOUNT_LOCKED")
	try(1, email, customerPassword, "")
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(reason_code='PAIR') FROM wallet_security_events WHERE kind='LOCK')")
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(locked_until BETWEEN now()+interval '14 minutes' AND now()+interval '16 minutes') FROM wallet_login_guards WHERE locked_until IS NOT NULL)")
	// Whoever keeps trying does not make the lock longer.
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '10 minutes',locked_until=locked_until-interval '10 minutes'")
	try(2, email, customerPassword, "ACCOUNT_LOCKED")
	expect(t, d.b, "(SELECT max(locked_until)<now()+interval '6 minutes' FROM wallet_login_guards)")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '5 minutes',locked_until=locked_until-interval '5 minutes'")
	try(2, email, customerPassword, "")

	// One source against many addresses, then many sources against one address.
	d.past(t, "UPDATE wallet_login_guards SET failures=30 WHERE kind='IP' AND subject_hmac=(SELECT ip_hmac FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
	try(2, email, customerPassword, "RATE_LIMITED")
	answered(t, c.register(t, 2, "new@example.test"), "RATE_LIMITED")
	try(4, email, "wrong horse battery", "INVALID_CREDENTIALS")
	d.past(t, "UPDATE wallet_login_guards SET failures=50 WHERE kind='EMAIL' AND subject_hmac=(SELECT email_hmac FROM wallet_security_events ORDER BY event_id DESC LIMIT 1)")
	try(5, email, customerPassword, "ACCOUNT_LOCKED")
	// Only a source that has succeeded before is known to the account.
	try(4, email, customerPassword, "ACCOUNT_LOCKED")
	try(1, email, customerPassword, "")
	try(5, email, customerPassword, "ACCOUNT_LOCKED")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_security_events WHERE kind='LOCK' AND reason_code='EMAIL')")

	// Guesses at the same moment do not share one place.
	d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL")
	other := openCustomers(t, d.b, walletKey(1))
	var group sync.WaitGroup
	results := make(chan error, 12)
	for _, process := range []*customers{c, other} {
		group.Go(func() {
			for range 6 {
				_, err := process.store.Challenge(context.Background(), from(6), ports.NewSecret(email))
				results <- err
			}
		})
	}
	group.Wait()
	close(results)
	free := 0
	for err := range results {
		if err == nil {
			free++
		}
	}
	if free != 5 {
		t.Fatal("attempts beyond the limit", free)
	}
}

// One process still writes with the first key and the next one already with the
// second. For both of them it is one customer and one count.
func TestWalletSignInKeys(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	old, next := openCustomers(t, d.a, walletKey(1), walletKey(2)), openCustomers(t, d.b, walletKey(2), walletKey(1))
	const rounds = 8
	for n := range rounds {
		email := fmt.Sprintf("person%d@example.test", n)
		var group sync.WaitGroup
		for i, process := range []*customers{old, next} {
			group.Go(func() {
				// The numbers differ, so that only the address can refuse the second.
				u := walletauth.NewUser{UID: fmt.Sprintf("u%d-%d", n, i), Locale: "en-US", Email: ports.NewSecret(email),
					Credential: walletauth.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), MemoryKiB: 19456, Iterations: 2, Parallelism: 1},
					Link:       walletauth.Link{Digest: []byte(fmt.Sprintf("%032d", n*2+i)), Letter: walletauth.Letter{Template: "mail.verifyEmail", To: ports.NewSecret(email), Subject: "s", Body: ports.NewSecret("b")}}}
				if err := process.store.Register(context.Background(), from(n), u); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
	}
	expect(t, d.b, fmt.Sprintf("(SELECT count(*)=%d FROM wallet_users) AND (SELECT count(*)=%d FROM wallet_security_events WHERE reason_code='EMAIL_TAKEN')", rounds, rounds))

	answered(t, old.register(t, 100, "kept@example.test"), "")
	for i, process := range []*customers{old, next} {
		_, err := process.enter(t, 100, "kept@example.test", customerPassword)
		answered(t, err, "")
		_, err = process.enter(t, 101, "kept@example.test", "wrong horse battery")
		answered(t, err, "INVALID_CREDENTIALS")
		expect(t, d.a, fmt.Sprintf("(SELECT max(failures)=%d AND count(*)=2 FROM wallet_login_guards WHERE kind='PAIR')", i+1))
	}
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='SIGNUP'")
	answered(t, next.register(t, 100, "Kept@example.test"), "")
	answered(t, old.register(t, 100, "Kept@example.test"), "RATE_LIMITED")
	expect(t, d.b, fmt.Sprintf("(SELECT count(*)=%d FROM wallet_users)", rounds+1))
	// A process that has lost the older key finds nobody and opens nothing.
	_, err := openCustomers(t, d.a, walletKey(2)).enter(t, 100, "kept@example.test", customerPassword)
	answered(t, err, "INVALID_CREDENTIALS")
}

func TestWalletLetters(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	answered(t, c.register(t, 1, "person@example.test"), "")
	one, two := c.store.Outbox(time.Minute), openCustomers(t, d.b, walletKey(1)).store.Outbox(time.Minute)
	take := func(o *postgres.Outbox, want bool) walletauth.Job {
		t.Helper()
		job, found, err := o.Claim(ctx)
		if err != nil || found != want {
			t.Fatal("wrong claim", found, err)
		}
		return job
	}
	first := take(one, true)
	take(two, false)
	// The worker is gone. The next one sends the same letter with the same link.
	d.past(t, "UPDATE wallet_mail_outbox SET lease_until=now()-interval '1 second'")
	second := take(two, true)
	if first.Message != second.Message || second.Attempt != 2 || first.Message.To.Reveal() != "person@example.test" || linkIn(t, first) != linkIn(t, second) {
		t.Fatal("another letter")
	}
	// Too late: the letter belongs to the other worker.
	requireOK(t, one.Settle(ctx, first, walletauth.Outcome{Status: "SENT"}))
	expect(t, d.b, "(SELECT status='SENDING' FROM wallet_mail_outbox)")
	requireOK(t, two.Settle(ctx, second, walletauth.Outcome{Status: "PENDING", Code: "UNKNOWN", Delay: time.Minute}))
	take(two, false)
	expect(t, d.b, "(SELECT status='PENDING' AND last_error='UNKNOWN' AND due_at>now()+interval '50 seconds' FROM wallet_mail_outbox) AND (SELECT count(*)=1 FROM wallet_email_tokens)")
	for range 3 {
		d.past(t, "UPDATE wallet_mail_outbox SET due_at=now()")
		requireOK(t, two.Settle(ctx, take(two, true), walletauth.Outcome{Status: "PENDING", Code: "TIMEOUT"}))
	}
	take(two, false)
	expect(t, d.b, "(SELECT status='FAILED' AND attempts=5 AND last_error='TIMEOUT' FROM wallet_mail_outbox)")

	for _, email := range []string{"second@example.test", "third@example.test", "fourth@example.test"} {
		answered(t, c.register(t, 1, email), "")
	}
	// A crash during the last attempt, a letter nobody can read, and a normal one.
	job := take(one, true)
	d.past(t, "UPDATE wallet_mail_outbox SET attempts=5,lease_until=now()-interval '1 second' WHERE mail_id='"+job.Message.MessageID+"'")
	job = take(one, true)
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_mail_outbox WHERE status='FAILED' AND last_error='INTERRUPTED')")
	requireOK(t, one.Settle(ctx, job, walletauth.Outcome{Status: "SENT"}))
	take(openCustomers(t, d.b, walletKey(2)).store.Outbox(time.Minute), false)
	take(one, false)
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_mail_outbox WHERE status='FAILED' AND last_error='UNREADABLE') AND (SELECT count(*)=1 FROM wallet_mail_outbox WHERE status='SENT' AND lease_owner IS NULL)")
}

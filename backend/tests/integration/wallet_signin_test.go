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

	"github.com/ckanner/lp-mm/backend/internal/adapters/passhash"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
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
	return &customers{store: store, Service: walletauth.Service{Store: store, Hasher: passhash.NewHasher(1, 8, 10*time.Second), Rules: walletRules(),
		Letters: &walletauth.Letters{Origin: "https://wallet.example.test", Brand: "Sample", Support: "help@example.test", Pages: map[string]string{"VERIFY_EMAIL": "/verify-email", "RESET_PASSWORD": "/reset-password", "CHANGE_EMAIL": "/change-email", "RECOVERY": "/recovery", "VERIFY_BENEFICIARY": "/recipients"}, Text: func(_, key string) string { return key + " {link}." }},
		Step:    time.Nanosecond, Wait: walletauth.Pause, Now: time.Now}}
}

func from(n int) walletauth.Origin {
	return at(fmt.Sprintf("10.0.%d.1", n))
}

func at(address string) walletauth.Origin {
	return walletauth.Origin{Address: address, RequestID: "R1"}
}

func (c *customers) register(t *testing.T, n int, email string) error {
	t.Helper()
	_, err := c.Register(t.Context(), from(n), walletauth.Registration{Email: ports.NewSecret(email), Password: ports.NewSecret(customerPassword), Locale: "en-US"})
	return err
}

func (c *customers) enter(t *testing.T, n int, email, secret string) (walletauth.Pass, error) {
	t.Helper()
	return c.SignIn(t.Context(), from(n), login(email, secret))
}

func login(email, secret string) walletauth.SignIn {
	return walletauth.SignIn{Email: ports.NewSecret(email), Password: ports.NewSecret(secret)}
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
	if err != nil || found != walletauth.Held {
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
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_users) AND (SELECT array_agg(template ORDER BY due_at)='{mail.verifyEmail,mail.accountExists}' FROM wallet_mail_outbox) AND (SELECT count(*)=1 FROM wallet_email_tokens) AND "+
		"(SELECT count(*)=1 FROM wallet_security_events WHERE kind='REGISTER' AND reason_code='EMAIL_TAKEN' AND NOT succeeded)")
	expect(t, d.b, "(SELECT position('person' in lower(encode(email_cipher,'escape')))=0 FROM wallet_users) AND (SELECT bool_and(position('token' in encode(payload_cipher,'escape'))=0) FROM wallet_mail_outbox)")

	for _, bad := range [][2]string{{"person@example.test", "wrong horse battery"}, {"nobody@example.test", customerPassword}} {
		_, err := c.enter(t, 1, bad[0], bad[1])
		answered(t, err, "INVALID_CREDENTIALS")
	}
	expect(t, d.b, "(SELECT array_agg(reason_code ORDER BY event_id)='{BAD_PASSWORD,NO_USER}' AND bool_and(ip_hmac IS NOT NULL AND email_hmac IS NOT NULL) FROM wallet_security_events WHERE kind='SIGN_IN')")
	pass, err := c.enter(t, 1, "person@example.test", customerPassword)
	answered(t, err, "")
	ticket, seen := pass.Ticket, pass.Session
	if seen.Email.Reveal() != "Person@example.test" || seen.Verified || seen.KYC != "UNSUBMITTED" || seen.Scope != "FULL" || seen.Revision != 1 || !seen.CooldownUntil.IsZero() ||
		time.Until(seen.ExpiresAt) < 11*time.Hour || time.Until(seen.ExpiresAt) > 12*time.Hour {
		t.Fatal("wrong session")
	}
	expect(t, d.b, "(SELECT session_hash<>csrf_hash FROM wallet_sessions) AND (SELECT array_agg(failures ORDER BY failures)='{0,1,1,1}' FROM wallet_login_guards WHERE kind='PAIR')")

	// One link, one use, and the next letter only after a minute.
	first := linkIn(t, c.letter(t))
	// Whoever has the address already is told so, at the address that was stored.
	// That letter has no token, and still it is no letter whose link has ended.
	if n := c.letter(t).Message; n.Template != "mail.accountExists" || n.To.Reveal() != "Person@example.test" || strings.Contains(n.Body.Reveal(), "token") {
		t.Fatal("wrong notice", n.Template)
	}
	_, err = c.SendVerification(ctx, from(1), seen)
	answered(t, err, "RATE_LIMITED")
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='MAIL'")
	again, err := c.SendVerification(ctx, from(1), seen)
	answered(t, err, "")
	if wait := time.Until(again); wait < 50*time.Second || wait > time.Minute {
		t.Fatal("wrong time for the next letter", wait)
	}
	second := linkIn(t, c.letter(t))
	answered(t, c.VerifyEmail(ctx, from(1), seen, ports.NewSecret(strings.Repeat("a", 43))), "TOKEN_INVALID")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'")
	answered(t, c.VerifyEmail(ctx, from(1), seen, first), "TOKEN_INVALID")
	d.past(t, "UPDATE wallet_email_tokens SET created_at=created_at+interval '1 hour',expires_at=expires_at+interval '1 hour'")
	answered(t, c.VerifyEmail(ctx, from(1), seen, second), "")
	for _, link := range []ports.Secret{second, first} {
		answered(t, c.VerifyEmail(ctx, from(1), seen, link), "TOKEN_INVALID")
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
	// A page that asks by itself keeps nobody signed in.
	_, err = c.Peek(ctx, next)
	answered(t, err, "")
	expect(t, d.b, "(SELECT seen_at<now()-interval '28 minutes' FROM wallet_sessions WHERE revoked_at IS NULL)")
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
	rescue := login("person@example.test", customerPassword)
	rescue.Recovery = true
	pass, err = c.SignIn(ctx, from(1), rescue)
	ticket, seen = pass.Ticket, pass.Session
	if err != nil || seen.Scope != "RECOVERY" || time.Until(seen.ExpiresAt) > 30*time.Minute {
		t.Fatal("wrong recovery session", err)
	}
	d.run(t, "UPDATE wallet_users SET identity_revision=identity_revision+1")
	_, err = c.Read(ctx, ticket)
	answered(t, err, "UNAUTHENTICATED")
	pass, err = c.enter(t, 1, "person@example.test", customerPassword)
	answered(t, err, "")
	ticket = pass.Ticket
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
	found, err := c.store.Challenge(ctx, from(1), email, nil)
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
	pass, err := c.enter(t, 2, "other@example.test", customerPassword)
	answered(t, err, "")
	other := openCustomers(t, d.b, walletKey(1))
	results := make(chan error, 2)
	for _, tab := range []*customers{c, other} {
		go func() {
			_, _, err := tab.Renew(ctx, from(2), pass.Ticket)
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
	home, err := c.enter(t, 1, email, customerPassword)
	answered(t, err, "")
	if home.Device == (ports.Secret{}) {
		t.Fatal("no device")
	}
	// The browser of the customer, from any network.
	known := func(n int, want string) {
		t.Helper()
		in := login(email, customerPassword)
		in.Device = home.Device
		pass, err := c.SignIn(t.Context(), from(n), in)
		if answered(t, err, want); (pass.Device == (ports.Secret{})) != (err != nil) || pass.Device == home.Device {
			t.Fatal("a known browser does not stay known for the full time")
		}
	}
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
	// Whoever shares the network of the customer cannot lock the known browser.
	known(2, "")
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
	// An address that has succeeded before proves nothing. The browser does.
	try(1, email, customerPassword, "ACCOUNT_LOCKED")
	known(5, "")
	stranger := login(email, customerPassword)
	stranger.Device = ports.NewSecret(strings.Repeat("a", 43))
	_, err = c.SignIn(t.Context(), from(5), stranger)
	answered(t, err, "ACCOUNT_LOCKED")
	expect(t, d.b, "(SELECT count(*)>0 AND bool_and(expires_at BETWEEN created_at+interval '2159 hours' AND created_at+interval '2160 hours') FROM wallet_devices)")
	d.past(t, "UPDATE wallet_devices SET created_at=created_at-interval '2160 hours',expires_at=expires_at-interval '2160 hours'")
	known(5, "ACCOUNT_LOCKED")
	d.past(t, "UPDATE wallet_devices SET created_at=created_at+interval '2160 hours',expires_at=expires_at+interval '2160 hours'")
	known(5, "")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_security_events WHERE kind='LOCK' AND reason_code='EMAIL')")
	// It is known to one customer only, and to nobody after a security change.
	d.past(t, "UPDATE wallet_login_guards SET failures=50,window_from=clock_timestamp() WHERE kind='EMAIL'")
	stranger = login("nobody@example.test", customerPassword)
	stranger.Device = home.Device
	_, err = c.SignIn(t.Context(), from(5), stranger)
	answered(t, err, "ACCOUNT_LOCKED")
	d.run(t, "UPDATE wallet_users SET identity_revision=identity_revision+1")
	known(5, "ACCOUNT_LOCKED")

	// Guesses at the same moment do not share one place.
	d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL")
	other := openCustomers(t, d.b, walletKey(1))
	var group sync.WaitGroup
	results := make(chan error, 12)
	for _, process := range []*customers{c, other} {
		group.Go(func() {
			for range 6 {
				_, err := process.store.Challenge(context.Background(), from(6), ports.NewSecret(email), nil)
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
					Link:       walletauth.Link{Digest: []byte(fmt.Sprintf("%032d", n*2+i)), Purpose: "VERIFY_EMAIL", Letter: walletauth.Letter{Template: "mail.verifyEmail", To: ports.NewSecret(email), Subject: "s", Body: ports.NewSecret("b")}},
					Notice: func(to ports.Secret, _ string) walletauth.Link {
						return walletauth.Link{Digest: []byte(fmt.Sprintf("notice%d", n)), Letter: walletauth.Letter{Template: "mail.accountExists", To: to}}
					}}
				if _, err := process.store.Register(context.Background(), from(n), u); err != nil {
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
		expect(t, d.a, fmt.Sprintf("(SELECT max(failures)=%d AND count(*)=4 FROM wallet_login_guards WHERE kind='PAIR')", i+1))
	}
	d.past(t, "UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='SIGNUP'")
	answered(t, next.register(t, 100, "Kept@example.test"), "")
	answered(t, old.register(t, 100, "Kept@example.test"), "RATE_LIMITED")
	expect(t, d.b, fmt.Sprintf("(SELECT count(*)=%d FROM wallet_users)", rounds+1))
	// A process that has lost the older key finds nobody and opens nothing.
	_, err := openCustomers(t, d.a, walletKey(2)).enter(t, 100, "kept@example.test", customerPassword)
	answered(t, err, "INVALID_CREDENTIALS")
}

// A process that was left behind cannot see who is stored under the next key.
// It must not register that customer again, nor anybody else.
func TestWalletMissingKeys(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	none := "(SELECT count(*)=1 FROM wallet_users)"
	answered(t, openCustomers(t, d.a, walletKey(2)).register(t, 1, "person@example.test"), "")
	for i, held := range [][]postgres.VaultKey{{walletKey(1)}, {walletKey(3)}, {walletKey(1), walletKey(3)}, {walletKey(4), walletKey(1), walletKey(3)}} {
		c := openCustomers(t, d.b, held[0], held[1:]...)
		answered(t, c.register(t, 2+i, fmt.Sprintf("other%d@example.test", i)), "UNAVAILABLE")
		answered(t, c.register(t, 12+i, "person@example.test"), "UNAVAILABLE")
		expect(t, d.a, none)
		// The customer has done nothing wrong and may try again at once.
		answered(t, c.register(t, 12+i, "person@example.test"), "UNAVAILABLE")
	}
	expect(t, d.a, "(SELECT count(*)>0 AND bool_and(failures=0) FROM wallet_login_guards WHERE kind='SIGNUP' AND window_from>(SELECT registered_at FROM wallet_users) AND subject_hmac<>(SELECT subject_hmac FROM wallet_login_guards WHERE kind='MAIL'))")
	expect(t, d.a, "(SELECT count(*)=12 FROM wallet_security_events WHERE kind='REGISTER' AND reason_code='UNKNOWN_KEY' AND NOT succeeded)")
	answered(t, openCustomers(t, d.b, walletKey(3), walletKey(2)).register(t, 30, "other@example.test"), "")
}

// Eleven /64 of one customer line used to be enough to keep an address locked.
func TestWalletNetworks(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	const email = "person@example.test"
	answered(t, c.register(t, 1, email), "")
	guess := func(format string, networks, each int) (free int) {
		t.Helper()
		for i := range networks * each {
			_, err := c.store.Challenge(ctx, at(fmt.Sprintf(format, i%networks)), ports.NewSecret(email), nil)
			if err == nil {
				free++
			}
		}
		return free
	}
	if free := guess("2001:db8:0:1%02x::1", 11, 5); free != 10 {
		t.Fatal("one /56 has guessed", free)
	}
	if free := guess("2001:db8:0:%x00::1", 11, 5); free != 10 {
		t.Fatal("one /48 has guessed again", free)
	}
	if free := guess("192.0.2.%d", 11, 5); free != 20 {
		t.Fatal("one /24 has guessed", free)
	}
	// Together they are below the limit of the address, so nobody else is locked.
	expect(t, d.b, "(SELECT failures=40 AND locked_until IS NULL FROM wallet_login_guards WHERE kind='EMAIL')")
	_, err := c.enter(t, 9, email, customerPassword)
	answered(t, err, "")
	// The wide limits of a source hold against many addresses, too.
	d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL")
	free := 0
	for i := range 130 {
		if err := c.store.Admit(ctx, at(fmt.Sprintf("2001:db8:1:%x::1", i<<8)), ports.NewSecret(fmt.Sprintf("p%d@example.test", i))); err == nil {
			free++
		}
	}
	if free != 120 {
		t.Fatal("one /48 has registered", free)
	}
}

// Strangers use up what their whole network may do. A browser that the customer
// has signed in with answers only for its own address there.
func TestWalletCrowdedNetwork(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	const email = "person@example.test"
	answered(t, c.register(t, 1, email), "")
	home, err := c.enter(t, 1, email, customerPassword)
	answered(t, err, "")
	free := 0
	for i := range 130 {
		if c.store.Admit(ctx, at(fmt.Sprintf("192.0.2.%d", 1+i%10)), ports.NewSecret(fmt.Sprintf("p%d@example.test", i))) == nil {
			free++
		}
	}
	if free != 120 {
		t.Fatal("one /24 has registered", free)
	}
	in := login(email, customerPassword)
	_, err = c.SignIn(ctx, at("192.0.2.99"), in)
	answered(t, err, "RATE_LIMITED")
	in.Device = home.Device
	_, err = c.SignIn(ctx, at("192.0.2.99"), in)
	answered(t, err, "")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_login_guards WHERE kind='IP' AND locked_until IS NOT NULL)")
	// Nor does it use up what the others there may do, but its own address counts.
	in.Password = ports.NewSecret("wrong horse battery")
	for i := range 40 {
		in.Email = ports.NewSecret(email)
		if _, err = c.SignIn(ctx, at("192.0.2.99"), in); i == 30 {
			break
		}
		d.past(t, "UPDATE wallet_login_guards SET failures=0,locked_until=NULL WHERE kind='PAIR'")
	}
	answered(t, err, "RATE_LIMITED")
}

// full refuses like a queue without room.
type full struct{ walletauth.Hasher }

func (full) Hash(context.Context, ports.Secret) (walletauth.Credential, error) {
	return walletauth.Credential{}, walletauth.ErrUnavailable
}
func (full) Verify(context.Context, ports.Secret, walletauth.Credential) (bool, error) {
	return false, walletauth.ErrUnavailable
}

// Nobody has judged these attempts, so none of them counts.
func TestWalletBusy(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.a, walletKey(1))
	const email = "person@example.test"
	busy := *c
	busy.Hasher = full{c.Hasher}
	for range 3 {
		answered(t, busy.register(t, 1, email), "UNAVAILABLE")
	}
	answered(t, c.register(t, 1, email), "")
	pass, err := c.enter(t, 1, email, customerPassword)
	answered(t, err, "")
	in := login(email, customerPassword)
	for _, device := range []ports.Secret{{}, pass.Device} {
		in.Device = device
		for range 7 {
			_, err := busy.SignIn(t.Context(), from(1), in)
			answered(t, err, "UNAVAILABLE")
		}
	}
	expect(t, d.b, "(SELECT bool_and(failures=0 AND locked_until IS NULL) FROM wallet_login_guards WHERE kind IN ('PAIR','EMAIL'))")
	expect(t, d.b, "(SELECT bool_and(failures=1) FROM wallet_login_guards WHERE kind='IP') AND (SELECT count(*)=0 FROM wallet_security_events WHERE kind='LOCK')")
}

// The last step of a sign-in cannot be stored. However often that happens, the right
// password locks nobody out, and whoever guesses has as many attempts as before.
func TestWalletSignInUnstored(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.a, walletKey(1))
	const email = "person@example.test"
	answered(t, c.register(t, 1, email), "")
	home, err := c.enter(t, 1, email, customerPassword)
	answered(t, err, "")
	try := func(times int, secret, want string) {
		t.Helper()
		for range times {
			_, err := c.enter(t, 2, email, secret)
			answered(t, err, want)
		}
	}
	execute(t, d.b, "ALTER TABLE wallet_sessions ADD CONSTRAINT no_more CHECK (false) NOT VALID")
	try(7, customerPassword, "UNAVAILABLE")
	known := login(email, customerPassword)
	known.Device = home.Device
	for range 7 {
		_, err = c.SignIn(t.Context(), from(2), known)
		answered(t, err, "UNAVAILABLE")
	}
	expect(t, d.b, "(SELECT bool_and(failures=0 AND locked_until IS NULL) FROM wallet_login_guards WHERE kind IN ('PAIR','EMAIL'))")
	// Nobody gets a guess back for the failures of the customer in between.
	try(3, "wrong horse battery", "INVALID_CREDENTIALS")
	try(7, customerPassword, "UNAVAILABLE")
	expect(t, d.b, "(SELECT max(failures)=3 FROM wallet_login_guards WHERE kind='PAIR') AND (SELECT max(failures)=3 FROM wallet_login_guards WHERE kind='EMAIL')")
	try(2, "wrong horse battery", "INVALID_CREDENTIALS")
	try(1, "wrong horse battery", "ACCOUNT_LOCKED")
	execute(t, d.b, "ALTER TABLE wallet_sessions DROP CONSTRAINT no_more")
	try(1, customerPassword, "ACCOUNT_LOCKED")
	_, err = c.SignIn(t.Context(), from(2), known)
	answered(t, err, "")
}

// Somebody registers the address of another person and waits for that person to
// open the link. It verifies nothing without the session of the same account.
func TestWalletVerifyNeedsItsCustomer(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	answered(t, c.register(t, 1, "victim@example.test"), "")
	link := linkIn(t, c.letter(t))
	answered(t, c.register(t, 2, "other@example.test"), "")
	other, err := c.enter(t, 2, "other@example.test", customerPassword)
	answered(t, err, "")
	for _, who := range []walletauth.Session{{}, other.Session} {
		answered(t, c.VerifyEmail(ctx, from(2), who, link), "UNAUTHENTICATED")
	}
	expect(t, d.b, "(SELECT count(*)=0 FROM wallet_users WHERE email_verified_at IS NOT NULL) AND (SELECT count(consumed_at)=0 FROM wallet_email_tokens)")
	own, err := c.enter(t, 1, "victim@example.test", customerPassword)
	answered(t, err, "")
	answered(t, c.VerifyEmail(ctx, from(1), own.Session, link), "")
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_users WHERE email_verified_at IS NOT NULL)")
}

func TestWalletLetters(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c, ctx := openCustomers(t, d.a, walletKey(1)), t.Context()
	resend, err := c.Register(ctx, from(1), walletauth.Registration{Email: ports.NewSecret("person@example.test"), Password: ports.NewSecret(customerPassword), Locale: "en-US"})
	answered(t, err, "")
	// Whoever waits as long as the answer says gets the next letter.
	expect(t, d.b, "(SELECT window_from+interval '60 seconds'<='"+resend.Format(time.RFC3339Nano)+"' FROM wallet_login_guards WHERE kind='MAIL')")
	one, two := c.store.Outbox(time.Minute), openCustomers(t, d.b, walletKey(1)).store.Outbox(time.Minute)
	take := func(o *postgres.Outbox, want bool) walletauth.Job {
		t.Helper()
		job, found, err := o.Claim(ctx)
		if err != nil || (found == walletauth.Held) != want {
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

// The link of a letter may end while the letter waits for its server.
func TestWalletLateLetters(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	c := openCustomers(t, d.a, walletKey(1))
	outbox := c.store.Outbox(time.Minute)
	for name, end := range map[string]string{
		"used": "consumed_at=clock_timestamp()", "replaced": "voided_at=clock_timestamp()",
		"expired": "created_at=created_at-interval '1 hour',expires_at=expires_at-interval '1 hour'",
		"changed": "identity_revision=identity_revision+1",
	} {
		answered(t, c.register(t, 1, name+"@example.test"), "")
		d.past(t, "UPDATE wallet_email_tokens SET "+end+" WHERE consumed_at IS NULL AND voided_at IS NULL")
		if _, found, err := outbox.Claim(t.Context()); found != walletauth.Ended || err != nil {
			t.Fatal("sent a link that opens nothing:", name, err)
		}
		expect(t, d.b, "(SELECT bool_and(status='FAILED' AND last_error='EXPIRED' AND lease_owner IS NULL) FROM wallet_mail_outbox)")
	}
	// A dead letter in front does not hold up the good one behind it.
	answered(t, c.register(t, 1, "dead@example.test"), "")
	d.past(t, "UPDATE wallet_email_tokens SET voided_at=clock_timestamp() WHERE consumed_at IS NULL AND voided_at IS NULL")
	answered(t, c.register(t, 1, "good@example.test"), "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sender := &postman{done: cancel}
	courier := walletauth.Courier{Outbox: outbox, Sender: sender, Timeout: time.Second, Idle: time.Hour, Report: func(code string) { t.Error(code) },
		Wait: func(context.Context, time.Duration) { t.Error("waited behind a dead letter"); cancel() }}
	if err := courier.Run(ctx); err != nil || sender.to != "good@example.test" {
		t.Fatal("the good letter did not go out", err)
	}

	answered(t, c.register(t, 1, "disabled@example.test"), "")
	d.run(t, "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1")
	if _, found, err := outbox.Claim(t.Context()); found != walletauth.Ended || err != nil {
		t.Fatal("wrote to a disabled customer", err)
	}
}

// postman takes one letter and goes home.
type postman struct {
	to   string
	done func()
}

func (p *postman) Send(_ context.Context, m mail.Message) (mail.Receipt, error) {
	p.to = m.To.Reveal()
	p.done()
	return mail.Receipt{}, nil
}

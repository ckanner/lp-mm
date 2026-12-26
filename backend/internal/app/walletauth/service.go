package walletauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	ScopeFull     = "FULL"
	ScopeRecovery = "RECOVERY"
)

// Origin says who asks. The address comes from the trusted proxy only.
type Origin struct{ Address, RequestID string }

type Registration struct {
	ports.Redacted
	Email, Password ports.Secret
	Locale          string
}

type SignIn struct {
	ports.Redacted
	Email, Password ports.Secret
	Code            ports.Secret // Of the authenticator, if one is bound.
	// Device is what this browser was given when its customer signed in before.
	Device   ports.Secret
	Recovery bool
}

// Pass is what a successful sign-in, or a change that ended all sessions, hands
// to the browser. Without a new Device the browser keeps the one it has.
type Pass struct {
	ports.Redacted
	Ticket  authn.Ticket
	Device  ports.Secret
	Keep    time.Duration // How long the browser keeps it.
	Session Session
}

// Credential is an Argon2id result with the parameters it was made with.
type Credential struct {
	ports.Redacted
	Salt, Hash                         []byte
	MemoryKiB, Iterations, Parallelism int32
}

// Hasher bounds how many hashes run at once, because each needs its own memory.
// Verify spends the same time on a missing credential and refuses it. After an
// error nothing was computed.
type Hasher interface {
	Hash(context.Context, ports.Secret) (Credential, error)
	Verify(context.Context, ports.Secret, Credential) (bool, error)
}

// Link is a one-time token by its digest, and the letter that carries it. A
// letter without a purpose has no token.
type Link struct {
	ports.Redacted
	Digest  []byte
	Purpose string
	Letter  Letter
}

// Writer makes a letter once the store knows who gets it.
type Writer func(to ports.Secret, locale string) Link

type NewUser struct {
	ports.Redacted
	UID, Locale string
	Email       ports.Secret
	Credential  Credential
	Link        Link
	// Notice goes to the customer who has this address already.
	Notice Writer
}

// Challenge is what a customer is checked against, as it was At one moment of
// the database clock. Without a user the UID is empty and the credential missing.
type Challenge struct {
	ports.Redacted
	UID, Locale        string
	Email              ports.Secret
	Credential, Fund   Credential
	Login, Identity    int64
	Disabled, Verified bool
	// Pending is an authenticator that has not proved itself yet.
	Factor, Pending Factor
	At              time.Time
	// Step is the window of the code that was right. The store spends it.
	Step int64
	// Device is the digest of a browser that this customer has signed in with.
	Device []byte
}

// Entry is a new session by its digests, and the browser it is the first of.
type Entry struct {
	ports.Redacted
	Digest, CSRF []byte
	Scope        string
	Device       []byte
}

// Session is what the database says about a live session at this moment.
type Session struct {
	ports.Redacted
	UID, Locale, Scope, KYC                string
	Email                                  ports.Secret
	Revision                               int64
	Verified, FundPassword, TwoFactor      bool
	RegisteredAt, ExpiresAt, CooldownUntil time.Time
}

// Store keeps the facts. Every method is one transaction, returns a Refusal,
// and leaves its entry in the security log also when it refuses.
type Store interface {
	// Admit counts a registration of the source and of the address. It cannot
	// tell whether the address is taken, and neither can its answer.
	Admit(context.Context, Origin, ports.Secret) error
	// Dismiss gives back what Admit took for a registration that never ran.
	Dismiss(context.Context, Origin, ports.Secret) error
	// Register does nothing for an address that is taken. It returns when
	// another letter may be asked for, in both cases.
	Register(context.Context, Origin, NewUser) (time.Time, error)
	// Challenge counts an attempt before it is judged. Open gives it back.
	Challenge(ctx context.Context, from Origin, email ports.Secret, device []byte) (Challenge, error)
	// Waive gives back an attempt that nobody has judged, or whose password was right.
	Waive(context.Context, Origin, ports.Secret, Challenge) error
	// Reject records a wrong proof under the kind of what it was for.
	Reject(ctx context.Context, from Origin, email ports.Secret, uid, kind, reason string) error
	Open(context.Context, Origin, ports.Secret, Challenge, Entry) (Session, error)
	// Read counts as a sign of life unless it is quiet.
	Read(ctx context.Context, e Entry, quiet bool) (Session, error)
	Renew(ctx context.Context, from Origin, old, next Entry) (Session, error)
	Close(context.Context, Origin, Entry) error
	// Verify leaves the token alone unless it belongs to this customer.
	Verify(ctx context.Context, from Origin, who Session, token []byte) error
	// Invite sends another link, unless one was sent just now.
	Invite(context.Context, Origin, Session, Link) (time.Time, error)
	// Examine counts a proof of somebody who is known. Pardon gives it back.
	Examine(ctx context.Context, from Origin, uid string, next ...Look) (Challenge, error)
	Pardon(context.Context, Origin, Challenge) error
	// Guess counts a look at a second secret, for the customer and not for the
	// identity. Spare gives it back to whoever knew the secret, and to nobody else.
	Guess(ctx context.Context, from Origin, c Challenge, at Look, next ...Look) error
	Spare(context.Context, Origin, Challenge, Look) error
	// Forget writes to the customer of an address, if there is one. A browser that
	// this customer uses has no daily limit, which strangers could use up.
	Forget(ctx context.Context, from Origin, email ports.Secret, device []byte, letter Writer) (time.Time, error)
	// Redeem finds the customer of a link that can still be used.
	Redeem(ctx context.Context, token []byte, purpose string) (Challenge, error)
	// Apply makes one change of a proved customer, ends all sessions and links and
	// starts the cooldown. Whoever changed something first makes it a conflict.
	Apply(context.Context, Origin, Challenge, Change) (Session, error)
	Enroll(context.Context, Origin, Challenge, Factor) (time.Time, error)
	SetLocale(ctx context.Context, uid, locale string) error
	Propose(context.Context, Origin, Challenge, Proposal) (EmailChange, error)
	EmailChange(ctx context.Context, uid string) (EmailChange, error)
	Cancel(ctx context.Context, from Origin, uid string) (EmailChange, error)
	// Confirm takes one side of a change. The second one completes it, and then
	// the browser is known by device.
	Confirm(ctx context.Context, from Origin, who Session, token, device []byte) (EmailChange, error)
	Recover(context.Context, Origin, Challenge, Request) (Recovery, error)
	Recovery(ctx context.Context, uid string) (Recovery, error)
}

// Service has no letters while no mail server is configured. Then nobody can
// register, because nobody could verify the address.
type Service struct {
	Store   Store
	Hasher  Hasher
	Letters *Letters
	Brand   string // Shown by the authenticator.
	Rules   Rules
	// Answers that must look alike also take the same time: whole steps of this
	// length. A busy machine takes more of them, and still shows nothing between.
	Step time.Duration
	Wait func(context.Context, time.Duration)
	Now  func() time.Time
}

// Pause waits, or stops with the request.
func Pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (s Service) even(ctx context.Context, from time.Time) {
	s.Wait(ctx, s.Step-s.Now().Sub(from)%s.Step)
}

// unjudged runs after a hash that found no room, or a store that failed later. It was
// not the customer who failed, so the attempt does not count, even if the customer
// has left by now. The site in front waits 2 seconds longer than the request may take.
func (s Service) unjudged(ctx context.Context, back func(context.Context) error, err error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	// If this fails as well, the attempt stays counted. The store has logged it.
	_ = back(ctx)
	return err
}

// Register answers the same for a free and for a taken address, after the same
// work. It returns when another letter may be asked for.
func (s Service) Register(ctx context.Context, from Origin, in Registration) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, ErrUnavailable
	}
	if !strong(in.Password, in.Email) {
		return time.Time{}, ErrWeak
	}
	defer s.even(ctx, s.Now())
	if err := s.Store.Admit(ctx, from, in.Email); err != nil {
		return time.Time{}, err
	}
	credential, err := s.Hasher.Hash(ctx, in.Password)
	if err != nil {
		return time.Time{}, s.unjudged(ctx, func(ctx context.Context) error { return s.Store.Dismiss(ctx, from, in.Email) }, err)
	}
	link := s.Letters.link(in.Email, in.Locale, VerifyEmail, s.Rules.Link)
	return s.Store.Register(ctx, from, NewUser{UID: rand.Text()[:16], Locale: in.Locale, Email: in.Email, Credential: credential, Link: link,
		Notice: s.writer(accountExists)})
}

func (s Service) writer(kind Kind) Writer {
	return func(to ports.Secret, locale string) Link { return s.Letters.link(to, locale, kind, s.Rules.Link) }
}

// SignIn has one answer for an unknown address, a wrong password and a disabled
// account. Whoever has the password learns that a code is missing.
func (s Service) SignIn(ctx context.Context, from Origin, in SignIn) (Pass, error) {
	defer s.even(ctx, s.Now())
	refuse := func(err error) (Pass, error) { return Pass{}, err }
	c, err := s.Store.Challenge(ctx, from, in.Email, deviceDigest(in.Device))
	if err != nil {
		return refuse(err)
	}
	waive := func(ctx context.Context) error { return s.Store.Waive(ctx, from, in.Email, c) }
	proved, err := s.Hasher.Verify(ctx, in.Password, c.Credential)
	if err != nil {
		return refuse(s.unjudged(ctx, waive, err))
	}
	reason := ""
	switch {
	case c.UID == "":
		reason = "NO_USER"
	case !proved:
		reason = "BAD_PASSWORD"
	case c.Disabled:
		reason = "DISABLED"
	}
	if reason != "" {
		if err = s.Store.Reject(ctx, from, in.Email, c.UID, "SIGN_IN", reason); err != nil {
			return refuse(err)
		}
		return refuse(ErrCredentials)
	}
	scope := ScopeFull
	if in.Recovery {
		scope = ScopeRecovery
	} else if c.Factor.ID != "" {
		if in.Code == (ports.Secret{}) {
			// The password was right, so this was no failure.
			return refuse(s.unjudged(ctx, waive, ErrCodeMissing))
		}
		// Nor is it one when nobody looks at the code. The lock of the code would
		// otherwise lock the address and this network as well.
		live, err := s.Store.Examine(ctx, from, c.UID, AtCode)
		if err != nil {
			return refuse(s.unjudged(ctx, waive, err))
		}
		if err = s.Store.Guess(ctx, from, live, AtCode); err != nil {
			return refuse(s.unjudged(ctx, func(ctx context.Context) error {
				return errors.Join(s.Store.Pardon(ctx, from, live), waive(ctx))
			}, err))
		}
		if c.Step = c.Factor.step(in.Code, live.At); c.Step == 0 {
			if err = s.Store.Reject(ctx, from, in.Email, c.UID, "SIGN_IN", "BAD_CODE"); err != nil {
				return refuse(err)
			}
			return refuse(ErrCode)
		}
		if err = s.known(ctx, from, live, AtCode); err != nil {
			return refuse(s.unjudged(ctx, waive, err))
		}
	}
	out := Pass{Ticket: authn.Issue()}
	next := entry(out.Ticket, scope)
	if scope == ScopeFull {
		s.know(&out, &next)
	}
	if out.Session, err = s.Store.Open(ctx, from, in.Email, c, next); err == ErrUnavailable {
		// The password was right, but nothing of Open is stored, so its attempt still
		// counts. Any other answer may come with it given back already. A second time
		// would take back the failure of somebody else.
		err = s.unjudged(ctx, waive, err)
	}
	if err != nil {
		return refuse(err)
	}
	return out, nil
}

// know makes this browser a known one, or lets it stay one for the full time
// again. An older proof of it runs out by itself.
func (s Service) know(out *Pass, next *Entry) {
	out.Device, out.Keep = ports.NewSecret(newToken()), s.Rules.Device
	next.Device = deviceDigest(out.Device)
}

func deviceDigest(device ports.Secret) []byte {
	if device == (ports.Secret{}) {
		return nil
	}
	h := sha256.Sum256([]byte("lpmm/wallet/device/1|" + device.Reveal()))
	return h[:]
}

func entry(t authn.Ticket, scope string) Entry {
	csrf := sha256.Sum256([]byte(t.CSRF()))
	return Entry{Digest: t.Digest(), CSRF: csrf[:], Scope: scope}
}

// Read runs before every request of a customer. A change of the password, the
// address or the state of the account has ended all sessions before it.
func (s Service) Read(ctx context.Context, t authn.Ticket) (Session, error) {
	return s.Store.Read(ctx, entry(t, ""), false)
}

// Peek is Read for what a page asks by itself, over and over. A session that nobody uses
// ends all the same.
func (s Service) Peek(ctx context.Context, t authn.Ticket) (Session, error) {
	return s.Store.Read(ctx, entry(t, ""), true)
}

// Renew replaces the secret of a session. Its end stays where it was.
func (s Service) Renew(ctx context.Context, from Origin, old authn.Ticket) (authn.Ticket, Session, error) {
	next := authn.Issue()
	session, err := s.Store.Renew(ctx, from, entry(old, ""), entry(next, ""))
	if err != nil {
		return authn.Ticket{}, Session{}, err
	}
	return next, session, nil
}

// SignOut is complete when the session is gone, whoever ended it.
func (s Service) SignOut(ctx context.Context, from Origin, t authn.Ticket) error {
	return s.Store.Close(ctx, from, entry(t, ""))
}

func (s Service) SendVerification(ctx context.Context, from Origin, who Session) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, ErrUnavailable
	}
	if who.Verified {
		return time.Time{}, ErrConflict
	}
	return s.Store.Invite(ctx, from, who, s.Letters.link(who.Email, who.Locale, VerifyEmail, s.Rules.Link))
}

// VerifyEmail needs the session of the same customer. Otherwise whoever registers
// the address of somebody else only has to wait until its owner opens the link.
func (s Service) VerifyEmail(ctx context.Context, from Origin, who Session, token ports.Secret) error {
	return s.Store.Verify(ctx, from, who, tokenDigest(token.Reveal()))
}

func newToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// LinkDigest is what the store knows of the token in a letter.
func LinkDigest(token ports.Secret) []byte { return tokenDigest(token.Reveal()) }

func tokenDigest(token string) []byte {
	h := sha256.Sum256([]byte("lpmm/wallet/link/1|" + token))
	return h[:]
}

package walletauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	Recovery        bool
}

// Credential is an Argon2id result with the parameters it was made with.
type Credential struct {
	ports.Redacted
	Salt, Hash                         []byte
	MemoryKiB, Iterations, Parallelism int32
}

// Hasher bounds how many hashes run at once, because each needs its own memory.
// Verify spends the same time on a missing credential and refuses it.
type Hasher interface {
	Hash(context.Context, ports.Secret) (Credential, error)
	Verify(context.Context, ports.Secret, Credential) (bool, error)
}

// Link is a one-time token by its digest, and the letter that carries it.
type Link struct {
	ports.Redacted
	Digest []byte
	Letter Letter
}

type NewUser struct {
	ports.Redacted
	UID, Locale string
	Email       ports.Secret
	Credential  Credential
	Link        Link
}

// Challenge is what a password is checked against. Without a user the UID is
// empty and the credential missing.
type Challenge struct {
	ports.Redacted
	UID                 string
	Credential          Credential
	Login, Identity     int64
	Disabled, TwoFactor bool
}

// Entry is a new session by its digests.
type Entry struct {
	ports.Redacted
	Digest, CSRF []byte
	Scope        string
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
	Admit(context.Context, Origin, ports.Secret) (time.Time, error)
	// Register does nothing for an address that is taken.
	Register(context.Context, Origin, NewUser) error
	// Challenge counts an attempt before it is judged. Open gives it back.
	Challenge(context.Context, Origin, ports.Secret) (Challenge, error)
	Reject(ctx context.Context, from Origin, email ports.Secret, uid, reason string) error
	Open(context.Context, Origin, ports.Secret, Challenge, Entry) (Session, error)
	Read(context.Context, Entry) (Session, error)
	Renew(ctx context.Context, from Origin, old, next Entry) (Session, error)
	Close(context.Context, Origin, Entry) error
	Verify(context.Context, Origin, []byte) error
	// Invite sends another link, unless one was sent just now.
	Invite(context.Context, Origin, Session, Link) (time.Time, error)
}

// Service has no letters while no mail server is configured. Then nobody can
// register, because nobody could verify the address.
type Service struct {
	Store   Store
	Hasher  Hasher
	Letters *Letters
	Rules   Rules
	// Answers that must look alike also take the same time: at least this long.
	Floor time.Duration
	Wait  func(context.Context, time.Duration)
	Now   func() time.Time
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
	if rest := s.Floor - s.Now().Sub(from); rest > 0 {
		s.Wait(ctx, rest)
	}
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
	again, err := s.Store.Admit(ctx, from, in.Email)
	if err != nil {
		return time.Time{}, err
	}
	credential, err := s.Hasher.Hash(ctx, in.Password)
	if err != nil {
		return time.Time{}, err
	}
	link := s.Letters.link(in.Email, in.Locale, VerifyEmail, s.Rules.Link)
	if err = s.Store.Register(ctx, from, NewUser{UID: rand.Text()[:16], Locale: in.Locale, Email: in.Email, Credential: credential, Link: link}); err != nil {
		return time.Time{}, err
	}
	return again, nil
}

// SignIn has one answer for an unknown address, a wrong password and a disabled
// account. A second factor cannot be checked yet, so it is never skipped.
func (s Service) SignIn(ctx context.Context, from Origin, in SignIn) (authn.Ticket, Session, error) {
	defer s.even(ctx, s.Now())
	refuse := func(err error) (authn.Ticket, Session, error) { return authn.Ticket{}, Session{}, err }
	c, err := s.Store.Challenge(ctx, from, in.Email)
	if err != nil {
		return refuse(err)
	}
	proved, err := s.Hasher.Verify(ctx, in.Password, c.Credential)
	if err != nil {
		return refuse(err)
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
		if err = s.Store.Reject(ctx, from, in.Email, c.UID, reason); err != nil {
			return refuse(err)
		}
		return refuse(ErrCredentials)
	}
	scope := ScopeFull
	if in.Recovery {
		scope = ScopeRecovery
	} else if c.TwoFactor {
		return refuse(ErrUnavailable)
	}
	ticket := authn.Issue()
	session, err := s.Store.Open(ctx, from, in.Email, c, entry(ticket, scope))
	if err != nil {
		return refuse(err)
	}
	return ticket, session, nil
}

func entry(t authn.Ticket, scope string) Entry {
	csrf := sha256.Sum256([]byte(t.CSRF()))
	return Entry{Digest: t.Digest(), CSRF: csrf[:], Scope: scope}
}

// Read runs before every request of a customer. A change of the password, the
// address or the state of the account has ended all sessions before it.
func (s Service) Read(ctx context.Context, t authn.Ticket) (Session, error) {
	return s.Store.Read(ctx, entry(t, ""))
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

func (s Service) VerifyEmail(ctx context.Context, from Origin, token ports.Secret) error {
	return s.Store.Verify(ctx, from, tokenDigest(token.Reveal()))
}

func newToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func tokenDigest(token string) []byte {
	h := sha256.Sum256([]byte("lpmm/wallet/link/1|" + token))
	return h[:]
}

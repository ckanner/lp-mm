// Package authn owns the session secret and the sequence of login checks.
// The repository returns only a challenge, never raw enrollment factors.
package authn

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"regexp"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

var factor = regexp.MustCompile("^[0-9]{6}$")

type Challenge struct {
	Credential     identity.Credential
	Revision, Step int64
}
type Proof struct {
	Revision, Step int64
	Digest         []byte
}
type Attempts interface {
	Challenge(context.Context, identity.Request, string, identity.Rules) (Challenge, error)
	Establish(context.Context, identity.Request, string, identity.Rules, Proof) (identity.Session, error)
}
type Verifier interface {
	Verify(org, principal, password, otp string, c identity.Credential, step int64) (int64, error)
}

type Ticket struct {
	identity.Session
	secret string
}

func Issue() Ticket {
	var b [32]byte
	rand.Read(b[:])
	return Ticket{secret: base64.RawURLEncoding.EncodeToString(b[:])}
}

func Parse(token string) (Ticket, error) {
	if len(token) != 43 {
		return Ticket{}, identity.ErrLogin
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(b) != 32 {
		return Ticket{}, identity.ErrLogin
	}
	return Ticket{secret: token}, nil
}

func (t Ticket) Cookie() string   { return t.secret }
func (t Ticket) String() string   { return "[session]" }
func (t Ticket) GoString() string { return t.String() }
func (t Ticket) Digest() []byte {
	h := sha256.Sum256([]byte("lpmm/session/1|" + t.secret))
	return h[:]
}
func (t Ticket) CSRF() string {
	h := sha256.Sum256([]byte("lpmm/csrf/1|" + t.secret))
	return base64.RawURLEncoding.EncodeToString(h[:])
}
func (t Ticket) Matches(value string) bool {
	return t.secret != "" && subtle.ConstantTimeCompare([]byte(t.CSRF()), []byte(value)) == 1
}

type Service struct {
	Repository Attempts
	Verifier   Verifier
	Rules      identity.Rules
}

func (s Service) Login(ctx context.Context, r identity.Request, user, password, otp string) (Ticket, error) {
	if !r.Valid() || !s.Rules.Valid() || !identity.ValidID(user) || len(password) == 0 || len(password) > 256 || !utf8.ValidString(password) || !factor.MatchString(otp) {
		return Ticket{}, identity.ErrInvalid
	}
	c, err := s.Repository.Challenge(ctx, r, user, s.Rules)
	if err != nil {
		return Ticket{}, err
	}
	step, err := s.Verifier.Verify(r.Organization, user, password, otp, c.Credential, c.Step)
	if err != nil {
		return Ticket{}, err
	}
	t := Issue()
	t.Session, err = s.Repository.Establish(ctx, r, user, s.Rules, Proof{Revision: c.Revision, Step: step, Digest: t.Digest()})
	if err != nil {
		return Ticket{}, err
	}
	return t, nil
}

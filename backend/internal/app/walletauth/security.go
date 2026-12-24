package walletauth

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Change is what a proved customer changes. The names are those of the security
// log and of the cooldown that follows.
type Change struct {
	ports.Redacted
	Kind, Cooldown string
	Token          []byte // A link that proved the customer instead of a session.
	Login, Fund    *Credential
	// Factor is the authenticator that replaces the bound one, proved by a code
	// of the window Step.
	Factor string
	Step   int64
	// Next is the session that goes on in this browser, if it has a digest.
	Next Entry
}

// PasswordChange and FundPasswordChange carry what the customer has typed.
type PasswordChange struct {
	ports.Redacted
	Current, Next, Code ports.Secret
}

type FundPasswordChange struct {
	ports.Redacted
	Login, Current, Next, Code ports.Secret
}

// Enrollment shows a new seed, this one time.
type Enrollment struct {
	ports.Redacted
	ID          string
	Secret, URI ports.Secret
	ExpiresAt   time.Time
}

// proof is what somebody with a session has to know besides.
type proof struct {
	kind           string
	password, code ports.Secret
	fund           *ports.Secret // Only a change of the fund password asks for it.
	lost           bool          // The authenticator is what the customer has lost.
}

// prove counts the attempt before it judges it. Only a wrong secret stays
// counted. A session that is stolen therefore gives few guesses.
func (s Service) prove(ctx context.Context, from Origin, who Session, p proof) (Challenge, error) {
	c, err := s.Store.Examine(ctx, from, who.UID)
	if err != nil {
		return Challenge{}, err
	}
	excused := func(answer error) (Challenge, error) {
		return Challenge{}, s.unjudged(ctx, func(ctx context.Context) error { return s.Store.Pardon(ctx, from, c) }, answer)
	}
	wrong := func(reason string, answer Refusal) (Challenge, error) {
		if err := s.Store.Reject(ctx, from, who.Email, who.UID, p.kind, reason); err != nil {
			return Challenge{}, err
		}
		return Challenge{}, answer
	}
	if c.Disabled || c.Identity != who.Revision {
		return excused(ErrUnauthenticated)
	}
	right, err := s.Hasher.Verify(ctx, p.password, c.Credential)
	if err != nil {
		return excused(err)
	}
	if !right {
		return wrong("BAD_PASSWORD", ErrCredentials)
	}
	if p.fund != nil && c.Fund.Hash != nil {
		if *p.fund == (ports.Secret{}) {
			return excused(ErrNoFundPassword)
		}
		if right, err = s.Hasher.Verify(ctx, *p.fund, c.Fund); err != nil {
			return excused(err)
		}
		if !right {
			return wrong("BAD_FUND_PASSWORD", ErrFundPassword)
		}
	}
	if c.Factor.ID != "" && !p.lost {
		if p.code == (ports.Secret{}) {
			return excused(ErrCodeMissing)
		}
		if c.Step = c.Factor.step(p.code, c.At); c.Step == 0 {
			return wrong("BAD_CODE", ErrCode)
		}
	}
	return c, s.Store.Pardon(ctx, from, c)
}

// fresh hashes a new secret, unless one of the current ones is the same. The
// password that signs in must never also move money.
func (s Service) fresh(ctx context.Context, next ports.Secret, c Challenge) (*Credential, error) {
	for _, old := range []Credential{c.Credential, c.Fund} {
		if old.Hash == nil {
			continue
		}
		same, err := s.Hasher.Verify(ctx, next, old)
		if err != nil {
			return nil, err
		}
		if same {
			return nil, ErrReused
		}
	}
	out, err := s.Hasher.Hash(ctx, next)
	return &out, err
}

// apply goes on in this browser. Every other session ends.
func (s Service) apply(ctx context.Context, from Origin, c Challenge, change Change, session bool) (Pass, error) {
	var out Pass
	if session {
		out.Ticket = authn.Issue()
		change.Next = entry(out.Ticket, ScopeFull)
	}
	s.know(&out, &change.Next)
	var err error
	if out.Session, err = s.Store.Apply(ctx, from, c, change); err != nil {
		return Pass{}, err
	}
	return out, nil
}

// ForgotPassword answers the same whether the address is known or not.
func (s Service) ForgotPassword(ctx context.Context, from Origin, email ports.Secret) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, ErrUnavailable
	}
	defer s.even(ctx, s.Now())
	return s.Store.Forget(ctx, from, email, s.writer(ResetPassword))
}

// ResetPassword trusts whoever reads the mail of the address. That also verifies
// the address, and it is the way back in while others keep the address locked.
func (s Service) ResetPassword(ctx context.Context, from Origin, token, next ports.Secret) (Pass, error) {
	defer s.even(ctx, s.Now())
	digest := tokenDigest(token.Reveal())
	c, err := s.Store.Redeem(ctx, digest, ResetPassword.Purpose)
	if err != nil {
		return Pass{}, err
	}
	if !strong(next, c.Email) {
		return Pass{}, ErrWeak
	}
	login, err := s.fresh(ctx, next, c)
	if err != nil {
		return Pass{}, err
	}
	return s.apply(ctx, from, c, Change{Kind: "PASSWORD_RESET", Cooldown: "LOGIN_PASSWORD_RESET", Token: digest, Login: login}, false)
}

// ChangePassword ends also the session that asked for it.
func (s Service) ChangePassword(ctx context.Context, from Origin, who Session, in PasswordChange) (Pass, error) {
	if !strong(in.Next, who.Email) {
		return Pass{}, ErrWeak
	}
	const kind = "PASSWORD_CHANGE"
	c, err := s.prove(ctx, from, who, proof{kind: kind, password: in.Current, code: in.Code})
	if err != nil {
		return Pass{}, err
	}
	login, err := s.fresh(ctx, in.Next, c)
	if err != nil {
		return Pass{}, err
	}
	return s.apply(ctx, from, c, Change{Kind: kind, Cooldown: "LOGIN_PASSWORD_CHANGED", Login: login}, false)
}

// SetFundPassword also sets the first one.
func (s Service) SetFundPassword(ctx context.Context, from Origin, who Session, in FundPasswordChange) (Pass, error) {
	if !who.Verified {
		return Pass{}, ErrUnverified
	}
	if !strong(in.Next, who.Email) {
		return Pass{}, ErrWeak
	}
	const kind = "FUND_PASSWORD"
	c, err := s.prove(ctx, from, who, proof{kind: kind, password: in.Login, code: in.Code, fund: &in.Current})
	if err != nil {
		return Pass{}, err
	}
	fund, err := s.fresh(ctx, in.Next, c)
	if err != nil {
		return Pass{}, err
	}
	return s.apply(ctx, from, c, Change{Kind: kind, Cooldown: "FUND_PASSWORD_CHANGED", Fund: fund}, true)
}

// EnrollTotp needs a verified address, or whoever registers the address of
// somebody else could keep its owner out with an authenticator.
func (s Service) EnrollTotp(ctx context.Context, from Origin, who Session, password, code ports.Secret) (Enrollment, error) {
	if !who.Verified {
		return Enrollment{}, ErrUnverified
	}
	c, err := s.prove(ctx, from, who, proof{kind: "TOTP_ENROL", password: password, code: code})
	if err != nil {
		return Enrollment{}, err
	}
	f := newFactor()
	ends, err := s.Store.Enroll(ctx, from, c, f)
	if err != nil {
		return Enrollment{}, err
	}
	return Enrollment{ID: f.ID, Secret: f.Seed, URI: f.uri(s.Brand, who.Email), ExpiresAt: ends}, nil
}

// ConfirmTotp binds the new authenticator. The bound one works until then.
func (s Service) ConfirmTotp(ctx context.Context, from Origin, who Session, id string, code ports.Secret) (Pass, error) {
	const kind = "TOTP_BIND"
	c, err := s.Store.Examine(ctx, from, who.UID)
	if err != nil {
		return Pass{}, err
	}
	step := c.Pending.step(code, c.At)
	answer := error(nil)
	switch {
	case c.Disabled || c.Identity != who.Revision:
		answer = ErrUnauthenticated
	case c.Pending.ID == "" || c.Pending.ID != id:
		answer = ErrConflict
	case step == 0:
		if err = s.Store.Reject(ctx, from, who.Email, who.UID, kind, "BAD_CODE"); err != nil {
			return Pass{}, err
		}
		return Pass{}, ErrCode
	}
	if answer != nil {
		return Pass{}, s.unjudged(ctx, func(ctx context.Context) error { return s.Store.Pardon(ctx, from, c) }, answer)
	}
	if err = s.Store.Pardon(ctx, from, c); err != nil {
		return Pass{}, err
	}
	return s.apply(ctx, from, c, Change{Kind: kind, Cooldown: "TOTP_CHANGED", Factor: id, Step: step}, true)
}

func (s Service) SetLocale(ctx context.Context, t authn.Ticket, who Session, locale string) (Session, error) {
	if err := s.Store.SetLocale(ctx, who.UID, locale); err != nil {
		return Session{}, err
	}
	return s.Read(ctx, t)
}

// MayMoveFunds is asked before any request that moves money. The fund password
// and the code themselves are checked by that request.
func (s Session) MayMoveFunds(withdraw bool) error {
	switch {
	case s.Scope != ScopeFull:
		return ErrForbidden
	case !s.Verified:
		return ErrUnverified
	case !withdraw:
		return nil
	case !s.FundPassword:
		return ErrNoFundPassword
	case !s.TwoFactor:
		return ErrNoFactor
	case !s.CooldownUntil.IsZero():
		return Cooling(s.CooldownUntil)
	}
	return nil
}

package walletauth

import (
	"context"
	"slices"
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

// Look says which second secret is being looked at, and by whom. The holder of
// a link and the one of a session cannot use up the looks of each other: the
// link is the way to get rid of somebody who has the password.
type Look string

const (
	AtCode Look = "CODE"
	AtFund Look = "FUND"
	ByLink Look = "FUND_BY_LINK"
	// Every change of the login password asks too, also the honest ones. They
	// leave the looks for the fund password itself alone.
	AtChange Look = "FUND_AT_CHANGE"
	noLook   Look = ""
)

// proof is what somebody with a session has to know besides.
type proof struct {
	kind           string
	password, code ports.Secret
	fund           *ports.Secret // Only a change of the fund password asks for it.
	lost           bool          // The authenticator is what the customer has lost.
	next           []Look        // What the request compares after the proof.
}

// prove counts the attempt before it judges it. Only a wrong secret stays
// counted. A session that is stolen therefore gives few guesses.
func (s Service) prove(ctx context.Context, from Origin, who Session, p proof) (Challenge, error) {
	// A refusal names the time at which none of these would refuse again.
	next := p.next
	if !p.lost {
		next = append([]Look{AtCode}, next...)
	}
	if p.fund != nil {
		next = append([]Look{AtFund}, next...)
	}
	c, err := s.Store.Examine(ctx, from, who.UID, next...)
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
	// Whoever knows a second secret gets the look back at once.
	look := func(at Look, judge func() (bool, error), reason string, answer Refusal) error {
		if err := s.Store.Guess(ctx, from, c, at, next[slices.Index(next, at)+1:]...); err != nil {
			_, err = excused(err)
			return err
		}
		right, err := judge()
		if err != nil {
			return s.unjudged(ctx, func(ctx context.Context) error { return s.known(ctx, from, c, at) }, err)
		}
		if !right {
			_, err = wrong(reason, answer)
			return err
		}
		return s.Store.Spare(ctx, from, c, at)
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
		if err = look(AtFund, func() (bool, error) { return s.Hasher.Verify(ctx, *p.fund, c.Fund) }, "BAD_FUND_PASSWORD", ErrFundPassword); err != nil {
			return Challenge{}, err
		}
	}
	if c.Factor.ID != "" && !p.lost {
		if p.code == (ports.Secret{}) {
			return excused(ErrCodeMissing)
		}
		if err = look(AtCode, func() (bool, error) { c.Step = c.Factor.step(p.code, c.At); return c.Step != 0, nil }, "BAD_CODE", ErrCode); err != nil {
			return Challenge{}, err
		}
	}
	return c, s.Store.Pardon(ctx, from, c)
}

// known gives back what was counted for somebody who has proved a secret.
func (s Service) known(ctx context.Context, from Origin, c Challenge, at Look) error {
	if err := s.Store.Pardon(ctx, from, c); err != nil {
		return err
	}
	return s.Store.Spare(ctx, from, c, at)
}

// fresh hashes a new secret, unless one of the current ones is the same. The
// password that signs in must never also move money. The answer may tell what a
// current one is, so it costs a look for good, unless it was proved before. Of
// two that were not, a link tells even without a fund password. The look comes
// first: whoever has none left gets no work done. The fund password is compared
// before the other one. Until that has an answer nothing was learned, so a busy
// hasher gives the look back. Later it stays, or a busy hasher would give free
// looks to somebody who waits for the one answer that differs.
func (s Service) fresh(ctx context.Context, from Origin, next ports.Secret, c Challenge, kind string, at Look) (*Credential, error) {
	counted := at == ByLink || at == AtChange && c.Fund.Hash != nil
	if counted {
		if err := s.Store.Guess(ctx, from, c, at); err != nil {
			return nil, err
		}
	}
	busy := func(err error) error {
		if counted {
			return s.unjudged(ctx, func(ctx context.Context) error { return s.Store.Spare(ctx, from, c, at) }, err)
		}
		return err
	}
	out, err := s.Hasher.Hash(ctx, next)
	if err != nil {
		return nil, busy(err)
	}
	for _, old := range []Credential{c.Fund, c.Credential} {
		if old.Hash == nil {
			continue
		}
		same, err := s.Hasher.Verify(ctx, next, old)
		if err != nil {
			return nil, busy(err)
		}
		counted = false
		if same {
			if err = s.Store.Reject(ctx, from, c.Email, c.UID, kind, "REUSED"); err != nil {
				return nil, err
			}
			return nil, ErrReused
		}
	}
	return &out, nil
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
func (s Service) ForgotPassword(ctx context.Context, from Origin, email, device ports.Secret) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, ErrUnavailable
	}
	defer s.even(ctx, s.Now())
	return s.Store.Forget(ctx, from, email, deviceDigest(device), s.writer(ResetPassword))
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
	const kind = "PASSWORD_RESET"
	login, err := s.fresh(ctx, from, next, c, kind, ByLink)
	if err != nil {
		return Pass{}, err
	}
	return s.apply(ctx, from, c, Change{Kind: kind, Cooldown: "LOGIN_PASSWORD_RESET", Token: digest, Login: login}, false)
}

// ChangePassword ends also the session that asked for it.
func (s Service) ChangePassword(ctx context.Context, from Origin, who Session, in PasswordChange) (Pass, error) {
	if !strong(in.Next, who.Email) {
		return Pass{}, ErrWeak
	}
	const kind = "PASSWORD_CHANGE"
	c, err := s.prove(ctx, from, who, proof{kind: kind, password: in.Current, code: in.Code, next: []Look{AtChange}})
	if err != nil {
		return Pass{}, err
	}
	login, err := s.fresh(ctx, from, in.Next, c, kind, AtChange)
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
	fund, err := s.fresh(ctx, from, in.Next, c, kind, noLook)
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

// SetLocale does not read the session again. It was read for this request, and once
// the locale is stored nothing may answer that it is not.
func (s Service) SetLocale(ctx context.Context, who Session, locale string) (Session, error) {
	if err := s.Store.SetLocale(ctx, who.UID, locale); err != nil {
		return Session{}, err
	}
	who.Locale = locale
	return who, nil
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

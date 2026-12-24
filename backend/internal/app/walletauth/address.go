package walletauth

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// EmailChange is the latest one of a customer. The old address has to agree only
// if it was verified.
type EmailChange struct {
	ports.Redacted
	ID, Status                              string
	Email                                   ports.Secret
	OldRequired, OldConfirmed, NewConfirmed bool
	ExpiresAt, ResendAt                     time.Time
}

type EmailRequest struct {
	ports.Redacted
	Password, Email, Code ports.Secret
}

// Proposal carries a letter for each address. If the new one belongs to somebody
// already, that customer gets the notice instead of a link.
type Proposal struct {
	ports.Redacted
	ID           string
	Email        ports.Secret
	Leave, Enter Link
	Notice       Writer
}

// ChangeEmail replaces a change that is still open. Its answer does not tell
// whether the new address has an account.
func (s Service) ChangeEmail(ctx context.Context, from Origin, who Session, in EmailRequest) (EmailChange, error) {
	if s.Letters == nil {
		return EmailChange{}, ErrUnavailable
	}
	if strings.EqualFold(in.Email.Reveal(), who.Email.Reveal()) {
		return EmailChange{}, ErrInvalid
	}
	defer s.even(ctx, s.Now())
	c, err := s.prove(ctx, from, who, proof{kind: "EMAIL_CHANGE", password: in.Password, code: in.Code})
	if err != nil {
		return EmailChange{}, err
	}
	return s.Store.Propose(ctx, from, c, Proposal{ID: rand.Text(), Email: in.Email, Leave: s.writer(LeaveAddress)(who.Email, who.Locale),
		Enter: s.writer(EnterAddress)(in.Email, who.Locale), Notice: s.writer(accountExists)})
}

func (s Service) ReadEmailChange(ctx context.Context, who Session) (EmailChange, error) {
	return s.Store.EmailChange(ctx, who.UID)
}

func (s Service) CancelEmailChange(ctx context.Context, from Origin, who Session) (EmailChange, error) {
	return s.Store.Cancel(ctx, from, who.UID)
}

// ConfirmEmailChange needs the session of the same customer for both links, for
// the same reason as VerifyEmail. The last one ends that session.
func (s Service) ConfirmEmailChange(ctx context.Context, from Origin, who Session, token ports.Secret) (EmailChange, Pass, error) {
	var out Pass
	var next Entry
	s.know(&out, &next)
	change, err := s.Store.Confirm(ctx, from, who, tokenDigest(token.Reveal()), next.Device)
	if err != nil || change.Status != "COMPLETED" {
		return change, Pass{}, err
	}
	return change, out, nil
}

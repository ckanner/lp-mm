package walletauth

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	LostTotp         = "LOST_TOTP"
	LostFundPassword = "LOST_FUND_PASSWORD"
)

type RecoveryRequest struct {
	ports.Redacted
	Kind, Attachment      string
	Password, Token, Fund ports.Secret
}

// Request is a proved request that two people have to review. A new fund
// password is stored with it and takes effect with the approval.
type Request struct {
	ports.Redacted
	ID, Kind, Attachment string
	Token                []byte
	Fund                 *Credential
}

type Recovery struct {
	ID, Kind, Status       string
	SubmittedAt, DecidedAt time.Time
}

func (s Service) SendRecoveryMail(ctx context.Context, from Origin, who Session) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, ErrUnavailable
	}
	return s.Store.Invite(ctx, from, who, s.writer(Recover)(who.Email, who.Locale))
}

// StartRecovery proves the password and the mailbox. A customer who only lost
// the fund password still has the authenticator, and therefore a full session.
func (s Service) StartRecovery(ctx context.Context, from Origin, who Session, in RecoveryRequest) (Recovery, error) {
	fund := in.Kind == LostFundPassword
	switch {
	case fund && who.Scope != ScopeFull:
		return Recovery{}, ErrForbidden
	case fund && !who.FundPassword, !fund && !who.TwoFactor:
		return Recovery{}, ErrConflict
	case fund == (in.Fund == (ports.Secret{})), fund == (in.Attachment != ""):
		return Recovery{}, ErrInvalid
	case fund && !strong(in.Fund, who.Email):
		return Recovery{}, ErrWeak
	}
	const kind = "RECOVERY_REQUEST"
	request := Request{ID: rand.Text(), Kind: in.Kind, Attachment: in.Attachment, Token: tokenDigest(in.Token.Reveal())}
	var looks []Look
	if fund {
		looks = []Look{ByLink}
		// Without the link there is nothing to compare. Recover uses it up.
		owner, err := s.Store.Redeem(ctx, request.Token, Recover.Purpose)
		if err != nil && err != ErrToken {
			return Recovery{}, err
		}
		if err != nil || owner.UID != who.UID || owner.Identity != who.Revision {
			if err = s.Store.Reject(ctx, from, who.Email, who.UID, kind, "TOKEN_INVALID"); err != nil {
				return Recovery{}, err
			}
			return Recovery{}, ErrToken
		}
	}
	c, err := s.prove(ctx, from, who, proof{kind: kind, password: in.Password, lost: true, next: looks})
	if err != nil {
		return Recovery{}, err
	}
	if fund {
		if request.Fund, err = s.fresh(ctx, from, in.Fund, c, kind, ByLink); err != nil {
			return Recovery{}, err
		}
	}
	return s.Store.Recover(ctx, from, c, request)
}

func (s Service) ReadRecovery(ctx context.Context, who Session) (Recovery, error) {
	return s.Store.Recovery(ctx, who.UID)
}

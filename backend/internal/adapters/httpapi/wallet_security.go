package httpapi

import (
	"context"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Security are the use cases that change how a customer proves who it is.
type Security interface {
	ForgotPassword(ctx context.Context, from auth.Origin, email, device ports.Secret) (time.Time, error)
	ResetPassword(ctx context.Context, from auth.Origin, token, next ports.Secret) (auth.Pass, error)
	ChangePassword(context.Context, auth.Origin, auth.Session, auth.PasswordChange) (auth.Pass, error)
	SetFundPassword(context.Context, auth.Origin, auth.Session, auth.FundPasswordChange) (auth.Pass, error)
	ChangeEmail(context.Context, auth.Origin, auth.Session, auth.EmailRequest) (auth.EmailChange, error)
	ReadEmailChange(context.Context, auth.Session) (auth.EmailChange, error)
	CancelEmailChange(context.Context, auth.Origin, auth.Session) (auth.EmailChange, error)
	ConfirmEmailChange(context.Context, auth.Origin, auth.Session, ports.Secret) (auth.EmailChange, auth.Pass, error)
	EnrollTotp(ctx context.Context, from auth.Origin, who auth.Session, password, code ports.Secret) (auth.Enrollment, error)
	ConfirmTotp(ctx context.Context, from auth.Origin, who auth.Session, id string, code ports.Secret) (auth.Pass, error)
	SendRecoveryMail(context.Context, auth.Origin, auth.Session) (time.Time, error)
	StartRecovery(context.Context, auth.Origin, auth.Session, auth.RecoveryRequest) (auth.Recovery, error)
	ReadRecovery(context.Context, auth.Session) (auth.Recovery, error)
	SetLocale(ctx context.Context, t authn.Ticket, who auth.Session, locale string) (auth.Session, error)
}

const (
	forgotRoute        = routes.ForgotPasswordMethod + " " + routes.ForgotPasswordPath
	resetRoute         = routes.ResetPasswordMethod + " " + routes.ResetPasswordPath
	passwordRoute      = routes.ChangePasswordMethod + " " + routes.ChangePasswordPath
	fundRoute          = routes.SetFundPasswordMethod + " " + routes.SetFundPasswordPath
	changeRoute        = routes.ChangeEmailMethod + " " + routes.ChangeEmailPath
	readChangeRoute    = routes.ReadEmailChangeMethod + " " + routes.ReadEmailChangePath
	cancelChangeRoute  = routes.CancelEmailChangeMethod + " " + routes.CancelEmailChangePath
	confirmChangeRoute = routes.ConfirmEmailChangeMethod + " " + routes.ConfirmEmailChangePath
	enrollRoute        = routes.EnrollTotpMethod + " " + routes.EnrollTotpPath
	bindRoute          = routes.ConfirmTotpMethod + " " + routes.ConfirmTotpPath
	recoveryMailRoute  = routes.SendRecoveryMailMethod + " " + routes.SendRecoveryMailPath
	recoverRoute       = routes.StartRecoveryMethod + " " + routes.StartRecoveryPath
	readRecoveryRoute  = routes.ReadRecoveryMethod + " " + routes.ReadRecoveryPath
	localeRoute        = routes.SetLocaleMethod + " " + routes.SetLocalePath
)

func (w Wallet) forgotPassword(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, _ auth.Session) (proto.Message, error) {
	var in wallet.MailRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return accepted(w.Accounts.ForgotPassword(ctx, from, ports.NewSecret(in.Email), w.device(c)))
}

// resetPassword opens no session. The browser is known from now on, so that its
// customer can sign in while others keep the address locked.
func (w Wallet) resetPassword(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, _ auth.Session) (proto.Message, error) {
	var in wallet.ResetPasswordRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	p, err := w.Accounts.ResetPassword(ctx, from, ports.NewSecret(in.Token), ports.NewSecret(in.NewPassword))
	if err != nil {
		return nil, err
	}
	w.know(c, p)
	return nil, nil
}

func (w Wallet) changePassword(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.ChangePasswordRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	p, err := w.Accounts.ChangePassword(ctx, from, who, auth.PasswordChange{Current: ports.NewSecret(in.CurrentPassword), Next: ports.NewSecret(in.NewPassword), Code: ports.NewSecret(in.GetOtp())})
	if err != nil {
		return nil, err
	}
	w.leave(c)
	w.know(c, p)
	return nil, nil
}

func (w Wallet) setFundPassword(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.FundPasswordRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	p, err := w.Accounts.SetFundPassword(ctx, from, who, auth.FundPasswordChange{Login: ports.NewSecret(in.LoginPassword), Current: ports.NewSecret(in.GetCurrentFundPassword()),
		Next: ports.NewSecret(in.NewFundPassword), Code: ports.NewSecret(in.GetOtp())})
	return w.entered(c, p, err)
}

func changed(e auth.EmailChange, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return &wallet.EmailChange{ChangeId: e.ID, NewEmail: e.Email.Reveal(), OldRequired: e.OldRequired, OldConfirmed: e.OldConfirmed, NewConfirmed: e.NewConfirmed,
		Status: e.Status, ExpiresAt: instant(e.ExpiresAt), ResendAt: instant(e.ResendAt)}, nil
}

func (w Wallet) changeEmail(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.ChangeEmailRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return changed(w.Accounts.ChangeEmail(ctx, from, who, auth.EmailRequest{Password: ports.NewSecret(in.Password), Email: ports.NewSecret(in.NewEmail), Code: ports.NewSecret(in.GetOtp())}))
}

func (w Wallet) readEmailChange(ctx context.Context, _ *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	return changed(w.Accounts.ReadEmailChange(ctx, who))
}

func (w Wallet) cancelEmailChange(ctx context.Context, _ *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	return changed(w.Accounts.CancelEmailChange(ctx, from, who))
}

// confirmEmailChange signs out with the last of the two links.
func (w Wallet) confirmEmailChange(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.TokenRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	e, p, err := w.Accounts.ConfirmEmailChange(ctx, from, who, ports.NewSecret(in.Token))
	if err == nil && p.Device != (ports.Secret{}) {
		w.leave(c)
		w.know(c, p)
	}
	return changed(e, err)
}

func (w Wallet) enrollTotp(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.TotpEnrollRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	e, err := w.Accounts.EnrollTotp(ctx, from, who, ports.NewSecret(in.LoginPassword), ports.NewSecret(in.GetCurrentOtp()))
	if err != nil {
		return nil, err
	}
	return &wallet.TotpEnrollment{EnrollmentId: e.ID, Secret: e.Secret.Reveal(), OtpauthUri: e.URI.Reveal(), ExpiresAt: instant(e.ExpiresAt)}, nil
}

func (w Wallet) confirmTotp(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.TotpConfirmRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	p, err := w.Accounts.ConfirmTotp(ctx, from, who, in.EnrollmentId, ports.NewSecret(in.Otp))
	return w.entered(c, p, err)
}

func (w Wallet) sendRecoveryMail(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	if err := w.decode(c, &wallet.Nothing{}); err != nil {
		return nil, err
	}
	return accepted(w.Accounts.SendRecoveryMail(ctx, from, who))
}

func recovering(r auth.Recovery, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	out := &wallet.RecoveryStatus{RecoveryId: r.ID, Kind: r.Kind, Status: r.Status, SubmittedAt: instant(r.SubmittedAt)}
	if !r.DecidedAt.IsZero() {
		out.DecidedAt = new(instant(r.DecidedAt))
	}
	return out, nil
}

func (w Wallet) startRecovery(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.RecoveryRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return recovering(w.Accounts.StartRecovery(ctx, from, who, auth.RecoveryRequest{Kind: in.Kind, Attachment: in.GetAttachmentId(), Password: ports.NewSecret(in.LoginPassword),
		Token: ports.NewSecret(in.MailToken), Fund: ports.NewSecret(in.GetNewFundPassword())}))
}

func (w Wallet) readRecovery(ctx context.Context, _ *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	return recovering(w.Accounts.ReadRecovery(ctx, who))
}

func (w Wallet) setLocale(ctx context.Context, c *app.RequestContext, _ auth.Origin, t authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.LocaleRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	s, err := w.Accounts.SetLocale(ctx, t, who, in.Locale)
	if err != nil {
		return nil, err
	}
	return described(t, s), nil
}

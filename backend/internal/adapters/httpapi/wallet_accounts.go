package httpapi

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Accounts are the use cases of walletauth.Service.
type Accounts interface {
	Register(context.Context, auth.Origin, auth.Registration) (time.Time, error)
	SignIn(context.Context, auth.Origin, auth.SignIn) (auth.Pass, error)
	Read(context.Context, authn.Ticket) (auth.Session, error)
	Peek(context.Context, authn.Ticket) (auth.Session, error)
	Renew(context.Context, auth.Origin, authn.Ticket) (authn.Ticket, auth.Session, error)
	SignOut(context.Context, auth.Origin, authn.Ticket) error
	SendVerification(context.Context, auth.Origin, auth.Session) (time.Time, error)
	VerifyEmail(context.Context, auth.Origin, auth.Session, ports.Secret) error
	Security
}

const (
	registerRoute = routes.RegisterMethod + " " + routes.RegisterPath
	signInRoute   = routes.SignInMethod + " " + routes.SignInPath
	readRoute     = routes.ReadSessionMethod + " " + routes.ReadSessionPath
	renewRoute    = routes.RenewSessionMethod + " " + routes.RenewSessionPath
	signOutRoute  = routes.SignOutMethod + " " + routes.SignOutPath
	sendRoute     = routes.SendVerificationMethod + " " + routes.SendVerificationPath
	verifyRoute   = routes.VerifyEmailMethod + " " + routes.VerifyEmailPath
)

// openRoutes need no session. Every other one is refused without a live one,
// also while it has no use case yet.
var openRoutes = []string{registerRoute, signInRoute,
	forgotRoute, resetRoute}

// numbered routes write something under a number that the customer keeps until it is
// found, so UNAVAILABLE there promises that nothing was accepted under it. Conversions
// join with their use cases.
var numbered = []string{submitRoute, addPayeeRoute, submitWithdrawalRoute}

// quietRoutes are those that a page asks over and over while the customer waits, or has
// gone away. They keep no session alive.
var quietRoutes = []string{readWithdrawalRoute, findWithdrawalRoute}

func instant(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// serve runs the use case of a route.
func (w Wallet) serve(ctx context.Context, c *app.RequestContext, r id.Request, route string) {
	out, err := w.answer(ctx, c, r, route)
	w.reply(c, r, out, err)
}

// reply puts the outcome of a use case into words. UNAVAILABLE promises that the request was
// certainly not accepted. An error without a code leaves its outcome open. No
// message, address or error text is ever logged here.
func (w Wallet) reply(c *app.RequestContext, r id.Request, out proto.Message, err error) {
	var refusal auth.Refusal
	var incomplete kyc.Refusal
	switch {
	case errors.As(err, &refusal):
		w.explain(c, r, Trouble{Code: refusal.Code, RetryAt: instant(refusal.RetryAt), Limit: refusal.Limit, Currency: refusal.Currency})
	case errors.As(err, &incomplete):
		w.explain(c, r, Trouble{Code: incomplete.Code, Fields: incomplete.Fields})
	case errors.Is(err, id.ErrLogin):
		w.refuse(c, r, "UNAUTHENTICATED")
	case errors.Is(err, id.ErrDenied):
		w.refuse(c, r, "FORBIDDEN")
	case errors.Is(err, errStalled):
		c.AbortWithStatus(consts.StatusRequestTimeout)
	case err != nil:
		w.refuse(c, r, "RESULT_UNKNOWN")
	case out == nil:
		c.Status(204)
	default:
		body, err := w.Encode(out)
		if err != nil {
			w.refuse(c, r, "RESULT_UNKNOWN")
			return
		}
		c.Data(200, "application/json", body)
	}
}

// signedIn finds out who asks, from the headers alone.
func (w Wallet) signedIn(ctx context.Context, c *app.RequestContext, route string) (ticket authn.Ticket, who auth.Session, err error) {
	if w.Accounts == nil {
		return ticket, who, auth.ErrUnavailable
	}
	if slices.Contains(openRoutes, route) {
		return ticket, who, nil
	}
	// Signing out succeeds also when the session has ended meanwhile.
	if ticket, err = w.ticket(c, route == readRoute); err != nil || route == signOutRoute {
		return ticket, who, err
	}
	read := w.Accounts.Read
	if slices.Contains(quietRoutes, route) {
		read = w.Accounts.Peek
	}
	if who, err = read(ctx, ticket); err == nil && !ScopeAllows(who.Scope, route) {
		err = id.ErrDenied
	}
	return ticket, who, err
}

func (w Wallet) answer(ctx context.Context, c *app.RequestContext, r id.Request, route string) (proto.Message, error) {
	from := auth.Origin{Address: r.Address, RequestID: r.RequestID}
	ticket, who, err := w.signedIn(ctx, c, route)
	if errors.Is(err, auth.ErrUnavailable) && slices.Contains(numbered, route) {
		// Nobody has looked for the number. An earlier request may have been accepted.
		err = auth.ErrUnknown
	}
	if err != nil {
		return nil, err
	}
	call := w.calls()[route]
	if call == nil {
		return nil, auth.ErrUnavailable
	}
	if len(c.URI().QueryString()) != 0 && routes.Queries[route] == nil || !c.IsGet() && string(c.Method()) != "DELETE" && !sentJSON(c) {
		return nil, auth.ErrInvalid
	}
	return call(ctx, c, from, ticket, who)
}

type walletCall func(context.Context, *app.RequestContext, auth.Origin, authn.Ticket, auth.Session) (proto.Message, error)

func (w Wallet) calls() map[string]walletCall {
	return map[string]walletCall{
		registerRoute: w.register, signInRoute: w.signIn, readRoute: readSession, renewRoute: w.renew,
		signOutRoute: w.signOut, sendRoute: w.sendVerification, verifyRoute: w.verifyEmail,
		forgotRoute: w.forgotPassword, resetRoute: w.resetPassword, passwordRoute: w.changePassword, fundRoute: w.setFundPassword,
		changeRoute: w.changeEmail, readChangeRoute: w.readEmailChange, cancelChangeRoute: w.cancelEmailChange, confirmChangeRoute: w.confirmEmailChange,
		enrollRoute: w.enrollTotp, bindRoute: w.confirmTotp, recoveryMailRoute: w.sendRecoveryMail, recoverRoute: w.startRecovery, readRecoveryRoute: w.readRecovery,
		localeRoute: w.setLocale, readDraftRoute: w.readDraft, saveDraftRoute: w.saveDraft, dropPaperRoute: w.dropPaper,
		submitRoute: w.submit, progressRoute: w.readProgress,
		payeeMailRoute: w.mailPayee, addPayeeRoute: w.addPayee, payeesRoute: w.listPayees, findPayeeRoute: w.findPayee, deletePayeeRoute: w.deletePayee,
		previewRoute: w.previewWithdrawal, submitWithdrawalRoute: w.submitWithdrawal, readWithdrawalRoute: w.readWithdrawal, findWithdrawalRoute: w.findWithdrawal,
	}
}

func (w Wallet) decode(c *app.RequestContext, in proto.Message) error {
	if w.Decode(c.Request.Body(), in) != nil {
		return auth.ErrInvalid
	}
	return nil
}

const walletCookie = "; Path=/; Secure; HttpOnly; SameSite=Strict"

func (w Wallet) enter(c *app.RequestContext, t authn.Ticket) {
	c.Response.Header.Add("Set-Cookie", w.cookie()+"="+t.Cookie()+walletCookie)
}

func (w Wallet) leave(c *app.RequestContext) {
	c.Response.Header.Add("Set-Cookie", w.cookie()+"=; Max-Age=0"+walletCookie)
}

func (w Wallet) know(c *app.RequestContext, p auth.Pass) {
	if p.Device != (ports.Secret{}) {
		c.Response.Header.Add("Set-Cookie", w.cookie()+deviceCookie+"="+p.Device.Reveal()+"; Max-Age="+strconv.Itoa(int(p.Keep.Seconds()))+walletCookie)
	}
}

// The browser of a customer who has signed in before says so in a cookie of its
// own. It outlives the session, opens nothing, and only keeps the guesses of
// others from locking the customer out. The site in front relays both names.
const deviceCookie = "-device"

func (w Wallet) device(c *app.RequestContext) ports.Secret {
	var found []string
	c.VisitAllCookie(func(name, value []byte) {
		if string(name) == w.cookie()+deviceCookie {
			found = append(found, string(value))
		}
	})
	if len(found) != 1 {
		return ports.Secret{}
	}
	return ports.NewSecret(found[0])
}

func (w Wallet) register(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, _ auth.Session) (proto.Message, error) {
	var in wallet.RegisterRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	again, err := w.Accounts.Register(ctx, from, auth.Registration{Email: ports.NewSecret(in.Email), Password: ports.NewSecret(in.Password), Locale: in.Locale})
	return accepted(again, err)
}

func accepted(again time.Time, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return &wallet.MailAccepted{ResendAt: instant(again)}, nil
}

func (w Wallet) signIn(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, _ auth.Session) (proto.Message, error) {
	var in wallet.SignInRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	p, err := w.Accounts.SignIn(ctx, from, auth.SignIn{Email: ports.NewSecret(in.Email), Password: ports.NewSecret(in.Password), Code: ports.NewSecret(in.GetOtp()), Device: w.device(c), Recovery: in.GetRecovery()})
	return w.entered(c, p, err)
}

// entered puts the session of a pass into the browser.
func (w Wallet) entered(c *app.RequestContext, p auth.Pass, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	w.enter(c, p.Ticket)
	w.know(c, p)
	return described(p.Ticket, p.Session), nil
}

func readSession(_ context.Context, _ *app.RequestContext, _ auth.Origin, t authn.Ticket, s auth.Session) (proto.Message, error) {
	return described(t, s), nil
}

func (w Wallet) renew(ctx context.Context, c *app.RequestContext, from auth.Origin, old authn.Ticket, _ auth.Session) (proto.Message, error) {
	if err := w.decode(c, &wallet.Nothing{}); err != nil {
		return nil, err
	}
	t, s, err := w.Accounts.Renew(ctx, from, old)
	if err != nil {
		return nil, err
	}
	w.enter(c, t)
	return described(t, s), nil
}

func (w Wallet) signOut(ctx context.Context, c *app.RequestContext, from auth.Origin, t authn.Ticket, _ auth.Session) (proto.Message, error) {
	if err := w.decode(c, &wallet.Nothing{}); err != nil {
		return nil, err
	}
	if err := w.Accounts.SignOut(ctx, from, t); err != nil {
		return nil, err
	}
	w.leave(c)
	return nil, nil
}

func (w Wallet) sendVerification(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	if err := w.decode(c, &wallet.Nothing{}); err != nil {
		return nil, err
	}
	return accepted(w.Accounts.SendVerification(ctx, from, who))
}

func (w Wallet) verifyEmail(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.TokenRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return nil, w.Accounts.VerifyEmail(ctx, from, who, ports.NewSecret(in.Token))
}

func described(t authn.Ticket, s auth.Session) *wallet.WalletSession {
	out := &wallet.WalletSession{Uid: s.UID, Email: s.Email.Reveal(), EmailVerified: s.Verified, Locale: s.Locale, Csrf: t.CSRF(), ExpiresAt: instant(s.ExpiresAt),
		IdentityRevision: strconv.FormatInt(s.Revision, 10), FundPasswordSet: s.FundPassword, TotpEnabled: s.TwoFactor, KycStatus: s.KYC,
		RegisteredAt: instant(s.RegisteredAt), Scope: s.Scope}
	if !s.CooldownUntil.IsZero() {
		out.CooldownUntil = new(instant(s.CooldownUntil))
	}
	return out
}

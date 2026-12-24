package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// ask records what a use case was asked, and for whom.
func (k *clerk) ask(name string, from auth.Origin, who auth.Session, in any) error {
	k.asked, k.who = in, who.UID
	return k.note(name, from)
}

func (k *clerk) pass(session bool) auth.Pass {
	out := auth.Pass{Device: ports.NewSecret("this browser"), Keep: time.Hour}
	if session {
		out.Ticket, out.Session = k.next, k.session()
	}
	return out
}

func (k *clerk) ForgotPassword(_ context.Context, from auth.Origin, to, device ports.Secret) (time.Time, error) {
	return walletNow, k.ask("forgot", from, auth.Session{}, [2]ports.Secret{to, device})
}
func (k *clerk) ResetPassword(_ context.Context, from auth.Origin, token, next ports.Secret) (auth.Pass, error) {
	return k.pass(false), k.ask("reset", from, auth.Session{}, [2]ports.Secret{token, next})
}
func (k *clerk) ChangePassword(_ context.Context, from auth.Origin, who auth.Session, in auth.PasswordChange) (auth.Pass, error) {
	return k.pass(false), k.ask("password", from, who, in)
}
func (k *clerk) SetFundPassword(_ context.Context, from auth.Origin, who auth.Session, in auth.FundPasswordChange) (auth.Pass, error) {
	return k.pass(true), k.ask("fund", from, who, in)
}
func (k *clerk) change() auth.EmailChange {
	return auth.EmailChange{ID: "C1", Status: k.status, Email: ports.NewSecret("next@example.test"), OldRequired: true, OldConfirmed: true, ExpiresAt: walletNow, ResendAt: walletNow.Add(time.Minute)}
}
func (k *clerk) ChangeEmail(_ context.Context, from auth.Origin, who auth.Session, in auth.EmailRequest) (auth.EmailChange, error) {
	return k.change(), k.ask("change", from, who, in)
}
func (k *clerk) ReadEmailChange(_ context.Context, who auth.Session) (auth.EmailChange, error) {
	return k.change(), k.ask("read change", auth.Origin{}, who, nil)
}
func (k *clerk) CancelEmailChange(_ context.Context, from auth.Origin, who auth.Session) (auth.EmailChange, error) {
	return k.change(), k.ask("cancel change", from, who, nil)
}
func (k *clerk) ConfirmEmailChange(_ context.Context, from auth.Origin, who auth.Session, token ports.Secret) (auth.EmailChange, auth.Pass, error) {
	var p auth.Pass
	if k.status == "COMPLETED" {
		p = k.pass(false)
	}
	return k.change(), p, k.ask("confirm change", from, who, token)
}
func (k *clerk) EnrollTotp(_ context.Context, from auth.Origin, who auth.Session, password, code ports.Secret) (auth.Enrollment, error) {
	return auth.Enrollment{ID: "F1", Secret: ports.NewSecret("SEED"), URI: ports.NewSecret("otpauth://totp/a"), ExpiresAt: walletNow}, k.ask("enroll", from, who, [2]ports.Secret{password, code})
}
func (k *clerk) ConfirmTotp(_ context.Context, from auth.Origin, who auth.Session, id string, code ports.Secret) (auth.Pass, error) {
	return k.pass(true), k.ask("bind", from, who, [2]ports.Secret{ports.NewSecret(id), code})
}
func (k *clerk) SendRecoveryMail(_ context.Context, from auth.Origin, who auth.Session) (time.Time, error) {
	return walletNow, k.ask("recovery mail", from, who, nil)
}
func (k *clerk) recovery() auth.Recovery {
	return auth.Recovery{ID: "R1", Kind: "LOST_TOTP", Status: "PENDING_REVIEW", SubmittedAt: walletNow, DecidedAt: k.cool}
}
func (k *clerk) StartRecovery(_ context.Context, from auth.Origin, who auth.Session, in auth.RecoveryRequest) (auth.Recovery, error) {
	return k.recovery(), k.ask("recover", from, who, in)
}
func (k *clerk) ReadRecovery(_ context.Context, who auth.Session) (auth.Recovery, error) {
	return k.recovery(), k.ask("read recovery", auth.Origin{}, who, nil)
}
func (k *clerk) SetLocale(_ context.Context, t authn.Ticket, who auth.Session, locale string) (auth.Session, error) {
	s := k.session()
	s.Locale = locale
	return s, k.ask("locale "+t.CSRF(), auth.Origin{}, who, locale)
}

var securityBodies = map[string]proto.Message{
	forgotRoute:        &wallet.MailRequest{Email: "person@example.test"},
	resetRoute:         &wallet.ResetPasswordRequest{Token: "the link", NewPassword: "next"},
	passwordRoute:      &wallet.ChangePasswordRequest{CurrentPassword: "current", NewPassword: "next", Otp: new("123456")},
	fundRoute:          &wallet.FundPasswordRequest{LoginPassword: "login", CurrentFundPassword: new("current"), NewFundPassword: "next", Otp: new("123456")},
	changeRoute:        &wallet.ChangeEmailRequest{Password: "login", NewEmail: "next@example.test", Otp: new("123456")},
	readChangeRoute:    nil,
	cancelChangeRoute:  nil, // Nor does the listener let a body pass.
	confirmChangeRoute: &wallet.TokenRequest{Token: "the link"},
	enrollRoute:        &wallet.TotpEnrollRequest{LoginPassword: "login", CurrentOtp: new("123456")},
	bindRoute:          &wallet.TotpConfirmRequest{EnrollmentId: "F1", Otp: "123456"},
	recoveryMailRoute:  &wallet.Nothing{},
	recoverRoute:       &wallet.RecoveryRequest{Kind: "LOST_TOTP", LoginPassword: "login", MailToken: "the link", NewFundPassword: new("next"), AttachmentId: new("A1")},
	readRecoveryRoute:  nil,
	localeRoute:        &wallet.LocaleRequest{Locale: "zh-CN"},
	readDraftRoute:     nil,
	saveDraftRoute:     draftBody,
}

// Each route hands over exactly what was typed. Whatever ends the sessions of a
// customer takes the cookie away or replaces it, and keeps the browser known.
func TestWalletSecurityRoutes(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	k.status = "COMPLETED"
	s := ports.NewSecret
	const attributes = "; Path=/; Secure; HttpOnly; SameSite=Strict"
	left := "__Host-lpmm-wallet=; Max-Age=0" + attributes
	entered := "__Host-lpmm-wallet=" + k.next.Cookie() + attributes
	known := "__Host-lpmm-wallet-device=this browser; Max-Age=3600" + attributes
	session := described(k.next, k.session())
	mailed := &wallet.MailAccepted{ResendAt: "2026-01-02T03:04:05.678Z"}
	change := &wallet.EmailChange{ChangeId: "C1", NewEmail: "next@example.test", OldRequired: true, OldConfirmed: true, Status: "COMPLETED", ExpiresAt: "2026-01-02T03:04:05.678Z", ResendAt: "2026-01-02T03:05:05.678Z"}
	recovery := &wallet.RecoveryStatus{RecoveryId: "R1", Kind: "LOST_TOTP", Status: "PENDING_REVIEW", SubmittedAt: "2026-01-02T03:04:05.678Z"}
	moved := described(k.live, k.session())
	moved.Locale = "zh-CN"
	for route, want := range map[string]struct {
		call    string
		asked   any
		out     proto.Message
		cookies []string
	}{
		forgotRoute:        {"forgot", [2]ports.Secret{s("person@example.test"), s("mine")}, mailed, nil},
		resetRoute:         {"reset", [2]ports.Secret{s("the link"), s("next")}, nil, []string{known}},
		passwordRoute:      {"password", auth.PasswordChange{Current: s("current"), Next: s("next"), Code: s("123456")}, nil, []string{left, known}},
		fundRoute:          {"fund", auth.FundPasswordChange{Login: s("login"), Current: s("current"), Next: s("next"), Code: s("123456")}, session, []string{entered, known}},
		changeRoute:        {"change", auth.EmailRequest{Password: s("login"), Email: s("next@example.test"), Code: s("123456")}, change, nil},
		readChangeRoute:    {"read change", nil, change, nil},
		cancelChangeRoute:  {"cancel change", nil, change, nil},
		confirmChangeRoute: {"confirm change", s("the link"), change, []string{left, known}},
		enrollRoute:        {"enroll", [2]ports.Secret{s("login"), s("123456")}, &wallet.TotpEnrollment{EnrollmentId: "F1", Secret: "SEED", OtpauthUri: "otpauth://totp/a", ExpiresAt: "2026-01-02T03:04:05.678Z"}, nil},
		bindRoute:          {"bind", [2]ports.Secret{s("F1"), s("123456")}, session, []string{entered, known}},
		recoveryMailRoute:  {"recovery mail", nil, mailed, nil},
		recoverRoute:       {"recover", auth.RecoveryRequest{Kind: "LOST_TOTP", Attachment: "A1", Password: s("login"), Token: s("the link"), Fund: s("next")}, recovery, nil},
		readRecoveryRoute:  {"read recovery", nil, recovery, nil},
		localeRoute:        {"locale " + k.live.CSRF(), "zh-CN", moved, nil},
	} {
		k.calls = nil
		got := c.call(route, securityBodies[route], "Cookie", c.cookie()+"="+k.live.Cookie()+"; "+c.cookie()+"-device=mine")
		status := 200
		if want.out == nil {
			status = 204
		} else {
			seen := want.out.ProtoReflect().New().Interface()
			if err := protojson.Unmarshal([]byte(got.body), seen); err != nil || !proto.Equal(seen, want.out) {
				t.Error(route, "wrong answer", err)
			}
		}
		customer := "U1"
		if slices.Contains(openRoutes, route) {
			customer = ""
		}
		if got.status != status || !slices.Equal(k.calls, []string{want.call}) || k.asked != want.asked || k.who != customer || got.cookie != strings.Join(want.cookies, "\n") {
			t.Error(route, got.status, k.calls, k.who, "or a wrong request or cookie")
		}
	}
	// One side alone ends nothing.
	k.status, k.cool = "PENDING", walletNow
	if got := c.call(confirmChangeRoute, securityBodies[confirmChangeRoute]); got.status != 200 || got.cookie != "" {
		t.Error("half a change", got.status)
	}
	if got := c.call(readRecoveryRoute, nil); !strings.Contains(got.body, "decidedAt") {
		t.Error("no decision", got.status)
	}
	// Without a code the request carries none, not an empty one that might match.
	c.call(enrollRoute, &wallet.TotpEnrollRequest{LoginPassword: "login"})
	if k.asked != [2]ports.Secret{s("login"), {}} {
		t.Error("a code out of nowhere")
	}
}

// Whatever goes wrong with a request, neither the log nor the answer says what
// was typed. The requests are printed here in the way that a handler must not.
func TestWalletLogsNothing(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	hlog.SetOutput(&out)
	t.Cleanup(func() { slog.SetDefault(before); hlog.SetOutput(os.Stderr) })
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	bodies := maps.Clone(securityBodies)
	maps.Copy(bodies, map[string]proto.Message{registerRoute: &wallet.RegisterRequest{Email: "person@example.test", Password: "login", Locale: "en-US"}, signInRoute: signInBody,
		verifyRoute: &wallet.TokenRequest{Token: "the link"}, sendRoute: &wallet.Nothing{}, renewRoute: &wallet.Nothing{}, signOutRoute: &wallet.Nothing{}})
	secrets := []string{"person@", "next@", "correct horse", "the link", "login", "current", "123456", "the wealth", "the owner", c.clerk.live.Cookie(), c.clerk.live.CSRF()}
	for route, body := range bodies {
		text := fmt.Sprint(body)
		for name, fail := range map[string]func(){
			"refusal": func() { c.clerk.err = auth.ErrCredentials }, "error": func() { c.clerk.err = errors.New(text + strings.Join(secrets, " ")) },
			"panic": func() { c.clerk.broken = []any{body} }, "panic with an error": func() { c.clerk.broken = errors.New(strings.Join(secrets, " ")) },
		} {
			c.clerk.err, c.clerk.broken = nil, nil
			fail()
			out.Reset()
			got := c.call(route, body)
			for _, secret := range secrets {
				if strings.Contains(out.String()+got.body, secret) {
					t.Error(route, "tells a secret after a", name)
				}
			}
			if strings.HasPrefix(name, "panic") != strings.Contains(out.String(), "HTTP 请求处理异常") || got.status < 400 {
				t.Error(route, "a", name, "went unnoticed", got.status)
			}
		}
	}
}

package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var walletNow = time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)

// clerk plays the use cases. It knows one live session.
type clerk struct {
	live   authn.Ticket
	next   authn.Ticket
	scope  string
	err    error
	calls  []string
	from   auth.Origin
	reg    auth.Registration
	in     auth.SignIn
	secret ports.Secret
	device ports.Secret
	asked  any    // The last request of wallet_security_test.go.
	status string // Of a change of the address.
	who    string
	cool   time.Time
	broken any // Panics with it.
	draft  kyc.Draft
	typed  kyc.Change
	filler kyc.Customer
	sent   kyc.Upload
	unfit  error // Of an upload without its body.
	paper  kyc.Paper
	order  kyc.Request
	far    kyc.Progress
	payee  payees.Payee
	quote  withdrawals.Quote
	paid   withdrawals.Order
	peeked int // How often a session was read without a sign of life.
}

func newClerk() *clerk { return &clerk{live: authn.Issue(), next: authn.Issue(), scope: "FULL"} }

func (k *clerk) note(name string, from auth.Origin) error {
	k.calls, k.from = append(k.calls, name), from
	if k.broken != nil {
		panic(k.broken)
	}
	return k.err
}

func (k *clerk) session() auth.Session {
	return auth.Session{UID: "U1", Locale: "en-US", Scope: k.scope, KYC: "UNSUBMITTED", Email: ports.NewSecret("person@example.test"), Revision: 3,
		Verified: true, RegisteredAt: walletNow, ExpiresAt: walletNow.Add(time.Hour), CooldownUntil: k.cool}
}

func (k *clerk) Register(_ context.Context, from auth.Origin, in auth.Registration) (time.Time, error) {
	k.reg = in
	return walletNow, k.note("register", from)
}

func (k *clerk) SignIn(_ context.Context, from auth.Origin, in auth.SignIn) (auth.Pass, error) {
	k.in = in
	return auth.Pass{Ticket: k.next, Session: k.session(), Device: k.device, Keep: time.Hour}, k.note("sign in", from)
}

func (k *clerk) Read(_ context.Context, t authn.Ticket) (auth.Session, error) {
	if !bytes.Equal(t.Digest(), k.live.Digest()) {
		return auth.Session{}, auth.ErrUnauthenticated
	}
	return k.session(), nil
}

func (k *clerk) Peek(ctx context.Context, t authn.Ticket) (auth.Session, error) {
	k.peeked++
	return k.Read(ctx, t)
}

func (k *clerk) Renew(_ context.Context, from auth.Origin, _ authn.Ticket) (authn.Ticket, auth.Session, error) {
	return k.next, k.session(), k.note("renew", from)
}

func (k *clerk) SignOut(_ context.Context, from auth.Origin, _ authn.Ticket) error {
	return k.note("sign out", from)
}

func (k *clerk) SendVerification(_ context.Context, from auth.Origin, _ auth.Session) (time.Time, error) {
	return walletNow, k.note("send", from)
}

func (k *clerk) VerifyEmail(_ context.Context, from auth.Origin, who auth.Session, token ports.Secret) error {
	k.secret, k.who = token, who.UID
	return k.note("verify", from)
}

type answer struct {
	status       int
	body, cookie string
}

// counter serves one clerk. Every call is made by its live session, unless the
// headers say otherwise.
type counter struct {
	t *testing.T
	Wallet
	clerk *clerk
}

func counterFor(t *testing.T, b Browser, k *clerk) counter {
	t.Helper()
	w := walletFor(b)
	w.Accounts, w.Applications, w.Payees, w.Decode, w.Encode = k, k, k, protojson.Unmarshal, func(m proto.Message) ([]byte, error) { return protojson.Marshal(m) }
	w.Withdrawals = payouts{k}
	w.Problem = func(p Trouble) (int, []byte) {
		code := p.Code
		status := map[string]int{"UNAUTHENTICATED": 401, "FORBIDDEN": 403, "INVALID_REQUEST": 400, "RATE_LIMITED": 429}[code]
		if status == 0 {
			status = 503
		}
		return status, []byte(strings.TrimSpace(code + " " + p.RetryAt + strings.Join(p.Fields, ",") + p.Limit + p.Currency))
	}
	return counter{t, w, k}
}

func (c counter) call(route string, in proto.Message, headers ...string) answer {
	c.t.Helper()
	h := CustomerWallet(inertListener{})
	if err := c.Bind(h); err != nil {
		c.t.Fatal(err)
	}
	method, path, _ := strings.Cut(route, " ")
	body := ""
	if in != nil {
		raw, err := protojson.Marshal(in)
		if err != nil {
			c.t.Fatal(err)
		}
		body = string(raw)
	}
	all := append([]string{"Cookie", c.cookie() + "=" + c.clerk.live.Cookie(), "X-CSRF-Token", c.clerk.live.CSRF()}, headers...)
	got := browserCall(h, c.Browser, method, concrete(path), body, all...)
	var cookies []string
	got.Header().VisitAllCookie(func(_, value []byte) { cookies = append(cookies, string(value)) })
	return answer{got.Code, got.Body.String(), strings.Join(cookies, "\n")}
}

func (c counter) expect(name string, got answer, status int, body string) {
	c.t.Helper()
	if got.status != status || got.body != body {
		c.t.Errorf("%s: %d %q", name, got.status, got.body)
	}
}

var signInBody = &wallet.SignInRequest{Email: "person@example.test", Password: "correct horse battery"}

func TestWalletEntry(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	got := c.call(registerRoute, &wallet.RegisterRequest{Email: "person@example.test", Password: "correct horse battery", Locale: "en-US"}, "Cookie", "-", "X-CSRF-Token", "-")
	if got.status != 200 || strings.ReplaceAll(got.body, " ", "") != "{\"resendAt\":\"2026-01-02T03:04:05.678Z\"}" || got.cookie != "" {
		t.Error("registered", got)
	}
	if k.reg.Email.Reveal() != "person@example.test" || k.reg.Password.Reveal() != "correct horse battery" || k.reg.Locale != "en-US" {
		t.Error("wrong registration")
	}
	// Neither a forwarding header nor a forged client address is believed.
	got = c.call(signInRoute, signInBody, "Cookie", "-", "X-CSRF-Token", "-", "X-Lpmm-Client-IP", "203.0.113.20")
	if got.status != 200 || got.cookie != "__Host-lpmm-wallet="+k.next.Cookie()+"; Path=/; Secure; HttpOnly; SameSite=Strict" || strings.Contains(got.body, k.next.Cookie()) {
		t.Error("signed in", got.status)
	}
	if k.in.Email.Reveal() != "person@example.test" || k.in.Password.Reveal() != "correct horse battery" || k.in.Recovery || k.from.RequestID == "" || strings.HasPrefix(k.from.Address, "203.") || k.from.Address == "" {
		t.Error("wrong sign-in", k.from)
	}
	var seen wallet.WalletSession
	if err := protojson.Unmarshal([]byte(got.body), &seen); err != nil {
		t.Fatal(err)
	}
	want := &wallet.WalletSession{Uid: "U1", Email: "person@example.test", EmailVerified: true, Locale: "en-US", Csrf: k.next.CSRF(), ExpiresAt: "2026-01-02T04:04:05.678Z", IdentityRevision: "3",
		KycStatus: "UNSUBMITTED", RegisteredAt: "2026-01-02T03:04:05.678Z", Scope: "FULL"}
	if !proto.Equal(&seen, want) {
		t.Error("wrong session")
	}
	c.call(signInRoute, &wallet.SignInRequest{Email: "a", Password: "b", Recovery: proto.Bool(true), Otp: new("123456")})
	if !k.in.Recovery || k.in.Code.Reveal() != "123456" {
		t.Error("recovery lost")
	}
	// Opening a link is not enough. It takes the session of its customer.
	if got = c.call(verifyRoute, &wallet.TokenRequest{Token: "the link"}, "Cookie", "-", "X-CSRF-Token", "-"); got.status != 401 || got.body != "UNAUTHENTICATED" {
		t.Error("verified for a stranger", got)
	}
	if got = c.call(verifyRoute, &wallet.TokenRequest{Token: "the link"}); got != (answer{status: 204}) || k.secret.Reveal() != "the link" || k.who != "U1" {
		t.Error("verified", got)
	}
	if !slices.Equal(k.calls, []string{"register", "sign in", "sign in", "verify"}) {
		t.Error(k.calls)
	}
}

// The cookie of a known browser is no session, and it outlives one.
func TestWalletDevice(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	const name = "__Host-lpmm-wallet-device"
	k.device = ports.NewSecret("a new browser")
	session := "__Host-lpmm-wallet=" + k.next.Cookie() + "; Path=/; Secure; HttpOnly; SameSite=Strict"
	if got := c.call(signInRoute, signInBody, "Cookie", "-", "X-CSRF-Token", "-"); got.cookie != session+"\n"+name+"=a new browser; Max-Age=3600; Path=/; Secure; HttpOnly; SameSite=Strict" ||
		strings.Contains(got.body, "a new browser") || k.in.Device != (ports.Secret{}) {
		t.Error("new browser", got.status)
	}
	k.device = ports.Secret{}
	for cookies, want := range map[string]string{name + "=known": "known", name + "=known; " + name + "=other": "", "__Host-lpmm-platform-device=known": "", name + "=": ""} {
		if got := c.call(signInRoute, signInBody, "Cookie", cookies, "X-CSRF-Token", "-"); got.cookie != session || k.in.Device.Reveal() != want {
			t.Error("known browser", cookies, got.status)
		}
	}
	if got := c.call(readRoute, nil, "Cookie", name+"="+k.live.Cookie()); got.status != 401 {
		t.Error("a browser passed for a session", got)
	}
	if got := c.call(signOutRoute, &wallet.Nothing{}); strings.Contains(got.cookie, name) {
		t.Error("signing out forgets the browser")
	}
}

func TestWalletSession(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	k.cool = walletNow.Add(24 * time.Hour)
	// A page that has just been opened learns its token here, and only here.
	got := c.call(readRoute, nil, "X-CSRF-Token", "-")
	var seen wallet.WalletSession
	if err := protojson.Unmarshal([]byte(got.body), &seen); err != nil || got.status != 200 || seen.Csrf != k.live.CSRF() || seen.GetCooldownUntil() != "2026-01-03T03:04:05.678Z" || got.cookie != "" {
		t.Error("read", got.status, err)
	}
	if got = c.call(renewRoute, &wallet.Nothing{}); got.status != 200 || !strings.HasPrefix(got.cookie, "__Host-lpmm-wallet="+k.next.Cookie()+";") || !strings.Contains(got.body, k.next.CSRF()) {
		t.Error("renewed", got.status)
	}
	if got = c.call(sendRoute, &wallet.Nothing{}); got.status != 200 || !strings.Contains(got.body, "2026-01-02T03:04:05.678Z") {
		t.Error("sent", got)
	}
	const cleared = "__Host-lpmm-wallet=; Max-Age=0; Path=/; Secure; HttpOnly; SameSite=Strict"
	if got = c.call(signOutRoute, &wallet.Nothing{}); got != (answer{204, "", cleared}) {
		t.Error("signed out", got)
	}
	// The session may have ended before. Leaving it still succeeds.
	ended := authn.Issue()
	if got = c.call(signOutRoute, &wallet.Nothing{}, "Cookie", "__Host-lpmm-wallet="+ended.Cookie(), "X-CSRF-Token", ended.CSRF()); got.status != 204 {
		t.Error("signed out twice", got)
	}
	for name, headers := range map[string][]string{
		"no cookie": {"Cookie", "-"}, "ended": {"Cookie", "__Host-lpmm-wallet=" + ended.Cookie(), "X-CSRF-Token", ended.CSRF()},
		"two cookies":         {"Cookie", "__Host-lpmm-wallet=" + k.live.Cookie() + "; __Host-lpmm-wallet=" + k.live.Cookie()},
		"institution session": {"Cookie", "__Host-lpmm-platform=" + k.live.Cookie()},
	} {
		c.expect(name, c.call(renewRoute, &wallet.Nothing{}, headers...), 401, "UNAUTHENTICATED")
	}
	for name, token := range map[string]string{"no token": "-", "token of another session": ended.CSRF()} {
		c.expect(name, c.call(renewRoute, &wallet.Nothing{}, "X-CSRF-Token", token), 403, "FORBIDDEN")
	}
	c.expect("wrong token on reading", c.call(readRoute, nil, "X-CSRF-Token", ended.CSRF()), 403, "FORBIDDEN")
	if !slices.Equal(k.calls, []string{"renew", "send", "sign out", "sign out"}) {
		t.Error("a refused request reached its use case", k.calls)
	}
}

// Every route of the contract asks for a session first, except those that serve
// a customer without one. A recovery session reaches the recovery and no more.
func TestWalletScopes(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	ready := c.calls()
	if !slices.Equal(openRoutes, []string{"POST /wallet/v1/registration", "POST /wallet/v1/session/login", "POST /wallet/v1/password/forgot", "POST /wallet/v1/password/reset"}) {
		t.Error("another route needs no session", openRoutes)
	}
	// Other tasks bring these. An upload never comes this far: wallet_papers.go
	// answers it before its body is read.
	var later []string
	for route := range routes.BodyLimits {
		if _, path, _ := strings.Cut(route, " "); slices.ContainsFunc([]string{"kyc", "assets", "deposits", "beneficiaries", "withdrawals", "convert", "transactions"}, func(part string) bool {
			return strings.HasPrefix(path, "/wallet/v1/"+part)
		}) {
			later = append(later, route)
		}
	}
	for route := range routes.BodyLimits {
		if strings.Contains(route, " /webhooks/") {
			continue
		}
		open := slices.Contains(openRoutes, route)
		if got := c.call(route, nil, "Cookie", "-", "X-CSRF-Token", "-"); !open && got.body != "UNAUTHENTICATED" || open && got.status == 401 {
			t.Error("without a session", route, got)
		}
		c.clerk.scope = "FULL"
		upload := slices.Contains(routes.UploadRoutes, route)
		if got := c.call(route, nil); upload && (got.status != 200 || ready[route] != nil) || !upload && ready[route] == nil && (!slices.Contains(later, route) || got.body != "UNAVAILABLE") {
			t.Error("pending", route, got)
		}
		// Only the session itself may be read before a page knows its token.
		if got := c.call(route, nil, "X-CSRF-Token", "-"); !open && (got.body == "FORBIDDEN") == (route == readRoute) {
			t.Error("without a token", route, got)
		}
		c.clerk.scope = "RECOVERY"
		if got := c.call(route, nil); !open && (got.body == "FORBIDDEN") == slices.Contains(routes.RecoveryRoutes, route) {
			t.Error("recovery session", route, got)
		}
	}
	for _, scope := range []string{"", "recovery", "ADMIN"} {
		c.clerk.scope = scope
		c.expect("scope "+scope, c.call(readRoute, nil), 403, "FORBIDDEN")
	}
}

func TestWalletRefusals(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(before)
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	bodies := map[string]proto.Message{registerRoute: &wallet.RegisterRequest{Email: "person@example.test"}, signInRoute: signInBody, verifyRoute: &wallet.TokenRequest{Token: "the link"},
		renewRoute: &wallet.Nothing{}, signOutRoute: &wallet.Nothing{}, sendRoute: &wallet.Nothing{}}
	maps.Copy(bodies, securityBodies)
	maps.Copy(bodies, payeeBody)
	for route, body := range bodies {
		for _, bad := range []struct {
			err    error
			status int
			body   string
		}{
			{auth.Limited(walletNow), 429, "RATE_LIMITED 2026-01-02T03:04:05.678Z"},
			{fmt.Errorf("wrapped: %w", auth.ErrUnavailable), 503, "UNAVAILABLE"},
			{errors.New("person@example.test"), 503, "RESULT_UNKNOWN"},
		} {
			c.clerk.err = bad.err
			got := c.call(route, body)
			if c.expect(route, got, bad.status, bad.body); got.cookie != "" {
				t.Error(route, "refused, but the session changed")
			}
		}
		c.clerk.err, c.clerk.calls = nil, nil
		if body != nil {
			c.expect(route+" text", c.call(route, body, "Content-Type", "text/plain"), 400, "INVALID_REQUEST")
		}
		c.expect(route+" query", c.call(route+"?a=1", body), 400, "INVALID_REQUEST")
		if !slices.Contains([]string{readChangeRoute, cancelChangeRoute, readRecoveryRoute, readDraftRoute, payeesRoute, findPayeeRoute, deletePayeeRoute}, route) {
			c.expect(route+" body", c.call(route, nil), 400, "INVALID_REQUEST")
		}
		c.expect(route+" origin", c.call(route, body, "Origin", "https://platform.localhost:4166"), 403, "FORBIDDEN")
		if len(c.clerk.calls) != 0 {
			t.Error(route, "served an unclear request", c.clerk.calls)
		}
	}
	c.expect("query", c.call(readRoute+"?a=1", nil), 400, "INVALID_REQUEST")
	c.Encode = func(proto.Message) ([]byte, error) { return nil, errors.New("person@example.test") }
	c.expect("encoding", c.call(readRoute, nil), 503, "RESULT_UNKNOWN")
	if logged.Len() != 0 {
		t.Error("a customer request was logged", logged.String())
	}
}

// Behind a proxy its header is the only source, and only once.
func TestWalletClientAddress(t *testing.T) {
	b := browserFor(id.Wallet)
	b.TrustedProxy = "192.0.2.9"
	c := counterFor(t, b, newClerk())
	c.expect("another peer", c.call(signInRoute, signInBody, "X-Lpmm-Client-IP", "203.0.113.20"), 403, "FORBIDDEN")
	if len(c.clerk.calls) != 0 {
		t.Error("served a stranger")
	}
	one := []byte("203.0.113.20")
	if b.clientAddress("192.0.2.9", [][]byte{one}) != "203.0.113.20" || b.clientAddress("192.0.2.9", [][]byte{one, one}) != "" || b.clientAddress("192.0.2.9", nil) != "" {
		t.Error("wrong client address")
	}
}

func TestWalletAccountsBinding(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	for name, change := range map[string]func(*Wallet){"decoder": func(w *Wallet) { w.Decode = nil }, "encoder": func(w *Wallet) { w.Encode = nil },
		"form": func(w *Wallet) { w.Applications = nil }, "payout target": func(w *Wallet) { w.Payees = nil }, "withdrawal": func(w *Wallet) { w.Withdrawals = nil }} {
		w := c.Wallet
		if change(&w); w.Bind(CustomerWallet(inertListener{})) != id.ErrInvalid {
			t.Error("accounts without a", name)
		}
	}
}

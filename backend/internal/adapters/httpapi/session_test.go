package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

func browserFor(site id.Surface) Browser {
	return Browser{Site: site, Origin: "https://" + string(site) + ".localhost:4166", Organization: "issuer", Rules: id.Rules{
		Failures: 4, LoginPerMinute: 10, UserPerSecond: 20, ClientPerSecond: 50, Idle: time.Minute, Absolute: time.Hour}}
}

func browserCall(h *server.Hertz, b Browser, method, path, raw string, headers ...string) *ut.ResponseRecorder {
	payload := &ut.Body{Body: strings.NewReader(raw), Len: len(raw)}
	all := map[string]string{"Host": strings.TrimPrefix(b.Origin, "https://"), "Origin": b.Origin, "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin", "X-Forwarded-For": "203.0.113.19"}
	for i := 0; i < len(headers); i += 2 {
		all[headers[i]] = headers[i+1]
	}
	var hs []ut.Header
	for k, v := range all {
		if v != "-" {
			hs = append(hs, ut.Header{Key: k, Value: v})
		}
	}
	return ut.PerformRequest(h.Engine, method, path, payload, hs...)
}

func TestSessionIsolation(t *testing.T) {
	for _, site := range []id.Surface{id.Platform, id.Operations} {
		b := browserFor(site)
		h, base, other := Platform(inertListener{}), "/v1/session", "/ops/v1/session"
		account := id.Account{ID: "client", Name: "客户"}
		p := id.Profile{Organization: b.Organization, Principal: "alice", Role: id.Customer, Account: "client", Accounts: []id.Account{account}}
		if site == id.Operations {
			h, base, other = Operations(inertListener{}), other, base
			p.Role, p.Account, p.Grants = id.OpsReader, "", []string{"CASH_READ"}
		}
		lease := authn.Issue()
		lease.Session = id.Session{Profile: p, Revision: 3, ExpiresAt: time.UnixMilli(1767777777777)}
		check := func(r id.Request) {
			if !r.Valid() || r.Surface != site || r.Organization != b.Organization || r.Address == "203.0.113.19" {
				t.Errorf("request %+v", r)
			}
		}
		calls := 0
		auth := Sessions{Browser: b, Login: func(_ context.Context, r id.Request, user, pass, otp string) (authn.Ticket, error) {
			calls++
			check(r)
			if user != "alice" || pass != "canary" || otp != "000009" {
				t.Fatal("credentials corrupted")
			}
			return lease, nil
		}, Lookup: func(_ context.Context, r id.Request, rules id.Rules, old authn.Ticket, action id.Action) (authn.Ticket, error) {
			calls++
			check(r)
			if old.Cookie() != lease.Cookie() || b.Rules != rules {
				t.Fatal("ticket invocation")
			}
			if action == id.Renew {
				s := lease.Session
				lease = authn.Issue()
				lease.Session = s
			}
			return lease, nil
		}}
		if err := auth.Bind(h); err != nil {
			t.Fatal(err)
		}
		login := `{"username":"alice","password":"canary","otp":"000009"}`
		if out := browserCall(h, b, "POST", other+"/login", login); out.Code != 404 {
			t.Fatal("crossed hosts", out.Code)
		}
		checkBody := func(out *ut.ResponseRecorder, change bool) {
			t.Helper()
			res := out.Result()
			var s trading.Session
			if out.Code != 200 || protojson.Unmarshal(res.Body(), &s) != nil || s.Csrf != lease.CSRF() || s.AuthorizationVersion != "3" || s.Account != p.Account || len(s.Accounts) != 1 || s.Role != string(p.Role) || s.ExpiresAt != "2026-01-07T09:22:57.777Z" ||
				string(res.Header.Peek("Cache-Control")) != "no-store" || strings.Contains(string(res.Body()), "canary") || strings.Contains(string(res.Body()), lease.Cookie()) {
				t.Fatalf("session %d %s", out.Code, res.Body())
			}
			v := string(res.Header.Peek("Set-Cookie"))
			if !change {
				if v != "" {
					t.Fatal("overwriting rotated cookie")
				}
				return
			}
			c, e := http.ParseSetCookie(v)
			if e != nil || c.Name != b.cookie() || c.Value != lease.Cookie() || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" {
				t.Fatal("cookie flags")
			}
		}
		checkBody(browserCall(h, b, "POST", base+"/login", login), true)
		cookie := b.cookie() + "=" + lease.Cookie()
		checkBody(browserCall(h, b, "GET", base, "", "Origin", "-", "Cookie", cookie), false)
		checkBody(browserCall(h, b, "POST", base+"/renew", "{}", "Cookie", cookie, "X-CSRF-Token", lease.CSRF()), true)
		if cookie == b.cookie()+"="+lease.Cookie() {
			t.Fatal("ticket reused")
		}
		out := browserCall(h, b, "POST", base+"/logout", "{}", "Cookie", b.cookie()+"="+lease.Cookie(), "X-CSRF-Token", lease.CSRF())
		c, err := http.ParseSetCookie(string(out.Result().Header.Peek("Set-Cookie")))
		if err != nil || c.MaxAge != -1 || c.Name != b.cookie() || c.Value != "" || out.Code != 204 || len(out.Result().Body()) != 0 || calls != 4 {
			t.Fatalf("logout %v %v %d %d", err, c, out.Code, calls)
		}
	}
}

func TestBrowserGuard(t *testing.T) {
	b, h := browserFor(id.Platform), Platform(inertListener{})
	lease := authn.Issue()
	calls := 0
	var rejected error
	s := Sessions{Browser: b, Login: func(context.Context, id.Request, string, string, string) (authn.Ticket, error) {
		calls++
		return lease, rejected
	},
		Lookup: func(context.Context, id.Request, id.Rules, authn.Ticket, id.Action) (authn.Ticket, error) {
			calls++
			return lease, rejected
		}}
	for _, origin := range []string{"", "http://host", "https://host/path", "https://a@host", "https://%"} {
		s.Origin = origin
		if s.Bind(h) == nil {
			t.Fatal("unsafe origin")
		}
	}
	s.Origin = b.Origin
	if err := s.Bind(h); err != nil {
		t.Fatal(err)
	}
	cookie := b.cookie() + "=" + lease.Cookie()
	csrf := lease.CSRF()
	for _, tc := range []struct {
		method, path, body string
		status             int
		extra              []string
	}{
		{"GET", "", "", 401, nil},
		{"GET", "", "", 401, []string{"Cookie", "__Host-lpmm-ops=" + lease.Cookie()}},
		{"GET", "", "", 401, []string{"Cookie", cookie + "; " + cookie}},
		{"GET", "", "", 403, []string{"Cookie", cookie, "X-CSRF-Token", authn.Issue().CSRF()}},
		{"GET", "", "", 403, []string{"Cookie", cookie, "Origin", "https://other.localhost"}},
		{"GET", "", "", 403, []string{"Host", "other.localhost"}},
		{"GET", "", "", 403, []string{"Sec-Fetch-Site", "same-site"}},
		{"GET", "", "{}", 400, []string{"Cookie", cookie}},
		{"GET", "?a=1", "", 400, nil},
		{"GET", "", "", 400, []string{"X-Account-ID", "other"}},
		{"POST", "/login", "{}", 403, []string{"Origin", "-"}},
		{"POST", "/login", "{}", 400, []string{"Content-Type", "application/json; charset=shift-jis"}},
		{"POST", "/login", "{}", 400, []string{"Content-Type", "text/plain"}},
		{"POST", "/login", `{"username":"a","user\u006eame":"b"}`, 400, nil},
		{"POST", "/login", `{"Username":"a"}`, 400, nil},
		{"POST", "/login", `{"username":null}`, 400, nil},
		{"POST", "/login", `{"otp":123456}`, 400, nil},
		{"POST", "/login", `null`, 400, nil},
		{"POST", "/renew", "{}", 403, []string{"Cookie", cookie}},
		{"POST", "/logout", "{}", 403, []string{"Cookie", cookie, "X-CSRF-Token", "invalid"}},
		{"POST", "/logout", `{"actor":"other"}`, 400, []string{"Cookie", cookie, "X-CSRF-Token", csrf}},
	} {
		out := browserCall(h, b, tc.method, "/v1/session"+tc.path, tc.body, tc.extra...)
		if out.Code != tc.status || calls != 0 {
			t.Fatalf("%s %s %s: %d calls=%d", tc.method, tc.path, tc.body, out.Code, calls)
		}
	}
	for _, tc := range []struct {
		reason error
		status int
		code   string
	}{
		{nil, 403, "FORBIDDEN"}, {id.ErrLogin, 401, "UNAUTHENTICATED"}, {id.ErrLimited, 429, "RATE_LIMITED"},
		{id.ErrInvalid, 400, "INVALID_REQUEST"}, {errors.New("canary"), 503, "RESULT_UNKNOWN"},
	} {
		rejected = tc.reason
		out := browserCall(h, b, "POST", "/v1/session/login", "{}", "Content-Type", "application/json; charset=UTF-8")
		body := out.Result().Body()
		var p trading.Problem
		if out.Code != tc.status || protojson.Unmarshal(body, &p) != nil || p.Code != tc.code || !id.ValidID(p.RequestId) || strings.Contains(string(body), "canary") || len(out.Result().Header.Peek("Set-Cookie")) != 0 {
			t.Fatal(tc, out.Code, string(body))
		}
	}
}

func TestWireErrors(t *testing.T) {
	if readMessage([]byte(`{"quantity":"1","amount":"2"}`), &trading.QuoteRequest{}) == nil {
		t.Fatal("oneof")
	}
	if readMessage([]byte(`{"quote_id":"x"}`), &trading.LookupQuote{}) == nil {
		t.Fatal("alias")
	}
	h := Platform(inertListener{})
	h.GET("/malformed", func(_ context.Context, c *app.RequestContext) { reply(c, 200, &trading.Problem{Code: "\xff"}) })
	if ut.PerformRequest(h.Engine, "GET", "/malformed", nil).Code != 500 {
		t.Fatal("malformed response")
	}
	c := app.NewContext(0)
	b := browserFor(id.Platform)
	c.Request.Header.Add("Origin", b.Origin)
	c.Request.Header.Add("Origin", b.Origin)
	if exactHeader(c, "Origin", b.Origin, true) {
		t.Fatal("duplicate")
	}
}

func TestTrustedProxyAddress(t *testing.T) {
	b := browserFor(id.Platform)
	values := [][]byte{[]byte("192.0.2.7")}
	if b.clientAddress("10.0.0.2", values) != "10.0.0.2" {
		t.Fatal("direct client chose quota address")
	}
	b.TrustedProxy = "10.0.0.2"
	for _, peer := range []string{"", "10.0.0.1", "10.0.0.3"} {
		if b.clientAddress(peer, values) != "" {
			t.Fatal("wrong peer", peer)
		}
	}
	for _, v := range [][][]byte{nil, {values[0], values[0]}, {[]byte("192.0.2.7, 192.0.2.8")}, {[]byte("fe80::1%lo0")}, {[]byte("::")}, {[]byte("::ffff:0.0.0.0")}, {[]byte("224.1.2.3")}} {
		if b.clientAddress(b.TrustedProxy, v) != "" {
			t.Fatal("ambiguous address accepted")
		}
	}
	for raw, want := range map[string]string{"192.0.2.7": "192.0.2.7", "::ffff:192.0.2.8": "192.0.2.8", "2001:db8:0:0::1": "2001:db8::1"} {
		if b.clientAddress("::ffff:10.0.0.2", [][]byte{[]byte(raw)}) != want {
			t.Fatal("client not attributed", raw)
		}
	}
}

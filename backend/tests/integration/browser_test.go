//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

func TestBrowserSessionTLS(t *testing.T) {
	f := createAuthFixture(t)
	store := postgres.New(f.a)
	// The Go test CA is scoped to this client. No system roots are changed.
	helper := httptest.NewTLSServer(http.NotFoundHandler())
	defer helper.Close()
	client := helper.Client()
	client.Timeout = 5 * time.Second
	client.Transport.(*http.Transport).Proxy = nil
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: helper.TLS.Certificates})
	requireOK(t, err)
	addr := l.Addr().(*net.TCPAddr)
	var logs bytes.Buffer
	hlog.SetOutput(&logs)
	defer hlog.SetOutput(os.Stderr)
	h := httpapi.Platform(l)
	const host = "platform.localhost:5173"
	s := httpapi.Sessions{
		Browser: httpapi.Browser{Site: identity.Platform, Organization: "issuer", Origin: "https://" + host, Rules: f.Rules},
		Login:   f.Login, Lookup: store.Session}
	requireOK(t, s.Bind(h))
	done := make(chan error, 1)
	go func() { done <- h.Run() }()
	stop := func() {
		client.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Error(err)
			_ = l.Close()
		}
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-ctx.Done():
			t.Error("server did not stop")
		}
	}
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()
	canary := "test-only-" + rand.Text()
	call := func(path, body, cookie, csrf string, want int) (string, *trading.Session) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r, e := http.NewRequestWithContext(t.Context(), method, fmt.Sprintf("https://127.0.0.1:%d%s", addr.Port, path), strings.NewReader(body))
		requireOK(t, e)
		r.Host = host
		r.Header.Set("Origin", s.Origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-MBX-APIKEY", canary)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-lpmm-platform", Value: cookie})
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		resp, e := client.Do(r)
		requireOK(t, e)
		defer func() { requireOK(t, resp.Body.Close()) }()
		raw, e := io.ReadAll(resp.Body)
		requireOK(t, e)
		if resp.StatusCode != want || bytes.Contains(raw, []byte(canary)) || bytes.Contains(raw, []byte(f.secret)) || cookie != "" && bytes.Contains(raw, []byte(cookie)) {
			t.Fatalf("unexpected reply to %s, status %d", path, resp.StatusCode)
		}
		msg := trading.Session{}
		if want == 200 {
			requireOK(t, protojson.Unmarshal(raw, &msg))
		}
		cookies := resp.Cookies()
		if len(cookies) == 0 {
			return "", &msg
		}
		if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Name != "__Host-lpmm-platform" {
			t.Fatal("insecure or duplicate cookie")
		}
		return cookies[0].Value, &msg
	}
	const endpoint = "/v1/session"
	call("/ops/v1/session", "", "", "", 404)
	call(endpoint, "", "", "", 401)
	body := fmt.Sprintf(`{"username":"alice","password":%q,"otp":%q}`, f.secret, f.code())
	a, s1 := call(endpoint+"/login", body, "", "", 200)
	if len(a) != 43 || s1.Account != "AC1" || s1.AuthorizationVersion != "1" {
		t.Fatal("initial grant")
	}
	call(endpoint+"/login", body, "", "", 401)
	call(endpoint+"/renew", "{}", a, "", 403)
	b, s2 := call(endpoint+"/renew", "{}", a, s1.Csrf, 200)
	if b == a || len(b) != 43 || s1.Csrf == s2.Csrf {
		t.Fatal("renew")
	}
	call(endpoint, "", a, "", 401)
	call(endpoint+"/logout", "{}", b, s1.Csrf, 403)
	call(endpoint, "", b, "", 200)
	call(endpoint+"/logout", "{}", b, s2.Csrf, 204)
	call(endpoint, "", b, "", 401)
	stopped = true
	stop()
	var audit string
	requireOK(t, f.a.QueryRow(t.Context(), "SELECT json_agg(row_to_json(e))::text FROM access_events e").Scan(&audit))
	for _, marker := range []string{a, b, s1.Csrf, s2.Csrf, f.secret, canary, body} {
		if strings.Contains(audit, marker) || strings.Contains(logs.String(), marker) {
			t.Fatal("browser credential disclosed in logs")
		}
	}
	expect(t, f.a, `NOT EXISTS (SELECT FROM access_sessions)
 AND (SELECT count(*)=1 FROM access_events WHERE action='LOGIN' AND outcome='OK')
 AND (SELECT count(*)=1 FROM access_events WHERE action='RENEW' AND outcome='OK')
 AND (SELECT count(*)=1 FROM access_events WHERE action='LOGOUT' AND outcome='OK')`)
}

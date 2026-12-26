package httpapi

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
	wallet "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

// The statuses are arbitrary here. Bootstrap tests check the shared table.
func walletFor(b Browser) Wallet {
	return Wallet{Browser: b, Problem: func(p Trouble) (int, []byte) {
		code, requestID := p.Code, p.RequestID
		status := map[string]int{"UNAVAILABLE": 503, "RESULT_UNKNOWN": 503, "FORBIDDEN": 403, "INVALID_REQUEST": 400, "ATTACHMENT_TOO_LARGE": 413}[code]
		return status, fmt.Appendf(nil, "{\"code\":%q,\"requestId\":%q}", code, requestID)
	}}
}

func concrete(path string) string {
	path, query, asked := strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, ":") {
			parts[i] = "item-1"
		}
	}
	if asked {
		query = "?" + query
	}
	return strings.Join(parts, "/") + query
}

func problemCode(t *testing.T, body []byte) string {
	t.Helper()
	var p struct{ Code, RequestID string }
	if json.Unmarshal(body, &p) != nil || p.RequestID == "" {
		t.Fatalf("not a problem %q", body)
	}
	return p.Code
}

func TestWalletRoutes(t *testing.T) {
	b := browserFor(id.Wallet)
	h := CustomerWallet(inertListener{})
	if err := walletFor(b).Bind(h); err != nil {
		t.Fatal(err)
	}
	if got := browserCall(h, b, "GET", "/wallet/healthz", ""); got.Code != 200 {
		t.Fatal("health", got.Code)
	}
	customers := 0
	for route, limit := range wallet.BodyLimits {
		method, path, _ := strings.Cut(route, " ")
		path = concrete(path)
		if strings.HasPrefix(path, "/webhooks/") {
			if got := browserCall(h, b, method, path, "{}"); got.Code != 404 {
				t.Error("callback route is reachable", route, got.Code)
			}
			continue
		}
		customers++
		body, over := "", strings.Repeat("a", limit+1)
		if method == "POST" || method == "PUT" {
			body = strings.Repeat("a", limit)
		}
		got := browserCall(h, b, method, path, body)
		want := "UNAVAILABLE"
		if slices.Contains(numbered, route) {
			want = "RESULT_UNKNOWN" // Another process may have accepted its number.
		}
		if got.Code != 503 || problemCode(t, got.Body.Bytes()) != want || got.Header().Get("Cache-Control") != "no-store" {
			t.Error("pending route", route, got.Code)
		}
		got = browserCall(h, b, method, path, over)
		if got.Code != 413 {
			t.Error("oversized body accepted", route, got.Code)
		}
		if upload := slices.Contains(wallet.UploadRoutes, route); upload != (got.Body.Len() > 0) || upload && problemCode(t, got.Body.Bytes()) != "ATTACHMENT_TOO_LARGE" {
			t.Errorf("oversized reply %s %q", route, got.Body.String())
		}
		if method == "GET" || method == "DELETE" {
			if got = browserCall(h, b, method, path, "{}"); got.Code != 400 || problemCode(t, got.Body.Bytes()) != "INVALID_REQUEST" {
				t.Error("body on a query", route, got.Code)
			}
		}
		if method != "GET" {
			got = browserCall(h, b, method, path, body, "Origin", "-")
			if got.Code != 403 || problemCode(t, got.Body.Bytes()) != "FORBIDDEN" {
				t.Error("write without an origin", route, got.Code)
			}
		}
		if got = browserCall(h, b, method, path, body, "Sec-Fetch-Site", "cross-site"); got.Code != 403 {
			t.Error("cross-site request", route, got.Code)
		}
	}
	if customers < 40 || customers != len(h.Routes())-1 {
		t.Fatal("missing customer routes", customers)
	}
	for _, path := range []string{routes.LoginPath, routes.SessionInfoPath, routes.OpsLoginPath, "/healthz", "/ops/healthz", "/wallet/v1", "/wallet/v1/unknown"} {
		if got := browserCall(h, b, "GET", path, ""); got.Code != 404 {
			t.Error("foreign route", path, got.Code)
		}
	}
	for _, other := range []struct {
		site   id.Surface
		status int
	}{{id.Platform, 404}, {id.Operations, 404}} {
		s := Platform(inertListener{})
		if other.site == id.Operations {
			s = Operations(inertListener{})
		}
		for _, path := range []string{"/wallet/healthz", wallet.ReadSessionPath} {
			if got := browserCall(s, browserFor(other.site), "GET", path, ""); got.Code != other.status {
				t.Error("wallet route on", other.site, got.Code)
			}
		}
	}
}

func TestWalletBinding(t *testing.T) {
	b := browserFor(id.Wallet)
	insecure := b
	insecure.Origin = "http://wallet.localhost:4166"
	for _, w := range []Wallet{{}, {Browser: b}, walletFor(insecure), walletFor(browserFor(id.Platform)), walletFor(browserFor(id.Operations))} {
		if w.Bind(CustomerWallet(inertListener{})) != id.ErrInvalid {
			t.Error("accepted binding", w.Site, w.Origin)
		}
	}
	// Neither a foreign listener nor one without its own health check.
	if walletFor(b).Bind(Platform(inertListener{})) != id.ErrInvalid || walletFor(b).Bind(newServer(inertListener{}, 1)) != id.ErrInvalid {
		t.Error("accepted another listener")
	}
	// Wallet customers must never reach the institution login.
	if (Sessions{Browser: b, Login: noLogin, Lookup: noLookup}).Bind(CustomerWallet(inertListener{})) != id.ErrInvalid {
		t.Error("institution session on the wallet")
	}
}

func TestRecoveryScope(t *testing.T) {
	allowed := map[string]bool{
		"POST /wallet/v1/recovery": true, "GET /wallet/v1/recovery": true, "POST /wallet/v1/recovery/mail": true,
		"PUT /wallet/v1/recovery/attachments/:attachmentId": true, "GET /wallet/v1/session": true, "POST /wallet/v1/session/logout": true,
	}
	if len(allowed) != len(wallet.RecoveryRoutes) {
		t.Fatal("recovery contract changed", wallet.RecoveryRoutes)
	}
	for route := range wallet.BodyLimits {
		customer := strings.Contains(route, " /wallet/v1/")
		if ScopeAllows("FULL", route) != customer || ScopeAllows("RECOVERY", route) != allowed[route] || ScopeAllows("", route) || ScopeAllows("recovery", route) {
			t.Error("scope", route)
		}
	}
	for _, route := range []string{"", "GET", "POST /v1/orders", "PATCH /wallet/v1/recovery", "GET /wallet/v1/recovery/"} {
		if ScopeAllows("FULL", route) || ScopeAllows("RECOVERY", route) {
			t.Error("unknown route", route)
		}
	}
}

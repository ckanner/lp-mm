package httpapi

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
)

func noLogin(context.Context, id.Request, string, string, string) (authn.Ticket, error) {
	return authn.Ticket{}, id.ErrLogin
}
func noLookup(context.Context, id.Request, id.Rules, authn.Ticket, id.Action) (authn.Ticket, error) {
	return authn.Ticket{}, id.ErrLogin
}

func TestDeskClosed(t *testing.T) {
	b := browserFor(id.Platform)
	h := Platform(inertListener{})
	CloseDesk(h)
	paths := []string{routes.LoginPath, routes.SessionInfoPath, routes.PlacePath, routes.QuotePricePath, routes.HaltPath, "/v1/stream", "/v1/unknown/deep"}
	// The public example of RFC 6455, encoded here so that no key is stored.
	handshake := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	for _, path := range paths {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
			got := browserCall(h, b, method, path, "")
			if got.Code != 503 || problemCode(t, got.Body.Bytes()) != "DESK_DISABLED" || got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Request-ID") == "" {
				t.Error("desk reachable", method, path, got.Code)
			}
		}
		// A WebSocket handshake receives the same refusal, never 101.
		got := browserCall(h, b, "GET", path, "", "Connection", "Upgrade", "Upgrade", "websocket",
			"Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", handshake)
		if got.Code != 503 || got.Header().Get("Upgrade") != "" {
			t.Error("upgraded", path, got.Code)
		}
	}
	if got := browserCall(h, b, "GET", "/healthz", ""); got.Code != 200 {
		t.Error("liveness", got.Code)
	}
	for _, path := range []string{"/v1", "/ops/v1/session", "/wallet/v1/session"} {
		if got := browserCall(h, b, "GET", path, ""); got.Code != 404 {
			t.Error("unrelated path", path, got.Code)
		}
	}
}

package httpapi

import (
	"context"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

const walletPrefix = "/wallet/v1/"

// CustomerWallet is the listener of the customer wallet. Hertz reads at most
// the largest declared body. Every route then applies its own lower limit.
func CustomerWallet(ln net.Listener) *server.Hertz {
	h := newServer(ln, slices.Max(slices.Collect(maps.Values(routes.BodyLimits))))
	h.GET("/wallet/healthz", health)
	return h
}

// Wallet registers the customer routes of the wallet contract. Webhooks have
// their own prefix and stay unregistered until a signature check exists.
type Wallet struct {
	Browser
	// Problem encodes a code of the shared table with its HTTP status. The
	// codec belongs to the wire adapter, which this package may not import.
	Problem func(code, requestID string) (int, []byte)
}

func (w Wallet) Bind(h *server.Hertz) error {
	if !w.valid() || w.Site != id.Wallet || w.Problem == nil {
		return id.ErrInvalid
	}
	found := false
	for _, registered := range h.Routes() {
		if !strings.HasPrefix(registered.Path, "/wallet/") {
			return id.ErrInvalid
		}
		found = found || registered.Path == "/wallet/healthz"
	}
	if !found {
		return id.ErrInvalid
	}
	for _, route := range slices.Sorted(maps.Keys(routes.BodyLimits)) {
		if method, path, _ := strings.Cut(route, " "); strings.HasPrefix(path, walletPrefix) {
			h.Handle(method, path, w.pending(route))
		}
	}
	return nil
}

// No wallet use case exists yet. Refuse without touching storage: UNAVAILABLE
// promises the caller that the request was certainly not accepted.
func (w Wallet) pending(route string) app.HandlerFunc {
	limit, upload := routes.BodyLimits[route], slices.Contains(routes.UploadRoutes, route)
	return func(_ context.Context, c *app.RequestContext) {
		r, err := w.admit(c)
		size := len(c.Request.Body())
		switch {
		case err != nil:
			w.refuse(c, r, "FORBIDDEN")
		case size > limit && upload:
			w.refuse(c, r, "ATTACHMENT_TOO_LARGE")
		case size > limit:
			// The shared table reserves its only 413 code for attachments.
			c.AbortWithStatus(consts.StatusRequestEntityTooLarge)
		case size > 0 && (c.IsGet() || string(c.Method()) == consts.MethodDelete):
			w.refuse(c, r, "INVALID_REQUEST")
		default:
			w.refuse(c, r, "UNAVAILABLE")
		}
	}
}

func (w Wallet) refuse(c *app.RequestContext, r id.Request, code string) {
	status, body := w.Problem(code, r.RequestID)
	c.Data(status, "application/json", body)
}

// ScopeAllows decides whether a wallet session may use a route, written as in
// the contract ("POST /wallet/v1/recovery"). A RECOVERY session reaches only
// the declared recovery routes. An unknown scope or route is refused.
func ScopeAllows(scope, route string) bool {
	_, path, _ := strings.Cut(route, " ")
	if _, known := routes.BodyLimits[route]; !known || !strings.HasPrefix(path, walletPrefix) {
		return false
	}
	return scope == "FULL" || scope == "RECOVERY" && slices.Contains(routes.RecoveryRoutes, route)
}

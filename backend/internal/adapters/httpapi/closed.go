package httpapi

import (
	"context"
	"crypto/rand"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

// CloseDesk replaces the complete institution API while the OTC desk is
// switched off. No store or identity service is attached, so no request can
// log in, read, trade or upgrade to a WebSocket, whoever sent it.
func CloseDesk(h *server.Hertz) { h.Any("/v1/*path", deskClosed) }

// The code is deliberately absent from the trading client's list of final
// rejections. A page left open keeps its original order number for lookup.
func deskClosed(_ context.Context, c *app.RequestContext) {
	r := rand.Text()
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Request-ID", r)
	reply(c, 503, &trading.Problem{Code: "DESK_DISABLED", RequestId: r})
}

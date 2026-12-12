// Package httpapi keeps the public and internal route tables separate.
package httpapi

import (
	"context"
	"log/slog"
	"net"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/middlewares/server/recovery"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/network/standard"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

func Platform(ln net.Listener) *server.Hertz {
	h := newServer(ln, 64<<10)
	h.GET("/healthz", health)
	return h
}

func Operations(ln net.Listener) *server.Hertz {
	h := newServer(ln, 256<<10)
	h.GET("/ops/healthz", health)
	return h
}

func newServer(ln net.Listener, bodyLimit int) *server.Hertz {
	// The startup barrier wraps the listener. Hertz's standard transport
	// supports wrapped listeners without requiring a raw file descriptor.
	h := server.New(
		server.WithListener(ln), server.WithTransport(standard.NewTransporter),
		server.WithMaxRequestBodySize(bodyLimit), server.WithMaxHeaderBytes(16<<10),
		server.WithReadTimeout(5*time.Second), server.WithWriteTimeout(5*time.Second),
		server.WithIdleTimeout(5*time.Second), server.WithExitWaitTime(12*time.Second),
		server.WithRedirectTrailingSlash(false), server.WithHandleMethodNotAllowed(true),
		server.WithDisablePreParseMultipartForm(true), server.WithDisablePrintRoute(true),
	)
	h.Use(recovery.Recovery(recovery.WithRecoveryHandler(recoverRequest)))
	return h
}

// Liveness only. A healthy listener does not authorize trading or indicate
// that a database, quote source or external venue is available.
func health(_ context.Context, c *app.RequestContext) {
	c.Header("Cache-Control", "no-store")
	c.Data(consts.StatusOK, "application/json", []byte("{\"status\":\"ok\"}"))
}

func recoverRequest(ctx context.Context, c *app.RequestContext, _ any, _ []byte) {
	// A panic may contain a credential, a raw payload, or a partial reply.
	slog.ErrorContext(ctx, "HTTP 请求处理异常")
	c.Response.Reset()
	c.AbortWithStatus(consts.StatusInternalServerError)
}

// Package httpapi keeps the public and internal route tables separate.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/middlewares/server/recovery"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/config"
	"github.com/cloudwego/hertz/pkg/network"
	"github.com/cloudwego/hertz/pkg/network/standard"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

// total ends a request before the site in front and the page give up on it, which both do
// after 10 seconds. A database that has fallen silent must not hold it, or its connection,
// any longer. One second is left for what the storage still notes about it.
const total = 8 * time.Second

// parting is how long a connection outlives an answer to an unread body.
const parting = 500 * time.Millisecond

func Platform(ln net.Listener) *server.Hertz {
	h := newServer(ln, 64<<10)
	h.Use(timed)
	h.GET("/healthz", health)
	return h
}

func Operations(ln net.Listener) *server.Hertz {
	h := newServer(ln, 256<<10)
	h.Use(timed)
	h.GET("/ops/healthz", health)
	return h
}

func newServer(ln net.Listener, bodyLimit int, extra ...config.Option) *server.Hertz {
	// The startup barrier wraps the listener. Hertz's standard transport
	// supports wrapped listeners without requiring a raw file descriptor.
	h := server.New(append([]config.Option{
		server.WithListener(ln), server.WithTransport(standard.NewTransporter),
		server.WithMaxRequestBodySize(bodyLimit), server.WithMaxHeaderBytes(16 << 10),
		server.WithReadTimeout(5 * time.Second), server.WithWriteTimeout(5 * time.Second),
		server.WithIdleTimeout(5 * time.Second), server.WithExitWaitTime(12 * time.Second),
		server.WithRedirectTrailingSlash(false), server.WithHandleMethodNotAllowed(true),
		server.WithDisablePreParseMultipartForm(true), server.WithDisablePrintRoute(true),
	}, extra...)...)
	// The recovery below replaces the answer, so this must run after it.
	h.Use(abandonBody, recovery.Recovery(recovery.WithRecoveryHandler(recoverRequest)))
	return h
}

func timed(ctx context.Context, c *app.RequestContext) {
	ctx, cancel := context.WithTimeout(ctx, total)
	defer cancel()
	c.Next(ctx)
}

// within runs a use case. A request that has run out of time is never refused: what the
// use case could not read may look like a rule to it, and an earlier request may have
// been accepted under the same number.
//
// A halt has no such end. It goes on after everybody has given up on its answer, and it
// starts over when a connection could not be had in time, so that it takes effect as soon
// as the database hears of it. The same number halts once, however often it arrives.
func within[T any](ctx context.Context, halt bool, run func(context.Context) (T, error)) (T, error) {
	if halt {
		ctx = context.WithoutCancel(ctx)
	}
	for {
		out, err := run(ctx)
		if err != nil && ctx.Err() != nil {
			return out, ctx.Err()
		}
		if !halt || !errors.Is(err, context.DeadlineExceeded) {
			return out, err
		}
	}
}

// abandonBody answers without a body that nobody read. Hertz would otherwise
// receive all of it to reuse the connection. The dropped stream leaves its
// bytes on the wire, where they must never be taken for another request. Only
// a server with streamed bodies has one to drop. The end of a connection also
// ends the writing at the other side, and a proxy that fails to write forgets to
// read. So the answer gets a moment before the end, like in net/http.
func abandonBody(ctx context.Context, c *app.RequestContext) {
	c.Next(ctx)
	if c.Request.IsBodyStream() {
		c.Request.ResetBody()
		c.SetConnectionClose()
		c.Hijack(func(network.Conn) { time.Sleep(parting) })
	}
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

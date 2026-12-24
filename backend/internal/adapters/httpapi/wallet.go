package httpapi

import (
	"context"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"google.golang.org/protobuf/proto"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

const (
	walletPrefix = "/wallet/v1/"
	// Hertz sets no deadline before the second request of a connection. This
	// one covers the handshake, the headers and a JSON body together.
	walletRead = 5 * time.Second
	// An admitted attachment starts its own deadline. The site in front stops
	// waiting for an answer after 10 seconds, so more could never be used.
	uploadRead = 10 * time.Second
	// Attachments are the only large bodies, and they arrive before anybody has
	// signed in. The memory of the deployment is measured with this many.
	uploadSlots = 4
	// No admitted attachment keeps its slot longer than uploadRead.
	uploadRetry = "10"
)

// CustomerWallet is the listener of the customer wallet. Hertz hands over a
// request after at most 8 KiB of its body, so that the route, the Host and the
// Origin are judged before the rest is read. Each route applies its own limit.
func CustomerWallet(ln net.Listener) *server.Hertz {
	h := newServer(ln, slices.Max(slices.Collect(maps.Values(routes.BodyLimits))),
		server.WithStreamBody(true), server.WithOnAccept(func(conn net.Conn) context.Context {
			_ = conn.SetReadDeadline(time.Now().Add(walletRead))
			return context.Background()
		}))
	h.GET("/wallet/healthz", health)
	return h
}

// Wallet registers the customer routes of the wallet contract. Webhooks have
// their own prefix and stay unregistered until a signature check exists.
type Wallet struct {
	Browser
	// Problem encodes a code of the shared table with its HTTP status. The
	// codec belongs to the wire adapter, which this package may not import.
	Problem func(code, requestID, retryAt string, fields []string) (int, []byte)
	// Accounts is missing in a process without the keys of the customers. Then
	// no route has a use case, and the rest is not needed.
	Accounts     Accounts
	Applications Applications
	Decode       func([]byte, proto.Message) error
	Encode       func(proto.Message) ([]byte, error)
}

func (w Wallet) Bind(h *server.Hertz) error {
	if !w.valid() || w.Site != id.Wallet || w.Problem == nil || w.Accounts != nil && (w.Applications == nil || w.Decode == nil || w.Encode == nil) {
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
	slots := make(chan struct{}, uploadSlots)
	for _, route := range slices.Sorted(maps.Keys(routes.BodyLimits)) {
		if method, path, _ := strings.Cut(route, " "); strings.HasPrefix(path, walletPrefix) {
			h.Handle(method, path, w.pending(route, slots))
		}
	}
	return nil
}

// pending judges a request by its origin and size before anything looks into it.
//
// All attachment routes share the slots. A request holds one from before its
// body is read until its handler ends, however it ends. Without a free slot it
// is refused unread, which also closes the connection. Other routes never wait.
func (w Wallet) pending(route string, slots chan struct{}) app.HandlerFunc {
	limit, upload := routes.BodyLimits[route], slices.Contains(routes.UploadRoutes, route)
	return func(ctx context.Context, c *app.RequestContext) {
		r, err := w.admit(c)
		if err != nil {
			w.refuse(c, r, "FORBIDDEN")
			return
		}
		size := c.Request.Header.ContentLength()
		if size <= limit {
			if upload {
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				default:
					c.Header("Retry-After", uploadRetry)
					w.refuse(c, r, "UNAVAILABLE")
					return
				}
			}
			if size, err = receive(c, limit, upload); err != nil {
				c.AbortWithStatus(consts.StatusRequestTimeout)
				return
			}
		}
		switch {
		case size > limit && upload:
			w.refuse(c, r, "ATTACHMENT_TOO_LARGE")
		case size > limit:
			// The shared table reserves its only 413 code for attachments.
			c.AbortWithStatus(consts.StatusRequestEntityTooLarge)
		case size > 0 && (c.IsGet() || string(c.Method()) == consts.MethodDelete):
			w.refuse(c, r, "INVALID_REQUEST")
		default:
			w.serve(ctx, c, r, route)
		}
	}
}

// receive reads the body of an admitted request. An announced body ends at its
// length: Hertz would also hand over what follows it, which belongs to the next
// request. Its length is also its only allocation, never beyond the limit. A
// chunked body announces nothing, so stop one byte beyond the limit. A body within the limit replaces the stream and keeps the connection usable.
func receive(c *app.RequestContext, limit int, upload bool) (int, error) {
	if conn := c.GetConn(); upload && conn != nil {
		_ = conn.SetReadTimeout(uploadRead)
	}
	var body []byte
	var err error
	most := limit + 1
	if size := c.Request.Header.ContentLength(); size >= 0 {
		body = make([]byte, min(most, size))
		_, err = io.ReadFull(c.RequestBodyStream(), body)
	} else {
		body, err = io.ReadAll(io.LimitReader(c.RequestBodyStream(), int64(most)))
	}
	if err == nil && len(body) <= limit {
		c.Request.SetBodyRaw(body)
	}
	return len(body), err
}

func (w Wallet) refuse(c *app.RequestContext, r id.Request, code string) {
	w.explain(c, r, code, time.Time{}, nil)
}

func (w Wallet) explain(c *app.RequestContext, r id.Request, code string, retry time.Time, fields []string) {
	status, body := w.Problem(code, r.RequestID, instant(retry), fields)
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

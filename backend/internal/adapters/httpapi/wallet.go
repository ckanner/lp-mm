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
	Problem func(Trouble) (int, []byte)
	// Accounts is missing in a process without the keys of the customers. Then
	// no route has a use case, and the rest is not needed.
	Accounts     Accounts
	Applications Applications
	Payees       Payees
	Withdrawals  Withdrawals
	Decode       func([]byte, proto.Message) error
	Encode       func(proto.Message) ([]byte, error)
}

func (w Wallet) Bind(h *server.Hertz) error {
	if !w.valid() || w.Site != id.Wallet || w.Problem == nil || w.Accounts != nil && (w.Applications == nil || w.Payees == nil || w.Withdrawals == nil || w.Decode == nil || w.Encode == nil) {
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
	taken := &slots{by: map[string]int{}}
	for _, route := range slices.Sorted(maps.Keys(routes.BodyLimits)) {
		if method, path, _ := strings.Cut(route, " "); strings.HasPrefix(path, walletPrefix) {
			h.Handle(method, path, w.pending(route, taken))
		}
	}
	return nil
}

// pending judges a request by its origin and size before anything looks into it.
// All attachment routes share the slots.
func (w Wallet) pending(route string, taken *slots) app.HandlerFunc {
	limit, upload := routes.BodyLimits[route], slices.Contains(routes.UploadRoutes, route)
	return func(ctx context.Context, c *app.RequestContext) {
		r, err := w.admit(c)
		if err != nil {
			w.refuse(c, r, "FORBIDDEN")
			return
		}
		size := c.Request.Header.ContentLength()
		if upload && size <= limit {
			out, err := w.upload(ctx, c, r, route, limit, taken)
			w.reply(c, r, out, err)
			return
		}
		ctx, cancel := context.WithTimeout(ctx, total)
		defer cancel()
		if size <= limit {
			if size, err = receive(c, limit, 0); err != nil {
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
// request. Its length is also its only allocation, never beyond the limit but for
// the room that its reader asks for. A
// chunked body announces nothing, so stop one byte beyond the limit. A body within
// the limit replaces the stream and keeps the connection usable.
func receive(c *app.RequestContext, limit, spare int) (int, error) {
	var body []byte
	var err error
	most := limit + 1
	if size := c.Request.Header.ContentLength(); size >= 0 {
		size = min(most, size)
		body = make([]byte, size, size+spare)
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
	w.explain(c, r, Trouble{Code: code})
}

// Trouble is why a request was refused, with what helps the customer to ask better.
type Trouble struct {
	Code, RequestID, RetryAt string
	Fields                   []string
	Limit, Currency          string // The bound that an amount broke, both or neither.
}

func (w Wallet) explain(c *app.RequestContext, r id.Request, t Trouble) {
	t.RequestID = r.RequestID
	status, body := w.Problem(t)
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

package httpapi

import (
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"mime"
	"net"
	"net/netip"
	"net/url"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

// Scope and public origin are provisioned separately on each listener. A
// browser may never choose the legal entity or supply a trusted client IP.
type Browser struct {
	Site                 id.Surface
	Origin, Organization string
	TrustedProxy         string
	Rules                id.Rules
}

func (b Browser) valid() bool {
	u, e := url.Parse(b.Origin)
	return e == nil && u.Scheme == "https" && u.Hostname() != "" && b.Origin == "https://"+u.Host &&
		b.Site.Valid() && id.ValidID(b.Organization) && b.Rules.Valid()
}

func (b Browser) cookie() string { return "__Host-lpmm-" + string(b.Site) }

func exactHeader(c *app.RequestContext, key, expected string, optional bool) bool {
	h := c.Request.Header.PeekAll(key)
	return len(h) == 0 && optional || len(h) == 1 && string(h[0]) == expected
}

// Direct mode never accepts a browser-supplied forwarding address. In
// proxy mode require one configured TCP peer and a single socket address
// inserted by that peer. Login quotas and audit share this canonical IP.
func (b Browser) clientAddress(peer string, values [][]byte) string {
	if b.TrustedProxy == "" {
		return peer
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil || addr.Unmap().String() != b.TrustedProxy || len(values) != 1 {
		return ""
	}
	client, err := netip.ParseAddr(string(values[0]))
	if err != nil || client.Zone() != "" || client.Unmap().IsUnspecified() || client.Unmap().IsMulticast() {
		return ""
	}
	return client.Unmap().String()
}

// admit checks where a request comes from. Its body is judged separately.
func (b Browser) admit(c *app.RequestContext) (id.Request, error) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	r := id.Request{Surface: b.Site, Organization: b.Organization, Address: b.clientAddress(host, c.Request.Header.PeekAll("X-Lpmm-Client-IP")), RequestID: rand.Text()}
	c.Header("X-Request-ID", r.RequestID)
	if !r.Valid() || "https://"+string(c.Request.Header.Host()) != b.Origin ||
		!exactHeader(c, "Origin", b.Origin, c.IsGet()) || !exactHeader(c, "Sec-Fetch-Site", "same-origin", true) {
		return r, id.ErrDenied
	}
	return r, nil
}

func (b Browser) begin(c *app.RequestContext) (id.Request, error) {
	r, err := b.admit(c)
	if err != nil {
		return r, err
	}
	if c.IsPost() {
		if !sentJSON(c) {
			return r, id.ErrInvalid
		}
	} else if len(c.Request.Body()) > 0 {
		return r, id.ErrInvalid
	}
	return r, nil
}

func sentJSON(c *app.RequestContext) bool {
	mt, params, err := mime.ParseMediaType(string(c.Request.Header.ContentType()))
	return err == nil && mt == "application/json" && (len(params) == 0 || len(params) == 1 && strings.EqualFold(params["charset"], "utf-8"))
}

// A different tab may replace the shared Cookie. Bind every protected read
// and write to the session held by this page. Only the session bootstrap
// itself can discover the token, and it must not ignore a mismatched proof.
func (b Browser) ticket(c *app.RequestContext, bootstrap bool) (authn.Ticket, error) {
	token, count := "", 0
	c.VisitAllCookie(func(name, value []byte) {
		if string(name) == b.cookie() {
			token = string(value)
			count++
		}
	})
	t, err := authn.Parse(token)
	if count != 1 || err != nil {
		return authn.Ticket{}, id.ErrLogin
	}
	h := c.Request.Header.PeekAll("X-CSRF-Token")
	if bootstrap && c.IsGet() && len(h) == 0 {
		return t, nil
	}
	if len(h) != 1 || !t.Matches(string(h[0])) {
		return authn.Ticket{}, id.ErrDenied
	}
	return t, nil
}

// Reject duplicate keys, nulls and protobuf field-name aliases before decoding.
// json/v2 checks escaped duplicate names and UTF-8 on the original input.
func readMessage(body []byte, m proto.Message) error {
	var fields map[string]jsontext.Value
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return id.ErrInvalid
	}
	desc := m.ProtoReflect().Descriptor().Fields()
	for k, v := range fields {
		f := desc.ByJSONName(k)
		if f == nil || v.Kind() == 'n' || f.Kind() == protoreflect.StringKind && v.Kind() != '"' {
			return id.ErrInvalid
		}
	}
	if protojson.Unmarshal(body, m) != nil {
		return id.ErrInvalid
	}
	return nil
}

func reply(c *app.RequestContext, status int, message proto.Message) {
	data, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(message)
	if err != nil {
		panic("invalid response")
	}
	c.Data(status, "application/json", data)
}

func failure(c *app.RequestContext, r id.Request, err error) {
	code, status := "RESULT_UNKNOWN", 503
	switch {
	case errors.Is(err, id.ErrInvalid):
		code, status = "INVALID_REQUEST", 400
	case errors.Is(err, id.ErrDenied):
		code, status = "FORBIDDEN", 403
	case errors.Is(err, id.ErrLogin):
		code, status = "UNAUTHENTICATED", 401
	case errors.Is(err, id.ErrLimited):
		code, status = "RATE_LIMITED", 429
	}
	reply(c, status, &trading.Problem{Code: code, RequestId: r.RequestID})
}

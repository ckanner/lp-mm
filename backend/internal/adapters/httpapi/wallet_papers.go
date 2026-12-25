package httpapi

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

const (
	// The site in front stops waiting for the answer to an attachment after 30
	// seconds. What the body leaves of them is for the document store.
	uploadTotal = 28 * time.Second
	// An admitted attachment starts its own deadline.
	uploadRead = 20 * time.Second
	// Attachments are the only large bodies. The memory of the deployment is
	// measured with this many.
	uploadSlots = 4
	// One source, however many customers it has, leaves room for the others.
	sourceSlots = 2
	uploadRetry = "10"

	uploadPaperRoute = routes.UploadAttachmentMethod + " " + routes.UploadAttachmentPath
	uploadProofRoute = routes.UploadRecoveryAttachmentMethod + " " + routes.UploadRecoveryAttachmentPath
	dropPaperRoute   = routes.DeleteAttachmentMethod + " " + routes.DeleteAttachmentPath
)

var errStalled = errors.New("the body did not arrive in time")

// slots counts the attachments in progress, in all and by who sends them.
type slots struct {
	mu  sync.Mutex
	all int
	by  map[string]int
}

func (s *slots) take(from, customer string) (give func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from, customer = "source "+from, "customer "+customer
	if s.all == uploadSlots || s.by[from] == sourceSlots || s.by[customer] == 1 {
		return nil, false
	}
	s.count(1, from, customer)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.count(-1, from, customer)
	}, true
}

func (s *slots) count(n int, who ...string) {
	s.all += n
	for _, name := range who {
		if s.by[name] += n; s.by[name] == 0 {
			delete(s.by, name)
		}
	}
}

// source is one address, or the network of an IPv6 customer, who owns 2^64 of
// them.
func source(address string) string {
	if a, err := netip.ParseAddr(address); err == nil && a.Unmap().Is6() {
		network, _ := a.WithZone("").Prefix(64) // It has more bits than that.
		return network.String()
	}
	return address
}

// upload decides everything that the headers tell before it reads the body. A
// request that is refused unread also loses its connection. An admitted one
// holds its slot from before its body until its end, however it ends.
func (w Wallet) upload(ctx context.Context, c *app.RequestContext, r id.Request, route string, limit int, taken *slots) (proto.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, uploadTotal)
	defer cancel()
	_, session, err := w.signedIn(ctx, c, route)
	if err != nil {
		return nil, err
	}
	who, in := applicant(session), kyc.Upload{ID: c.Param("attachmentId"), MediaType: string(c.Request.Header.ContentType()), Proof: route == uploadProofRoute}
	if in.Document, err = purpose(string(c.URI().QueryString()), routes.Queries[route]); err != nil {
		return nil, err
	}
	if err = w.Applications.Expects(who, in); err != nil {
		return nil, err
	}
	give, ok := taken.take(source(r.Address), who.UID)
	if !ok {
		c.Header("Retry-After", uploadRetry)
		return nil, auth.ErrUnavailable
	}
	defer give()
	if conn := c.GetConn(); conn != nil {
		_ = conn.SetReadTimeout(uploadRead)
	}
	switch size, err := receive(c, limit, kyc.Spare); {
	case err != nil:
		return nil, errStalled
	case size > limit:
		return nil, auth.Refusal{Code: "ATTACHMENT_TOO_LARGE"}
	}
	in.Body = c.Request.Body()
	p, err := w.Applications.Upload(ctx, who, in)
	if err != nil {
		return nil, err
	}
	return attachment(p), nil
}

// purpose reads what the document is for. The body is the file alone, so the
// address has to say it.
func purpose(query string, names []string) (d kyc.Document, _ error) {
	all, err := url.ParseQuery(query)
	for name, values := range all {
		switch {
		case !slices.Contains(names, name) || len(values) != 1 || values[0] == "":
			return d, auth.ErrInvalid
		case name == "slot":
			d.Slot = values[0]
		case name == "ownerId":
			d.Owner = values[0]
		default:
			// In the contract, but nothing here reads it.
			return d, auth.ErrInvalid
		}
	}
	if err != nil {
		return d, auth.ErrInvalid
	}
	return d, nil
}

func (w Wallet) dropPaper(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	return nil, w.Applications.DropPaper(ctx, applicant(who), c.Param("attachmentId"))
}

package cex

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// WindowStore must join the committed hedge and the whole window on
// the same primary. A second independent boolean check is insufficient.
type WindowStore interface {
	spot.Windows
	ConfirmVenueWrite(context.Context, spot.WindowScope, int64, hedge.WriteApproval) error
}

// Window binds a loopback client or rehearsal to one canonical alias,
// regardless of symbol or the wire format of their synthetic account keys.
// These constructors never silently downgrade to an isolated quota.
type Window struct {
	Store WindowStore
	Scope spot.WindowScope
}

func (w Window) Client(origin string, rules spot.Rules, now func() time.Time) (*Client, error) {
	if w.Store == nil || !w.Scope.Valid() {
		return nil, venue.ErrInvalid
	}
	c, err := NewLoopback(origin, w.Scope.Batch, w.Scope.Account, rules, now)
	if err != nil {
		return nil, err
	}
	c.account = w.Scope.ManagedAccount()
	c.window = &w
	return c, nil
}

func (w Window) Rehearsal(origin string, rules spot.Rules, now func() time.Time, owner TrialOwner) (*Rehearsal, error) {
	if w.Store == nil || !w.Scope.Valid() || owner.UID != w.Scope.UID || owner.Entity != w.Scope.Entity {
		return nil, venue.ErrInvalid
	}
	p, err := NewRehearsal(origin, w.Scope.Batch, w.Scope.Account, rules, now, owner)
	if err != nil {
		return nil, err
	}
	p.client.window = &w
	return p, nil
}

// A claim covers one REST operation or one complete five-call rehearsal.
// The transaction is committed before I/O. There is never a refund on error.
type windowCall struct {
	client   *Client
	ticket   int64
	retryMS  int64
	approval *hedge.WriteApproval
}

func (c *Client) claim(ctx context.Context, use spot.WindowUse) (*windowCall, error) {
	if c.retired.Load() || ctx.Err() != nil {
		return nil, venue.ErrUnavailable
	}
	r := &windowCall{client: c}
	if w := c.window; w != nil {
		ticket, err := w.Store.ClaimVenueWindow(ctx, w.Scope, use)
		if err != nil || ticket <= 0 {
			return nil, venue.ErrUnavailable
		}
		r.ticket = ticket
	}
	return r, nil
}

func (c *Client) active(ctx context.Context, ticket int64) bool {
	w := c.window
	return !c.retired.Load() && (w == nil || w.Store.CheckVenueWindow(ctx, w.Scope, ticket) == nil)
}

func (c *Client) inbound(ctx context.Context) bool {
	w := c.window
	return !c.retired.Load() && (w == nil || w.Store.CheckVenueInbound(ctx, w.Scope) == nil)
}

func (r *windowCall) finish(ctx context.Context, response error) error {
	if w := r.client.window; w != nil {
		// Persist any cooldown even if the browser has already disconnected.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), signedWindow)
		defer cancel()
		live, err := w.Store.FinishVenueWindow(cleanup, w.Scope, r.ticket, r.retryMS)
		if err != nil || !live || r.client.retired.Load() {
			return venue.ErrUnknown
		}
	}
	return response
}

func restUse(method, path string, args url.Values) spot.WindowUse {
	switch {
	case method == http.MethodPost && path == orderPath:
		return spot.WindowUse{Kind: "NEW", Reference: args.Get("newClientOrderId")}
	case method == http.MethodDelete && path == orderPath:
		return spot.WindowUse{Kind: "CANCEL"}
	case method == http.MethodGet && path == orderPath:
		return spot.WindowUse{Kind: "LOOKUP"}
	case method == http.MethodGet && path == "/api/v3/myTrades":
		return spot.WindowUse{Kind: "FILLS"}
	case method == http.MethodGet && path == "/api/v3/account":
		return spot.WindowUse{Kind: "BALANCE"}
	default:
		return spot.WindowUse{}
	}
}

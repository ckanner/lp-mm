package hedge

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Permit is returned to the winner of a committed SENDING transition only.
// An uncertain commit must never expose this value to a transport.
type Permit struct {
	Intent
	Order                             venue.Order
	OrderID, ControlID, RouteRevision int64
	Claimed, Deadline                 time.Time
}

// Enter is the last stop check for both normal and forced orders. It must
// reject a revoked writer or changed control and return a cancellable write
// context and release callback. It cannot call the transport itself.
type Dispatcher struct {
	Claim  func(context.Context, Intent) (Permit, error)
	Enter  func(context.Context, Permit) (context.Context, func(), error)
	Sender venue.Sender
	Now    func() time.Time
}

// Dispatch tries one write only. From the committed claim onwards, every
// inconclusive outcome requires original-ID verification including a crash
// between claim and the first byte. The caller must reconcile even a valid
// response against actual fill evidence before releasing funds.
func (d Dispatcher) Dispatch(ctx context.Context, i Intent) (venue.Evidence, error) {
	if !i.Valid() || d.Claim == nil || d.Enter == nil || d.Sender == nil || d.Now == nil {
		return venue.Evidence{}, venue.ErrInvalid
	}
	p, err := d.Claim(ctx, i)
	if err != nil {
		return venue.Evidence{}, err
	}
	o := p.Order
	if p.Intent != i || o.Key.ClientID != i.ClientID() || o.Key.Pair != i.Instrument || p.OrderID <= 0 || p.ControlID <= 0 || p.RouteRevision <= 0 ||
		p.Claimed.IsZero() || !p.Claimed.Before(p.Deadline) {
		return venue.Evidence{}, venue.ErrUnknown
	}
	unknown := venue.Evidence{Order: o}
	write, leave, err := d.Enter(ctx, p)
	if err != nil || write == nil || leave == nil {
		return unknown, errors.Join(venue.ErrUnknown, err)
	}
	defer leave()
	now := d.Now()
	if write.Err() != nil || ctx.Err() != nil || now.Before(p.Claimed) || !now.Before(p.Deadline) {
		return unknown, venue.ErrUnknown
	}
	// Limit connection setup, queuing and the actual write, even if the
	// independent stop gate supplied only a cancellation signal.
	bounded, cancel := context.WithDeadline(write, p.Deadline)
	defer cancel()
	reply, err := d.Sender.SendOnce(bounded, o)
	if err != nil || reply.Order != o || !spot.ValidStatus(reply) {
		return unknown, errors.Join(venue.ErrUnknown, err)
	}
	return reply, nil
}

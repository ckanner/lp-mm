package hedge

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Permit is returned to the winner of a committed SENDING transition only.
// An uncertain commit must never expose this value to a transport.
type Permit struct {
	direct *refusalAttempt
	Intent
	Order                             venue.Order
	OrderID, ControlID, RouteRevision int64
	Claimed, Deadline                 time.Time
}

// This in-process capability exists only during the synchronous submit
// callback. Neither a stored permit nor a restarted worker can recreate it.
type refusalAttempt struct {
	proof string
	open  atomic.Bool
}

// WriteApproval binds a normal or forced permit to the observed control
// epoch. An adapter that waits for a second quota must verify both against
// the primary together. The approval itself is not permission to write.
type WriteApproval struct {
	Control Control
	Node    string
	Permit  Permit
}

// A checked sender may release the writer after the only possible
// transport has returned and its body is closed. Completing quota
// accounting may still block. The callback cancels the write context.
type checkedSender interface {
	SendChecked(context.Context, WriteApproval, func()) (venue.Evidence, error)
}

// Enter pins a cancellable writer. Checked senders must retain this context
// while waiting for admission and until the transport has returned.
type Dispatcher struct {
	approval *WriteApproval
	Decline  func(context.Context, Permit, venue.Evidence) error
	Claim    func(context.Context, Intent) (Permit, error)
	Enter    func(context.Context, Permit) (context.Context, func(), error)
	Sender   venue.Sender
	Now      func() time.Time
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
	// Fall back to release on every return, including rejection before
	// transport. Early completion must never release a second writer.
	leave = sync.OnceFunc(leave)
	defer leave()
	now := d.Now()
	if write.Err() != nil || ctx.Err() != nil || now.Before(p.Claimed) || !now.Before(p.Deadline) {
		return unknown, venue.ErrUnknown
	}
	// Limit connection setup, queuing and the actual write, even if the
	// independent stop gate supplied only a cancellation signal.
	bounded, cancel := context.WithDeadline(write, p.Deadline)
	defer cancel()
	var reply venue.Evidence
	if staged, ok := d.Sender.(checkedSender); ok && d.approval != nil {
		a := *d.approval
		a.Permit = p
		reply, err = staged.SendChecked(bounded, a, leave)
	} else {
		reply, err = d.Sender.SendOnce(bounded, o)
	}
	if err != nil || reply.Order != o || !spot.ValidStatus(reply) {
		return unknown, errors.Join(venue.ErrUnknown, err)
	}
	if reply.Refusal != (venue.Refusal{}) {
		if d.Decline == nil || bounded.Err() != nil {
			return unknown, venue.ErrUnknown
		}
		p.direct = &refusalAttempt{proof: reply.Proof()}
		p.direct.open.Store(true)
		defer p.direct.open.Store(false)
		if err = d.Decline(bounded, p, reply); err != nil {
			return unknown, errors.Join(venue.ErrUnknown, err)
		}
	}
	return reply, nil
}

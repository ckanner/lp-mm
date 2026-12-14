package hedge

import (
	"context"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Each process incarnation has one gate per legal entity and sender.
// Use an independent pool for Sync. The send path never holds this mutex
// across a database call, a network operation or a quota queue.
type Gate struct {
	entity, node, writer string
	mu                   sync.Mutex
	current              Control
	acked                int64
	lost                 bool
	active               map[*writeHandle]struct{}
}
type writeHandle struct{ cancel context.CancelFunc }

func NewGate(entity, node, writer string) *Gate {
	return &Gate{entity: entity, node: node, writer: writer, current: Control{Entity: entity, Halted: true}, active: make(map[*writeHandle]struct{})}
}

type ControlStore interface {
	ExecutionState(context.Context, string) (Control, error)
	AckHalt(context.Context, Control, string, string) error
}

// Revocation is permanent for this incarnation. A lost authority channel
// cannot reopen an old queue by replaying a cached running snapshot.
func (g *Gate) Revoke() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lost = true
	g.cancelAll()
}
func (g *Gate) cancelAll() {
	for h := range g.active {
		h.cancel()
	}
}

// Sync is called by the dedicated control worker on change and heartbeat.
// Acknowledgement follows cancellation AND observed transport completion.
// A stuck writer therefore remains unconfirmed on the operator dashboard.
func (g *Gate) Sync(ctx context.Context, source ControlStore) error {
	c, err := source.ExecutionState(ctx, g.entity)
	if err != nil {
		g.Revoke()
		return err
	}
	g.mu.Lock()
	prev := g.current
	if c.Entity != g.entity || c.Revision < prev.Revision || (c.Revision == prev.Revision && c != prev) {
		g.mu.Unlock()
		g.Revoke()
		return venue.ErrConflict
	}
	if c != prev {
		g.current = c
		g.cancelAll()
	}
	ack := c.Halted && c.Revision > g.acked && len(g.active) == 0
	g.mu.Unlock()
	if !ack {
		return nil
	}
	if err = source.AckHalt(ctx, c, g.node, g.writer); err != nil {
		return err
	}
	g.mu.Lock()
	g.acked = max(g.acked, c.Revision)
	g.mu.Unlock()
	return nil
}

func (g *Gate) allowed(c Control) bool {
	return !g.lost && c == g.current && c.Revision > 0 && !c.Halted && c.Writer == g.writer &&
		token.MatchString(g.node) && token.MatchString(g.writer) && token.MatchString(c.ID) && !c.ChangedAt.IsZero()
}

// CheckWrite consults the primary for every plan and every actual order.
// OrderID zero means pre-claim verification only.
type CheckWrite func(context.Context, Control, string, Permit) error

// Bind pins the current epoch to a normal or forced dispatcher. Neither an
// old dispatcher's queue nor plans made before resume can be recycled.
func (g *Gate) Bind(check CheckWrite, claim func(context.Context, Intent) (Permit, error), sender venue.Sender, now func() time.Time) Dispatcher {
	if check == nil || claim == nil || now == nil {
		return Dispatcher{}
	}
	g.mu.Lock()
	c := g.current
	g.mu.Unlock()
	return Dispatcher{
		Sender: sender, Now: now,
		approval: &WriteApproval{Control: c, Node: g.node},
		Claim: func(ctx context.Context, i Intent) (Permit, error) {
			if i.Entity != g.entity || !g.matches(c) {
				return Permit{}, venue.ErrUnavailable
			}
			if err := check(ctx, c, g.node, Permit{Intent: i}); err != nil {
				return Permit{}, err
			}
			if !g.matches(c) {
				return Permit{}, venue.ErrUnavailable
			}
			return claim(ctx, i)
		},
		Enter: func(ctx context.Context, p Permit) (context.Context, func(), error) {
			if p.Claimed.Before(c.ChangedAt) || !g.matches(c) {
				return nil, nil, venue.ErrUnavailable
			}
			// Count even the last primary read against the write budget.
			// A stale response after a partition must not start a write.
			write, cancel := context.WithTimeout(ctx, min(500*time.Millisecond, p.Deadline.Sub(now())))
			if err := check(write, c, g.node, p); err != nil {
				cancel()
				return nil, nil, err
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if !g.allowed(c) || write.Err() != nil {
				cancel()
				return nil, nil, venue.ErrUnavailable
			}
			h := &writeHandle{cancel}
			g.active[h] = struct{}{}
			return write, func() {
				cancel()
				g.mu.Lock()
				delete(g.active, h)
				g.mu.Unlock()
			}, nil
		},
	}
}
func (g *Gate) matches(c Control) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.allowed(c)
}

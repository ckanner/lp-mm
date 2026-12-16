package postgres

import (
	"context"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"golang.org/x/sync/semaphore"
)

// TradingConnections is shared by the local and persistent platform pools.
// Keep two connections available to admissions and reads when every pricing
// or trading transaction is waiting for the same global budget row.
const TradingConnections = 5

func NewTrading(source Beginner) *Store {
	return &Store{source: source, decisions: semaphore.NewWeighted(TradingConnections - 2), sessions: sessionSlots{active: make(map[[32]byte]*sessionSlot)}}
}

// Queue only AFTER admission and its quota debit have committed. No pooled
// connection or row lock is held by a queued request. WithAccess rechecks
// the grant inside the new transaction; all market and funds decisions still
// use the primary, even across processes. This gate has no financial state.
func (s *Store) withDecisionSlot(ctx context.Context, action identity.Action, ticket authn.Ticket, apply func(*Facts) error) error {
	if s.decisions != nil && (action == identity.Trade || action == identity.Quote || action == identity.Manual) {
		// Bound the queue like the primary lock timeout. Never shorten a
		// transaction already in progress, nor extend the caller's deadline.
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.decisions.Acquire(wait, 1)
		cancel()
		if err != nil {
			return err
		}
		defer s.decisions.Release(1)
	}
	release, err := s.sessions.acquire(ctx, ticket)
	if err != nil {
		return err
	}
	defer release()
	return s.WithinFacts(ctx, apply)
}

// An overlapping admission for the same session needs FOR UPDATE while
// its first business transaction holds FOR SHARE. Serialize that wait
// outside the pool, otherwise two retries can consume both spare connections.
// Track only active digests. Between admission and business there is no
// reservation; revocation can still win and the primary grant is rechecked.
type sessionSlots struct {
	mu     sync.Mutex
	active map[[32]byte]*sessionSlot
}

type sessionSlot struct {
	turn  *semaphore.Weighted
	users int
}

func (q *sessionSlots) acquire(ctx context.Context, ticket authn.Ticket) (func(), error) {
	if q.active == nil {
		return func() {}, nil
	}
	key := [32]byte(ticket.Digest())
	q.mu.Lock()
	slot := q.active[key]
	if slot == nil {
		slot = &sessionSlot{turn: semaphore.NewWeighted(1)}
		q.active[key] = slot
	}
	slot.users++
	q.mu.Unlock()
	drop := func() {
		q.mu.Lock()
		slot.users--
		if slot.users == 0 {
			delete(q.active, key)
		}
		q.mu.Unlock()
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := slot.turn.Acquire(wait, 1); err != nil {
		drop()
		return nil, err
	}
	return func() { slot.turn.Release(1); drop() }, nil
}

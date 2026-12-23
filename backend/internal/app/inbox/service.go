package inbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	// ErrConflict means the event number returned with other content.
	ErrConflict = errors.New("event number belongs to different content")
	ErrInvalid  = errors.New("invalid inbox event or observation")
	ErrMissing  = errors.New("no such inbox event")
)

// Key is the unique constraint (provider, delivery_event_id).
type Key struct{ Provider, EventID string }

// Evidence is one observation in its provider-neutral form. Detail holds decimal
// and identifier text for the handler, without names, bank account numbers or
// applicant data.
type Evidence struct {
	ports.Redacted
	Fact   Fact
	Detail map[string]string
	// Counterparty is the payer's name or address. Encoding it gives redacted
	// text, so a store has to call Reveal and protect the value at rest.
	Counterparty ports.Secret
}

// Event is an authenticated webhook. Raw is the original evidence and may
// contain personal data, so a persistent store has to protect it at rest.
type Event struct {
	ports.Redacted
	Evidence
	Key        Key
	Digest     ports.Digest
	Kind       ports.EventKind
	OccurredAt time.Time
	Raw        []byte
}

type State string

const (
	Received  State = "RECEIVED" // Stored but not consumed. Safe to try again.
	Processed State = "PROCESSED"
)

// Result is what the first successful attempt produced. Reference names the
// business record, for example a deposit or a review case.
type Result struct {
	Disposition Disposition
	Reference   string
}

type Record struct {
	Event    Event
	State    State
	Attempts int
	Result   Result
	Replay   bool // This call changed nothing. Result is the original one.
}

// Facts is the transaction a handler works in. A persistent store passes its
// own transaction type with more methods, so that journals and facts commit
// together.
type Facts interface {
	// Fact locks the subject until the transaction ends and returns its latest
	// fact, or one with stage None. A row that does not exist cannot be locked,
	// so two first observations would both find nothing and both take effect.
	// Insert a placeholder with stage None first, ignoring a conflict, and then
	// lock the row. In PostgreSQL that is INSERT … ON CONFLICT DO NOTHING
	// followed by SELECT … FOR UPDATE as a second statement under READ COMMITTED.
	//
	// Package inboxtest checks this and every other rule of a store.
	Fact(ctx context.Context, subject string) (Fact, error)
	// SetFact stores every field, Source and At included.
	SetFact(context.Context, Fact) error
}

type Store[T Facts] interface {
	// Receive inserts under the unique Key and commits. If the key exists with an
	// equal digest it returns the stored record. If the digest differs it
	// commits a conflict entry, leaves the original alone and returns ErrConflict.
	Receive(context.Context, Event) (Record, error)
	// Consume locks the record. A processed record comes back with Replay set and
	// apply is not called. Otherwise the writes of apply, the result and the
	// PROCESSED state commit in one transaction. If apply or the commit fails,
	// only the attempt count changes.
	Consume(context.Context, Key, func(context.Context, T, Event) (Result, error)) (Record, error)
	// Pending lists received records, fewest attempts first and then oldest, so
	// that one poisoned event cannot starve the rest.
	Pending(ctx context.Context, limit int) ([]Key, error)
}

// Change is what a handler has to act on. Before is the fact as it was, and After
// is the observation with its Source. A handler books the difference between the
// two, never the total in After.
type Change struct {
	Evidence    // The observation. Its Fact is After.
	Disposition Disposition
	Before      Fact
}

func (c Change) After() Fact { return c.Fact }

// Handler writes the business effect inside the transaction and returns its
// reference. It is not called for UNCHANGED and STALE. COST_ADJUSTED changes the
// channel cost only. For DIVERGENT and UNREADABLE it must open a review and may
// not change the outcome: Before is still the stored fact.
type Handler[T Facts] func(context.Context, T, Change) (string, error)

// Apply merges one observation inside the caller's transaction. Synchronous
// answers, queries and statement lines call it directly and name their Source.
// Webhooks reach it through Service.
func Apply[T Facts](ctx context.Context, tx T, from Source, e Evidence, handle Handler[T]) (Result, error) {
	if e.Fact.Subject == "" || !from.valid() {
		return Result{}, ErrInvalid
	}
	before, err := tx.Fact(ctx, e.Fact.Subject)
	if err != nil {
		return Result{}, err
	}
	e.Fact.Source = from
	out := Result{Disposition: Merge(before, e.Fact)}
	switch out.Disposition {
	case Applied, CostAdjusted:
		if err := tx.SetFact(ctx, e.Fact); err != nil {
			return Result{}, err
		}
	case Divergent:
	default:
		return out, nil
	}
	out.Reference, err = handle(ctx, tx, Change{Evidence: e, Disposition: out.Disposition, Before: before})
	return out, err
}

type Service[T Facts] struct {
	store   Store[T]
	handler Handler[T]
}

func New[T Facts](store Store[T], handler Handler[T]) *Service[T] {
	return &Service[T]{store: store, handler: handler}
}

// Accept stores an event before it tries to consume it. After an error other
// than ErrConflict or ErrInvalid the event may be stored already: the provider
// may repeat it, or Resume finishes it.
func (s *Service[T]) Accept(ctx context.Context, e Event) (Record, error) {
	if e.Key.Provider == "" || e.Key.EventID == "" || e.Fact.Subject == "" || e.Digest != sha256.Sum256(e.Raw) {
		return Record{}, ErrInvalid
	}
	if r, err := s.store.Receive(ctx, e); err != nil {
		return r, err
	}
	return s.store.Consume(ctx, e.Key, s.apply)
}

// Resume consumes stored events that failed or were interrupted. One failure
// does not stop the others.
func (s *Service[T]) Resume(ctx context.Context, limit int) (int, error) {
	keys, err := s.store.Pending(ctx, limit)
	done := 0
	for _, key := range keys {
		_, failure := s.store.Consume(ctx, key, s.apply)
		if failure != nil {
			err = errors.Join(err, fmt.Errorf("event %s/%s: %w", key.Provider, key.EventID, failure))
			continue
		}
		done++
	}
	return done, err
}

func (s *Service[T]) apply(ctx context.Context, tx T, e Event) (Result, error) {
	from := Source{Webhook, e.Key.EventID}
	if e.Kind != ports.EventUnreadable {
		return Apply(ctx, tx, from, e.Evidence, s.handler)
	}
	// Nothing to merge. Once the review exists the event counts as processed, so
	// neither the provider nor Resume tries it again.
	e.Fact.Source = from
	reference, err := s.handler(ctx, tx, Change{Evidence: e.Evidence, Disposition: Unreadable, Before: Fact{Subject: e.Fact.Subject}})
	return Result{Unreadable, reference}, err
}

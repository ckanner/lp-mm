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
	ErrInvalid  = errors.New("invalid inbox event")
	ErrMissing  = errors.New("no such inbox event")
)

// Key is the unique constraint (provider, delivery_event_id).
type Key struct{ Provider, EventID string }

// Event is an authenticated event in its provider-neutral form. Detail holds
// decimal and identifier text for the handler, without bank account numbers or
// applicant data. Raw is the original evidence and may contain both, so a
// persistent store has to protect it at rest.
type Event struct {
	ports.Redacted
	Key        Key
	Digest     [sha256.Size]byte
	Kind       ports.EventKind
	OccurredAt time.Time
	Fact       Fact
	Detail     map[string]string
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
	// Fact locks the subject and returns its latest fact, or one with stage None.
	Fact(ctx context.Context, subject string) (Fact, error)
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

// Handler writes the business effect of an event inside the transaction and
// returns its reference. It is called for APPLIED and DIVERGENT events only. For
// DIVERGENT it must open a review and may not change the outcome.
type Handler[T Facts] func(context.Context, T, Event, Disposition) (string, error)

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
	known, err := tx.Fact(ctx, e.Fact.Subject)
	if err != nil {
		return Result{}, err
	}
	out := Result{Disposition: Merge(known, e.Fact)}
	switch out.Disposition {
	case Applied:
		if err := tx.SetFact(ctx, e.Fact); err != nil {
			return Result{}, err
		}
	case Divergent:
	default:
		return out, nil
	}
	out.Reference, err = s.handler(ctx, tx, e, out.Disposition)
	return out, err
}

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

// Key is the unique constraint (provider, delivery_event_id). The number of an
// unreadable event also contains the digest of its bytes, so it never occupies
// the number of the readable one.
type Key struct{ Provider, EventID string }

// Evidence is one observation in its provider-neutral form. Detail holds decimal
// and identifier text for the handler, without names, bank account numbers or
// applicant data.
type Evidence struct {
	ports.Redacted
	Fact   Fact // Without Content, CostAt and Source, which Apply fills in.
	Detail map[string]string
	// Counterparty is the payer's name or address as reported. Content has the
	// values that can never change, in comparable form and by name. Encoding
	// either gives redacted text, so a store has to call Reveal and encrypt.
	Counterparty ports.Secret
	Content      map[string]ports.Secret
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
	// Unverified is copied from the fact: its receiver is still to be queried.
	Unverified bool
	// CostConflict is the ID of a contradicting cost, also when it is reported
	// again and the handler was not told.
	CostConflict string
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
	// SetFact stores every field. The sums of Content need Reveal.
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

// Change is what a handler has to act on. Before is the fact as it was and After
// as it is stored now. Only for DIVERGENT, After is the contradicting report,
// Before is still stored and Differs names the contradiction.
//
// A handler books the difference between Before and After, never the total. That
// holds for the progress and for the cost, which may both change at once.
//
// CostConflict may come with any disposition that reaches the handler. Before
// and After then hold the known cost, and only CostConflict has the other one.
type Change struct {
	Evidence    // The observation as it arrived.
	Disposition Disposition
	Source      Source
	Before      Fact
	After       Fact
	Differs     []string
	// CostConflict is nil when this contradiction has been reported before.
	CostConflict *CostConflict
}

// Handler writes the business effect inside the transaction and returns its
// reference. It is not called for UNCHANGED and STALE. If After.Unverified is
// set, it has to schedule a query by payout number, and COMPLETED reports the
// result. For DIVERGENT and UNREADABLE it must open a review and may not change
// the outcome. If CostConflict is set, it opens a review under that ID, books
// everything else as usual and does not touch the cost. If Known and Reported
// differ in the asset, all such conflicts of one subject belong to one review.
type Handler[T Facts] func(context.Context, T, Change) (string, error)

// Merger applies observations with one set of keys and one handler.
type Merger[T Facts] struct {
	sealer  *Sealer
	handler Handler[T]
}

func NewMerger[T Facts](sealer *Sealer, handler Handler[T]) (*Merger[T], error) {
	m := &Merger[T]{sealer, handler}
	if !m.usable() {
		return nil, ErrUnconfigured
	}
	return m, nil
}

func (m *Merger[T]) usable() bool { return m != nil && m.sealer.usable() && m.handler != nil }

// Apply merges one observation inside the caller's transaction. Synchronous
// answers, queries and statement lines call it directly and name their Source.
// Webhooks reach it through Service.
func (m *Merger[T]) Apply(ctx context.Context, tx T, from Source, e Evidence) (Result, error) {
	if !m.usable() {
		return Result{}, ErrUnconfigured
	}
	if e.Fact.Subject == "" || !from.valid() {
		return Result{}, ErrInvalid
	}
	before, err := tx.Fact(ctx, e.Fact.Subject)
	if err != nil {
		return Result{}, err
	}
	e.Fact.Source = from
	// The precision of the database, or one moment would read as two.
	e.Fact.At = e.Fact.At.UTC().Truncate(time.Microsecond)
	merged, err := m.sealer.Merge(before, e)
	if err != nil {
		return Result{}, err
	}
	d := merged.Disposition
	// A repeated report may still move the time of the cost or renew a seal.
	if d != Divergent && !merged.After.Equal(before) {
		if err := tx.SetFact(ctx, merged.After); err != nil {
			return Result{}, err
		}
	}
	out := Result{Disposition: d, Unverified: merged.After.Unverified, CostConflict: merged.ConflictID}
	if d == Divergent {
		out.Unverified = before.Unverified // The known fact stays.
	}
	if d == Unchanged || d == Stale {
		return out, nil
	}
	out.Reference, err = m.handler(ctx, tx, Change{Evidence: e, Disposition: d, Source: from, Before: before, After: merged.After, Differs: merged.Differs, CostConflict: merged.CostConflict})
	return out, err
}

type Service[T Facts] struct {
	*Merger[T]
	store Store[T]
}

func New[T Facts](store Store[T], merger *Merger[T]) (*Service[T], error) {
	if store == nil || !merger.usable() {
		return nil, ErrUnconfigured
	}
	return &Service[T]{merger, store}, nil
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
		return s.Apply(ctx, tx, from, e.Evidence)
	}
	// Nothing to merge. Once the review exists the event counts as processed, so
	// neither the provider nor Resume tries it again.
	none := Fact{Subject: e.Fact.Subject}
	reference, err := s.handler(ctx, tx, Change{Evidence: e.Evidence, Disposition: Unreadable, Source: from, Before: none, After: none})
	return Result{Disposition: Unreadable, Reference: reference}, err
}

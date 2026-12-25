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
	// ErrUnfiled means that a genuine event could not be stored in any form. The
	// provider must be told that the delivery has failed, because it then holds the
	// only copy. It always comes together with ErrInvalid.
	ErrUnfiled = errors.New("the event could not be filed")
	// ErrSuspended means that the event waits for a person. It is stored, so the
	// provider need not send it again.
	ErrSuspended = errors.New("inbox event is suspended")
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
	// Suspended events have failed too often. Nothing about them is decided, and
	// they are tried again only after Release.
	Suspended State = "SUSPENDED"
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
	// Guard waits for every other transaction with the same name, and keeps the
	// name until the end. It comes before every fact and every business record.
	Guard(ctx context.Context, name string) error
	// Trigger is the last write of a message. It counts one more reason to ask, and
	// makes the open question due at once. If none is open it opens one, unless
	// this is not Recorded and there is no room: then it reports false. Somebody
	// who is asking right now finds the count changed and may not end the question.
	Trigger(ctx context.Context, about Lookup, room int) (bool, error)
}

type Store[T Facts] interface {
	// Receive inserts under the unique Key and commits. If the key exists with an
	// equal digest it returns the stored record. If the digest differs it
	// commits a conflict entry, leaves the original alone and returns ErrConflict.
	// What it cannot hold is ErrInvalid, for example a null character in the key,
	// the kind or the subject, and leaves nothing behind.
	Receive(context.Context, Event) (Record, error)
	// Consume locks the record. A processed record comes back with Replay set and
	// apply is not called. Otherwise the writes of apply, the result and the
	// PROCESSED state commit in one transaction. If apply or the commit fails,
	// only the attempt count and the time of the next attempt change. After
	// Retry.Limit failures the event becomes SUSPENDED, and from then on Consume
	// returns ErrSuspended. A missing key is not the fault of the event:
	// ErrIncomparable delays it and never suspends it.
	//
	// An attempt is counted before it starts, or an event that kills the process
	// would be tried for ever.
	Consume(context.Context, Key, func(context.Context, T, Event) (Result, error)) (Record, error)
	// Fail reports why an attempt has failed, once. Consume does it by itself. An
	// attempt that somebody else has replaced, or that has reported before, may not
	// change anything: the event then belongs to the newer attempt, to a person or
	// to nobody. It returns the state of the event.
	Fail(ctx context.Context, key Key, attempt int, cause error) (State, error)
	// Pending lists received records, fewest attempts first and then oldest, so
	// that one poisoned event cannot starve the rest.
	Pending(ctx context.Context, limit int) ([]Key, error)
	// Claim lists received events whose next attempt is due, in the order of
	// Pending, and keeps them from every other Claim for Retry.Lease. An event
	// that somebody is consuming right now is left out.
	Claim(ctx context.Context, limit int) ([]Key, error)
	// Release makes an event due at once and lets it fail Retry.Limit times again.
	// It names who decided that and in which case. A processed event is ErrInvalid.
	Release(ctx context.Context, key Key, by, reference string) error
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
// reference. It is not called for UNCHANGED and STALE, and never with what a
// message says: of those it gets the unreadable ones only. If After.Unverified is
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
	alarm   Alarm
}

func NewMerger[T Facts](sealer *Sealer, handler Handler[T], alarm Alarm) (*Merger[T], error) {
	m := &Merger[T]{sealer, handler, alarm}
	if !m.usable() {
		return nil, ErrUnconfigured
	}
	return m, nil
}

func (m *Merger[T]) usable() bool {
	return m != nil && m.sealer.usable() && m.handler != nil && m.alarm != nil
}

// Apply merges one observation inside the caller's transaction. Synchronous
// answers, queries and statement lines name their Source. A message is refused,
// whatever it is about: see Lookup.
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
	var key *Incomparable
	if errors.As(err, &key) {
		key.Source = from
		m.alarm(ctx, Incident{KeyMissing, key.Subject, from, key.Missing})
	}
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

// Service files the messages of the providers and turns them into questions.
type Service[T Facts] struct {
	merger   *Merger[T]
	store    Store[T]
	listener Listener[T]
}

// New takes the merger only for its handler and its alarm: unreadable events need
// a review as well.
func New[T Facts](store Store[T], merger *Merger[T], listener Listener[T]) (*Service[T], error) {
	if store == nil || !merger.usable() || !listener.usable() {
		return nil, ErrUnconfigured
	}
	return &Service[T]{merger, store, listener}, nil
}

// Accept stores an event before it tries to consume it. An event that the store
// refuses is stored as unreadable instead, so that its bytes are kept and somebody
// reviews them. ErrUnfiled means that even this was impossible. After an error
// other than ErrConflict or ErrInvalid the event may be stored already: the provider
// may repeat it, or Resume finishes it.
func (s *Service[T]) Accept(ctx context.Context, e Event) (Record, error) {
	if e.Key.Provider == "" || e.Key.EventID == "" || e.Digest != sha256.Sum256(e.Raw) {
		return s.unfiled(ctx, e)
	}
	original, r, err := e, Record{}, ErrInvalid // For an event about nothing.
	if e.Fact.Subject != "" {
		r, err = s.store.Receive(ctx, e)
	}
	refused := errors.Is(err, ErrInvalid) && e.Kind != ports.EventUnreadable
	if refused {
		// Genuine, but it says something that the store cannot hold, for example a
		// null character or a number that is too long. Nothing of that is used any more, only the bytes.
		e = unreadable(e.Key, e.Digest, e.Raw, codeRefused)
		r, err = s.store.Receive(ctx, e)
	}
	if errors.Is(err, ErrInvalid) {
		return s.unfiled(ctx, original)
	}
	if closed, ok := errors.AsType[*Incomparable](err); ok {
		// The number is known, and only the old key can tell a repeat from a conflict.
		s.merger.alarm(ctx, Incident{KeyMissing, closed.Subject, Source{Webhook, e.Key.EventID}, closed.Missing})
	}
	if err != nil || r.State == Suspended {
		return r, err // A person decides when it is tried again, not the provider.
	}
	if refused && r.State == Received {
		s.merger.alarm(ctx, Incident{Kind: Refused, Subject: e.Fact.Subject, Source: Source{Webhook, e.Key.EventID}})
	}
	return s.consume(ctx, e.Key)
}

// unfiled reports an event of which nothing is left here. Its own number may be
// what the store refused, so it is cut and quoted.
func (s *Service[T]) unfiled(ctx context.Context, e Event) (Record, error) {
	s.merger.alarm(ctx, Incident{Kind: Unfiled, Subject: "digest:" + ports.Digest(sha256.Sum256(e.Raw)).String(), Source: Source{Webhook, fmt.Sprintf("%.128q", e.Key.EventID)}})
	return Record{}, errors.Join(ErrInvalid, ErrUnfiled)
}

// Resume consumes stored events that failed or were interrupted and are due
// again. Several processes may call it at the same time. One failure does not
// stop the others.
func (s *Service[T]) Resume(ctx context.Context, limit int) (int, error) {
	keys, err := s.store.Claim(ctx, limit)
	done := 0
	for _, key := range keys {
		_, failure := s.consume(ctx, key)
		if failure != nil {
			err = errors.Join(err, fmt.Errorf("event %s/%s: %w", key.Provider, key.EventID, failure))
			continue
		}
		done++
	}
	return done, err
}

// consume tells the people on duty that the event cannot be opened, that it has
// failed for the last time, or that nobody will ask about it. Many events about
// strangers may mean that somebody else has the key of the messages.
func (s *Service[T]) consume(ctx context.Context, key Key) (Record, error) {
	r, err := s.store.Consume(ctx, key, s.apply)
	from := Source{Webhook, key.EventID}
	if closed, ok := errors.AsType[*Incomparable](err); ok {
		s.merger.alarm(ctx, Incident{KeyMissing, closed.Subject, from, closed.Missing})
	}
	if err != nil && r.State == Suspended {
		s.merger.alarm(ctx, Incident{Kind: NeedsPerson, Subject: r.Event.Fact.Subject, Source: from})
	}
	if kind := unasked[r.Result.Disposition]; err == nil && !r.Replay && kind != "" {
		s.merger.alarm(ctx, Incident{Kind: kind, Subject: r.Event.Fact.Subject, Source: from})
	}
	return r, err
}

var unasked = map[Disposition]IncidentKind{UnknownReference: Unheard, Overloaded: Crowded, Unasked: NeedsPerson}

func (s *Service[T]) apply(ctx context.Context, tx T, e Event) (Result, error) {
	if e.Kind != ports.EventUnreadable {
		return s.listener.hear(ctx, tx, e)
	}
	// Nothing to ask. Once the review exists the event counts as processed, so
	// neither the provider nor Resume tries it again.
	none := Fact{Subject: e.Fact.Subject}
	reference, err := s.merger.handler(ctx, tx, Change{Evidence: e.Evidence, Disposition: Unreadable, Source: Source{Webhook, e.Key.EventID}, Before: none, After: none})
	return Result{Disposition: Unreadable, Reference: reference}, err
}

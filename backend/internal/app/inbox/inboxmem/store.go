// Package inboxmem keeps an inbox in memory, for tests and simulations. It loses
// everything on exit, so nothing that ships may import it.
package inboxmem

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
)

// Store implements inbox.Store.
type Store struct {
	mu        sync.Mutex
	order     []inbox.Key
	records   map[inbox.Key]*inbox.Record
	conflicts map[inbox.Key]int
	facts     map[string]inbox.Fact
	effects   []string
	plans     map[inbox.Key]*plan
	retry     inbox.Retry
	now       func() time.Time
}

// plan is the retry state of one event.
type plan struct {
	due      time.Time
	failures int
	lease    time.Time
	open     bool // The last attempt has neither succeeded nor reported a failure.
}

// Tx stages writes until the handler has succeeded.
type Tx struct {
	facts   map[string]inbox.Fact
	effects []string
}

// New tries failed events again at once and for ever.
func New() *Store { return NewRetrying(inbox.Retry{}, time.Now) }

func NewRetrying(retry inbox.Retry, now func() time.Time) *Store {
	return &Store{retry: retry, now: now, plans: make(map[inbox.Key]*plan), records: make(map[inbox.Key]*inbox.Record), conflicts: make(map[inbox.Key]int), facts: make(map[string]inbox.Fact)}
}

func (t *Tx) Fact(_ context.Context, subject string) (inbox.Fact, error) {
	f := t.facts[subject]
	f.Subject = subject
	return f, nil
}

func (t *Tx) SetFact(_ context.Context, f inbox.Fact) error {
	t.facts[f.Subject] = f
	return nil
}

// Post stands for a journal entry.
func (t *Tx) Post(effect string) { t.effects = append(t.effects, effect) }

func (m *Store) Receive(ctx context.Context, e inbox.Event) (inbox.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return inbox.Record{}, err
	}
	for _, text := range []string{e.Key.Provider, e.Key.EventID, string(e.Kind), e.Fact.Subject} {
		if strings.Contains(text, "\x00") || !utf8.ValidString(text) {
			return inbox.Record{}, inbox.ErrInvalid // As PostgreSQL does.
		}
	}
	if old := m.records[e.Key]; old != nil {
		if old.Event.Digest != e.Digest {
			m.conflicts[e.Key]++
			return inbox.Record{}, inbox.ErrConflict
		}
		return *old, nil
	}
	e.Raw, e.Detail, e.Content = slices.Clone(e.Raw), maps.Clone(e.Detail), maps.Clone(e.Content)
	m.order = append(m.order, e.Key)
	m.records[e.Key], m.plans[e.Key] = &inbox.Record{Event: e, State: inbox.Received}, &plan{due: m.now()}
	return *m.records[e.Key], nil
}

func (m *Store) Consume(ctx context.Context, key inbox.Key, apply func(context.Context, *Tx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[key]
	if r == nil {
		return inbox.Record{}, inbox.ErrMissing
	}
	if r.State == inbox.Processed {
		out := *r
		out.Replay = true
		return out, nil
	}
	if r.State == inbox.Suspended {
		return *r, inbox.ErrSuspended
	}
	next, now, attempt := m.plans[key], m.now(), 0
	if !next.open || !next.lease.After(now) {
		if m.retry.Limit > 0 && next.failures >= m.retry.Limit {
			r.State, next.open = inbox.Suspended, false // The last attempt has never come back.
			return *r, inbox.ErrSuspended
		}
		r.Attempts++
		next.failures++
		attempt, next.open, next.lease = r.Attempts, true, now.Add(m.retry.Lease)
		next.due = now.Add(max(m.retry.Lease, m.retry.Delay(attempt)))
	}
	var result inbox.Result
	err := m.transact(ctx, func(ctx context.Context, tx *Tx) (err error) {
		result, err = apply(ctx, tx, r.Event)
		return err
	})
	if err != nil {
		m.fail(key, attempt, err)
		return *r, err
	}
	r.State, r.Result, next.open = inbox.Processed, result, false
	return *r, nil
}

func (m *Store) Fail(_ context.Context, key inbox.Key, attempt int, cause error) (inbox.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records[key] == nil {
		return "", inbox.ErrMissing
	}
	return m.fail(key, attempt, cause), nil
}

func (m *Store) fail(key inbox.Key, attempt int, cause error) inbox.State {
	r, next := m.records[key], m.plans[key]
	if next.open && r.Attempts == attempt {
		next.open, next.due = false, m.now().Add(m.retry.Delay(attempt))
		if errors.Is(cause, inbox.ErrIncomparable) {
			next.failures--
		}
		if m.retry.Limit > 0 && next.failures >= m.retry.Limit {
			r.State = inbox.Suspended
		}
	}
	return r.State
}

// Within runs one transaction that belongs to no event, for example to Apply a
// synchronous answer.
func (m *Store) Within(ctx context.Context, do func(context.Context, *Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transact(ctx, do)
}

func (m *Store) transact(ctx context.Context, do func(context.Context, *Tx) error) error {
	tx := &Tx{facts: maps.Clone(m.facts), effects: slices.Clone(m.effects)}
	if err := do(ctx, tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err // A canceled transaction does not commit.
	}
	m.facts, m.effects = tx.facts, tx.effects
	return nil
}

func (m *Store) Pending(ctx context.Context, limit int) ([]inbox.Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.received(ctx, limit, func(*plan) bool { return true })
}

func (m *Store) Claim(ctx context.Context, limit int) ([]inbox.Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	out, err := m.received(ctx, limit, func(p *plan) bool { return !p.due.After(now) })
	for _, key := range out {
		m.plans[key].due = now.Add(m.retry.Lease)
	}
	return out, err
}

func (m *Store) Release(_ context.Context, key inbox.Key, _, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[key]
	switch {
	case r == nil:
		return inbox.ErrMissing
	case r.State == inbox.Processed:
		return inbox.ErrInvalid
	}
	r.State, *m.plans[key] = inbox.Received, plan{due: m.now()}
	return nil
}

func (m *Store) received(ctx context.Context, limit int, wanted func(*plan) bool) ([]inbox.Key, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []inbox.Key
	for _, key := range m.order {
		if m.records[key].State == inbox.Received && wanted(m.plans[key]) {
			out = append(out, key)
		}
	}
	slices.SortStableFunc(out, func(a, b inbox.Key) int { return cmp.Compare(m.records[a].Attempts, m.records[b].Attempts) })
	return out[:min(max(limit, 0), len(out))], nil
}

// Effects lists what committed handlers have posted.
func (m *Store) Effects() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.effects)
}

// Conflicts counts the rejected deliveries under one event number.
func (m *Store) Conflicts(key inbox.Key) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conflicts[key]
}

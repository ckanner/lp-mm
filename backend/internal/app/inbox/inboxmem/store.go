// Package inboxmem keeps an inbox in memory, for tests and simulations. It loses
// everything on exit, so nothing that ships may import it.
package inboxmem

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"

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
}

// Tx stages writes until the handler has succeeded.
type Tx struct {
	facts   map[string]inbox.Fact
	effects []string
}

func New() *Store {
	return &Store{records: make(map[inbox.Key]*inbox.Record), conflicts: make(map[inbox.Key]int), facts: make(map[string]inbox.Fact)}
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
	if old := m.records[e.Key]; old != nil {
		if old.Event.Digest != e.Digest {
			m.conflicts[e.Key]++
			return inbox.Record{}, inbox.ErrConflict
		}
		return *old, nil
	}
	e.Raw, e.Detail, e.Content = slices.Clone(e.Raw), maps.Clone(e.Detail), maps.Clone(e.Content)
	m.order = append(m.order, e.Key)
	m.records[e.Key] = &inbox.Record{Event: e, State: inbox.Received}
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
	r.Attempts++
	var result inbox.Result
	err := m.transact(ctx, func(ctx context.Context, tx *Tx) (err error) {
		result, err = apply(ctx, tx, r.Event)
		return err
	})
	if err != nil {
		return *r, err
	}
	r.State, r.Result = inbox.Processed, result
	return *r, nil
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []inbox.Key
	for _, key := range m.order {
		if m.records[key].State == inbox.Received {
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

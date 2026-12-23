package inbox

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
)

// Memory is the store for tests and simulations. It loses everything on exit
// and must never hold real funds.
type Memory struct {
	mu        sync.Mutex
	order     []Key
	records   map[Key]*Record
	conflicts map[Key]int
	facts     map[string]Fact
	effects   []string
}

// MemoryTx stages writes until the handler has succeeded.
type MemoryTx struct {
	facts   map[string]Fact
	effects []string
}

func NewMemory() *Memory {
	return &Memory{records: make(map[Key]*Record), conflicts: make(map[Key]int), facts: make(map[string]Fact)}
}

func (t *MemoryTx) Fact(_ context.Context, subject string) (Fact, error) {
	f := t.facts[subject]
	f.Subject = subject
	return f, nil
}

func (t *MemoryTx) SetFact(_ context.Context, f Fact) error {
	t.facts[f.Subject] = f
	return nil
}

// Post stands for a journal entry.
func (t *MemoryTx) Post(effect string) { t.effects = append(t.effects, effect) }

func (m *Memory) Receive(ctx context.Context, e Event) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if old := m.records[e.Key]; old != nil {
		if old.Event.Digest != e.Digest {
			m.conflicts[e.Key]++
			return Record{}, ErrConflict
		}
		return *old, nil
	}
	e.Raw, e.Detail = slices.Clone(e.Raw), maps.Clone(e.Detail)
	m.order = append(m.order, e.Key)
	m.records[e.Key] = &Record{Event: e, State: Received}
	return *m.records[e.Key], nil
}

func (m *Memory) Consume(ctx context.Context, key Key, apply func(context.Context, *MemoryTx, Event) (Result, error)) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[key]
	if r == nil {
		return Record{}, ErrMissing
	}
	if r.State == Processed {
		out := *r
		out.Replay = true
		return out, nil
	}
	r.Attempts++
	var result Result
	err := m.transact(ctx, func(ctx context.Context, tx *MemoryTx) (err error) {
		result, err = apply(ctx, tx, r.Event)
		return err
	})
	if err != nil {
		return *r, err
	}
	r.State, r.Result = Processed, result
	return *r, nil
}

// Within runs one transaction that belongs to no event, for example to Apply a
// synchronous answer.
func (m *Memory) Within(ctx context.Context, do func(context.Context, *MemoryTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transact(ctx, do)
}

func (m *Memory) transact(ctx context.Context, do func(context.Context, *MemoryTx) error) error {
	tx := &MemoryTx{facts: maps.Clone(m.facts), effects: slices.Clone(m.effects)}
	if err := do(ctx, tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err // A canceled transaction does not commit.
	}
	m.facts, m.effects = tx.facts, tx.effects
	return nil
}

func (m *Memory) Pending(ctx context.Context, limit int) ([]Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Key
	for _, key := range m.order {
		if m.records[key].State == Received {
			out = append(out, key)
		}
	}
	slices.SortStableFunc(out, func(a, b Key) int { return cmp.Compare(m.records[a].Attempts, m.records[b].Attempts) })
	return out[:min(max(limit, 0), len(out))], nil
}

// Effects lists what committed handlers have posted.
func (m *Memory) Effects() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.effects)
}

// Conflicts counts the rejected deliveries under one event number.
func (m *Memory) Conflicts(key Key) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conflicts[key]
}

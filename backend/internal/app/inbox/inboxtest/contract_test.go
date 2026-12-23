package inboxtest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxmem"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxtest"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

type report struct{ lines []string }

func (*report) Helper()                        {}
func (r *report) Errorf(f string, args ...any) { r.lines = append(r.lines, fmt.Sprintf(f, args...)) }

// expect requires the suite to name the broken rule, and to accept the store
// when rule is empty.
func expect[T inbox.Facts](t *testing.T, s inboxtest.Store[T], rule string) {
	t.Helper()
	var r report
	s.Run(t.Context(), &r)
	found := slices.ContainsFunc(r.lines, func(line string) bool { return strings.Contains(line, rule) })
	if rule == "" && len(r.lines) != 0 || rule != "" && !found {
		t.Fatalf("wanted %q, got %q", rule, r.lines)
	}
}

// table imitates PostgreSQL rows: a lock needs a row, belongs to one
// transaction and lasts until its end. Writes are visible after the commit.
type table struct {
	mu      sync.Mutex
	rows    map[string]*row
	effects []string
	// placeholder inserts the subject before it is locked.
	placeholder bool
}

type row struct {
	lock sync.Mutex
	fact inbox.Fact
}

type tx struct {
	table   *table
	held    map[string]*row
	staged  map[string]inbox.Fact
	effects []string
}

func (x *tx) Fact(_ context.Context, subject string) (inbox.Fact, error) {
	if f, ok := x.staged[subject]; ok {
		return f, nil
	}
	x.table.mu.Lock()
	r := x.table.rows[subject]
	if r == nil && x.table.placeholder {
		r = &row{}
		x.table.rows[subject] = r
	}
	x.table.mu.Unlock()
	if r == nil {
		return inbox.Fact{Subject: subject}, nil // SELECT … FOR UPDATE found no row and locked nothing.
	}
	if x.held[subject] == nil {
		r.lock.Lock()
		x.held[subject] = r
	}
	f := r.fact
	f.Subject = subject
	return f, nil
}

func (x *tx) SetFact(_ context.Context, f inbox.Fact) error {
	x.staged[f.Subject] = f
	return nil
}

func (t *table) within(ctx context.Context, do func(context.Context, *tx) error) error {
	x := &tx{table: t, held: map[string]*row{}, staged: map[string]inbox.Fact{}}
	defer func() {
		for _, r := range x.held {
			r.lock.Unlock()
		}
	}()
	if err := do(ctx, x); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for subject, f := range x.staged {
		if t.rows[subject] == nil {
			t.rows[subject] = &row{}
		}
		t.rows[subject].fact = f
	}
	t.effects = append(t.effects, x.effects...)
	return nil
}

// events keeps the event rows. Each consumption holds the row of its event.
type events struct {
	*table
	mu        sync.Mutex
	locks     map[inbox.Key]*sync.Mutex
	records   map[inbox.Key]*inbox.Record
	order     []inbox.Key
	conflicts map[inbox.Key]int
}

func (s *events) Receive(_ context.Context, e inbox.Event) (inbox.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.records[e.Key]; old != nil {
		if old.Event.Digest != e.Digest {
			s.conflicts[e.Key]++
			return inbox.Record{}, inbox.ErrConflict
		}
		return *old, nil
	}
	s.records[e.Key], s.locks[e.Key], s.order = &inbox.Record{Event: e, State: inbox.Received}, &sync.Mutex{}, append(s.order, e.Key)
	return *s.records[e.Key], nil
}

func (s *events) Consume(ctx context.Context, key inbox.Key, apply func(context.Context, *tx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	s.mu.Lock()
	r, lock := s.records[key], s.locks[key]
	s.mu.Unlock()
	if r == nil {
		return inbox.Record{}, inbox.ErrMissing
	}
	lock.Lock()
	defer lock.Unlock()
	s.mu.Lock()
	next := *r
	s.mu.Unlock()
	if next.State == inbox.Processed {
		next.Replay = true
		return next, nil
	}
	next.Attempts++
	err := s.within(ctx, func(ctx context.Context, x *tx) (err error) {
		next.Result, err = apply(ctx, x, next.Event)
		return err
	})
	if err == nil {
		next.State = inbox.Processed
	} else {
		next.Result = inbox.Result{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	*r = next
	return next, err
}

func (s *events) Pending(_ context.Context, limit int) ([]inbox.Key, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.DeleteFunc(slices.Clone(s.order), func(k inbox.Key) bool { return s.records[k].State == inbox.Processed })
	slices.SortStableFunc(out, func(a, b inbox.Key) int { return s.records[a].Attempts - s.records[b].Attempts })
	return out[:min(limit, len(out))], nil
}

// A lock on a row that does not exist holds nobody back, so the same first
// payment is booked twice.
func TestPlaceholderBeforeLock(t *testing.T) {
	for placeholder, rule := range map[bool]string{true: "", false: "the second reader of a new subject waits for the first"} {
		s := &events{table: &table{rows: map[string]*row{}, placeholder: placeholder}, locks: map[inbox.Key]*sync.Mutex{}, records: map[inbox.Key]*inbox.Record{}, conflicts: map[inbox.Key]int{}}
		expect(t, inboxtest.Store[*tx]{
			Store: s, Within: s.within, Grace: 50 * time.Millisecond,
			Post: func(_ context.Context, x *tx, effect string) error { x.effects = append(x.effects, effect); return nil },
			Effects: func(context.Context) ([]string, error) {
				s.table.mu.Lock()
				defer s.table.mu.Unlock()
				return slices.Clone(s.effects), nil
			},
			Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return s.conflicts[key], nil },
		}, rule)
	}
}

type apply = func(context.Context, *inboxmem.Tx, inbox.Event) (inbox.Result, error)

type spoiled struct {
	*inboxmem.Store
	receive func(context.Context, inbox.Event) (inbox.Record, error)
	consume func(context.Context, inbox.Key, apply) (inbox.Record, error)
	pending func(context.Context, int) ([]inbox.Key, error)
	within  func(context.Context, func(context.Context, *inboxmem.Tx) error) error
}

func (s *spoiled) Receive(ctx context.Context, e inbox.Event) (inbox.Record, error) {
	return s.receive(ctx, e)
}
func (s *spoiled) Consume(ctx context.Context, key inbox.Key, do apply) (inbox.Record, error) {
	return s.consume(ctx, key, do)
}
func (s *spoiled) Pending(ctx context.Context, limit int) ([]inbox.Key, error) {
	return s.pending(ctx, limit)
}

// stored changes the fact that every transaction without an event leaves behind.
func stored(change func(*inbox.Fact)) func(*spoiled) {
	return func(s *spoiled) {
		s.within = func(ctx context.Context, do func(context.Context, *inboxmem.Tx) error) error {
			return s.Within(ctx, func(ctx context.Context, tx *inboxmem.Tx) error {
				if err := do(ctx, tx); err != nil {
					return err
				}
				f, err := tx.Fact(ctx, "payout:sim:replay")
				change(&f)
				return errors.Join(err, tx.SetFact(ctx, f))
			})
		}
	}
}

func TestStoreDefects(t *testing.T) {
	for name, c := range map[string]struct {
		rule  string
		spoil func(*spoiled)
	}{
		"sound": {"", func(*spoiled) {}},
		"encoded secret": {"an event comes back complete", func(s *spoiled) {
			s.receive = func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				e.Counterparty = ports.NewSecret(e.Counterparty.String()) // What a JSON column would hold.
				return s.Store.Receive(ctx, e)
			}
		}},
		"reformatted evidence": {"an event comes back complete", func(s *spoiled) {
			s.receive = func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				e.Raw = []byte(strings.TrimSpace(string(e.Raw)))
				return s.Store.Receive(ctx, e)
			}
		}},
		"encoded seals": {"a fact comes back complete", stored(func(f *inbox.Fact) {
			f.Content = maps.Clone(f.Content)
			for name, seal := range f.Content {
				seal.Sum = ports.NewSecret(seal.Sum.String())
				f.Content[name] = seal
			}
		})},
		"rounded time":          {"a fact comes back complete", stored(func(f *inbox.Fact) { f.At = f.At.Truncate(time.Second) })},
		"forgotten cost time":   {"a fact comes back complete", stored(func(f *inbox.Fact) { f.CostAt = time.Time{} })},
		"forgotten cost state":  {"a fact comes back complete", stored(func(f *inbox.Fact) { f.CostStage = inbox.None })},
		"forgotten cost amount": {"a fact comes back complete", stored(func(f *inbox.Fact) { f.CostProgress = f.Progress })},
		"forgotten conflicts":   {"a fact comes back complete", stored(func(f *inbox.Fact) { f.CostConflicts = nil })},
		"forgotten mark":        {"a fact comes back complete", stored(func(f *inbox.Fact) { f.Unverified, f.Registered = false, false })},
		"forgotten content": {"an event comes back complete", func(s *spoiled) {
			s.receive = func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				e.Content = nil
				return s.Store.Receive(ctx, e)
			}
		}},
		"replay runs the handler": {"a replay has no effect", func(s *spoiled) {
			s.consume = func(ctx context.Context, key inbox.Key, do apply) (inbox.Record, error) {
				r, err := s.Store.Consume(ctx, key, do)
				if r.Replay {
					err = s.Within(ctx, func(_ context.Context, tx *inboxmem.Tx) error { tx.Post(r.Event.Fact.Subject); return nil })
				}
				return r, err
			}
		}},
		"conflict accepted": {"recorded as a conflict", func(s *spoiled) {
			s.receive = func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				r, err := s.Store.Receive(ctx, e)
				if errors.Is(err, inbox.ErrConflict) {
					err = nil
				}
				return r, err
			}
		}},
		"failure commits": {"a failed attempt leaves nothing behind", func(s *spoiled) {
			s.consume = func(ctx context.Context, key inbox.Key, do apply) (inbox.Record, error) {
				r, err := s.Store.Consume(ctx, key, do)
				if err != nil && r.State == inbox.Received {
					_ = s.Within(ctx, func(ctx context.Context, tx *inboxmem.Tx) error { _, _ = do(ctx, tx, r.Event); return nil })
				}
				return r, err
			}
		}},
		"attempts ignored": {"the least tried event comes first", func(s *spoiled) {
			s.pending = func(ctx context.Context, _ int) ([]inbox.Key, error) {
				keys, err := s.Store.Pending(ctx, 10)
				slices.Reverse(keys)
				return keys, err
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m := inboxmem.New()
			s := &spoiled{m, m.Receive, m.Consume, m.Pending, m.Within}
			c.spoil(s)
			expect(t, inboxtest.Store[*inboxmem.Tx]{
				Store: s, Within: s.within, Grace: time.Millisecond,
				Post:      func(_ context.Context, tx *inboxmem.Tx, effect string) error { tx.Post(effect); return nil },
				Effects:   func(context.Context) ([]string, error) { return m.Effects(), nil },
				Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return m.Conflicts(key), nil },
			}, c.rule)
		})
	}
}

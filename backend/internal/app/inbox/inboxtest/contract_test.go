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
	unguarded   bool // Nobody waits for a name.
	asked       map[inbox.Lookup]int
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
	asked   map[inbox.Lookup]int
}

func (x *tx) Fact(_ context.Context, subject string) (inbox.Fact, error) {
	if f, ok := x.staged[subject]; ok {
		return f, nil
	}
	x.table.mu.Lock()
	missing := x.table.rows[subject] == nil && !x.table.placeholder
	x.table.mu.Unlock()
	if missing {
		return inbox.Fact{Subject: subject}, nil // SELECT … FOR UPDATE found no row and locked nothing.
	}
	f := x.lock(subject).fact
	f.Subject = subject
	return f, nil
}

func (x *tx) lock(name string) *row {
	x.table.mu.Lock()
	r := x.table.rows[name]
	if r == nil {
		r = &row{}
		x.table.rows[name] = r
	}
	x.table.mu.Unlock()
	if x.held[name] == nil {
		r.lock.Lock()
		x.held[name] = r
	}
	return r
}

func (x *tx) Guard(_ context.Context, name string) error {
	if !x.table.unguarded {
		x.lock("name " + name)
	}
	return nil
}

// Trigger has one lock for all questions.
func (x *tx) Trigger(_ context.Context, q inbox.Lookup, room int) (bool, error) {
	x.lock("questions")
	if x.asked == nil {
		x.asked = maps.Clone(x.table.asked)
	}
	plain, recorded := q, q
	plain.Recorded, recorded.Recorded = false, true
	n, open := x.asked[plain]+x.asked[recorded], 0
	for other := range x.asked {
		if plain.Reference, plain.Transfer = other.Reference, other.Transfer; other == plain {
			open++
		}
	}
	if n == 0 && !q.Recorded && open >= room {
		return false, nil
	}
	plain.Reference, plain.Transfer = q.Reference, q.Transfer
	if q.Recorded || x.asked[recorded] > 0 {
		delete(x.asked, plain)
		plain.Recorded = true
	}
	x.asked[plain] = n + 1
	return true, nil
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
	if x.asked != nil {
		t.asked = x.asked
	}
	return nil
}

// events keeps its event rows in the memory store and its facts in the table.
type events struct {
	*table
	*inboxmem.Store
}

func (s *events) Consume(ctx context.Context, key inbox.Key, apply func(context.Context, *tx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	return s.Store.Consume(ctx, key, func(ctx context.Context, _ *inboxmem.Tx, e inbox.Event) (out inbox.Result, err error) {
		err = s.within(ctx, func(ctx context.Context, x *tx) (err error) {
			out, err = apply(ctx, x, e)
			return err
		})
		return out, err
	})
}

// policy waits for hours, and only the test moves the clock.
var policy = inbox.Retry{Limit: 3, First: time.Hour, Max: 6 * time.Hour, Lease: 2 * time.Hour}

type clock struct{ now time.Time }

func (c *clock) store(retry inbox.Retry) *inboxmem.Store {
	c.now = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	return inboxmem.NewRetrying(retry, func() time.Time { return c.now })
}

func (c *clock) later(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

// A lock on a row that does not exist holds nobody back, so the same first
// payment is booked twice. A name that nobody waits for helps as little.
func TestPlaceholderBeforeLock(t *testing.T) {
	for how, rule := range map[[2]bool]string{{true, false}: "", {false, false}: "the second reader of a new subject waits for the first", {true, true}: "one name lets one transaction in at a time"} {
		c := &clock{}
		s := &events{&table{rows: map[string]*row{}, placeholder: how[0], unguarded: how[1], asked: map[inbox.Lookup]int{}}, c.store(policy)}
		expect(t, inboxtest.Store[*tx]{
			Store: s, Within: s.within, Grace: 50 * time.Millisecond, Retry: policy, Later: c.later,
			Post: func(_ context.Context, x *tx, effect string) error { x.effects = append(x.effects, effect); return nil },
			Effects: func(context.Context) ([]string, error) {
				s.mu.Lock()
				defer s.mu.Unlock()
				return slices.Clone(s.effects), nil
			},
			Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return s.Conflicts(key), nil },
			Questions: func(_ context.Context, q inbox.Lookup) (int, error) {
				s.mu.Lock()
				defer s.mu.Unlock()
				return reasons(s.asked, q), nil
			},
		}, rule)
	}
}

// reasons finds the question whether it is recorded or not.
func reasons(all map[inbox.Lookup]int, q inbox.Lookup) (n int) {
	for _, q.Recorded = range []bool{false, true} {
		n += all[q]
	}
	return n
}

// loose is a transaction that treats questions in its own way.
type loose struct {
	*inboxmem.Tx
	trigger func(*inboxmem.Tx, inbox.Lookup, int) (bool, error)
}

func (x loose) Trigger(_ context.Context, q inbox.Lookup, room int) (bool, error) {
	return x.trigger(x.Tx, q, room)
}

type shop struct {
	*inboxmem.Store
	trigger func(*inboxmem.Tx, inbox.Lookup, int) (bool, error)
}

func (s shop) Consume(ctx context.Context, key inbox.Key, do func(context.Context, loose, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	return s.Store.Consume(ctx, key, func(ctx context.Context, x *inboxmem.Tx, e inbox.Event) (inbox.Result, error) {
		return do(ctx, loose{x, s.trigger}, e)
	})
}

func (s shop) within(ctx context.Context, do func(context.Context, loose) error) error {
	return s.Within(ctx, func(ctx context.Context, x *inboxmem.Tx) error { return do(ctx, loose{x, s.trigger}) })
}

func TestQuestionDefects(t *testing.T) {
	ask := func(x *inboxmem.Tx, q inbox.Lookup, room int) (bool, error) { return x.Trigger(t.Context(), q, room) }
	for rule, trigger := range map[string]func(*inboxmem.Tx, inbox.Lookup, int) (bool, error){
		"":                         ask,
		"every reason counts":      func(*inboxmem.Tx, inbox.Lookup, int) (bool, error) { return true, nil },
		"without room no question": func(x *inboxmem.Tx, q inbox.Lookup, _ int) (bool, error) { return ask(x, q, 100) },
		"there is always room for a record": func(x *inboxmem.Tx, q inbox.Lookup, room int) (bool, error) {
			q.Recorded = false
			return ask(x, q, room)
		},
		"each provider, environment and kind has its own room": func(x *inboxmem.Tx, q inbox.Lookup, room int) (bool, error) {
			q.Kind = ports.EventTransfer
			return ask(x, q, room)
		},
	} {
		now := &clock{}
		s := shop{now.store(policy), trigger}
		expect(t, inboxtest.Store[loose]{
			Store: s, Within: s.within, Grace: time.Millisecond, Retry: policy, Later: now.later,
			Post:      func(_ context.Context, x loose, effect string) error { x.Post(effect); return nil },
			Effects:   func(context.Context) ([]string, error) { return s.Effects(), nil },
			Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return s.Conflicts(key), nil },
			Questions: func(_ context.Context, q inbox.Lookup) (int, error) { return reasons(s.Questions(), q), nil },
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
	claim   func(context.Context, int) ([]inbox.Key, error)
	release func(context.Context, inbox.Key, string, string) error
	fail    func(context.Context, inbox.Key, int, error) (inbox.State, error)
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

func (s *spoiled) Claim(ctx context.Context, limit int) ([]inbox.Key, error) {
	return s.claim(ctx, limit)
}
func (s *spoiled) Release(ctx context.Context, key inbox.Key, by, reference string) error {
	return s.release(ctx, key, by, reference)
}

func (s *spoiled) Fail(ctx context.Context, key inbox.Key, attempt int, cause error) (inbox.State, error) {
	return s.fail(ctx, key, attempt, cause)
}

// failing gives every failed attempt another cause.
func failing(cause func(error) error) func(*spoiled) {
	return func(s *spoiled) {
		s.consume = func(ctx context.Context, key inbox.Key, do apply) (inbox.Record, error) {
			var original error
			r, err := s.Store.Consume(ctx, key, func(ctx context.Context, tx *inboxmem.Tx, e inbox.Event) (out inbox.Result, err error) {
				if out, original = do(ctx, tx, e); original != nil {
					err = cause(original)
				}
				return out, err
			})
			return r, errors.Join(err, original)
		}
	}
}

// stored changes the fact that every transaction without an event leaves behind.
func stored(change func(*inbox.Fact)) func(*spoiled) {
	return func(s *spoiled) {
		s.within = func(ctx context.Context, do func(context.Context, *inboxmem.Tx) error) error {
			return s.Within(ctx, func(ctx context.Context, tx *inboxmem.Tx) error {
				if err := do(ctx, tx); err != nil {
					return err
				}
				f, err := tx.Fact(ctx, "payout:sim:complete")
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
		"refusal without a cause": {"text that no column holds is invalid", func(s *spoiled) {
			s.receive = func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				r, err := s.Store.Receive(ctx, e)
				if errors.Is(err, inbox.ErrInvalid) {
					err = errors.New("22021")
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
		"one event for two workers": {"a claimed event is out of reach", func(s *spoiled) { s.claim = s.Store.Pending }},
		"claims for ever": {"a claim runs out", func(s *spoiled) {
			given := map[inbox.Key]bool{}
			s.claim = func(ctx context.Context, limit int) ([]inbox.Key, error) {
				keys, err := s.Store.Claim(ctx, limit)
				keys = slices.DeleteFunc(keys, func(k inbox.Key) bool { return given[k] })
				for _, k := range keys {
					given[k] = true
				}
				return keys, err
			}
		}},
		"gives up on a missing key": {"a failure has the right state", failing(func(error) error { return errors.New("failed") })},
		"never gives up":            {"a failure has the right state", failing(func(error) error { return inbox.ErrIncomparable })},
		"anybody reports": {"a late report leaves the lease to the newer attempt", func(s *spoiled) {
			s.fail = func(ctx context.Context, key inbox.Key, _ int, cause error) (state inbox.State, err error) {
				for attempt := range 9 {
					state, err = s.Store.Fail(ctx, key, attempt, cause)
				}
				return state, err
			}
		}},
		"release forgotten": {"a released event is due at once", func(s *spoiled) { s.release = func(context.Context, inbox.Key, string, string) error { return nil } }},
	} {
		t.Run(name, func(t *testing.T) {
			now := &clock{}
			m := now.store(policy)
			s := &spoiled{m, m.Receive, m.Consume, m.Pending, m.Within, m.Claim, m.Release, m.Fail}
			c.spoil(s)
			expect(t, inboxtest.Store[*inboxmem.Tx]{
				Store: s, Within: s.within, Grace: time.Millisecond, Retry: policy, Later: now.later,
				Post:      func(_ context.Context, tx *inboxmem.Tx, effect string) error { tx.Post(effect); return nil },
				Effects:   func(context.Context) ([]string, error) { return m.Effects(), nil },
				Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return m.Conflicts(key), nil },
				Questions: func(_ context.Context, q inbox.Lookup) (int, error) { return reasons(m.Questions(), q), nil },
			}, c.rule)
		})
	}
}

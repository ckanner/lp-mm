// Package inboxtest states what every inbox store must do. The memory store runs
// it now, and the PostgreSQL store runs the same suite against a real database.
package inboxtest

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Reporter is the part of testing.TB the suite needs.
type Reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// Store is one empty store under test. The suite reports every broken rule.
type Store[T inbox.Facts] struct {
	inbox.Store[T]
	// Within runs one transaction that belongs to no event.
	Within func(context.Context, func(context.Context, T) error) error
	// Post writes one business effect in the transaction. Effects lists the
	// committed ones in any order.
	Post      func(context.Context, T, string) error
	Effects   func(context.Context) ([]string, error)
	Conflicts func(context.Context, inbox.Key) (int, error)
	// Questions counts the committed reasons for an open question, or none.
	Questions func(context.Context, inbox.Lookup) (int, error)
	// Retry is the policy the store was opened with, in hours rather than seconds.
	// Later lets that much time pass for it.
	Retry inbox.Retry
	Later func(context.Context, time.Duration) error
	// Grace is how long a transaction stays open to see whether another one
	// waits for it. A store that does not lock is caught at once.
	Grace time.Duration
}

var at = time.Date(2026, 12, 23, 1, 0, 0, 123456000, time.UTC)

func sample(id string) inbox.Event {
	raw := []byte("{\"id\": \"" + id + "\"}\n") // Not canonical JSON: a store must keep the bytes.
	paid, _ := amount.Parse("600.000001", 6)
	gas, _ := ports.ParseMoney("ETH", "0.000000000000000001")
	return inbox.Event{
		Key: inbox.Key{Provider: "sim", EventID: id}, Digest: sha256.Sum256(raw), Raw: raw, Kind: ports.EventPayout, OccurredAt: at,
		Evidence: inbox.Evidence{Detail: map[string]string{"k": "v"}, Counterparty: ports.NewSecret("Ada"),
			Content: map[string]ports.Secret{"amount": ports.NewSecret("1000"), "counterparty": ports.NewSecret("ADA")},
			Fact:    inbox.Fact{Subject: "payout:sim:" + id, Stage: inbox.Final, Outcome: "PARTIAL", Progress: paid, Unverified: true, Cost: gas, At: at}},
	}
}

type suite[T inbox.Facts] struct {
	Reporter
	Store[T]
	merger *inbox.Merger[T]
}

func (s suite[T]) rule(ok bool, text string, seen ...any) {
	s.Helper()
	if !ok {
		s.Errorf("inbox store: %s, got %v", text, seen)
	}
}

func (s suite[T]) effects(ctx context.Context, name string) int {
	all, err := s.Effects(ctx)
	s.rule(err == nil, "effects are readable", err)
	return len(slices.DeleteFunc(all, func(e string) bool { return e != name }))
}

func (s suite[T]) known(ctx context.Context, subject string) (out inbox.Fact) {
	err := s.Within(ctx, func(ctx context.Context, tx T) (err error) {
		out, err = tx.Fact(ctx, subject)
		return err
	})
	s.rule(err == nil && out.Subject == subject, "a fact names its subject", out, err)
	return out
}

// apply records a fact and one effect named after the subject, as if the provider
// had been asked meanwhile. That is more than a message may do, and shows that
// everything written commits together.
func (s suite[T]) apply(ctx context.Context, tx T, e inbox.Event) (inbox.Result, error) {
	out, err := s.merger.Apply(ctx, tx, inbox.Source{Channel: inbox.Query, Reference: e.Key.EventID}, e.Evidence)
	out.Disposition = inbox.Triggered
	return out, err
}

func (h Store[T]) Run(ctx context.Context, r Reporter) {
	r.Helper()
	// A fixed key that protects nothing. A real one comes from the caller.
	sealer, invalid := inbox.NewSealer(inbox.SealKey{Version: 2, Secret: ports.NewSecret(strings.Repeat("inboxtest-", 4))})
	merger, err := inbox.NewMerger(sealer, func(ctx context.Context, tx T, c inbox.Change) (string, error) {
		return "ref-" + c.Source.Reference, h.Post(ctx, tx, c.After.Subject)
	}, func(context.Context, inbox.Incident) {})
	s := suite[T]{r, h, merger}
	s.rule(errors.Join(invalid, err) == nil, "the suite has a key", invalid, err)
	s.replay(ctx)
	s.refusals(ctx)
	s.failure(ctx)
	s.retries(ctx)
	s.fences(ctx)
	s.simultaneous(ctx)
	s.firstFacts(ctx)
	s.questions(ctx)
	s.guards(ctx)
}

// refusals sends text that a database cannot hold.
func (s suite[T]) refusals(ctx context.Context) {
	s.Helper()
	for name, change := range map[string]func(e *inbox.Event, text string){
		"provider": func(e *inbox.Event, text string) { e.Key.Provider += text }, "number": func(e *inbox.Event, text string) { e.Key.EventID += text },
		"kind": func(e *inbox.Event, text string) { e.Kind += ports.EventKind(text) }, "subject": func(e *inbox.Event, text string) { e.Fact.Subject += text },
	} {
		for _, text := range []string{"\x00", "\xff"} {
			e := sample("refused")
			change(&e, text)
			_, err := s.Receive(ctx, e)
			s.rule(errors.Is(err, inbox.ErrInvalid), "text that no column holds is invalid", name, err)
		}
	}
	keys, err := s.Pending(ctx, 10)
	s.rule(err == nil && len(keys) == 0, "a refused event leaves nothing behind", keys, err)
}

func (s suite[T]) replay(ctx context.Context) {
	s.Helper()
	e := sample("replay")
	_, err := s.Consume(ctx, e.Key, s.apply)
	s.rule(errors.Is(err, inbox.ErrMissing), "an unknown event is missing", err)
	stored, err := s.Receive(ctx, e)
	s.rule(err == nil && stored.State == inbox.Received && stored.Attempts == 0, "a new event is received", stored.State, err)
	var seen inbox.Event
	first, err := s.Consume(ctx, e.Key, func(ctx context.Context, tx T, e inbox.Event) (inbox.Result, error) {
		seen = e
		return s.apply(ctx, tx, e)
	})
	s.rule(seen.Key == e.Key && seen.Digest == e.Digest && string(seen.Raw) == string(e.Raw) && seen.Kind == e.Kind && seen.OccurredAt.Equal(e.OccurredAt) &&
		maps.Equal(seen.Detail, e.Detail) && seen.Counterparty == e.Counterparty && maps.Equal(seen.Content, e.Content) && seen.Fact.Equal(e.Fact), "an event comes back complete", seen.Key)
	want := inbox.Result{Disposition: inbox.Triggered, Reference: "ref-replay", Unverified: true}
	s.rule(err == nil && first.State == inbox.Processed && !first.Replay && first.Attempts == 1 && first.Result == want, "an event is processed", first.Result, err)
	fact := s.known(ctx, e.Fact.Subject)
	fact.Source, fact.CostAt, fact.Registered = inbox.Source{Channel: inbox.Query, Reference: "replay"}, at, true
	fact.CostStage, fact.CostProgress, fact.CostConflicts = inbox.Open, e.Fact.Cost.Value, []string{"b", "a"}
	s.keeps(ctx, fact)
	fact.Subject = "payout:sim:complete"
	amount := inbox.Seal{Version: 2, Sum: ports.NewSecret(strings.Repeat("1a", 32))}
	fact.Content = map[string]inbox.Seal{"amount": amount, "counterparty": {Version: 1, Sum: ports.NewSecret(strings.Repeat("2b", 32))}}
	s.keeps(ctx, fact)
	// A later cost and a seal under the next key replace what is stored.
	fact.Cost, fact.CostAt, fact.CostStage, fact.CostConflicts = ports.Money{Asset: "TRX"}, at.Add(time.Microsecond), inbox.Final, []string{"b", "a", "c"}
	fact.Content = map[string]inbox.Seal{"amount": amount, "counterparty": {Version: 2, Sum: ports.NewSecret(strings.Repeat("3c", 32))}, "network": amount}
	fact.Unverified, fact.Source = false, inbox.Source{Channel: inbox.Query}
	s.keeps(ctx, fact)

	again, err := s.Receive(ctx, e)
	s.rule(err == nil && again.State == inbox.Processed && again.Result == want, "an equal delivery returns the stored record", again.State, err)
	again, err = s.Consume(ctx, e.Key, s.apply)
	s.rule(err == nil && again.Replay && again.Result == want && again.Attempts == 1, "a replay returns the original result", again.Result, err)
	s.rule(s.effects(ctx, e.Fact.Subject) == 1, "a replay has no effect")

	altered := sample("replay")
	altered.Raw = []byte("other")
	altered.Digest = sha256.Sum256(altered.Raw)
	_, err = s.Receive(ctx, altered)
	n, failure := s.Conflicts(ctx, e.Key)
	s.rule(errors.Is(err, inbox.ErrConflict) && failure == nil && n == 1, "other content under one number is recorded as a conflict", n, err)
	again, err = s.Receive(ctx, e)
	s.rule(err == nil && again.Result == want && again.Event.Digest == e.Digest, "a conflict leaves the original alone", again.Result, err)
}

// keeps stores the fact and reads it in another transaction.
func (s suite[T]) keeps(ctx context.Context, fact inbox.Fact) {
	s.Helper()
	err := s.Within(ctx, func(ctx context.Context, tx T) error {
		_, err := tx.Fact(ctx, fact.Subject)
		return errors.Join(err, tx.SetFact(ctx, fact))
	})
	s.rule(err == nil && s.known(ctx, fact.Subject).Equal(fact), "a fact comes back complete", fact.Subject, err)
}

func (s suite[T]) failure(ctx context.Context) {
	s.Helper()
	e, other := sample("failure"), sample("waiting")
	for _, x := range []inbox.Event{e, other} {
		_, err := s.Receive(ctx, x)
		s.rule(err == nil, "a new event is received", err)
	}
	broken := errors.New("handler failed")
	r, err := s.Consume(ctx, e.Key, func(ctx context.Context, tx T, e inbox.Event) (inbox.Result, error) {
		out, err := s.apply(ctx, tx, e)
		return out, errors.Join(err, broken)
	})
	s.rule(errors.Is(err, broken) && r.State == inbox.Received && r.Attempts == 1, "a failed attempt is counted", r.State, r.Attempts, err)
	s.rule(s.effects(ctx, e.Fact.Subject) == 0 && s.known(ctx, e.Fact.Subject).Stage == inbox.None, "a failed attempt leaves nothing behind")
	keys, err := s.Pending(ctx, 1)
	s.rule(err == nil && slices.Equal(keys, []inbox.Key{other.Key}), "the least tried event comes first", keys, err)
	keys, err = s.Pending(ctx, 10)
	s.rule(err == nil && slices.Equal(keys, []inbox.Key{other.Key, e.Key}), "pending lists what is not processed", keys, err)
	r, err = s.Consume(ctx, e.Key, s.apply)
	s.rule(err == nil && !r.Replay && r.Attempts == 2 && s.effects(ctx, e.Fact.Subject) == 1, "a failed event can be finished", r.Attempts, err)
}

// claims lets some time pass and expects these events to be due.
func (s suite[T]) claims(ctx context.Context, wait time.Duration, limit int, text string, want ...inbox.Event) {
	s.Helper()
	late := s.Later(ctx, wait)
	keys, err := s.Claim(ctx, limit)
	s.rule(late == nil && err == nil && slices.EqualFunc(keys, want, func(k inbox.Key, e inbox.Event) bool { return k == e.Key }), text, keys, late, err)
}

func (s suite[T]) retries(ctx context.Context) {
	s.Helper()
	waiting, e, other := sample("waiting"), sample("retry"), sample("other") // The first one is left from the failures above.
	for _, x := range []inbox.Event{e, other} {
		_, err := s.Receive(ctx, x)
		s.rule(err == nil, "a new event is received", err)
	}
	s.claims(ctx, 0, 1, "a claim starts with the least tried event", waiting)
	s.claims(ctx, 0, 10, "a claimed event is out of reach", e, other)
	s.claims(ctx, 0, 10, "a claimed event is out of reach")
	s.claims(ctx, s.Retry.Lease, 10, "a claim runs out", waiting, e, other)
	for _, x := range []inbox.Event{waiting, other} {
		_, err := s.Consume(ctx, x.Key, s.apply)
		s.rule(err == nil, "a claimed event can be processed", err)
	}
	attempts := 0
	fail := func(cause error, want inbox.State) {
		s.Helper()
		attempts++
		r, err := s.Consume(ctx, e.Key, func(context.Context, T, inbox.Event) (inbox.Result, error) { return inbox.Result{}, cause })
		s.rule(errors.Is(err, cause) && r.State == want && r.Attempts == attempts && r.Event.Fact.Subject == e.Fact.Subject, "a failure has the right state", r.State, r.Attempts, err)
	}
	broken := errors.New("handler failed")
	fail(broken, inbox.Received)
	first := s.Retry.Delay(1)
	s.claims(ctx, first/2, 10, "a failed event waits")
	s.claims(ctx, first/2, 10, "a failed event is due again", e)
	fail(&inbox.Incomparable{Subject: e.Fact.Subject}, inbox.Received)
	s.claims(ctx, first, 10, "the wait grows with every attempt")
	s.claims(ctx, s.Retry.Delay(2)-first, 10, "a failed event is due again", e)
	for range s.Retry.Limit {
		fail(&inbox.Incomparable{Subject: e.Fact.Subject}, inbox.Received) // Not the fault of the event.
	}
	for range s.Retry.Limit - 2 {
		fail(broken, inbox.Received)
	}
	fail(broken, inbox.Suspended)
	s.claims(ctx, s.Retry.Max, 10, "a suspended event is not claimed")
	r, err := s.Consume(ctx, e.Key, s.apply)
	s.rule(errors.Is(err, inbox.ErrSuspended) && r.State == inbox.Suspended && r.Attempts == attempts && s.effects(ctx, e.Fact.Subject) == 0, "a suspended event waits for a person", r.State, r.Attempts, err)
	r, err = s.Receive(ctx, e)
	s.rule(err == nil && r.State == inbox.Suspended, "an equal delivery returns the stored record", r.State, err)

	err = s.Release(ctx, inbox.Key{Provider: "sim", EventID: "nobody"}, "operator", "case-1")
	s.rule(errors.Is(err, inbox.ErrMissing), "an unknown event is missing", err)
	err = s.Release(ctx, other.Key, "operator", "case-1")
	s.rule(errors.Is(err, inbox.ErrInvalid), "a processed event cannot be released", err)
	err = s.Release(ctx, e.Key, "operator", "case-1")
	s.rule(err == nil, "a suspended event can be released", err)
	s.claims(ctx, 0, 10, "a released event is due at once", e)
	fail(broken, inbox.Received) // It has all its attempts again.
	r, err = s.Consume(ctx, e.Key, s.apply)
	s.rule(err == nil && r.State == inbox.Processed && r.Attempts == attempts+1 && s.effects(ctx, e.Fact.Subject) == 1, "a released event can be finished", r.State, r.Attempts, err)
	s.claims(ctx, s.Retry.Max, 10, "a processed event is not claimed")
}

var errDead = errors.New("the process is gone")

// dies runs one attempt that never comes back, as if its process had ended.
func (s suite[T]) dies(ctx context.Context, e inbox.Event) {
	s.Helper()
	defer func() { s.rule(recover() == errDead, "an attempt runs the handler") }()
	_, _ = s.Consume(ctx, e.Key, func(context.Context, T, inbox.Event) (inbox.Result, error) { panic(errDead) })
}

// fences lets an attempt report its failure after another one has taken over.
func (s suite[T]) fences(ctx context.Context) {
	s.Helper()
	e, broken, missing := sample("fenced"), errors.New("handler failed"), &inbox.Incomparable{}
	_, err := s.Receive(ctx, e)
	s.rule(err == nil, "a new event is received", err)
	s.dies(ctx, e)
	s.claims(ctx, 0, 10, "an attempt under way is out of reach")
	s.claims(ctx, s.Retry.Lease, 10, "an attempt that never came back is due after its lease", e)
	s.dies(ctx, e)
	reports := func(attempt int, cause error, want inbox.State) {
		s.Helper()
		state, err := s.Fail(ctx, e.Key, attempt, cause)
		s.rule(err == nil && state == want, "a report returns the state of the event", state, err)
	}
	fails := func(attempts int, want inbox.State, text string) {
		s.Helper()
		r, err := s.Consume(ctx, e.Key, func(context.Context, T, inbox.Event) (inbox.Result, error) { return inbox.Result{}, broken })
		s.rule(errors.Is(err, broken) && r.State == want && r.Attempts == attempts, text, r.State, r.Attempts, err)
	}
	for range s.Retry.Limit {
		reports(1, broken, inbox.Received)
	}
	fails(2, inbox.Received, "a late report leaves the lease to the newer attempt")
	reports(2, missing, inbox.Received)
	reports(2, missing, inbox.Received) // As after a commit whose end was unknown.
	s.claims(ctx, s.Retry.Delay(2), 10, "a failed event is due again", e)
	for i := 2; i < s.Retry.Limit; i++ {
		fails(i+1, inbox.Received, "a failure has the right state")
	}
	fails(s.Retry.Limit+1, inbox.Suspended, "a missing key is given back once") // The first one is still counted.
	reports(s.Retry.Limit+1, missing, inbox.Suspended)
	_, err = s.Fail(ctx, inbox.Key{Provider: "sim", EventID: "nobody"}, 1, broken)
	s.rule(errors.Is(err, inbox.ErrMissing), "an unknown event is missing", err)

	fatal := sample("fatal")
	_, err = s.Receive(ctx, fatal)
	for range s.Retry.Limit {
		s.dies(ctx, fatal)
		err = errors.Join(err, s.Later(ctx, s.Retry.Lease))
	}
	r, last := s.Consume(ctx, fatal.Key, s.apply)
	s.rule(err == nil && errors.Is(last, inbox.ErrSuspended) && r.State == inbox.Suspended && r.Attempts == s.Retry.Limit, "an event that ends every attempt is suspended", r.State, r.Attempts, err, last)
}

func (s suite[T]) simultaneous(ctx context.Context) {
	s.Helper()
	e := sample("simultaneous")
	records, failures := make([]inbox.Record, 8), make([]error, 8)
	var wait sync.WaitGroup
	for i := range records {
		wait.Go(func() {
			_, received := s.Receive(ctx, e)
			r, err := s.Consume(ctx, e.Key, s.apply)
			records[i], failures[i] = r, errors.Join(received, err)
		})
	}
	wait.Wait()
	firsts := 0
	for _, r := range records {
		if !r.Replay {
			firsts++
		}
	}
	s.rule(errors.Join(failures...) == nil && firsts == 1 && s.effects(ctx, e.Fact.Subject) == 1, "simultaneous deliveries take effect once", firsts, errors.Join(failures...))
}

// firstFacts opens two transactions about a subject nobody has heard of. The
// second must wait for the first, although there is no row to lock yet.
func (s suite[T]) firstFacts(ctx context.Context) {
	s.Helper()
	e := sample("first")
	read, looked := make(chan struct{}), make(chan struct{})
	opened, seen := sync.OnceFunc(func() { close(read) }), sync.OnceFunc(func() { close(looked) })
	merge := func(ctx context.Context, tx T, from inbox.Channel) error {
		_, err := s.merger.Apply(ctx, tx, inbox.Source{Channel: from}, e.Evidence)
		return err
	}
	var failures [2]error
	var wait sync.WaitGroup
	wait.Go(func() {
		defer opened() // Also if the transaction never started.
		failures[0] = s.Within(ctx, func(ctx context.Context, tx T) error {
			_, err := tx.Fact(ctx, e.Fact.Subject)
			opened()
			select {
			case <-looked:
			case <-time.After(s.Grace):
			}
			return errors.Join(err, merge(ctx, tx, inbox.Response))
		})
	})
	<-read
	var second inbox.Fact
	wait.Go(func() {
		defer seen()
		failures[1] = s.Within(ctx, func(ctx context.Context, tx T) (err error) {
			second, err = tx.Fact(ctx, e.Fact.Subject)
			seen()
			return errors.Join(err, merge(ctx, tx, inbox.Query))
		})
	})
	wait.Wait()
	s.rule(errors.Join(failures[:]...) == nil, "both observations are merged", failures)
	s.rule(second.Stage == inbox.Final && s.effects(ctx, e.Fact.Subject) == 1, "the second reader of a new subject waits for the first", second.Stage)
}

func about(reference string, recorded bool) inbox.Lookup {
	return inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer, Reference: reference, Recorded: recorded,
		Transfer: ports.TransferID{Env: "sandbox", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: reference}}
}

// asks triggers one question in a transaction of its own.
func (s suite[T]) asks(ctx context.Context, q inbox.Lookup, room int, then error) (noted bool, err error) {
	err = s.Within(ctx, func(ctx context.Context, tx T) (err error) {
		noted, err = tx.Trigger(ctx, q, room)
		return errors.Join(err, then)
	})
	return noted, err
}

func (s suite[T]) open(ctx context.Context, q inbox.Lookup) int {
	n, err := s.Questions(ctx, q)
	s.rule(err == nil, "questions are readable", err)
	return n
}

// questions counts every reason to ask once, and leaves room for what matters.
func (s suite[T]) questions(ctx context.Context) {
	s.Helper()
	broken := errors.New("handler failed")
	first, second, third := about("q1", false), about("q2", false), about("q3", false)
	_, err := s.asks(ctx, first, 2, broken)
	s.rule(errors.Is(err, broken) && s.open(ctx, first) == 0, "a failed attempt asks nothing", err)
	for i := range 3 {
		noted, err := s.asks(ctx, first, 1, nil)
		s.rule(err == nil && noted && s.open(ctx, first) == i+1, "every reason counts, also when there is no more room", noted, s.open(ctx, first), err)
	}
	noted, err := s.asks(ctx, second, 1, nil)
	s.rule(err == nil && !noted && s.open(ctx, second) == 0, "without room no question is opened", noted, err)
	for _, change := range []func(*inbox.Lookup){func(q *inbox.Lookup) { q.Provider = "other" }, func(q *inbox.Lookup) { q.Environment = "production" }, func(q *inbox.Lookup) { q.Kind, q.Transfer = ports.EventPayout, ports.TransferID{} }} {
		q := second
		change(&q)
		noted, err = s.asks(ctx, q, 1, nil)
		s.rule(err == nil && noted && s.open(ctx, q) == 1 && s.open(ctx, second) == 0, "each provider, environment and kind has its own room", noted, err)
	}
	second.Recorded = true
	noted, err = s.asks(ctx, second, 0, nil)
	s.rule(err == nil && noted && s.open(ctx, second) == 1, "there is always room for a record", noted, err)
	// A record that turns up later frees the room of its question.
	first.Recorded = true
	noted, err = s.asks(ctx, first, 0, nil)
	s.rule(err == nil && noted && s.open(ctx, first) == 4, "every reason counts, also when there is no more room", noted, s.open(ctx, first), err)
	first.Recorded = false
	_, again := s.asks(ctx, first, 0, nil)
	noted, err = s.asks(ctx, third, 1, nil)
	s.rule(errors.Join(again, err) == nil && noted && s.open(ctx, third) == 1, "a recorded question takes no room", noted, again, err)

	many, failures := about("q4", true), make([]error, 8)
	var wait sync.WaitGroup
	for i := range failures {
		wait.Go(func() { _, failures[i] = s.asks(ctx, many, 0, nil) })
	}
	wait.Wait()
	s.rule(errors.Join(failures...) == nil && s.open(ctx, many) == len(failures), "simultaneous reasons all count", s.open(ctx, many), errors.Join(failures...))
}

// guards opens two transactions with the same name and lets the first one write
// only after the second one had time to read.
func (s suite[T]) guards(ctx context.Context) {
	s.Helper()
	e := sample("guarded")
	held, looked := make(chan struct{}), make(chan struct{})
	opened, seen := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(looked) })
	var failures [2]error
	var wait sync.WaitGroup
	wait.Go(func() {
		defer opened()
		failures[0] = s.Within(ctx, func(ctx context.Context, tx T) error {
			err := tx.Guard(ctx, "guarded")
			opened()
			select {
			case <-looked:
			case <-time.After(s.Grace):
			}
			_, wrong := s.merger.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, e.Evidence)
			return errors.Join(err, wrong)
		})
	})
	<-held
	var second inbox.Fact
	wait.Go(func() {
		defer seen()
		failures[1] = s.Within(ctx, func(ctx context.Context, tx T) error {
			err := tx.Guard(ctx, "guarded")
			var wrong error
			second, wrong = tx.Fact(ctx, e.Fact.Subject)
			seen()
			return errors.Join(err, wrong)
		})
	})
	wait.Wait()
	s.rule(errors.Join(failures[:]...) == nil && second.Stage == inbox.Final, "one name lets one transaction in at a time", second.Stage, failures)
}

// Package inboxtest states what every inbox store must do. The memory store runs
// it now, and the PostgreSQL store runs the same suite against a real database.
package inboxtest

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"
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
			Fact: inbox.Fact{Subject: "payout:sim:" + id, Stage: inbox.Final, Outcome: "PARTIAL", Content: ports.Fingerprint("c", id), Proof: ports.Fingerprint("p", id),
				Progress: paid, Cost: gas, At: at}},
	}
}

func equal(a, b inbox.Fact) bool {
	same := a.At.Equal(b.At)
	a.At, b.At = time.Time{}, time.Time{}
	return same && a == b
}

type suite[T inbox.Facts] struct {
	Reporter
	Store[T]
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

// apply records the fact and one effect named after the subject.
func (s suite[T]) apply(ctx context.Context, tx T, e inbox.Event) (inbox.Result, error) {
	return inbox.Apply(ctx, tx, inbox.Source{Channel: inbox.Webhook, Reference: e.Key.EventID}, e.Evidence,
		func(ctx context.Context, tx T, c inbox.Change) (string, error) {
			return "ref-" + e.Key.EventID, s.Post(ctx, tx, c.After().Subject)
		})
}

func (h Store[T]) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite[T]{r, h}
	s.replay(ctx)
	s.failure(ctx)
	s.simultaneous(ctx)
	s.firstFacts(ctx)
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
		maps.Equal(seen.Detail, e.Detail) && seen.Counterparty == e.Counterparty && equal(seen.Fact, e.Fact), "an event comes back complete", seen.Key)
	want := inbox.Result{Disposition: inbox.Applied, Reference: "ref-replay"}
	s.rule(err == nil && first.State == inbox.Processed && !first.Replay && first.Attempts == 1 && first.Result == want, "an event is processed", first.Result, err)
	e.Fact.Source = inbox.Source{Channel: inbox.Webhook, Reference: "replay"}
	s.rule(equal(s.known(ctx, e.Fact.Subject), e.Fact), "a fact comes back complete")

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
		_, err := inbox.Apply(ctx, tx, inbox.Source{Channel: from}, e.Evidence, func(ctx context.Context, tx T, c inbox.Change) (string, error) {
			return "", s.Post(ctx, tx, c.After().Subject)
		})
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

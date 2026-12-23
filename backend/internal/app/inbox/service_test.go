package inbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func dec(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.Parse(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestMerge(t *testing.T) {
	none := Fact{Subject: "payout:P1"}
	fact := func(stage Stage, outcome, progress string) Fact {
		return Fact{Subject: "payout:P1", Stage: stage, Outcome: outcome, Progress: dec(t, progress), At: time.Unix(1, 0)}
	}
	change := func(f Fact, edit func(*Fact)) Fact { edit(&f); return f }
	content := func(f *Fact) { f.Content = ports.Fingerprint("other") }
	proof := func(f *Fact) { f.Proof = ports.Fingerprint("other") }
	dearer := func(f *Fact) { f.Cost = ports.Money{Asset: "TRX", Value: dec(t, "3")} }
	earlier := func(f *Fact) { dearer(f); f.At = time.Unix(0, 0) }
	elsewhere := func(f *Fact) { f.Source, f.At = Source{Query, "q"}, time.Unix(0, 0) }
	accepted, part, most := fact(Open, "ACCEPTED", "0"), fact(Open, "PARTIAL", "600"), fact(Open, "PARTIAL", "700")
	paid, failed, partial := fact(Final, "SUCCEEDED", "1000"), fact(Final, "FAILED_UNPAID", "0"), fact(Final, "PARTIAL", "600")
	for _, c := range []struct {
		known, next Fact
		want        Disposition
	}{
		{none, accepted, Applied}, {none, paid, Applied}, {none, failed, Applied}, {none, none, Stale},
		{accepted, part, Applied}, {part, most, Applied}, {part, partial, Applied}, {part, paid, Applied}, {accepted, failed, Applied},
		{accepted, accepted, Unchanged}, {paid, paid, Unchanged},
		{part, accepted, Stale}, {most, part, Stale}, {part, none, Stale}, {part, fact(Open, "OTHER", "600"), Stale},
		{paid, accepted, Stale}, {paid, part, Stale}, {failed, accepted, Stale}, {partial, part, Stale}, {paid, none, Stale},
		{paid, failed, Divergent}, {failed, paid, Divergent}, {partial, paid, Divergent},
		{part, failed, Divergent}, {most, partial, Divergent}, // Money that was proven paid cannot become unpaid.
		{failed, part, Divergent}, {partial, most, Divergent}, // Money moved after the case was closed.
		// Changed content is never merely late or unchanged.
		{accepted, change(accepted, content), Divergent}, {accepted, change(paid, content), Divergent}, {part, change(accepted, content), Divergent},
		{paid, change(paid, content), Divergent}, {paid, change(accepted, content), Divergent}, {paid, change(paid, proof), Divergent},
		{none, change(paid, content), Applied}, {part, change(none, content), Stale},
		// Only the channel cost differs.
		{paid, change(paid, dearer), CostAdjusted}, {part, change(part, dearer), CostAdjusted}, {change(paid, dearer), paid, CostAdjusted},
		{paid, change(paid, earlier), Stale}, {paid, change(change(paid, dearer), proof), Divergent},
		{part, change(most, dearer), Applied}, {paid, change(part, dearer), Stale},
		{paid, change(paid, elsewhere), Unchanged}, // Where and when it was seen is no part of the fact.
	} {
		if got := Merge(c.known, c.next); got != c.want {
			t.Errorf("%v then %v: %s, want %s", c.known, c.next, got, c.want)
		}
	}
}

func event(t *testing.T, id, body string, stage Stage, outcome, progress string) Event {
	t.Helper()
	return Event{Key: Key{"simva", id}, Digest: sha256.Sum256([]byte(body)), Raw: []byte(body), Kind: ports.EventPayout,
		Evidence: Evidence{Fact: Fact{Subject: "payout:P1", Stage: stage, Outcome: outcome, Progress: dec(t, progress)}, Detail: map[string]string{"payout_id": "P1"}}}
}

func post(_ context.Context, tx *MemoryTx, c Change) (string, error) {
	tx.Post(string(c.Disposition) + ":" + c.After().Outcome)
	return "J-" + c.After().Source.Reference, nil
}

func TestReplayAndConflict(t *testing.T) {
	m := NewMemory()
	s := New(m, post)
	e := event(t, "e1", "one", Final, "SUCCEEDED", "1000")
	first, err := s.Accept(t.Context(), e)
	if err != nil || first.Replay || first.State != Processed || first.Result != (Result{Applied, "J-e1"}) {
		t.Fatal(first.Result, err)
	}
	again, err := s.Accept(t.Context(), e)
	if err != nil || !again.Replay || again.Result != first.Result || again.Attempts != 1 {
		t.Fatal("a replay must return the original result", again.Result, err)
	}
	// The number is reused for a different amount, with a genuine signature.
	forged := event(t, "e1", "two", Final, "SUCCEEDED", "9000")
	for n := range 2 {
		if r, err := s.Accept(t.Context(), forged); !errors.Is(err, ErrConflict) || r.State != "" || m.Conflicts(e.Key) != n+1 {
			t.Fatal(r.Result, err, m.Conflicts(e.Key))
		}
	}
	if again, err = s.Accept(t.Context(), e); err != nil || again.Result != first.Result || again.Event.Fact.Progress != dec(t, "1000") {
		t.Fatal("the conflict replaced the original", again.Result, err)
	}
	// The unique key covers both columns.
	other := event(t, "e1", "two", Final, "SUCCEEDED", "1000")
	other.Key.Provider = "simcobo"
	if r, err := s.Accept(t.Context(), other); err != nil || r.Result.Disposition != Unchanged {
		t.Fatal(r.Result, err)
	}
	if got := m.Effects(); !slices.Equal(got, []string{"APPLIED:SUCCEEDED"}) {
		t.Fatal(got)
	}
}

// Every order of the same four events ends in the same state and one payment.
func TestAnyOrder(t *testing.T) {
	events := []Event{
		event(t, "e1", "1", Open, "ACCEPTED", "0"), event(t, "e2", "2", Open, "PARTIAL", "600"),
		event(t, "e3", "3", Final, "SUCCEEDED", "1000"), event(t, "e4", "4", Final, "SUCCEEDED", "1000"),
	}
	var permute func(done, rest []Event)
	runs := 0
	permute = func(done, rest []Event) {
		if len(rest) == 0 {
			runs++
			m := NewMemory()
			s := New(m, post)
			for _, e := range done {
				if _, err := s.Accept(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			}
			settled := 0
			for _, effect := range m.Effects() {
				if strings.HasPrefix(effect, "DIVERGENT") {
					t.Fatal("late is not contradictory", m.Effects())
				}
				if effect == "APPLIED:SUCCEEDED" {
					settled++
				}
			}
			if m.facts["payout:P1"].essence() != events[2].Fact || settled != 1 {
				t.Fatal("a late event moved the final state", m.facts, m.Effects())
			}
			return
		}
		for i := range rest {
			next := append(slices.Clone(rest[:i]), rest[i+1:]...)
			permute(append(slices.Clone(done), rest[i]), next)
		}
	}
	permute(nil, events)
	if runs != 24 {
		t.Fatal(runs)
	}
}

func TestDivergenceKeepsTheKnownFact(t *testing.T) {
	m := NewMemory()
	s := New(m, post)
	for _, e := range []Event{event(t, "e1", "1", Final, "SUCCEEDED", "1000"), event(t, "e2", "2", Final, "FAILED_UNPAID", "0")} {
		if _, err := s.Accept(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if m.facts["payout:P1"].Outcome != "SUCCEEDED" || !slices.Equal(m.Effects(), []string{"APPLIED:SUCCEEDED", "DIVERGENT:FAILED_UNPAID"}) {
		t.Fatal(m.facts, m.Effects())
	}
}

func TestFailureIsRetriedOnce(t *testing.T) {
	m := NewMemory()
	broken := errors.New("ledger unavailable")
	failing := true
	s := New(m, func(ctx context.Context, tx *MemoryTx, c Change) (string, error) {
		reference, _ := post(ctx, tx, c)
		if failing && c.After().Source.Reference != "e2" {
			return "", broken // After the write, so that the rollback matters.
		}
		return reference, nil
	})
	first := event(t, "e1", "1", Open, "ACCEPTED", "0")
	if r, err := s.Accept(t.Context(), first); !errors.Is(err, broken) || r.State != Received || r.Attempts != 1 {
		t.Fatal(r.State, err)
	}
	if len(m.Effects()) != 0 || len(m.facts) != 0 {
		t.Fatal("a failed attempt left something behind", m.Effects(), m.facts)
	}
	second := event(t, "e2", "2", Final, "SUCCEEDED", "1000")
	second.Fact.Subject = "payout:P2"
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := m.Receive(ctx, second); err != nil {
		t.Fatal(err)
	}
	cancel()
	// The least tried event comes first, and one failure does not block another.
	if keys, err := m.Pending(t.Context(), 1); err != nil || !slices.Equal(keys, []Key{second.Key}) {
		t.Fatal(keys, err)
	}
	if n, err := s.Resume(t.Context(), 10); n != 1 || !errors.Is(err, broken) || !strings.Contains(err.Error(), "simva/e1") {
		t.Fatal(n, err)
	}
	failing = false
	if r, err := s.Accept(t.Context(), first); err != nil || r.Replay || r.Attempts != 3 || r.Result.Reference != "J-e1" {
		t.Fatal("a repeated delivery must finish the event", r.Result, err)
	}
	if n, err := s.Resume(t.Context(), 10); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if got := m.Effects(); !slices.Equal(got, []string{"APPLIED:SUCCEEDED", "APPLIED:ACCEPTED"}) {
		t.Fatal(got)
	}
	if n, err := s.Resume(ctx, 10); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	if keys, _ := m.Pending(t.Context(), -1); len(keys) != 0 {
		t.Fatal(keys)
	}
}

func TestCanceledTransaction(t *testing.T) {
	m := NewMemory()
	ctx, cancel := context.WithCancel(t.Context())
	s := New(m, func(ctx context.Context, tx *MemoryTx, c Change) (string, error) {
		cancel()
		return post(ctx, tx, c)
	})
	e := event(t, "e1", "1", Final, "SUCCEEDED", "1000")
	if r, err := s.Accept(ctx, e); !errors.Is(err, context.Canceled) || r.State != Received || len(m.Effects()) != 0 {
		t.Fatal(r.State, err)
	}
	if _, err := s.Accept(ctx, e); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n, err := s.Resume(t.Context(), 1); n != 1 || err != nil || len(m.Effects()) != 1 {
		t.Fatal(n, err)
	}
	if _, err := m.Consume(t.Context(), Key{"simva", "none"}, s.apply); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

// broken stands for a database that fails while facts are read or written.
type broken struct{ read, write error }

func (b broken) Fact(context.Context, string) (Fact, error) { return Fact{}, b.read }
func (b broken) SetFact(context.Context, Fact) error        { return b.write }

func TestFactFailures(t *testing.T) {
	down := errors.New("connection lost")
	s := New[broken](nil, func(context.Context, broken, Change) (string, error) {
		t.Fatal("effect without a fact")
		return "", nil
	})
	for _, b := range []broken{{read: down}, {write: down}} {
		if r, err := s.apply(t.Context(), b, event(t, "e1", "1", Final, "SUCCEEDED", "1")); !errors.Is(err, down) || r != (Result{}) {
			t.Fatal(r, err)
		}
	}
}

func TestInvalidEvents(t *testing.T) {
	m := NewMemory()
	s := New(m, post)
	for name, change := range map[string]func(*Event){
		"provider": func(e *Event) { e.Key.Provider = "" }, "number": func(e *Event) { e.Key.EventID = "" },
		"subject": func(e *Event) { e.Fact.Subject = "" }, "digest": func(e *Event) { e.Raw = []byte("other") },
	} {
		e := event(t, "e1", "1", Final, "SUCCEEDED", "1")
		change(&e)
		if _, err := s.Accept(t.Context(), e); !errors.Is(err, ErrInvalid) || len(m.records) != 0 {
			t.Error(name, err)
		}
	}
	if out := fmt.Sprintf("%+v", event(t, "e1", "canary", Final, "SUCCEEDED", "1")); strings.Contains(out, "canary") {
		t.Fatal(out)
	}
}

func TestConcurrentDeliveries(t *testing.T) {
	m := NewMemory()
	s := New(m, post)
	e := event(t, "e1", "1", Final, "SUCCEEDED", "1000")
	results := make([]Record, 32)
	var wait sync.WaitGroup
	for i := range results {
		wait.Go(func() { results[i], _ = s.Accept(t.Context(), e) })
	}
	wait.Wait()
	firsts := 0
	for _, r := range results {
		if r.Result != (Result{Applied, "J-e1"}) {
			t.Fatal(r.Result)
		}
		if !r.Replay {
			firsts++
		}
	}
	if firsts != 1 || len(m.Effects()) != 1 {
		t.Fatal(firsts, m.Effects())
	}
}

// An observation needs a complete subject and a known origin. Only a webhook
// has an event number, and nobody has to invent one.
func TestApplyRefusesUnknownOrigin(t *testing.T) {
	m := NewMemory()
	apply := func(from Source, subject string) (out Result, err error) {
		e := event(t, "", "1", Final, "SUCCEEDED", "1")
		e.Fact.Subject = subject
		err = m.Within(t.Context(), func(ctx context.Context, tx *MemoryTx) error {
			out, err = Apply(ctx, tx, from, e.Evidence, post)
			return err
		})
		return out, err
	}
	for _, from := range []Source{{}, {Channel: "GUESS", Reference: "1"}, {Channel: Webhook}} {
		if r, err := apply(from, "payout:P1"); !errors.Is(err, ErrInvalid) || r != (Result{}) {
			t.Error("accepted", from, err)
		}
	}
	if _, err := apply(Source{Channel: Query}, ""); !errors.Is(err, ErrInvalid) || len(m.facts) != 0 || len(m.Effects()) != 0 {
		t.Fatal(err, m.facts)
	}
	for i, from := range []Source{{Channel: Response}, {Channel: Query}, {Channel: Statement}, {Webhook, "e1"}} {
		subject := fmt.Sprint("payout:P", i)
		if r, err := apply(from, subject); err != nil || r.Disposition != Applied || m.facts[subject].Source != from {
			t.Error("refused", from, err)
		}
	}
}

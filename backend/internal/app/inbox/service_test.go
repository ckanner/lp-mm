package inbox_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxmem"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Fixed keys that protect nothing. The real ones come from the caller.
func sealKey(version string) inbox.SealKey {
	return inbox.SealKey{Version: version, Secret: ports.NewSecret(strings.Repeat(version, 32))}
}

func sealer(current string, older ...string) *inbox.Sealer {
	var keys []inbox.SealKey
	for _, version := range older {
		keys = append(keys, sealKey(version))
	}
	return must(inbox.NewSealer(sealKey(current), keys...))
}

type memTx = *inboxmem.Tx

func service(m *inboxmem.Store, handle inbox.Handler[memTx]) *inbox.Service[memTx] {
	return inbox.New(m, inbox.NewMerger(sealer("k1"), handle))
}

// recorder applies queries directly and keeps what the handler was told.
type recorder struct {
	*testing.T
	*inboxmem.Store
	sealer  *inbox.Sealer
	changes []inbox.Change
}

func record(t *testing.T) *recorder {
	return &recorder{T: t, Store: inboxmem.New(), sealer: sealer("k1")}
}

func (r *recorder) try(from inbox.Channel, e inbox.Evidence) (out inbox.Result, err error) {
	merger := inbox.NewMerger(r.sealer, func(_ context.Context, _ memTx, c inbox.Change) (string, error) {
		r.changes = append(r.changes, c)
		return "J", nil
	})
	err = r.Within(r.Context(), func(ctx context.Context, tx memTx) error {
		out, err = merger.Apply(ctx, tx, inbox.Source{Channel: from}, e)
		return err
	})
	return out, err
}

func (r *recorder) apply(e inbox.Evidence) inbox.Result {
	r.Helper()
	out, err := r.try(inbox.Query, e)
	if err != nil {
		r.Fatal(err)
	}
	return out
}

func (r *recorder) known(subject string) (out inbox.Fact) {
	r.Helper()
	return known(r.T, r.Store, subject)
}

func TestMerge(t *testing.T) {
	none := inbox.Fact{Subject: "payout:P1"}
	fact := func(stage inbox.Stage, outcome, progress string) inbox.Fact {
		return inbox.Fact{Subject: "payout:P1", Stage: stage, Outcome: outcome, Progress: dec(progress), At: time.Unix(1, 0)}
	}
	planned := fact(inbox.Planned, "REQUESTED", "0")
	accepted, part, most := fact(inbox.Open, "ACCEPTED", "0"), fact(inbox.Open, "PARTIAL", "600"), fact(inbox.Open, "PARTIAL", "700")
	paid, failed, partial := fact(inbox.Final, "SUCCEEDED", "1000"), fact(inbox.Final, "FAILED_UNPAID", "0"), fact(inbox.Final, "PARTIAL", "600")
	elsewhere := paid
	elsewhere.Source, elsewhere.At = inbox.Source{Channel: inbox.Query, Reference: "q"}, time.Unix(0, 0)
	for _, c := range []struct {
		known, next inbox.Fact
		want        inbox.Disposition
	}{
		{none, planned, inbox.Applied}, {none, accepted, inbox.Applied}, {none, paid, inbox.Applied}, {none, failed, inbox.Applied}, {none, none, inbox.Stale},
		{planned, accepted, inbox.Applied}, {planned, failed, inbox.Applied}, {accepted, planned, inbox.Stale}, {paid, planned, inbox.Stale},
		{accepted, part, inbox.Applied}, {part, most, inbox.Applied}, {part, partial, inbox.Applied}, {part, paid, inbox.Applied}, {accepted, failed, inbox.Applied},
		{accepted, accepted, inbox.Unchanged}, {paid, paid, inbox.Unchanged},
		{part, accepted, inbox.Stale}, {most, part, inbox.Stale}, {part, none, inbox.Stale}, {part, fact(inbox.Open, "OTHER", "600"), inbox.Stale},
		{paid, accepted, inbox.Stale}, {paid, part, inbox.Stale}, {failed, accepted, inbox.Stale}, {partial, part, inbox.Stale}, {paid, none, inbox.Stale},
		{paid, failed, inbox.Divergent}, {failed, paid, inbox.Divergent}, {partial, paid, inbox.Divergent},
		{part, failed, inbox.Divergent}, {most, partial, inbox.Divergent}, // Money that was proven paid cannot become unpaid.
		{failed, part, inbox.Divergent}, {partial, most, inbox.Divergent}, // Money moved after the case was closed.
		{paid, elsewhere, inbox.Unchanged}, // Where and when it was seen is no part of the fact.
	} {
		got, err := sealer("k1").Merge(c.known, inbox.Evidence{Fact: c.next})
		if err != nil || got.Disposition != c.want {
			t.Errorf("%v then %v: %s, want %s", c.known, c.next, got.Disposition, c.want)
		}
	}
}

func charged(state ports.Outcome, asset, cost string, at int) inbox.Evidence {
	settled := map[ports.Outcome]string{ports.Accepted: "0", ports.Partial: "600", ports.Succeeded: "1000"}[state]
	o := observed(state, "1000", settled, "0", "tx1")
	o.Cost, o.At = ports.Money{}, clock().Add(time.Duration(at)*time.Second)
	if asset != "" {
		o.Cost = ports.Money{Asset: asset, Value: dec(cost)}
	}
	return paid(o, func(*ports.PayoutObservation) {})
}

func TestCostRules(t *testing.T) {
	const full = ports.Succeeded
	trx := func(value string) ports.Money { return ports.Money{Asset: "TRX", Value: dec(value)} }
	for name, c := range map[string]struct {
		first, second inbox.Evidence
		want          inbox.Disposition
		cost          ports.Money
		at            int
	}{
		// The five rows of the review.
		"then unreported":          {charged(full, "TRX", "13.5", 1), charged(full, "", "", 2), inbox.Unchanged, trx("13.5"), 1},
		"first report is older":    {charged(full, "", "", 2), charged(full, "TRX", "13.5", 1), inbox.CostAdjusted, trx("13.5"), 1},
		"progress with older cost": {charged(ports.Partial, "TRX", "7", 5), charged(full, "TRX", "5", 4), inbox.Applied, trx("7"), 5},
		"one moment, 13.5 first":   {charged(full, "TRX", "13.5", 1), charged(full, "TRX", "14", 1), inbox.Divergent, trx("13.5"), 1},
		"one moment, 14 first":     {charged(full, "TRX", "14", 1), charged(full, "TRX", "13.5", 1), inbox.Divergent, trx("14"), 1},
		"another asset":            {charged(full, "TRX", "5", 1), charged(full, "ETH", "5", 2), inbox.Divergent, trx("5"), 1},
		// Their neighbours.
		"another asset with progress": {charged(ports.Partial, "TRX", "5", 1), charged(full, "ETH", "5", 2), inbox.Divergent, trx("5"), 1},
		"another asset, older":        {charged(full, "TRX", "5", 2), charged(full, "ETH", "5", 1), inbox.Divergent, trx("5"), 2},
		"zero after unreported":       {charged(full, "", "", 1), charged(full, "TRX", "0", 2), inbox.CostAdjusted, trx("0"), 2},
		"zero corrects":               {charged(full, "TRX", "5", 1), charged(full, "TRX", "0", 2), inbox.CostAdjusted, trx("0"), 2},
		"unreported after zero":       {charged(full, "TRX", "0", 1), charged(full, "", "", 2), inbox.Unchanged, trx("0"), 1},
		"progress without cost":       {charged(ports.Partial, "TRX", "7", 1), charged(full, "", "", 2), inbox.Applied, trx("7"), 1},
		"progress with newer cost":    {charged(ports.Partial, "TRX", "7", 1), charged(full, "TRX", "9", 2), inbox.Applied, trx("9"), 2},
		"correction":                  {charged(full, "TRX", "5", 1), charged(full, "TRX", "4", 2), inbox.CostAdjusted, trx("4"), 2},
		"older value":                 {charged(full, "TRX", "5", 2), charged(full, "TRX", "4", 1), inbox.Unchanged, trx("5"), 2},
		"confirmed later":             {charged(full, "TRX", "5", 1), charged(full, "TRX", "5", 3), inbox.Unchanged, trx("5"), 3},
		"late state, first cost":      {charged(full, "", "", 3), charged(ports.Partial, "TRX", "4", 1), inbox.CostAdjusted, trx("4"), 1},
	} {
		r := record(t)
		r.apply(c.first)
		before := r.known("payout:sim:P1")
		got := r.apply(c.second)
		f := r.known("payout:sim:P1")
		if got.Disposition != c.want || f.Cost != c.cost || !f.CostAt.Equal(clock().Add(time.Duration(c.at)*time.Second)) {
			t.Error(name, got.Disposition, f.Cost.Asset, f.Cost.Value, f.CostAt)
		}
		if told := len(r.changes) == 2; told != (c.want != inbox.Unchanged) {
			t.Error(name, "told the handler:", told)
			continue
		}
		if c.want == inbox.Divergent && (!f.Equal(before) || !slices.Equal(r.changes[1].Differs, []string{"cost"}) || r.changes[1].After.Cost != c.second.Fact.Cost) {
			t.Error(name, "a contradiction was not kept apart", r.changes[1].Differs)
		}
		if c.want == inbox.CostAdjusted && (f.Outcome != before.Outcome || f.Progress != before.Progress || !f.At.Equal(before.At) || !r.changes[1].Before.Equal(before) || !r.changes[1].After.Equal(f)) {
			t.Error(name, "the cost moved the state")
		}
	}
}

// Without contradictions, every order and any repetition ends with the cost of
// the latest report, and the handler has booked exactly that much.
func TestCostInAnyOrder(t *testing.T) {
	for seed := range uint64(300) {
		random := rand.New(rand.NewPCG(seed, 1)) // Reproducible.
		var reports []inbox.Evidence
		var want ports.Money
		for at := range 8 {
			state := []ports.Outcome{ports.Accepted, ports.Partial, ports.Succeeded}[min(at/2, 2)]
			if random.IntN(3) == 0 {
				reports = append(reports, charged(state, "", "", at))
				continue
			}
			value := fmt.Sprintf("%d.5", random.IntN(4))
			if random.IntN(4) == 0 {
				value = "0"
			}
			reports = append(reports, charged(state, "TRX", value, at))
			want = ports.Money{Asset: "TRX", Value: dec(value)}
		}
		for range 4 {
			order := append(slices.Clone(reports), reports[random.IntN(8)], reports[random.IntN(8)])
			random.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			r := record(t)
			for _, e := range order {
				r.apply(e)
			}
			var booked, moved amount.Decimal
			for _, c := range r.changes {
				if c.Disposition == inbox.Divergent {
					t.Fatal("late is not contradictory", seed, c.Differs)
				}
				booked = must(booked.Add(must(c.After.Cost.Value.Sub(c.Before.Cost.Value))))
				moved = must(moved.Add(must(c.After.Progress.Sub(c.Before.Progress))))
			}
			f := r.known("payout:sim:P1")
			if f.Cost != want || booked != want.Value || f.Outcome != "SUCCEEDED" || moved != dec("1000") {
				t.Fatal("seed", seed, "stored", f.Cost.Value, "booked", booked, "want", want.Value, f.Outcome, moved)
			}
		}
	}
}

func event(id, body string, stage inbox.Stage, outcome, progress string) inbox.Event {
	return inbox.Event{Key: inbox.Key{Provider: "simva", EventID: id}, Digest: sha256.Sum256([]byte(body)), Raw: []byte(body), Kind: ports.EventPayout,
		Evidence: inbox.Evidence{Fact: inbox.Fact{Subject: "payout:P1", Stage: stage, Outcome: outcome, Progress: dec(progress)}, Detail: map[string]string{"payout_id": "P1"}}}
}

func post(_ context.Context, tx memTx, c inbox.Change) (string, error) {
	tx.Post(string(c.Disposition) + ":" + c.After.Outcome)
	return "J-" + c.Source.Reference, nil
}

func TestReplayAndConflict(t *testing.T) {
	m := inboxmem.New()
	s := service(m, post)
	e := event("e1", "one", inbox.Final, "SUCCEEDED", "1000")
	first, err := s.Accept(t.Context(), e)
	if err != nil || first.Replay || first.State != inbox.Processed || first.Result != (inbox.Result{Disposition: inbox.Applied, Reference: "J-e1"}) {
		t.Fatal(first.Result, err)
	}
	again, err := s.Accept(t.Context(), e)
	if err != nil || !again.Replay || again.Result != first.Result || again.Attempts != 1 {
		t.Fatal("a replay must return the original result", again.Result, err)
	}
	// The number is reused for a different amount, with a genuine signature.
	forged := event("e1", "two", inbox.Final, "SUCCEEDED", "9000")
	for n := range 2 {
		if r, err := s.Accept(t.Context(), forged); !errors.Is(err, inbox.ErrConflict) || r.State != "" || m.Conflicts(e.Key) != n+1 {
			t.Fatal(r.Result, err, m.Conflicts(e.Key))
		}
	}
	if again, err = s.Accept(t.Context(), e); err != nil || again.Result != first.Result || again.Event.Fact.Progress != dec("1000") {
		t.Fatal("the conflict replaced the original", again.Result, err)
	}
	// The unique key covers both columns.
	other := event("e1", "two", inbox.Final, "SUCCEEDED", "1000")
	other.Key.Provider = "simcobo"
	if r, err := s.Accept(t.Context(), other); err != nil || r.Result.Disposition != inbox.Unchanged {
		t.Fatal(r.Result, err)
	}
	equal(t, m.Effects(), "APPLIED:SUCCEEDED")
}

// Every order of the same four events ends in the same state and one payment.
func TestAnyOrder(t *testing.T) {
	events := []inbox.Event{
		event("e1", "1", inbox.Open, "ACCEPTED", "0"), event("e2", "2", inbox.Open, "PARTIAL", "600"),
		event("e3", "3", inbox.Final, "SUCCEEDED", "1000"), event("e4", "4", inbox.Final, "SUCCEEDED", "1000"),
	}
	var permute func(done, rest []inbox.Event)
	runs := 0
	permute = func(done, rest []inbox.Event) {
		if len(rest) == 0 {
			runs++
			m := inboxmem.New()
			s := service(m, post)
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
			if f := known(t, m, "payout:P1"); f.Stage != inbox.Final || f.Outcome != "SUCCEEDED" || f.Progress != dec("1000") || settled != 1 {
				t.Fatal("a late event moved the final state", f, m.Effects())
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
	m := inboxmem.New()
	s := service(m, post)
	for _, e := range []inbox.Event{event("e1", "1", inbox.Final, "SUCCEEDED", "1000"), event("e2", "2", inbox.Final, "FAILED_UNPAID", "0")} {
		if _, err := s.Accept(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if f := known(t, m, "payout:P1"); f.Outcome != "SUCCEEDED" {
		t.Fatal(f)
	}
	equal(t, m.Effects(), "APPLIED:SUCCEEDED", "DIVERGENT:FAILED_UNPAID")
}

func TestFailureIsRetriedOnce(t *testing.T) {
	m := inboxmem.New()
	broken := errors.New("ledger unavailable")
	failing := true
	s := service(m, func(ctx context.Context, tx memTx, c inbox.Change) (string, error) {
		reference, _ := post(ctx, tx, c)
		if failing && c.Source.Reference != "e2" {
			return "", broken // After the write, so that the rollback matters.
		}
		return reference, nil
	})
	first := event("e1", "1", inbox.Open, "ACCEPTED", "0")
	if r, err := s.Accept(t.Context(), first); !errors.Is(err, broken) || r.State != inbox.Received || r.Attempts != 1 {
		t.Fatal(r.State, err)
	}
	if f := known(t, m, "payout:P1"); len(m.Effects()) != 0 || f.Stage != inbox.None {
		t.Fatal("a failed attempt left something behind", m.Effects(), f)
	}
	second := event("e2", "2", inbox.Final, "SUCCEEDED", "1000")
	second.Fact.Subject = "payout:P2"
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := m.Receive(ctx, second); err != nil {
		t.Fatal(err)
	}
	cancel()
	// The least tried event comes first, and one failure does not block another.
	if keys, err := m.Pending(t.Context(), 1); err != nil || !slices.Equal(keys, []inbox.Key{second.Key}) {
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
	equal(t, m.Effects(), "APPLIED:SUCCEEDED", "APPLIED:ACCEPTED")
	if n, err := s.Resume(ctx, 10); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	if keys, _ := m.Pending(t.Context(), -1); len(keys) != 0 {
		t.Fatal(keys)
	}
}

func TestCanceledTransaction(t *testing.T) {
	m := inboxmem.New()
	ctx, cancel := context.WithCancel(t.Context())
	s := service(m, func(ctx context.Context, tx memTx, c inbox.Change) (string, error) {
		cancel()
		return post(ctx, tx, c)
	})
	e := event("e1", "1", inbox.Final, "SUCCEEDED", "1000")
	if r, err := s.Accept(ctx, e); !errors.Is(err, context.Canceled) || r.State != inbox.Received || len(m.Effects()) != 0 {
		t.Fatal(r.State, err)
	}
	if _, err := s.Accept(ctx, e); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n, err := s.Resume(t.Context(), 1); n != 1 || err != nil || len(m.Effects()) != 1 {
		t.Fatal(n, err)
	}
}

// broken stands for a database that fails while facts are read or written.
type broken struct{ read, write error }

func (b broken) Fact(context.Context, string) (inbox.Fact, error) { return inbox.Fact{}, b.read }
func (b broken) SetFact(context.Context, inbox.Fact) error        { return b.write }

func TestFactFailures(t *testing.T) {
	down := errors.New("connection lost")
	m := inbox.NewMerger(sealer("k1"), func(context.Context, broken, inbox.Change) (string, error) {
		t.Fatal("effect without a fact")
		return "", nil
	})
	for _, b := range []broken{{read: down}, {write: down}} {
		if r, err := m.Apply(t.Context(), b, inbox.Source{Channel: inbox.Query}, event("e1", "1", inbox.Final, "SUCCEEDED", "1").Evidence); !errors.Is(err, down) || r != (inbox.Result{}) {
			t.Fatal(r, err)
		}
	}
}

func TestInvalidEvents(t *testing.T) {
	m := inboxmem.New()
	s := service(m, post)
	for name, change := range map[string]func(*inbox.Event){
		"provider": func(e *inbox.Event) { e.Key.Provider = "" }, "number": func(e *inbox.Event) { e.Key.EventID = "" },
		"subject": func(e *inbox.Event) { e.Fact.Subject = "" }, "digest": func(e *inbox.Event) { e.Raw = []byte("other") },
	} {
		e := event("e1", "1", inbox.Final, "SUCCEEDED", "1")
		change(&e)
		if _, err := s.Accept(t.Context(), e); !errors.Is(err, inbox.ErrInvalid) || len(must(m.Pending(t.Context(), 10))) != 0 {
			t.Error(name, err)
		}
	}
	if out := fmt.Sprintf("%+v", event("e1", "canary", inbox.Final, "SUCCEEDED", "1")); strings.Contains(out, "canary") {
		t.Fatal(out)
	}
}

func TestConcurrentDeliveries(t *testing.T) {
	m := inboxmem.New()
	s := service(m, post)
	e := event("e1", "1", inbox.Final, "SUCCEEDED", "1000")
	results := make([]inbox.Record, 32)
	var wait sync.WaitGroup
	for i := range results {
		wait.Go(func() { results[i], _ = s.Accept(t.Context(), e) })
	}
	wait.Wait()
	firsts := 0
	for _, r := range results {
		if r.Result != (inbox.Result{Disposition: inbox.Applied, Reference: "J-e1"}) {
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
	m := inboxmem.New()
	merger := inbox.NewMerger(sealer("k1"), post)
	apply := func(from inbox.Source, subject string) (out inbox.Result, err error) {
		e := event("", "1", inbox.Final, "SUCCEEDED", "1")
		e.Fact.Subject = subject
		err = m.Within(t.Context(), func(ctx context.Context, tx memTx) error {
			out, err = merger.Apply(ctx, tx, from, e.Evidence)
			return err
		})
		return out, err
	}
	for _, from := range []inbox.Source{{}, {Channel: "GUESS", Reference: "1"}, {Channel: inbox.Webhook}} {
		if r, err := apply(from, "payout:P1"); !errors.Is(err, inbox.ErrInvalid) || r != (inbox.Result{}) {
			t.Error("accepted", from, err)
		}
	}
	if _, err := apply(inbox.Source{Channel: inbox.Query}, ""); !errors.Is(err, inbox.ErrInvalid) || len(m.Effects()) != 0 {
		t.Fatal(err)
	}
	for i, from := range []inbox.Source{{Channel: inbox.Request}, {Channel: inbox.Response}, {Channel: inbox.Query}, {Channel: inbox.Statement}, {Channel: inbox.Webhook, Reference: "e1"}} {
		subject := fmt.Sprint("payout:P", i)
		if r, err := apply(from, subject); err != nil || r.Disposition != inbox.Applied || known(t, m, subject).Source != from {
			t.Error("refused", from, err)
		}
	}
}

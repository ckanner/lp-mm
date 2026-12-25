package inbox_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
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
func sealKey(version int32) inbox.SealKey {
	return inbox.SealKey{Version: version, Secret: ports.NewSecret(strings.Repeat(string('a'-1+version), 32))}
}

func unheard(context.Context, inbox.Incident) {}

func sealer(current int32, older ...int32) *inbox.Sealer {
	var keys []inbox.SealKey
	for _, version := range older {
		keys = append(keys, sealKey(version))
	}
	return must(inbox.NewSealer(sealKey(current), keys...))
}

type memTx = *inboxmem.Tx

// listens knows everything, and does something with it before it is asked about.
func listens(do func(context.Context, memTx, inbox.Event) error) inbox.Listener[memTx] {
	l := inbox.Listener[memTx]{Environment: "sandbox", Rules: map[ports.EventKind]inbox.Rule[memTx]{}}
	for _, kind := range []ports.EventKind{ports.EventDecision, ports.EventAccount, ports.EventPayout, ports.EventTransfer, ports.EventScreening} {
		l.Rules[kind] = inbox.Rule[memTx]{Lock: func(e inbox.Event) string { return e.Fact.Subject }, Knows: func(ctx context.Context, tx memTx, e inbox.Event) (inbox.Standing, error) {
			return inbox.Recorded, do(ctx, tx, e)
		}}
	}
	return l
}

func nothing(context.Context, memTx, inbox.Event) error { return nil }

// asker is the platform and a provider whose answers say the same as its messages.
type asker struct {
	*inbox.Service[memTx]
	merger *inbox.Merger[memTx]
	store  *inboxmem.Store
}

func service(m *inboxmem.Store, handle inbox.Handler[memTx]) asker {
	merger := must(inbox.NewMerger(sealer(1), handle, unheard))
	return asker{must(inbox.New(m, merger, listens(nothing))), merger, m}
}

func (a asker) learn(ctx context.Context, from inbox.Source, e inbox.Evidence) (out inbox.Result, err error) {
	err = a.store.Within(ctx, func(ctx context.Context, tx memTx) (err error) {
		out, err = a.merger.Apply(ctx, tx, from, e)
		return err
	})
	return out, err
}

// tell delivers a message and asks the question that it causes. The message alone
// has no effect.
func (a asker) tell(ctx context.Context, e inbox.Event) (inbox.Record, error) {
	before := len(a.store.Effects())
	r, err := a.Accept(ctx, e)
	if err != nil || r.Replay || r.Result.Disposition != inbox.Triggered {
		return r, err
	}
	if len(a.store.Effects()) != before {
		return r, errors.New("a message had an effect")
	}
	r.Result, err = a.learn(ctx, inbox.Source{Channel: inbox.Query, Reference: e.Key.EventID}, e.Evidence)
	return r, err
}

// recorder applies queries directly and keeps what the handler was told.
type recorder struct {
	*testing.T
	*inboxmem.Store
	sealer  *inbox.Sealer
	changes []inbox.Change
	alarms  []inbox.Incident
}

func record(t *testing.T) *recorder {
	return &recorder{T: t, Store: inboxmem.New(), sealer: sealer(1)}
}

func (r *recorder) try(from inbox.Channel, e inbox.Evidence) (out inbox.Result, err error) {
	merger := must(inbox.NewMerger(r.sealer, func(_ context.Context, _ memTx, c inbox.Change) (string, error) {
		r.changes = append(r.changes, c)
		return "J", nil
	}, func(_ context.Context, i inbox.Incident) { r.alarms = append(r.alarms, i) }))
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
		got, err := sealer(1).Merge(c.known, inbox.Evidence{Fact: c.next})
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
	const open, full = ports.Partial, ports.Succeeded
	trx := func(value string) ports.Money { return ports.Money{Asset: "TRX", Value: dec(value)} }
	for name, c := range map[string]struct {
		first, second inbox.Evidence
		want          inbox.Disposition
		cost          ports.Money
		at            int
		conflict      string // The end of its ID.
	}{
		"then unreported":             {charged(full, "TRX", "13.5", 1), charged(full, "", "", 2), inbox.Unchanged, trx("13.5"), 1, ""},
		"first report is older":       {charged(full, "", "", 2), charged(full, "TRX", "13.5", 1), inbox.CostAdjusted, trx("13.5"), 1, ""},
		"zero after unreported":       {charged(full, "", "", 1), charged(full, "TRX", "0", 2), inbox.CostAdjusted, trx("0"), 2, ""},
		"zero corrects":               {charged(full, "TRX", "5", 1), charged(full, "TRX", "0", 2), inbox.CostAdjusted, trx("0"), 2, ""},
		"unreported after zero":       {charged(full, "TRX", "0", 1), charged(full, "", "", 2), inbox.Unchanged, trx("0"), 1, ""},
		"correction":                  {charged(full, "TRX", "5", 1), charged(full, "TRX", "4", 2), inbox.CostAdjusted, trx("4"), 2, ""},
		"older value":                 {charged(full, "TRX", "5", 2), charged(full, "TRX", "4", 1), inbox.Unchanged, trx("5"), 2, ""},
		"confirmed later":             {charged(full, "TRX", "5", 1), charged(full, "TRX", "5", 3), inbox.Unchanged, trx("5"), 3, ""},
		"late state, first cost":      {charged(full, "", "", 3), charged(open, "TRX", "4", 1), inbox.CostAdjusted, trx("4"), 1, ""},
		"progress with older cost":    {charged(open, "TRX", "7", 5), charged(full, "TRX", "5", 4), inbox.Applied, trx("7"), 5, ""},
		"progress without cost":       {charged(open, "TRX", "7", 1), charged(full, "", "", 2), inbox.Applied, trx("7"), 1, ""},
		"progress with newer cost":    {charged(open, "TRX", "7", 1), charged(full, "TRX", "9", 2), inbox.Applied, trx("9"), 2, ""},
		"progress in one moment":      {charged(open, "TRX", "7", 1), charged(full, "TRX", "13", 1), inbox.Applied, trx("13"), 1, ""},
		"late state in one moment":    {charged(full, "TRX", "13", 1), charged(open, "TRX", "7", 1), inbox.Stale, trx("13"), 1, ""},
		"late first cost, one moment": {charged(full, "", "", 1), charged(open, "TRX", "7", 1), inbox.CostAdjusted, trx("7"), 1, ""},
		// Contradictions. The known cost stays and the state moves on.
		"one moment, 13.5 first":      {charged(full, "TRX", "13.5", 1), charged(full, "TRX", "14", 1), inbox.CostDivergent, trx("13.5"), 1, "#cost:TRX:14@2026-12-23T01:00:01Z/3/1000"},
		"one moment, 14 first":        {charged(full, "TRX", "14", 1), charged(full, "TRX", "13.5", 1), inbox.CostDivergent, trx("14"), 1, "#cost:TRX:13.5@2026-12-23T01:00:01Z/3/1000"},
		"another asset":               {charged(full, "TRX", "5", 1), charged(full, "ETH", "5", 2), inbox.CostDivergent, trx("5"), 1, "#cost:ETH:5"},
		"another asset, older":        {charged(full, "TRX", "5", 2), charged(full, "ETH", "5", 1), inbox.CostDivergent, trx("5"), 2, "#cost:ETH:5"},
		"another asset with progress": {charged(open, "TRX", "5", 1), charged(full, "ETH", "9", 2), inbox.Applied, trx("5"), 1, "#cost:ETH:9"},
	} {
		r := record(t)
		r.apply(c.first)
		before := r.known("payout:sim:P1")
		got := must(r.try(inbox.Statement, c.second))
		f := r.known("payout:sim:P1")
		if got.Disposition != c.want || f.Cost != c.cost || !f.CostAt.Equal(clock().Add(time.Duration(c.at)*time.Second)) {
			t.Error(name, got.Disposition, f.Cost.Asset, f.Cost.Value, f.CostAt)
		}
		if told := len(r.changes) == 2; told != (c.want != inbox.Unchanged && c.want != inbox.Stale) {
			t.Error(name, "told the handler:", told)
			continue
		}
		if c.want == inbox.Applied && (f.Outcome != "SUCCEEDED" || f.Progress != dec("1000")) {
			t.Error(name, "the cost held back the state")
		}
		if c.want != inbox.Applied && (f.Outcome != before.Outcome || f.Progress != before.Progress || !f.At.Equal(before.At)) {
			t.Error(name, "the cost moved the state")
		}
		if c.want == inbox.Unchanged || c.want == inbox.Stale {
			continue
		}
		change := r.changes[1]
		if !change.Before.Equal(before) || !change.After.Equal(f) || f.Source.Channel != inbox.Statement {
			t.Error(name, "the handler saw other facts than the store")
		}
		conflict := change.CostConflict
		if c.conflict == "" {
			if conflict != nil || got.CostConflict != "" || f.CostConflicts != nil {
				t.Error(name, "invented a contradiction", got.CostConflict)
			}
			continue
		}
		if conflict == nil || conflict.ID != "payout:sim:P1"+c.conflict || got.CostConflict != conflict.ID || conflict.Known != c.cost || conflict.Reported != c.second.Fact.Cost ||
			!conflict.KnownAt.Equal(f.CostAt) || !conflict.ReportedAt.Equal(c.second.Fact.At) || !slices.Equal(f.CostConflicts, []string{conflict.ID}) {
			t.Error(name, "the contradiction was not reported apart", got.CostConflict, f.CostConflicts)
			continue
		}
		// Asking again, also at a later time, opens no second case.
		repeat := []inbox.Evidence{c.second, c.first, c.second}
		if c.second.Fact.Cost.Asset != "TRX" {
			repeat = append(repeat, charged(full, "ETH", c.second.Fact.Cost.Value.String(), 9))
		}
		for _, e := range repeat {
			r.apply(e)
		}
		if again := r.apply(c.second); len(r.changes) != 2 || again.CostConflict != conflict.ID || !r.known("payout:sim:P1").Equal(f) {
			t.Error(name, "opened the same case again", len(r.changes))
		}
	}
}

// The cost of an older state arrives after the final state, both without and
// with a cost of its own. All three carry the same second.
func TestCostKeepsItsState(t *testing.T) {
	r := record(t)
	r.apply(charged(ports.Succeeded, "", "", 1))
	r.apply(charged(ports.Partial, "TRX", "7", 1))
	if out := r.apply(charged(ports.Partial, "TRX", "8", 1)); out.Disposition != inbox.CostDivergent {
		t.Fatal("two values for one state", out)
	}
	if out := r.apply(charged(ports.Succeeded, "TRX", "13", 1)); out.Disposition != inbox.CostAdjusted || out.CostConflict != "" || r.known("payout:sim:P1").Cost.Value != dec("13") {
		t.Fatal("the total of the final state counts", out)
	}
	// Another figure is another case.
	r.apply(charged(ports.Succeeded, "TRX", "14", 1))
	r.apply(charged(ports.Succeeded, "TRX", "15", 1))
	if f := r.known("payout:sim:P1"); len(f.CostConflicts) != 3 || len(r.changes) != 6 {
		t.Fatal(f.CostConflicts, len(r.changes))
	}
	// A contradiction and new content in one report.
	silent := charged(ports.Succeeded, "TRX", "16", 1)
	silent.Content["memo"] = ports.NewSecret("x")
	if out := r.apply(silent); out.Disposition != inbox.Completed || out.CostConflict == "" || r.changes[6].CostConflict == nil {
		t.Fatal(out)
	}
	// The cost is older than the state, and the conflict says so.
	r = record(t)
	r.apply(charged(ports.Partial, "TRX", "7", 2))
	r.apply(charged(ports.Succeeded, "", "", 5))
	r.apply(charged(ports.Succeeded, "ETH", "7", 6))
	if f := r.known("payout:sim:P1"); !f.At.Equal(clock().Add(5*time.Second)) || len(r.changes) != 3 || !r.changes[2].CostConflict.KnownAt.Equal(clock().Add(2*time.Second)) {
		t.Fatal("the known cost has the time of the state", f.At, f.CostAt, len(r.changes))
	}
	// Every figure in the other currency has an ID of its own. The handler puts
	// them into one review, because Known and Reported differ in the asset.
	r = record(t)
	r.apply(charged(ports.Accepted, "ETH", "0", 1))
	for i, value := range []string{"0", "1", "2", "3"} {
		r.apply(charged(ports.Partial, "TRX", value, 2+i))
		if c := r.changes[len(r.changes)-1].CostConflict; len(r.changes) != i+2 || c == nil || c.Known.Asset != "ETH" || c.Reported.Asset != "TRX" {
			t.Fatal("a report in another currency", value, len(r.changes))
		}
	}
	if f := r.known("payout:sim:P1"); len(f.CostConflicts) != 4 || f.Cost != (ports.Money{Asset: "ETH"}) {
		t.Fatal(f.CostConflicts, f.Cost)
	}
	// If the case cannot be written, the next report opens it.
	m := inboxmem.New()
	down, tries := errors.New("database down"), 0
	merger := must(inbox.NewMerger(sealer(1), func(_ context.Context, _ memTx, c inbox.Change) (string, error) {
		if c.CostConflict == nil {
			return "", nil
		}
		tries++
		return "", down
	}, unheard))
	apply := func(e inbox.Evidence) error {
		return m.Within(t.Context(), func(ctx context.Context, tx memTx) error {
			_, err := merger.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, e)
			return err
		})
	}
	if err := apply(charged(ports.Partial, "TRX", "5", 1)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := apply(charged(ports.Succeeded, "ETH", "5", 1)); !errors.Is(err, down) || known(t, m, "payout:sim:P1").Outcome != "PARTIAL" {
			t.Fatal(err)
		}
	}
	if tries != 2 {
		t.Fatal("the case was lost", tries)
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
				if c.Disposition == inbox.Divergent || c.CostConflict != nil {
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

// history is one possible real payout: parts are paid one after another, costs
// are running totals, and some reports leave out the cost or the receiver. The
// provider's clock counts whole seconds, so several reports share a moment.
func history(random *rand.Rand) (reports []inbox.Evidence, last inbox.Fact) {
	at, settled, cost := clock(), amount.Decimal{}, amount.Decimal{}
	report := func(outcome ports.Outcome, failed string, ref string) {
		o := observed(outcome, "1000", settled.String(), failed, ref)
		o.Cost, o.At = ports.Money{Asset: "TRX", Value: cost}, at.Truncate(time.Second)
		if random.IntN(4) == 0 {
			o.Cost = ports.Money{}
		}
		if random.IntN(4) == 0 {
			o.Target = ports.Secret{}
		}
		e := paid(o, func(*ports.PayoutObservation) {})
		reports = append(reports, e)
		last.Stage, last.Outcome, last.Progress = e.Fact.Stage, e.Fact.Outcome, e.Fact.Progress
		if o.Cost != (ports.Money{}) {
			last.Cost, last.CostAt = o.Cost, o.At
		}
	}
	report(ports.Accepted, "0", "")
	parts := 1 + random.IntN(4)
	for part := 1; part <= parts; part++ {
		at = at.Add(time.Duration(random.IntN(1200)) * time.Millisecond)
		settled, cost = must(settled.Add(dec("200"))), must(cost.Add(dec(fmt.Sprint(random.IntN(8)))))
		report(ports.Partial, "0", fmt.Sprint("tx", part))
	}
	switch random.IntN(3) {
	case 0: // The rest is paid.
		settled, cost = dec("1000"), must(cost.Add(dec("6")))
		report(ports.Succeeded, "0", "tx-last")
	case 1: // The rest fails for good. The failed attempt may cost something too.
		cost = must(cost.Add(dec(fmt.Sprint(random.IntN(3)))))
		report(ports.Partial, must(dec("1000").Sub(settled)).String(), "tx-last")
	}
	if last.Stage == inbox.Final && random.IntN(2) == 0 { // The fee is corrected later.
		at, cost = at.Add(2*time.Second), dec(fmt.Sprint(random.IntN(30)))
		o := reports[len(reports)-1]
		o.Fact.Cost, o.Fact.At = ports.Money{Asset: "TRX", Value: cost}, at.Truncate(time.Second)
		reports, last.Cost, last.CostAt = append(reports, o), o.Fact.Cost, o.Fact.At
	}
	return reports, last
}

// A history without a real contradiction never reads as one. Whatever the
// order, it ends in the most advanced state with the latest cost, and the
// differences the handler has booked add up to what is stored.
func TestHistoryInAnyOrder(t *testing.T) {
	const subject = "payout:sim:P1"
	shared := 0
	for seed := range uint64(1000) {
		random := rand.New(rand.NewPCG(seed, 2)) // Reproducible.
		reports, want := history(random)
		for i := 1; i < len(reports); i++ {
			if reports[i].Fact.At.Equal(reports[i-1].Fact.At) {
				shared++
			}
		}
		intent := must(inbox.Intent("sim", "P1", "TRC20", ports.Money{Asset: "USDT", Value: dec("1000")}, ports.NewSecret("receiver"), clock()))
		for range 4 {
			order := append(slices.Clone(reports), reports[random.IntN(len(reports))], intent)
			random.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			r := record(t)
			for _, e := range order {
				if out := r.apply(e); out.Disposition == inbox.Divergent || out.CostConflict != "" {
					t.Fatal("seed", seed, "invented a contradiction", out, r.changes[len(r.changes)-1].Differs)
				}
			}
			var booked, moved amount.Decimal
			for _, c := range r.changes {
				booked = must(booked.Add(must(c.After.Cost.Value.Sub(c.Before.Cost.Value))))
				moved = must(moved.Add(must(c.After.Progress.Sub(c.Before.Progress))))
			}
			f := r.known(subject)
			if f.Stage != want.Stage || f.Outcome != want.Outcome || f.Progress != want.Progress || moved != want.Progress ||
				f.Cost != want.Cost || !f.CostAt.Equal(want.CostAt) || booked != want.Cost.Value {
				t.Fatal("seed", seed, f.Stage, f.Outcome, f.Progress, f.Cost.Value, "booked", booked, moved, "want", want.Stage, want.Outcome, want.Progress, want.Cost.Value)
			}
		}
	}
	if shared < 1000 {
		t.Fatal("too few reports share a moment", shared)
	}
}

func TestUnconfigured(t *testing.T) {
	zero, handled := &inbox.Sealer{}, 0
	handle := func(context.Context, memTx, inbox.Change) (string, error) { handled++; return "", nil }
	for name, s := range map[string]*inbox.Sealer{"nil": nil, "zero": zero} {
		if m, err := inbox.NewMerger(s, handle, unheard); m != nil || !errors.Is(err, inbox.ErrUnconfigured) {
			t.Error("a merger with a sealer that is", name)
		}
		for _, e := range []inbox.Evidence{{}, charged(ports.Accepted, "", "", 1)} {
			if got, err := s.Merge(inbox.Fact{}, e); !errors.Is(err, inbox.ErrUnconfigured) || got.Disposition != "" {
				t.Error("merged with a sealer that is", name)
			}
		}
	}
	if m, err := inbox.NewMerger[memTx](sealer(1), nil, unheard); m != nil || !errors.Is(err, inbox.ErrUnconfigured) {
		t.Error("a merger without a handler")
	}
	if m, err := inbox.NewMerger(sealer(1), handle, nil); m != nil || !errors.Is(err, inbox.ErrUnconfigured) {
		t.Error("a merger that nobody would hear")
	}
	good, all := must(inbox.NewMerger(sealer(1), handle, unheard)), listens(nothing)
	store := inboxmem.New()
	if s, err := inbox.New(nil, good, all); s != nil || !errors.Is(err, inbox.ErrUnconfigured) {
		t.Error("a service without a store")
	}
	rule := all.Rules[ports.EventPayout]
	for name, change := range map[string]func(*inbox.Listener[memTx]){
		"an environment": func(l *inbox.Listener[memTx]) { l.Environment = "" }, "rules": func(l *inbox.Listener[memTx]) { l.Rules = nil },
		"a lock":    func(l *inbox.Listener[memTx]) { l.Rules[ports.EventPayout] = inbox.Rule[memTx]{Knows: rule.Knows} },
		"knowledge": func(l *inbox.Listener[memTx]) { l.Rules[ports.EventPayout] = inbox.Rule[memTx]{Lock: rule.Lock} },
		"room": func(l *inbox.Listener[memTx]) {
			l.Rules[ports.EventPayout] = inbox.Rule[memTx]{Lock: rule.Lock, Knows: rule.Knows, Room: -1}
		},
		"a readable event": func(l *inbox.Listener[memTx]) { l.Rules[ports.EventUnreadable] = rule },
	} {
		l := listens(nothing)
		change(&l)
		if s, err := inbox.New(store, good, l); s != nil || !errors.Is(err, inbox.ErrUnconfigured) {
			t.Error("a service that listens without", name)
		}
	}
	for name, m := range map[string]*inbox.Merger[memTx]{"nil": nil, "zero": {}} {
		if s, err := inbox.New(store, m, all); s != nil || !errors.Is(err, inbox.ErrUnconfigured) {
			t.Error("a service with a merger that is", name)
		}
		err := store.Within(t.Context(), func(ctx context.Context, tx memTx) error {
			out, err := m.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, charged(ports.Accepted, "", "", 1))
			if !errors.Is(err, inbox.ErrUnconfigured) || out != (inbox.Result{}) {
				t.Error("applied with a merger that is", name)
			}
			return nil // Even a caller that ignores the error has written nothing.
		})
		if err != nil || handled != 0 || known(t, store, "payout:sim:P1").Stage != inbox.None {
			t.Error("something was written", name, err)
		}
	}
}

// The database keeps microseconds. Times that become equal there are one moment
// from the start.
func TestTimePrecision(t *testing.T) {
	r := record(t)
	first, second := charged(ports.Succeeded, "TRX", "5", 1), charged(ports.Succeeded, "TRX", "6", 1)
	first.Fact.At = first.Fact.At.Add(1200 * time.Nanosecond).In(time.FixedZone("x", 3600))
	second.Fact.At = second.Fact.At.Add(1900 * time.Nanosecond)
	r.apply(first)
	want := clock().Add(time.Second + time.Microsecond).UTC()
	if f := r.known("payout:sim:P1"); f.At != want || f.CostAt != want {
		t.Fatal(f.At, f.CostAt)
	}
	if out := r.apply(second); out.Disposition != inbox.CostDivergent {
		t.Fatal(out)
	}
}

func event(id, body string, stage inbox.Stage, outcome, progress string) inbox.Event {
	return inbox.Event{Key: inbox.Key{Provider: "simva", EventID: id}, Digest: sha256.Sum256([]byte(body)), Raw: []byte(body), Kind: ports.EventPayout,
		Evidence: inbox.Evidence{Fact: inbox.Fact{Subject: "payout:simva:P1", Stage: stage, Outcome: outcome, Progress: dec(progress)}, Detail: map[string]string{"payout_id": "P1"}}}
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
	if err != nil || first.Replay || first.State != inbox.Processed || first.Result != (inbox.Result{Disposition: inbox.Triggered, Reference: "P1"}) {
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
	other.Key.Provider, other.Fact.Subject = "simcobo", "payout:simcobo:P1"
	if r, err := s.Accept(t.Context(), other); err != nil || r.Replay || r.Result.Disposition != inbox.Triggered {
		t.Fatal(r.Result, err)
	}
	// Another event that says the same is one more reason to ask.
	if r, err := s.Accept(t.Context(), event("e2", "one", inbox.Final, "SUCCEEDED", "1000")); err != nil || r.Replay || r.Result != first.Result {
		t.Fatal(r.Result, err)
	}
	ask := inbox.Lookup{Provider: "simva", Environment: "sandbox", Kind: ports.EventPayout, Reference: "P1", Recorded: true}
	elsewhere := ask
	elsewhere.Provider = "simcobo"
	if got := m.Questions(); !maps.Equal(got, map[inbox.Lookup]int{ask: 2, elsewhere: 1}) || len(m.Effects()) != 0 || known(t, m, "payout:simva:P1").Stage != inbox.None {
		t.Fatal(got, m.Effects())
	}
}

// A message about nothing of ours is kept and told, and nobody asks about it.
func TestStrangers(t *testing.T) {
	ask := func(name string) inbox.Lookup {
		return inbox.Lookup{Provider: "simva", Environment: "sandbox", Kind: ports.EventPayout, Reference: name}
	}
	broken := errors.New("connection lost")
	for name, c := range map[string]struct {
		change func(*inbox.Event)
		rule   func(*inbox.Rule[memTx])
		want   inbox.Disposition
		called inbox.IncidentKind
	}{
		"expected": {want: inbox.Triggered},
		"unknown": {rule: func(r *inbox.Rule[memTx]) {
			r.Knows = func(context.Context, memTx, inbox.Event) (inbox.Standing, error) { return inbox.Stranger, nil }
		}, want: inbox.UnknownReference, called: inbox.Unheard},
		"ended": {rule: func(r *inbox.Rule[memTx]) {
			r.Knows = func(context.Context, memTx, inbox.Event) (inbox.Standing, error) { return inbox.Ended, nil }
		}, want: inbox.Unasked, called: inbox.NeedsPerson},
		"no name to lock": {rule: func(r *inbox.Rule[memTx]) { r.Lock = func(inbox.Event) string { return "" } }, want: inbox.UnknownReference, called: inbox.Unheard},
		"no rule":         {change: func(e *inbox.Event) { e.Kind = ports.EventTransfer }, want: inbox.UnknownReference, called: inbox.Unheard},
		"other provider":  {change: func(e *inbox.Event) { e.Fact.Subject = "payout:simcobo:P1" }, want: inbox.UnknownReference, called: inbox.Unheard},
		"no number":       {change: func(e *inbox.Event) { e.Fact.Subject = "payout:simva:P 1" }, want: inbox.UnknownReference, called: inbox.Unheard},
		"no room":         {rule: func(r *inbox.Rule[memTx]) { r.Room = 0 }, want: inbox.Overloaded, called: inbox.Crowded},
		"broken": {rule: func(r *inbox.Rule[memTx]) {
			r.Knows = func(context.Context, memTx, inbox.Event) (inbox.Standing, error) { return inbox.Recorded, broken }
		}},
	} {
		var heard []inbox.Incident
		m := inboxmem.New()
		rule := inbox.Rule[memTx]{Lock: func(inbox.Event) string { return "P1" }, Room: 1, Knows: func(context.Context, memTx, inbox.Event) (inbox.Standing, error) { return inbox.Expected, nil }}
		if c.rule != nil {
			c.rule(&rule)
		}
		s := must(inbox.New(m, must(inbox.NewMerger(sealer(1), post, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) })),
			inbox.Listener[memTx]{Environment: "sandbox", Rules: map[ports.EventKind]inbox.Rule[memTx]{ports.EventPayout: rule}}))
		e := event("e1", "1", inbox.Final, "SUCCEEDED", "1000")
		if c.change != nil {
			c.change(&e)
		}
		if c.want == "" {
			if r, err := s.Accept(t.Context(), e); !errors.Is(err, broken) || r.State != inbox.Received || r.Result != (inbox.Result{}) || heard != nil {
				t.Error(name, r.State, r.Result, heard, err)
			}
			continue
		}
		for _, replay := range []bool{false, true} {
			if r, err := s.Accept(t.Context(), e); err != nil || r.State != inbox.Processed || r.Replay != replay || r.Result.Disposition != c.want {
				t.Error(name, r.State, r.Replay, r.Result, err)
			}
		}
		asked := map[inbox.Lookup]int{}
		if c.want == inbox.Triggered {
			asked[ask("P1")] = 1
		}
		if got := m.Questions(); !maps.Equal(got, asked) || len(m.Effects()) != 0 {
			t.Error(name, got, m.Effects())
		}
		if c.called == "" && heard != nil || c.called != "" && (len(heard) != 1 || heard[0].Kind != c.called || heard[0].Subject != e.Fact.Subject || heard[0].Source != (inbox.Source{Channel: inbox.Webhook, Reference: "e1"})) {
			t.Error(name, "called", heard)
		}
	}
}

// A message about a movement, or about its screening, asks for the movement by the
// whole of its identity. If a part is missing or belongs elsewhere, nobody could ask.
func TestMovementsAreAskedInFull(t *testing.T) {
	id := ports.TransferID{Env: "SIMULATED", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: "0xabc", LineIndex: 7}
	line := func(change func(*ports.Transfer)) ports.Transfer {
		x := ports.Transfer{ID: id, Kind: ports.Deposit, Status: ports.Booked, Risk: ports.RiskClear, Amount: dec("100"), Destination: "to", At: clock()}
		change(&x)
		return x
	}
	same := func(*ports.Transfer) {}
	ask := inbox.Lookup{Provider: "sim", Environment: "SIMULATED", Kind: ports.EventTransfer, Reference: id.Key(), Transfer: id, Recorded: true}
	for name, c := range map[string]struct {
		kind   ports.EventKind
		change func(*inbox.Event)
		of     func(*ports.Transfer)
		want   bool
	}{
		"transfer":            {kind: ports.EventTransfer, want: true},
		"screening":           {kind: ports.EventScreening, want: true},
		"no line":             {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.LineIndex = 0 }, change: func(e *inbox.Event) { delete(e.Detail, "line_index") }},
		"line beyond a table": {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.LineIndex = 1 << 31 }},
		"other environment":   {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.Env, x.ID.ExternalTxID = "PRODUCTION", strings.Repeat("ab", 32) }},
		"other number":        {kind: ports.EventTransfer, change: func(e *inbox.Event) { e.Detail["external_tx_id"] = "0xabd" }},
		"impossible account":  {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.ProviderAccount = "my vault" }},
		"impossible asset":    {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.Asset = "US DT" }},
		"impossible network":  {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.Network = "TRC 20" }},
		"impossible number":   {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.ExternalTxID = "0x\nabc" }},
		"no account":          {kind: ports.EventTransfer, of: func(x *ports.Transfer) { x.ID.ProviderAccount = "" }},
	} {
		if c.of == nil {
			c.of = same
		}
		e := inbox.Event{Key: inbox.Key{Provider: "sim", EventID: "e1"}, Digest: sha256.Sum256([]byte(name)), Kind: c.kind, Raw: []byte(name), Evidence: inbox.Transfer("sim", line(c.of))}
		if c.kind == ports.EventScreening {
			e.Evidence = inbox.Screening("sim", line(c.of))
		}
		if c.change != nil {
			c.change(&e)
		}
		m := inboxmem.New()
		l := listens(nothing)
		l.Environment = "SIMULATED"
		r, err := must(inbox.New(m, must(inbox.NewMerger(sealer(1), post, unheard)), l)).Accept(t.Context(), e)
		asked, disposition := map[inbox.Lookup]int{}, inbox.UnknownReference
		if c.want {
			asked[ask], disposition = 1, inbox.Triggered
		}
		if got := m.Questions(); err != nil || r.Result.Disposition != disposition || !maps.Equal(got, asked) {
			t.Error(name, r.Result, got, err)
		}
	}
	real := id
	real.Env, real.ExternalTxID = "PRODUCTION", "0xabc" // No transaction on that chain has this form.
	l := listens(nothing)
	l.Environment = "PRODUCTION"
	e := inbox.Event{Key: inbox.Key{Provider: "sim", EventID: "e1"}, Kind: ports.EventTransfer, Raw: []byte("x"), Digest: sha256.Sum256([]byte("x")),
		Evidence: inbox.Transfer("sim", line(func(x *ports.Transfer) { x.ID = real }))}
	if r, err := must(inbox.New(inboxmem.New(), must(inbox.NewMerger(sealer(1), post, unheard)), l)).Accept(t.Context(), e); err != nil || r.Result.Disposition != inbox.UnknownReference {
		t.Error("impossible transaction", r.Result, err)
	}
}

// torn is a transaction in which one step fails.
type torn struct {
	broken
	guard, trigger error
}

func (x torn) Guard(context.Context, string) error                      { return x.guard }
func (x torn) Trigger(context.Context, inbox.Lookup, int) (bool, error) { return true, x.trigger }

type tornStore struct {
	inbox.Store[torn]
	tx torn
}

func (s tornStore) Receive(_ context.Context, e inbox.Event) (inbox.Record, error) {
	return inbox.Record{Event: e, State: inbox.Received}, nil
}

func (s tornStore) Consume(ctx context.Context, _ inbox.Key, apply func(context.Context, torn, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	out, err := apply(ctx, s.tx, event("e1", "1", inbox.Final, "SUCCEEDED", "1"))
	return inbox.Record{Result: out}, err
}

func TestQuestionFailures(t *testing.T) {
	down := errors.New("connection lost")
	merger := must(inbox.NewMerger(sealer(1), func(context.Context, torn, inbox.Change) (string, error) { return "", nil }, unheard))
	rule := inbox.Rule[torn]{Lock: func(inbox.Event) string { return "P1" }, Knows: func(context.Context, torn, inbox.Event) (inbox.Standing, error) { return inbox.Recorded, nil }}
	for _, tx := range []torn{{guard: down}, {trigger: down}} {
		s := must(inbox.New(tornStore{tx: tx}, merger, inbox.Listener[torn]{Environment: "sandbox", Rules: map[ports.EventKind]inbox.Rule[torn]{ports.EventPayout: rule}}))
		if r, err := s.Accept(t.Context(), event("e1", "1", inbox.Final, "SUCCEEDED", "1")); !errors.Is(err, down) || r.Result != (inbox.Result{}) {
			t.Error(r.Result, err)
		}
	}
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
				if _, err := s.tell(t.Context(), e); err != nil {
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
			if f := known(t, m, "payout:simva:P1"); f.Stage != inbox.Final || f.Outcome != "SUCCEEDED" || f.Progress != dec("1000") || settled != 1 {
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
		if _, err := s.tell(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if f := known(t, m, "payout:simva:P1"); f.Outcome != "SUCCEEDED" {
		t.Fatal(f)
	}
	equal(t, m.Effects(), "APPLIED:SUCCEEDED", "DIVERGENT:FAILED_UNPAID")
}

func TestFailureIsRetriedOnce(t *testing.T) {
	m := inboxmem.New()
	broken := errors.New("ledger unavailable")
	failing := true
	s := must(inbox.New(m, must(inbox.NewMerger(sealer(1), post, unheard)), listens(func(_ context.Context, tx memTx, e inbox.Event) error {
		tx.Post(e.Key.EventID)
		if failing && e.Key.EventID != "e2" {
			return broken // After the write, so that the rollback matters.
		}
		return nil
	})))
	first := event("e1", "1", inbox.Open, "ACCEPTED", "0")
	if r, err := s.Accept(t.Context(), first); !errors.Is(err, broken) || r.State != inbox.Received || r.Attempts != 1 {
		t.Fatal(r.State, err)
	}
	if f := known(t, m, "payout:simva:P1"); len(m.Effects()) != 0 || f.Stage != inbox.None || len(m.Questions()) != 0 {
		t.Fatal("a failed attempt left something behind", m.Effects(), f)
	}
	second := event("e2", "2", inbox.Final, "SUCCEEDED", "1000")
	second.Fact.Subject = "payout:simva:P2"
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
	if r, err := s.Accept(t.Context(), first); err != nil || r.Replay || r.Attempts != 3 || r.Result.Reference != "P1" {
		t.Fatal("a repeated delivery must finish the event", r.Result, err)
	}
	if n, err := s.Resume(t.Context(), 10); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	equal(t, m.Effects(), "e2", "e1")
	if len(m.Questions()) != 2 {
		t.Fatal(m.Questions())
	}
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
	s := must(inbox.New(m, must(inbox.NewMerger(sealer(1), post, unheard)), listens(func(_ context.Context, tx memTx, e inbox.Event) error {
		cancel()
		tx.Post(e.Key.EventID)
		return nil
	})))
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
func (broken) Guard(context.Context, string) error                { panic("a fact needs no name") }
func (broken) Trigger(context.Context, inbox.Lookup, int) (bool, error) {
	panic("a fact asks nothing")
}

func TestFactFailures(t *testing.T) {
	down := errors.New("connection lost")
	m := must(inbox.NewMerger(sealer(1), func(context.Context, broken, inbox.Change) (string, error) {
		t.Fatal("effect without a fact")
		return "", nil
	}, unheard))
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
		"digest": func(e *inbox.Event) { e.Raw = []byte("other") },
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
		if r.Result != (inbox.Result{Disposition: inbox.Triggered, Reference: "P1"}) {
			t.Fatal(r.Result)
		}
		if !r.Replay {
			firsts++
		}
	}
	if got := m.Questions(); firsts != 1 || len(got) != 1 || got[inbox.Lookup{Provider: "simva", Environment: "sandbox", Kind: ports.EventPayout, Reference: "P1", Recorded: true}] != 1 {
		t.Fatal(firsts, got)
	}
}

// An observation needs a complete subject and a known origin. A message is none,
// whatever it is about and however well it is numbered.
func TestApplyRefusesUnknownOrigin(t *testing.T) {
	m := inboxmem.New()
	merger := must(inbox.NewMerger(sealer(1), post, unheard))
	apply := func(from inbox.Source, subject string) (out inbox.Result, err error) {
		e := event("", "1", inbox.Final, "SUCCEEDED", "1")
		e.Fact.Subject = subject
		err = m.Within(t.Context(), func(ctx context.Context, tx memTx) error {
			out, err = merger.Apply(ctx, tx, from, e.Evidence)
			return err
		})
		return out, err
	}
	for _, from := range []inbox.Source{{}, {Channel: "GUESS", Reference: "1"}, {Channel: inbox.Webhook}, {Channel: inbox.Webhook, Reference: "e1"}} {
		for _, subject := range []string{"payout:sim:P1", "kyc:sim:A1:1", "account:sim:V1", "transfer:sim:T1", "screening:sim:T1", "reversal:sim:T1"} {
			if r, err := apply(from, subject); !errors.Is(err, inbox.ErrInvalid) || r != (inbox.Result{}) || known(t, m, subject).Stage != inbox.None {
				t.Error("accepted", from, subject, err)
			}
		}
	}
	if _, err := apply(inbox.Source{Channel: inbox.Query}, ""); !errors.Is(err, inbox.ErrInvalid) || len(m.Effects()) != 0 {
		t.Fatal(err)
	}
	for i, from := range []inbox.Source{{Channel: inbox.Request}, {Channel: inbox.Response}, {Channel: inbox.Query}, {Channel: inbox.Statement}, {Channel: inbox.Query, Reference: "q1"}} {
		subject := fmt.Sprint("payout:P", i)
		if r, err := apply(from, subject); err != nil || r.Disposition != inbox.Applied || known(t, m, subject).Source != from {
			t.Error("refused", from, err)
		}
	}
}

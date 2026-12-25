package walletrecon

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestResultOrder(t *testing.T) {
	for n, want := range map[Counts]Result{
		{1, 1, 1, 1}: Incomplete, {0, 0, 1, 0}: Incomplete, {2, 1, 0, 1}: Unequal, {1, 0, 0, 1}: Waiting, {1, 0, 0, 0}: Equal, {}: NoItems,
	} {
		if got := n.result(); got != want {
			t.Error(n, got, want)
		}
	}
	if out := round.conclude(Bank, nil); out.Result != NoItems {
		t.Error(out)
	}
}

// The same content has the same digest, however and whenever it was read.
func TestReconUnchanged(t *testing.T) {
	s, o, _, _ := waitingDeposit()
	first := s.run(t, round, Bank)
	later := round
	later.CutAt = noon.Add(time.Minute)
	o.AsOf, o.Cut, o.Completed, o.Snapshot = noon, 6, 6, 51
	next := s.run(t, later, Bank)
	slices.Reverse(next.Items)
	if first.Digest(3) != next.Digest(3) || len(first.Digest(3)) != 64 {
		t.Error("the same content differs")
	}
}

// Running out of time is a change, although no amount has moved.
func TestReconPendingTurns(t *testing.T) {
	s, o, _, _ := waitingDeposit()
	o.Posted = num("105")
	s.line(usd, Deposit, "5", "") // Something else differs all the time, so the result stays.
	first := s.run(t, round, Bank)
	later := round
	later.CutAt = noon.Add(time.Hour)
	o.AsOf = later.CutAt
	next := s.run(t, later, Bank)
	first.want(t, Unequal, Counts{Compared: 1, Differences: 1, Unbooked: 1})
	next.want(t, Unequal, Counts{Compared: 1, Differences: 2})
	if next.Digest(3) == first.Digest(3) {
		t.Error("nobody would hear of it")
	}
}

func TestDigestCovers(t *testing.T) {
	one, two := num("1"), num("2")
	make := func() Outcome {
		return Outcome{Check: Bank, Result: Unequal, Items: []Item{{Level: LineLevel, Pool: usd, Kind: Deposit, Subject: "dep-1", Transfer: 4, Book: &one, Outside: &one, Difference: &one, Held: &one, InTransit: &one, State: Different, Reason: Divergent}},
			Debts: []Debt{{"OVERPAID", "USD", one, 1, true}}}
	}
	seen := map[string]int{make().Digest(1): -1}
	if make().Digest(1) == make().Digest(2) {
		t.Error("other limits, same digest")
	}
	for i, change := range []func(*Outcome){
		func(o *Outcome) { o.Check = Custody }, func(o *Outcome) { o.Result = Incomplete },
		func(o *Outcome) { o.Items[0].Level = PoolLevel }, func(o *Outcome) { o.Items[0].Environment = "x" }, func(o *Outcome) { o.Items[0].Provider = "x" },
		func(o *Outcome) { o.Items[0].Account = "x" }, func(o *Outcome) { o.Items[0].Network = "x" }, func(o *Outcome) { o.Items[0].Currency = "x" }, func(o *Outcome) { o.Items[0].Vault = "x" },
		func(o *Outcome) { o.Items[0].Kind = Payout }, func(o *Outcome) { o.Items[0].Subject = "x" }, func(o *Outcome) { o.Items[0].Transfer = 5 },
		func(o *Outcome) { o.Items[0].Book = &two }, func(o *Outcome) { o.Items[0].Outside = &two }, func(o *Outcome) { o.Items[0].Difference = &two },
		func(o *Outcome) { o.Items[0].Held = nil }, func(o *Outcome) { o.Items[0].InTransit = nil }, func(o *Outcome) { o.Items[0].State = Matched }, func(o *Outcome) { o.Items[0].Reason = Overpaid },
		func(o *Outcome) { o.Items = nil }, func(o *Outcome) { o.Debts = nil }, func(o *Outcome) { o.Debts[0].Kind = "x" }, func(o *Outcome) { o.Debts[0].Currency = "x" },
		func(o *Outcome) { o.Debts[0].Amount = two }, func(o *Outcome) { o.Debts[0].Customers = 2 }, func(o *Outcome) { o.Debts[0].Booked = false },
	} {
		o := make()
		change(&o)
		if old, dup := seen[o.Digest(1)]; dup {
			t.Error("not covered", i, old)
		}
		seen[o.Digest(1)] = i
	}
}

// A sum that cannot be represented is an error and never a rounded figure.
func TestNothingIsRounded(t *testing.T) {
	huge := num("99999999999999999999999999999999999999")
	for range 3 {
		var err error
		if huge, err = huge.Mul(num("99999999999999999999999999999999999999")); err != nil {
			t.Fatal(err)
		}
	}
	var m maths
	m.add(huge, num("0.000000000000000001"))
	if m.err == nil {
		t.Error("rounded")
	}
	first := m.err
	if m.sub(num("1"), num("1")); m.err != first {
		t.Error("forgotten")
	}
	// Nor is there any conclusion. One check of an earlier step may have such a sum.
	bank := bankOnly("1", "1").run(t, round, Bank)
	small := num("0.000000000000000001")
	bank.Items[0].Book = &huge
	bank.Items = append(bank.Items, bank.Items[0])
	bank.Items[1].Book = &small
	if out, err := Cover(round, bank, (&scene{}).run(t, round, Custody), nil, nil); err == nil || errors.Is(err, ErrBooks) || out.Result != "" || out.Items != nil {
		t.Error(err, out)
	}
	if out, err := m.final(Outcome{Result: Equal}); err != first || out.Result != "" {
		t.Error(err, out)
	}
}

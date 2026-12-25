package walletrecon

import (
	"errors"
	"testing"
	"time"
)

// since is a pool that a sealed round found equal at 300 in cut 3. Since then one
// deposit of 30 came in, and nothing else is handed in.
func since() (*scene, *Outside) {
	s := &scene{}
	o := s.pool(usd, "330", "330")
	o.Base = &Base{Cut: 3, Posted: num("300")}
	s.line(usd, Deposit, "30", "dep-9")
	s.booked(usd, Deposit, "dep-9", "30")
	return s, o
}

func TestReconBase(t *testing.T) {
	s, o := since()
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
	// What was settled before may be handed in as well.
	s.line(usd, Deposit, "200", "dep-1").Cut = 1
	s.booked(usd, Deposit, "dep-1", "200")
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
	// Without a base the same rows are not the whole history.
	o.Base = nil
	s.compare(t, round, Bank, s.Input).find(t, BalanceGap)
	// Once more at the cut of the base itself.
	s = &scene{}
	o = s.pool(usd, "300", "300")
	o.Base = &Base{Cut: 5, Posted: num("300")}
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
	o.Base.Posted = num("299.99")
	s.compare(t, round, Bank, s.Input).find(t, BalanceGap).says(t, Different, "300", "300", "0")
}

// A document that changed since comes with all of its lines, or it does not add up.
func TestReconBaseChanged(t *testing.T) {
	scenes := func(old bool) Outcome {
		s := &scene{}
		s.pool(usd, "240", "240").Base = &Base{Cut: 3, Posted: num("300")}
		if old {
			s.line(usd, Payout, "40", "wd-1").Cut = 3
		}
		s.line(usd, Payout, "60", "wd-1").Cut = 4
		s.booked(usd, Payout, "wd-1", "-100")
		return s.compare(t, round, Bank, s.Input)
	}
	scenes(true).want(t, Equal, Counts{Compared: 1})
	out := scenes(false)
	out.want(t, Unequal, Counts{Compared: 1, Differences: 1, Unbooked: 1})
	out.find(t, BalanceGap)
	out.find(t, BookedAhead).says(t, Unbooked, "-100", "-60", "40")
	// Money taken back from an old deposit is seen, with nothing listed for it.
	s := &scene{}
	s.pool(usd, "250", "300").Base = &Base{Cut: 3, Posted: num("300")}
	s.line(usd, Deposit, "200", "dep-1").Cut = 2
	s.booked(usd, Deposit, "dep-1", "150")
	out = s.compare(t, round, Bank, s.Input)
	out.want(t, Unequal, Counts{Compared: 1, Differences: 1})
	out.find(t, Divergent).says(t, Different, "150", "200", "50")
}

// A line that no cut has listed is not settled, however old its document is.
func TestReconBaseUnlisted(t *testing.T) {
	s, _ := since()
	s.Books[0].Balance = num("290")
	s.line(usd, Payout, "40", "wd-1").Cut = 0
	s.booked(usd, Payout, "wd-1", "-40")
	out := s.compare(t, round, Bank, s.Input)
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
	out.find(t, BookedAhead).says(t, Unbooked, "-40", "0", "40")
}

func TestReconBaseLeftOut(t *testing.T) {
	for name, forget := range map[string]func(*Input){
		"line":     func(in *Input) { in.Lines = nil },
		"document": func(in *Input) { in.Documents = nil },
		"both":     func(in *Input) { in.Lines, in.Documents = nil, nil },
	} {
		s, _ := since()
		forget(&s.Input)
		if out := s.compare(t, round, Bank, s.Input); out.Items[0].Reason != BalanceGap {
			t.Error(name, out.Items[0])
		}
	}
	// This is the limit of it. Two wrong documents without a net amount are not missed.
	s := &scene{}
	o := s.pool(usd, "300", "300")
	o.Base = &Base{Cut: 3, Posted: num("300")}
	s.line(usd, Deposit, "50", "dep-2")
	s.line(usd, Payout, "50", "wd-2")
	s.booked(usd, Deposit, "dep-2", "40")
	s.booked(usd, Payout, "wd-2", "-40")
	s.compare(t, round, Bank, s.Input).want(t, Unequal, Counts{Compared: 1, Differences: 1, Unbooked: 1})
	s.Lines, s.Documents = nil, nil
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
}

// Each pool has a base of its own, or none.
func TestReconBaseOfPool(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "110", "110").Base = &Base{Cut: 4, Posted: num("100")}
	s.line(erc, Deposit, "10", "dep-1")
	s.booked(erc, Deposit, "dep-1", "10")
	s.line(eth, Deposit, "2", "").Place = Platform
	s.Outside[0].Posted = num("2")
	out := s.compare(t, round, Custody, s.Input)
	out.want(t, Waiting, Counts{Compared: 2, Unbooked: 1})
	out.find(t, PlatformUnclaimed).says(t, Unbooked, "0", "2", "2")
}

func TestReconBaseRefused(t *testing.T) {
	for name, b := range map[string]Base{"later than the cut": {6, num("300")}, "without a cut": {0, num("300")}, "too precise": {3, num("300.001")}} {
		s, o := since()
		o.Base = &b
		if out, err := Compare(round, Bank, s.Input); !errors.Is(err, ErrInvalid) || out.Result != "" {
			t.Error(name, err, out)
		}
	}
}

// What the closing of a day has set apart for the next one was booked before the base
// and listed after it. The next round has to have it again.
func TestReconBaseNextDay(t *testing.T) {
	s := &scene{}
	o := closingPool(s, "360", "310")
	o.Base = &Base{Cut: 3, Posted: num("300")}
	s.line(usd, Deposit, "10", "dep-9")
	s.booked(usd, Deposit, "dep-9", "10")
	ahead := s.line(usd, Deposit, "50", "dep-10")
	ahead.Cut, ahead.At = 8, dayEnd
	s.booked(usd, Deposit, "dep-10", "50").At = dayCut.Add(time.Minute)
	out := s.compare(t, closing, Bank, s.Input)
	out.want(t, Equal, Counts{Compared: 1})
	out.find(t, NextDay).says(t, Matched, "50", "50", "0")

	next := &scene{}
	o = next.pool(usd, "360", "360")
	o.Cut, o.Completed, o.Base = 8, 8, &Base{Cut: 5, Posted: num("310")}
	next.compare(t, round, Bank, next.Input).find(t, BalanceGap)
	next.Lines, next.Documents = s.Lines[1:], s.Documents[1:]
	next.compare(t, round, Bank, next.Input).want(t, Equal, Counts{Compared: 1})
}

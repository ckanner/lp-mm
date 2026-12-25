package walletrecon

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata"
)

func moment(text string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		panic(err)
	}
	return at
}

func TestReconBusinessDay(t *testing.T) {
	for at, want := range map[string]string{
		"2026-12-25T15:59:59.999999Z": "2026-12-25",
		"2026-12-25T16:00:00Z":        "2026-12-26",
		"2026-12-25T16:00:00.000001Z": "2026-12-26",
	} {
		if day, err := Day(moment(at), "Asia/Hong_Kong"); err != nil || day.Format(time.DateOnly) != want {
			t.Error(at, day, err)
		}
	}
}

func TestReconDayLength(t *testing.T) {
	for _, c := range [][3]string{
		{"2026-12-25", "Asia/Hong_Kong", "2026-12-25T16:00:00Z"},
		{"2026-03-08", "America/New_York", "2026-03-09T04:00:00Z"}, // 23 hours
		{"2026-11-01", "America/New_York", "2026-11-02T05:00:00Z"}, // 25 hours
		{"2026-12-31", "UTC", "2027-01-01T00:00:00Z"},
	} {
		day, _ := time.Parse(time.DateOnly, c[0])
		if end, err := DayEnd(day, c[1]); err != nil || !end.Equal(moment(c[2])) {
			t.Error(c, end, err)
		}
	}
	for _, zone := range []string{"", "Local", "Mars/Olympus"} {
		if _, err := Day(noon, zone); !errors.Is(err, ErrInvalid) {
			t.Error(zone, err)
		}
		if _, err := DayEnd(noon, zone); !errors.Is(err, ErrInvalid) {
			t.Error(zone, err)
		}
	}
	// Cairo has no midnight between these two days.
	if end, err := DayEnd(time.Date(2026, 4, 23, 0, 0, 0, 0, time.UTC), "Africa/Cairo"); !errors.Is(err, ErrInvalid) {
		t.Error(end, err)
	}
}

var (
	dayEnd = moment("2026-12-25T16:00:00Z")
	// An hour after midnight, ten minutes after the cut of the day.
	closing = Round{Environment: "SIMULATED", CutAt: dayEnd.Add(time.Hour), DayEnd: dayEnd, Limits: limits}
	dayCut  = dayEnd.Add(50 * time.Minute)
)

func closingPool(s *scene, book, outside string) *Outside {
	o := s.pool(usd, book, outside)
	o.AsOf, o.Completed = dayCut, 8
	return o
}

func TestReconLateClose(t *testing.T) {
	for late, reason := range map[time.Duration]Reason{0: "", 2 * time.Hour: "", 2*time.Hour + 1: LateCut, -1: LateCut} {
		s := &scene{}
		closingPool(s, "10", "10").AsOf = dayEnd.Add(late)
		r := closing
		r.CutAt = dayEnd.Add(2 * time.Hour)
		if out := s.run(t, r, Bank); out.Items[0].Reason != reason {
			t.Error(late, out.Items[0])
		}
	}
	s := &scene{Input: Input{Channels: []Channel{{"SIMULATED", "simva", "va-1", "", ""}}}}
	s.run(t, closing, Bank).find(t, NotListed)
}

// The round itself has to be in time. Afterwards the books contain what nobody had
// booked when the day was decided.
func TestReconAfterWindow(t *testing.T) {
	s := &scene{}
	closingPool(s, "10", "10")
	for after, reason := range map[time.Duration]Reason{2 * time.Hour: "", 2*time.Hour + 1: LateCut} {
		r := closing
		r.CutAt = dayEnd.Add(after)
		if out := s.run(t, r, Bank); out.Items[0].Reason != reason {
			t.Error(after, out.Items[0])
		}
	}
	// Neither may the balance be of a later moment than the books.
	for ahead, reason := range map[time.Duration]Reason{skew: "", skew + 1: LateCut} {
		r := closing
		r.CutAt = dayCut.Add(-ahead)
		if out := s.run(t, r, Bank); out.Items[0].Reason != reason {
			t.Error(ahead, out.Items[0])
		}
	}
}

func TestReconNoWindow(t *testing.T) {
	s := &scene{}
	closingPool(s, "10", "10").AsOf = dayEnd
	r := closing
	r.Limits.Window = 0
	s.run(t, r, Bank).want(t, Incomplete, Counts{Missing: 1})
}

// The cut of the day stays. What was on its way at that moment may still be booked.
func TestReconDayFinal(t *testing.T) {
	s := &scene{}
	closingPool(s, "0", "100")
	l := s.line(usd, Deposit, "100", "dep-1")
	l.At = dayEnd.Add(-time.Minute)
	d := s.booked(usd, Deposit, "dep-1", "0")
	d.Pending = KYTPending
	r := closing
	r.Limits.Pending = map[Reason]time.Duration{KYTPending: 3 * time.Hour}
	s.run(t, r, Bank).want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
	r.CutAt = dayEnd.Add(2 * time.Hour)
	d.Booked, s.Books[0].Balance = num("100"), num("100")
	s.run(t, r, Bank).want(t, Equal, Counts{Compared: 1})
}

// The day is compared with its own cut, not with the one that came after.
func TestReconFirstCut(t *testing.T) {
	s := &scene{}
	closingPool(s, "150", "100")
	l := s.line(usd, Deposit, "50", "dep-2")
	l.Cut, l.At = 7, dayEnd.Add(time.Minute)
	s.booked(usd, Deposit, "dep-2", "50").At = closing.CutAt
	out := s.run(t, closing, Bank)
	out.want(t, Equal, Counts{Compared: 1})
	out.Items[0].says(t, Matched, "100", "100", "0")
	out.find(t, NextDay).says(t, Matched, "50", "50", "0")
	out = s.run(t, Round{Environment: "SIMULATED", CutAt: closing.CutAt, Limits: limits}, Bank) // During the day nothing is put off.
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
}

// A payment that was overdue at the cut is a finding of this day, not of the next.
func TestReconNextDayOverdue(t *testing.T) {
	for name, c := range map[string]struct {
		at    time.Time
		limit time.Duration
		want  Counts
	}{
		"in time":                   {dayCut.Add(-time.Hour), time.Hour, Counts{Compared: 1}},
		"overdue":                   {dayCut.Add(-time.Hour - 1), time.Hour, Counts{Compared: 1, Differences: 1}},
		"no number":                 {dayCut.Add(-time.Minute), 0, Counts{Compared: 1, Differences: 1}},
		"no number, but after it":   {dayCut, 0, Counts{Compared: 1}},
		"overdue by either's clock": {dayCut.Add(-time.Hour - 1), time.Hour, Counts{Compared: 1, Differences: 1}},
	} {
		s := &scene{}
		closingPool(s, "-50", "0")
		l := s.line(usd, Payout, "50", "wd-1")
		l.Cut, l.At = 7, dayCut.Add(time.Minute)
		s.booked(usd, Payout, "wd-1", "-50").At = c.at
		r := closing
		r.Limits.Pending = map[Reason]time.Duration{BookedAhead: c.limit}
		if name == "overdue by either's clock" {
			r.CutAt = dayCut.Add(-skew)
		}
		if out := s.run(t, r, Bank); out.Counts != c.want {
			t.Error(name, out.Counts, out.Items)
		}
	}
}

func TestReconNextDayProof(t *testing.T) {
	for name, c := range map[string]struct {
		cut    int64
		at     time.Time
		booked string
		amount string
		moved  string
		want   Counts
	}{
		"listed later":             {8, dayEnd, "50", "50", "50", Counts{Compared: 1}},
		"posted later":             {0, dayCut.Add(1), "50", "50", "50", Counts{Compared: 1}},
		"neither":                  {0, dayCut, "50", "50", "", Counts{Compared: 1, Unbooked: 1}},
		"in a cut not read to end": {9, dayCut, "50", "50", "", Counts{Compared: 1, Unbooked: 1}},
		"more booked than listed":  {8, dayEnd, "60", "50", "50", Counts{Compared: 1, Unbooked: 1}},
		"less booked than listed":  {8, dayEnd, "40", "50", "40", Counts{Compared: 1}},
		"not booked":               {8, dayEnd, "0", "50", "", Counts{Compared: 1}},
		"booked the wrong way":     {8, dayEnd, "-50", "50", "", Counts{Compared: 1, Differences: 1}},
	} {
		s := &scene{}
		closingPool(s, c.booked, "0")
		l := s.line(usd, Deposit, c.amount, "dep-3")
		l.Cut, l.At = c.cut, c.at
		s.booked(usd, Deposit, "dep-3", c.booked).At = dayEnd.Add(55 * time.Minute)
		out := s.run(t, closing, Bank)
		moved := ""
		for _, i := range out.Items {
			if i.Reason == NextDay {
				moved = said(i.Book)
			}
		}
		if out.Counts != c.want || moved != c.moved {
			t.Error(name, out.Counts, moved)
		}
	}
}

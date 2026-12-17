package risk_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Compute the summary independently from the full, potentially unsorted
// booking history. No event ID order or wait duration is assumed.
func summarize(t *testing.T, p risk.Position) risk.Position {
	t.Helper()
	s := risk.LotSummary{Count: int64(len(p.Lots))}
	for _, l := range p.Lots {
		s.Total, _ = s.Total.Add(l.Quantity)
		if l.OpenedAt.After(s.LastOpened) {
			s.LastOpened = l.OpenedAt
		}
		first := &s.FirstDelayed
		if l.OpenedAt.Equal(l.DueAt) {
			first = &s.FirstImmediate
		}
		if first.IsZero() || l.DueAt.Before(*first) {
			*first = l.DueAt
		}
	}
	for _, l := range p.Lots {
		if l.DueAt.After(s.LastOpened) {
			s.Pending = append(s.Pending, l)
		}
	}
	p.Lots = nil
	got, err := p.WithLotSummary(s)
	if err != nil || !got.Valid() || len(got.Lots) != 0 || p.Valid() {
		t.Fatal("inconsistent summary", s, got, err)
	}
	clear(s.Pending) // the caller no longer owns any data used by got
	return got
}

func TestLotSummaryEvidence(t *testing.T) {
	full := open(t, "-0.3", "30")
	p := full
	p.Lots = nil
	p.Revision = 3
	q := p.Net.Abs()
	later := at.Add(time.Microsecond)
	s := risk.LotSummary{Count: 2, Total: q, FirstImmediate: at, LastOpened: later}
	bound, err := p.WithLotSummary(s)
	if err != nil || !bound.Valid() {
		t.Fatal(bound, err)
	}
	over := s
	over.Total = n("0.300000000000000001")
	if _, err := p.WithLotSummary(over); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("expired lots diverge from net by a single unit", err)
	}
	for _, x := range []risk.Position{full, bound} {
		x.Revision = 3
		if _, err := x.WithLotSummary(s); !errors.Is(err, risk.ErrInvalid) {
			t.Fatal("rebound lot evidence", err)
		}
	}
	p.Average = n("101")
	if _, err := p.WithLotSummary(s); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("inconsistent basis", err)
	}
	for _, change := range []func(*risk.Position){
		func(x *risk.Position) { x.Lots = full.Lots },
		func(x *risk.Position) { x.Net = q },
		func(x *risk.Position) { x.Entity = "another" },
		func(x *risk.Position) { x.Instrument = "BTC/USD" },
		func(x *risk.Position) { x.Revision++ },
		func(x *risk.Position) { x.Net, x.OpenCost, x.Average = n("0"), n("0"), n("0") },
	} {
		x := bound
		change(&x)
		if x.Valid() || !bound.Valid() {
			t.Fatal("summary reused after position changed", x)
		}
	}
	if _, err := bound.Apply(4, risk.Movement{At: at, Quantity: n("0.1"), Value: n("-10")}); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("cannot reconstruct individual remainders", err)
	}
}

func TestLotSummaryInvalid(t *testing.T) {
	p := move(t, open(t, "0.1", "-10"), "0.2", "-20", 1)
	s := risk.LotSummary{Count: 2, Total: p.Net, FirstDelayed: p.Lots[0].DueAt, LastOpened: p.Lots[1].OpenedAt, Pending: p.Lots}
	p.Lots = nil
	p.Revision = 3
	if _, err := p.WithLotSummary(s); err != nil {
		t.Fatal(err)
	}
	for i, change := range []func(*risk.LotSummary){
		func(x *risk.LotSummary) { x.Count = 0 },
		func(x *risk.LotSummary) { x.Count = -1 },
		func(x *risk.LotSummary) { x.Count = 1 },
		func(x *risk.LotSummary) { x.Count = 3 },
		func(x *risk.LotSummary) {
			x.Count = 4
			x.Pending = nil
			x.FirstDelayed = time.Time{}
			x.FirstImmediate = at
		},
		func(x *risk.LotSummary) { x.Total = x.Total.Neg() },
		func(x *risk.LotSummary) { x.Total = n("0.300000000000000001") },
		func(x *risk.LotSummary) { x.LastOpened = time.Time{} },
		func(x *risk.LotSummary) { x.LastOpened = x.LastOpened.Add(time.Nanosecond) },
		func(x *risk.LotSummary) { x.LastOpened = x.LastOpened.Add(time.Microsecond) },
		func(x *risk.LotSummary) { x.FirstImmediate = x.LastOpened.Add(time.Microsecond) },
		func(x *risk.LotSummary) { x.FirstImmediate = at.Add(time.Nanosecond) },
		func(x *risk.LotSummary) { x.FirstImmediate = at },
		func(x *risk.LotSummary) { x.FirstDelayed = time.Time{} },
		func(x *risk.LotSummary) { x.FirstDelayed = x.FirstDelayed.Add(time.Nanosecond) },
		func(x *risk.LotSummary) { x.FirstDelayed = x.FirstDelayed.Add(-time.Microsecond) },
		func(x *risk.LotSummary) { x.FirstDelayed = x.Pending[1].DueAt },
		func(x *risk.LotSummary) { x.Pending[0].EventID = 0 },
		func(x *risk.LotSummary) { x.Pending[0].EventID = x.Pending[1].EventID },
		func(x *risk.LotSummary) { x.Pending[0].OpenedAt = x.LastOpened.Add(time.Microsecond) },
		func(x *risk.LotSummary) { x.Pending[0].OpenedAt = time.Time{} },
		func(x *risk.LotSummary) { x.Pending[0].DueAt = x.LastOpened },
		func(x *risk.LotSummary) { x.Pending[1].DueAt = x.Pending[1].DueAt.Add(time.Nanosecond) },
		func(x *risk.LotSummary) { x.Pending[1].Quantity = n("0.200000000000000001") },
		func(x *risk.LotSummary) { x.Pending[1].Quantity = n("0.199999999999999999") },
		func(x *risk.LotSummary) { x.Pending[0].Quantity = n("0"); x.Pending[1].Quantity = p.Net },
		func(x *risk.LotSummary) {
			x.Pending[0].Quantity, _ = n("0.000000000000000001").Mul(n("0.1"))
			x.Pending[1].Quantity, _ = x.Total.Sub(x.Pending[0].Quantity)
		},
		func(x *risk.LotSummary) {
			x.Pending = nil
			x.FirstDelayed = time.Time{}
			x.FirstImmediate = at
			x.Count = 1
		},
	} {
		x := s
		x.Pending = slices.Clone(s.Pending)
		change(&x)
		if _, err := p.WithLotSummary(x); !errors.Is(err, risk.ErrInvalid) {
			t.Fatal("invalid summary accepted", i, x, err)
		}
	}
}

func TestLotSummaryDeadlines(t *testing.T) {
	// The oldest delayed lot is due exactly at the last opening. The
	// remaining delayed lots are booked in reverse order of expiry.
	p := risk.Position{Key: key, Revision: 4, Net: n("0.1"), Average: n("100"), OpenCost: n("10")}
	for i, row := range []struct {
		q           string
		opened, due int
	}{
		{"0.01", 1, 1}, {"0.02", 0, 4}, {"0.03", 4, 7}, {"0.04", 2, 5},
	} {
		p.Lots = append(p.Lots, risk.Lot{EventID: int64(i + 1), Quantity: n(row.q), OpenedAt: at.Add(time.Duration(row.opened) * time.Second), DueAt: at.Add(time.Duration(row.due) * time.Second)})
	}
	in := fixture(summarize(t, p))
	in.At = at.Add(4*time.Second - time.Microsecond)
	if _, err := risk.Decide(in); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("future opening", err)
	}
	for _, tc := range []struct {
		sec  int
		want string
	}{{4, "-0.03"}, {5, "-0.07"}, {7, "-0.1"}} {
		in.At = at.Add(time.Duration(tc.sec) * time.Second)
		d := check(t, in, risk.Expired, tc.want, tc.want, "ELIGIBLE")
		if d.DueAt != p.Lots[0].DueAt {
			t.Fatal(d)
		}
	}
	// The same delayed boundary applies when immediate lots arrive later.
	p.Lots[0].OpenedAt, p.Lots[0].DueAt = in.At, in.At
	in.Position = summarize(t, p)
	if d := check(t, in, risk.Expired, "-0.1", "-0.1", "ELIGIBLE"); d.DueAt != p.Lots[1].DueAt {
		t.Fatal("later immediate lot masked older delayed expiry", d)
	}
	p.Lots[0].OpenedAt, p.Lots[0].DueAt = at.Add(time.Second), at.Add(time.Second)
	in.Position = summarize(t, p)
	in.At = p.Lots[1].DueAt
	in.Config.Long.Band = n("0")
	d := check(t, in, risk.Expired, "-0.1", "-0.1", "ELIGIBLE")
	if d.DueAt != p.Lots[1].DueAt {
		t.Fatal(d)
	}
	p.Lots = p.Lots[:1]
	p.Net, p.OpenCost = n("0.01"), n("1")
	in.Position = summarize(t, p)
	d = check(t, in, risk.Normal, "-0.01", "-0.01", "ELIGIBLE")
	if d.DueAt != in.At.Add(in.Config.MaxExcess) {
		t.Fatal(d)
	}
}

func TestLotSummaryWidePendingTotal(t *testing.T) {
	p := open(t, "1000000000000000000000", "-1000000000000000000000")
	p.Revision = 3
	p.Lots = []risk.Lot{
		{EventID: 1, Quantity: n("0.000000000000000001"), OpenedAt: at, DueAt: at},
		{EventID: 2, Quantity: n("999999999999999999999"), OpenedAt: at, DueAt: at.Add(time.Second)},
		{EventID: 3, Quantity: n("0.999999999999999999"), OpenedAt: at, DueAt: at.Add(time.Second)},
	}
	got, err := risk.Decide(fixture(summarize(t, p)))
	want, err2 := risk.Decide(fixture(p))
	if err != nil || err2 != nil || got != want || got.Mode != risk.Expired {
		t.Fatal(got, want, err, err2)
	}
}

func TestLotSummaryCountBound(t *testing.T) {
	p := open(t, "0.000000000000000001", "-0.000000000000000001")
	p.Revision = 2
	p.Lots = nil
	s := risk.LotSummary{Count: 2, Total: p.Net, LastOpened: at, FirstImmediate: at}
	if _, err := p.WithLotSummary(s); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("two positive lots share a single tick", err)
	}
	p.Net = n("0.000000000000000002")
	p.OpenCost = p.Net
	s.Total = p.Net
	if _, err := p.WithLotSummary(s); err != nil {
		t.Fatal(err)
	}
}

package risk_test

import (
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func compareDecisions(t *testing.T, p, s risk.Position, r *rand.Rand) {
	t.Helper()
	in := fixture(p)
	in.At = at.Add(time.Duration(5+r.IntN(55)) * time.Second)
	in.Config.BandsSet = r.IntN(2) == 0
	in.VenueAvailable = r.IntN(2) == 0
	in.Halted = r.IntN(8) == 0
	in.Pending.Sell = n(strconv.Itoa(r.IntN(3)))
	in.Pending.Buy = n(strconv.Itoa(r.IntN(3)))
	if r.IntN(3) == 0 {
		in.Bid = n("102")
	}
	executable := r.IntN(2) == 0
	route := func(risk.Decision) bool { return executable }
	want, err := risk.Resolve(in, route)
	in.Position = s
	got, err2 := risk.Resolve(in, route)
	if err != nil || err2 != nil || got != want {
		t.Fatal("decision mismatch", want, got, err, err2)
	}
	mark, err := p.Mark(in.Bid, in.Ask)
	other, err2 := s.Mark(in.Bid, in.Ask)
	if mark != other || err != err2 {
		t.Fatal("mark mismatch", mark, other, err, err2)
	}
}

func TestProjectionReplay(t *testing.T) {
	r := rand.New(rand.NewPCG(44, 121))
	p := risk.Position{Key: key}
	var cash amount.Decimal
	for id := int64(1); id <= 500; id++ {
		m := risk.Movement{At: at.Add(time.Duration(r.IntN(6)) * time.Second)}
		if r.IntN(2) == 0 {
			m.Window = win
			m.Window.LongWait = time.Duration(1+r.IntN(30)) * time.Second
		}
		m.Quantity = n(strconv.Itoa(1 + r.IntN(7)))
		if r.IntN(2) == 0 {
			m.Quantity = m.Quantity.Neg()
		}
		if p.Net.Sign() != 0 {
			p.ExcessSince, p.RouteBlocked = at, true
			switch id % 13 {
			case 0:
				m.Quantity = p.Net.Neg()
			case 7:
				m.Quantity, _ = p.Net.Neg().Mul(n("2"))
			}
		}
		m.Value, _ = m.Quantity.Neg().Mul(n(strconv.Itoa(95 + r.IntN(11))))
		cash, _ = cash.Add(m.Value)
		before := slices.Clone(p.Lots)
		got, err := p.Project(id, m)
		if err != nil {
			t.Fatal(id, err)
		}
		if p.Net.Sign() != 0 {
			s := summarize(t, p)
			compareDecisions(t, p, s, r)
			if other, err := s.Project(id, m); err != nil || other != got {
				t.Fatal("projection mismatch", id, got, other, err)
			}
		}
		next, err := p.Apply(id, m)
		if err != nil || !next.Valid() || !slices.Equal(before, p.Lots) ||
			got.Revision != id || got.Net != next.Net || got.Average != next.Average || got.OpenCost != next.OpenCost ||
			got.Realized != next.Realized || got.ExcessSince != next.ExcessSince {
			t.Fatal("replay mismatch", id, got, next, err)
		}
		// Independently check conservation of all confirmed cash, down
		// to the last unit of rounding carried on partial closes.
		basis := got.OpenCost
		if got.Net.Sign() < 0 {
			basis = basis.Neg()
		}
		if netCash, _ := got.Realized.Sub(basis); netCash != cash {
			t.Fatal("cash drift", id, netCash, cash)
		}
		if same := got.Net.Sign() == p.Net.Sign(); next.RouteBlocked != same || got.ExcessSince.IsZero() == same {
			t.Fatal("side transition", id, p, next)
		}
		p = next
	}
}

func TestProjectionBounds(t *testing.T) {
	maximum := n("99999999999999999999999999999999999999")
	tiny := n("0.000000000000000001")
	last := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	p := risk.Position{Key: key}
	buy := risk.Movement{At: at, Quantity: n("1"), Value: n("-1")}
	high := open(t, maximum.String(), maximum.Neg().String())
	long := open(t, "1", "-1")
	long.Realized = maximum
	for _, tc := range []struct {
		p  risk.Position
		id int64
		m  risk.Movement
	}{
		{risk.Position{}, 1, buy}, {risk.Position{Key: key, Revision: math.MaxInt64}, 1, buy},
		{p, 0, buy}, {high, 2, buy},
		{p, 1, risk.Movement{At: at, Quantity: tiny, Value: maximum.Neg()}},
		{p, 1, risk.Movement{At: at, Quantity: maximum, Value: tiny.Neg()}},
		{long, 2, risk.Movement{At: at, Quantity: n("-1"), Value: n("2")}},
		{p, 1, risk.Movement{At: at.Add(time.Nanosecond), Quantity: n("1"), Value: n("-1")}},
		{p, 1, risk.Movement{At: last, Quantity: n("1"), Value: n("-1"), Window: win}},
		{long, 2, risk.Movement{At: last, Quantity: n("-2"), Value: n("2"), Window: win}},
	} {
		if got, err := tc.p.Project(tc.id, tc.m); !errors.Is(err, risk.ErrInvalid) || got != (risk.Projection{}) {
			t.Fatal("invalid projection", tc, got, err)
		}
	}
	if got, err := long.Project(2, risk.Movement{At: last, Quantity: n("-1"), Value: n("1"), Window: win}); err != nil || got.Net.Sign() != 0 || got.Realized != maximum {
		t.Fatal("a flat close opens no new deadline", got, err)
	}
}

func TestPartialLotOutOfBounds(t *testing.T) {
	p := open(t, "2000000000000000000000", "-2000000000000000000000")
	p.Revision = 4
	p.Lots = nil
	for i, q := range []string{"0.000000000000000001", "1500000000000000000000", "0.999999999999999999", "499999999999999999999"} {
		p.Lots = append(p.Lots, risk.Lot{EventID: int64(i + 1), Quantity: n(q), OpenedAt: at, DueAt: at})
	}
	q := n("1000000000000000000000")
	m := risk.Movement{At: at, Quantity: q.Neg(), Value: q}
	if got, err := p.Project(5, m); err != nil || got.Net != q {
		t.Fatal("net exposure fits", got, err)
	}
	if _, err := p.Apply(5, m); !errors.Is(err, risk.ErrInvalid) || !p.Valid() {
		t.Fatal("individual FIFO remainder exceeds 38 digits", err)
	}
}

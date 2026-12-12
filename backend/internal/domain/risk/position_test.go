package risk_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func n(s string) amount.Decimal {
	d, err := amount.ParseSigned(s, 18)
	if err != nil {
		panic(err)
	}
	return d
}

var (
	key = risk.Key{Entity: "desk", Instrument: "BTC/USDT"}
	at  = time.Unix(3000, 0).UTC()
	win = risk.Window{Key: key, Revision: 2, LongWait: 30 * time.Second, ShortWait: 50 * time.Second}
)

func move(t *testing.T, p risk.Position, q, v string, sec int) risk.Position {
	t.Helper()
	a, err := p.Apply(p.Revision+1, risk.Movement{Quantity: n(q), Value: n(v), At: at.Add(time.Duration(sec) * time.Second), Window: win})
	if err != nil || !a.Valid() {
		t.Fatal(a, err)
	}
	return a
}
func open(t *testing.T, q, v string) risk.Position { return move(t, risk.Position{Key: key}, q, v, 0) }

func TestPositionCrossAndWeightedCost(t *testing.T) {
	p := open(t, "0.3", "-30")
	p.ExcessSince = at
	x := move(t, p, "-0.5", "55", 1)
	if x.Revision != 2 || x.Net != n("-0.2") || x.Average != n("110") || x.Realized != n("3") || x.OpenCost != n("22") || !x.ExcessSince.IsZero() || len(x.Lots) != 1 || x.Lots[0].EventID != 2 || !x.Lots[0].DueAt.Equal(at.Add(51*time.Second)) || p.Lots[0].Quantity != n("0.3") {
		t.Fatal(p, x)
	}
	mark, err := x.Mark(n("99"), n("101"))
	if err != nil || mark != n("1.8") {
		t.Fatal(mark, err)
	}
	y := move(t, x, "-0.1", "9.5", 3)
	if y.Average != n("105") || y.OpenCost != n("31.5") || y.Realized != x.Realized || len(y.Lots) != 2 {
		t.Fatal(y)
	}
	z := move(t, y, "0.22", "-24.2", 7)
	if z.Average != n("105") || z.Realized != n("1.9") || len(z.Lots) != 1 || z.Lots[0].Quantity != n("0.08") || z.Lots[0].EventID != 3 || !z.Lots[0].DueAt.Equal(y.Lots[1].DueAt) {
		t.Fatal(z)
	}
	flat := move(t, z, "0.08", "-8", 8)
	if flat.Net.Sign() != 0 || flat.Average.Sign() != 0 || flat.Realized != n("2.3") || len(flat.Lots) != 0 {
		t.Fatal(flat)
	}
	mark, err = p.Mark(n("99"), n("101"))
	if err != nil || mark != n("-0.3") {
		t.Fatal(mark, err)
	}
	x = open(t, "3", "-1")
	x = move(t, x, "-1", "1", 1)
	if x.OpenCost != n("0.666666666666666667") {
		t.Fatal("rounding carry", x)
	}
	x = move(t, x, "-2", "2", 2)
	if x.Realized != n("2") {
		t.Fatal("lost remainder", x)
	}
}
func TestPositionInvalid(t *testing.T) {
	f := risk.Fill{Key: key, ID: 42, Quantity: n("-1"), Price: n("1"), Fee: n("0.1"), At: at}
	if f.Valid() {
		t.Fatal("fee missing unit")
	}
	f.FeeCurrency = "EUR"
	if !f.Valid() {
		t.Fatal(f)
	}
	if (risk.Window{Key: key, Revision: 1, LongWait: time.Nanosecond}).ValidFor(key) {
		t.Fatal("unsupported time precision")
	}
	p := open(t, "1", "-100")
	if _, err := p.Mark(n("4"), n("3")); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal(err)
	}
	p.Lots[0].Quantity = n("1.2")
	if p.Valid() {
		t.Fatal("overstated lot")
	}
	p.Lots = nil
	if p.Valid() {
		t.Fatal("missing lot")
	}
	p.OpenCost = n("0")
	if p.Valid() {
		t.Fatal("missing basis")
	}
	p.Instrument = "BTC/BTC"
	if p.Valid() {
		t.Fatal("invalid key")
	}
	p = open(t, "99999999999999999999999999999999999999", "-99999999999999999999999999999999999999")
	_, err := p.Apply(10, risk.Movement{Quantity: n("1"), Value: n("-1"), At: at})
	if !errors.Is(err, risk.ErrInvalid) {
		t.Fatal(err)
	}
	_, err = p.Apply(10, risk.Movement{Quantity: n("1"), Value: n("1"), At: at})
	if !errors.Is(err, risk.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestFeeTakenFromAcquiredBase(t *testing.T) {
	f := risk.Fill{Key: key, ID: 1, At: at, Quantity: n("0.1"), Price: n("70000"), Fee: n("0.0001"), FeeCurrency: "BTC"}
	if !f.Valid() || f.NetBase() != n("0.0999") {
		t.Fatal(f)
	}
	f.Fee = f.Quantity
	if f.Valid() {
		t.Fatal("fee swallowed entire acquisition")
	}
	f.FeeCurrency = "USDT"
	if !f.Valid() || f.NetBase() != n("0.1") {
		t.Fatal(f)
	}
}

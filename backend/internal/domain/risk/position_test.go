package risk_test

import (
	"errors"
	"slices"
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
func TestConversionInvalid(t *testing.T) {
	good := risk.Conversion{Key: key, Order: "o1", Quantity: n("-199.6"), Value: n("200"), Price: n("1.002"), At: at}
	if !good.Valid() {
		t.Fatal(good)
	}
	for name, spoil := range map[string]func(*risk.Conversion){
		"instrument": func(c *risk.Conversion) { c.Instrument = "USD" },
		"direction":  func(c *risk.Conversion) { c.Value = c.Value.Neg() },
		"no value":   func(c *risk.Conversion) { c.Value = n("0") },
		"no price":   func(c *risk.Conversion) { c.Price = n("0") },
		"size":       func(c *risk.Conversion) { c.Value, _ = c.Value.Mul(n("99999999999999999999999999999999999999")) },
		"time":       func(c *risk.Conversion) { c.At = time.Time{} },
		"window":     func(c *risk.Conversion) { c.Window = risk.Window{Revision: 1} },
	} {
		c := good
		if spoil(&c); c.Valid() {
			t.Error("accepted with a wrong", name, c)
		}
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

func TestLotRemainders(t *testing.T) {
	// The first subtraction leaves more than 38 digits even though every
	// input fits and the lots sum exactly to the net position.
	p := open(t, "1000000000000000000000", "-1000000000000000000000")
	small := n("0.000000000000000001")
	p.Lots = []risk.Lot{
		{EventID: 1, Quantity: small, OpenedAt: at, DueAt: at},
		{EventID: 2, Quantity: n("999999999999999999999"), OpenedAt: at, DueAt: at},
		{EventID: 3, Quantity: n("0.999999999999999999"), OpenedAt: at, DueAt: at},
	}
	if !p.Valid() {
		t.Fatal("rejected exact sum")
	}
	for _, last := range []string{"0.999999999999999998", "1"} {
		p.Lots[2].Quantity = n(last)
		if p.Valid() {
			t.Fatal("accepted a difference of one unit at scale 18", last)
		}
	}
	p = open(t, "1", "-1")
	first, _ := small.Mul(n("0.1"))
	last, _ := n("1").Sub(first)
	p.Lots[0].Quantity = first
	p.Lots = append(p.Lots, risk.Lot{EventID: 2, Quantity: last, OpenedAt: at, DueAt: at})
	if p.Valid() {
		t.Fatal("balanced lots exceeding scale 18")
	}
	if _, err := p.Mark(n("99"), n("101")); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("marked invalid position", err)
	}
	if _, err := risk.Resolve(fixture(p), nil); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("resolved invalid position", err)
	}
	p = open(t, "1", "-1")
	if _, err := p.Mark(first, n("101")); !errors.Is(err, risk.ErrInvalid) {
		t.Fatal("marked with price exceeding scale 18", err)
	}
	in := fixture(p)
	in.Bid, in.Ask = n("101"), n("99")
	d, err := risk.Resolve(in, nil)
	if err != nil || !d.BlockBuy || !d.BlockSell || !d.Alarm || d.Sendable.Sign() != 0 {
		t.Fatal("crossed market allowed", d, err)
	}
}

func TestEqualLotRemainders(t *testing.T) {
	p := open(t, "1", "-1")
	p.Lots = nil
	tiny := n("0.000000000000000001")
	for i, q := range []amount.Decimal{tiny, tiny, n("0.2"), n("0.2"), n("0.2"), n("0.399999999999999996"), tiny, tiny} {
		p.Lots = append(p.Lots, risk.Lot{EventID: int64(i + 1), Quantity: q, OpenedAt: at, DueAt: at.Add(time.Second)})
	}
	before := slices.Clone(p.Lots)
	if !p.Valid() || !slices.Equal(before, p.Lots) {
		t.Fatal("multiple equal-quantity runs lost a lot")
	}
	for _, change := range []func(*risk.Lot){
		func(l *risk.Lot) { l.EventID = 0 },
		func(l *risk.Lot) { l.DueAt = l.OpenedAt.Add(-time.Microsecond) },
		func(l *risk.Lot) { l.Quantity = n("0.199999999999999999") },
		func(l *risk.Lot) { l.Quantity = n("0.200000000000000001") },
	} {
		copy(p.Lots, before)
		change(&p.Lots[3])
		if p.Valid() {
			t.Fatal("invalid interior lot or a difference of one unit at scale 18")
		}
	}
	p = open(t, "80000000000000000000000000000000000000", "-80000000000000000000000000000000000000")
	p.Lots[0].Quantity = n("40000000000000000000000000000000000000")
	p.Lots = append(p.Lots, risk.Lot{EventID: 2, Quantity: p.Lots[0].Quantity, OpenedAt: at, DueAt: at})
	if !p.Valid() {
		t.Fatal("large exact sum rejected")
	}
	p.Lots = append(p.Lots, risk.Lot{EventID: 3, Quantity: p.Lots[0].Quantity, OpenedAt: at, DueAt: at})
	if p.Valid() {
		t.Fatal("39-digit quantity accepted")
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

// A venue buy executed before the customer flipped the desk long, but
// reached the ledger afterwards. That unplanned exposure has no wait.
func TestLateExecutionReducesOldestExposure(t *testing.T) {
	recent := move(t, risk.Position{Key: key}, "0.1", "-10", 1)
	p, err := recent.Apply(2, risk.Movement{Quantity: n("0.2"), Value: n("-20"), At: at})
	if err != nil {
		t.Fatal(err)
	}
	original := slices.Clone(p.Lots)
	in := fixture(p)
	in.At = at.Add(2 * time.Second)
	check(t, in, risk.Expired, "-0.2", "-0.2", "ELIGIBLE")
	in.Pending.Sell = n("0.2")
	check(t, in, risk.Expired, "-0.2", "0", "PENDING")

	left := move(t, p, "-0.2", "20", 3)
	in = fixture(left)
	in.At = recent.Lots[0].DueAt.Add(-time.Microsecond)
	check(t, in, risk.Hold, "0", "0", "IN_BAND")
	if !slices.Equal(p.Lots, original) || !slices.Equal(left.Lots, recent.Lots) || left.Net != n("0.1") {
		t.Fatalf("expected the customer's original 0.1 to keep waiting, got %+v", left.Lots)
	}
	in.At = recent.Lots[0].DueAt
	check(t, in, risk.Expired, "-0.1", "-0.1", "ELIGIBLE")
}

func TestLotOrderPreservesBookingAndTies(t *testing.T) {
	// Deadlines increase in booking order, but opening times do not.
	// At +2s, event 99 was booked before event 1.
	p := risk.Position{Key: key}
	for _, row := range []struct {
		id        int64
		q, v      string
		sec, wait time.Duration
	}{
		{20, "0.1", "-10", 7, 3},
		{99, "0.3", "-30", 2, 10},
		{9, "0.2", "-20", 5, 11},
		{1, "0.1", "-10", 2, 20},
	} {
		window := win
		window.LongWait = row.wait * time.Second
		var err error
		p, err = p.Apply(row.id, risk.Movement{Quantity: n(row.q), Value: n(row.v), At: at.Add(row.sec * time.Second), Window: window})
		if err != nil {
			t.Fatal(err)
		}
	}
	original := slices.Clone(p.Lots)
	partial := move(t, p, "-0.12", "13.2", 8)
	want := slices.Clone(original)
	want[1].Quantity = n("0.18")
	if !slices.Equal(partial.Lots, want) || !slices.Equal(p.Lots, original) || partial.Realized != n("1.2") {
		t.Fatalf("partial offset must reduce the first booking at the oldest instant: %+v", partial)
	}
	left := move(t, partial, "-0.28", "30.8", 9)
	if !slices.Equal(left.Lots, []risk.Lot{original[0], original[2]}) || !slices.Equal(partial.Lots, want) || left.OpenCost != n("30") || left.Realized != n("4") {
		t.Fatalf("survivors must keep their booking order and deadlines: %+v", left)
	}
	flip := move(t, left, "-0.5", "55", 10)
	if len(flip.Lots) != 1 || flip.Lots[0].Quantity != n("0.2") || !flip.Lots[0].DueAt.Equal(at.Add(10*time.Second+win.ShortWait)) ||
		flip.Net != n("-0.2") || flip.OpenCost != n("22") || flip.Average != n("110") || flip.Realized != n("7") {
		t.Fatal(flip)
	}
}

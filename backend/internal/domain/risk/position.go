// Package risk projects confirmed movements onto net exposure. Nothing in
// this package reserves inventory or transmits a venue order.
package risk

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

var (
	ErrInvalid = errors.New("invalid exposure evidence")
	ErrPolicy  = errors.New("incomplete or inconsistent risk policy")
	// ErrUnpriced is a position whose market is missing right now. It says
	// nothing about the position itself, which stays valid.
	ErrUnpriced = errors.New("no current price for a position")
	subject     = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$")
	asset       = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
)

type Key struct{ Entity, Instrument string }

func (k Key) Valid() bool {
	b, q, _ := strings.Cut(k.Instrument, "/")
	return subject.MatchString(k.Entity) && asset.MatchString(b) && asset.MatchString(q) && b != q
}

// Desk separates the positions of the institutions from those of the wallet's
// conversions. Each desk has limits, prices and hedges of its own.
type Desk string

const (
	TradingDesk    Desk = "TRADING"
	ConversionDesk Desk = "CONVERSION"
)

func (d Desk) Valid() bool { return d == TradingDesk || d == ConversionDesk }

// DeskOf counts whatever is no conversion as trading, so an unknown instrument
// is limited and never overlooked.
func DeskOf(instrument string) Desk {
	if instrument == market.StableDollar {
		return ConversionDesk
	}
	return TradingDesk
}

// Window freezes the approved holding period at confirmation. The zero
// value means no waiting permission, including an unplanned reverse fill.
type Window struct {
	Key
	Revision            int64
	LongWait, ShortWait time.Duration
}

func (w Window) ValidFor(k Key) bool {
	return w == (Window{}) || w.Key == k && w.Revision > 0 && min(w.LongWait, w.ShortWait) >= 0 && w.LongWait%time.Microsecond == 0 && w.ShortWait%time.Microsecond == 0
}

type Lot struct {
	EventID         int64
	Quantity        amount.Decimal // unsigned remainder
	OpenedAt, DueAt time.Time
}
type Position struct {
	Key
	Revision, ControlID              int64
	ConfigRevision                   int64
	RouteBlocked                     bool
	Net, Average, OpenCost, Realized amount.Decimal
	Lots                             []Lot
	Stopped                          bool
	ExcessSince                      time.Time
	summary                          *boundLots
}

// Projection is the accounting result only. It cannot authorize a hedge
// until the matching FIFO remainders have been updated and validated.
type Projection struct {
	Revision                         int64
	Net, Average, OpenCost, Realized amount.Decimal
	ExcessSince                      time.Time
}

type Fill struct {
	Key
	ID                   int64
	Quantity, Price, Fee amount.Decimal // signed desk base, positive price and unsigned fee
	FeeCurrency          string
	At                   time.Time
	Window               Window
}
type Movement struct {
	Quantity, Value amount.Decimal // opposite signs, actual rounded counter-value
	At              time.Time
	Window          Window
}

func bounded(xs ...amount.Decimal) bool {
	for _, x := range xs {
		if !x.WithinInputBounds() {
			return false
		}
	}
	return true
}
func instant(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 && t.Nanosecond()%1000 == 0
}

// NetBase is the signed inventory movement. A buy paying commission
// from its received asset acquires less base, at unchanged gross cash cost.
func (f Fill) NetBase() amount.Decimal {
	base, _, _ := strings.Cut(f.Instrument, "/")
	if f.Quantity.Sign() > 0 && f.FeeCurrency == base {
		q, _ := f.Quantity.Sub(f.Fee)
		return q
	}
	return f.Quantity
}
func (f Fill) Valid() bool {
	return f.ID > 0 && f.Key.Valid() && f.NetBase().Sign()*f.Quantity.Sign() == 1 && f.Price.Sign() > 0 && f.Fee.Sign() >= 0 && bounded(f.Quantity, f.Price, f.Fee) &&
		(asset.MatchString(f.FeeCurrency) || f.Fee.Sign() == 0 && f.FeeCurrency == "") && instant(f.At) && f.Window.ValidFor(f.Key)
}

// Conversion is what a wallet customer exchanged at a quoted price. Quantity
// and Value are the amounts that changed hands, spread and fee inside, seen from
// the desk. Neither is rounded again here.
type Conversion struct {
	Key
	Order                  string
	Quantity, Value, Price amount.Decimal // signed desk base, opposite counter-value and the positive quoted rate
	At                     time.Time
	Window                 Window
}

func (c Conversion) Valid() bool {
	return c.Key.Valid() && c.Quantity.Sign()*c.Value.Sign() == -1 && c.Price.Sign() > 0 && bounded(c.Quantity, c.Value, c.Price) &&
		instant(c.At) && c.Window.ValidFor(c.Key)
}

func (p Position) balances() Projection {
	return Projection{p.Revision, p.Net, p.Average, p.OpenCost, p.Realized, p.ExcessSince}
}

func (p Projection) validBalances() bool {
	if p.Revision < 0 || !bounded(p.Net, p.Average, p.OpenCost, p.Realized) || (!p.ExcessSince.IsZero() && !instant(p.ExcessSince)) {
		return false
	}
	if p.Net.Sign() == 0 {
		return p.OpenCost.Sign() == 0 && p.Average.Sign() == 0 && p.ExcessSince.IsZero()
	}
	return p.Revision > 0 && p.Average.Sign() > 0 && p.OpenCost.Sign() > 0
}

func (p Position) Valid() bool {
	if !p.Key.Valid() || p.ControlID < 0 || !p.balances().validBalances() {
		return false
	}
	if p.Net.Sign() == 0 {
		return len(p.Lots) == 0 && p.summary == nil
	}
	avg, _ := p.OpenCost.Div(p.Net.Abs(), amount.MaxScale, amount.HalfEven)
	if s := p.summary; s != nil {
		return avg == p.Average && len(p.Lots) == 0 && s.key == p.Key && s.revision == p.Revision && s.net == p.Net
	}
	return avg == p.Average && p.validLots()
}

func (p Position) validLots() bool {
	rem := p.Net.Abs()
	first := 0
	for i, l := range p.Lots {
		if l.EventID <= 0 || l.Quantity.Sign() <= 0 || !bounded(l.Quantity) || !instant(l.OpenedAt) || !instant(l.DueAt) || l.DueAt.Before(l.OpenedAt) {
			return false
		}
		// Each lot keeps its own event ID, opening and due time. Only
		// arithmetic is shared across consecutive equal quantities.
		if i+1 < len(p.Lots) && l.Quantity == p.Lots[i+1].Quantity {
			continue
		}
		qty := l.Quantity
		if i > first {
			// A positive slice length has at most 19 digits. The exact
			// product uses at most 38+19 digits and scale 18.
			count, _ := amount.ParsePositive(strconv.Itoa(i-first+1), 0)
			qty, _ = qty.Mul(count)
		}
		first = i + 1
		var err error
		rem, err = rem.Sub(qty)
		if err != nil || rem.Sign() < 0 {
			return false
		}
	}
	return rem.Sign() == 0
}

// Each input has been bounded to 38/18. Apportion the closed cost once,
// keeping the rounding remainder on the open quantity until its final close.
func share(cost, closed, total amount.Decimal) amount.Decimal {
	a, _ := cost.Mul(closed)
	v, _ := a.Div(total, amount.MaxScale, amount.HalfEven)
	return v
}

// A late execution can be older than the first booked lot. Keep the stored
// order intact and use booking order as the tie-breaker for equal instants.
// In the normal, chronological case no separate index is needed.
func reduce(lots []Lot, q amount.Decimal) []Lot {
	var order []int
	if !slices.IsSortedFunc(lots, func(a, b Lot) int { return a.OpenedAt.Compare(b.OpenedAt) }) {
		order = make([]int, len(lots))
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(i, j int) int { return lots[i].OpenedAt.Compare(lots[j].OpenedAt) })
	}
	for i := 0; q.Sign() > 0; i++ {
		j := i
		if order != nil {
			j = order[i]
		}
		l := &lots[j]
		delta := q.Min(l.Quantity)
		l.Quantity, _ = l.Quantity.Sub(delta)
		q, _ = q.Sub(delta)
	}
	return slices.DeleteFunc(lots, func(l Lot) bool { return l.Quantity.Sign() == 0 })
}

// Project uses weighted-average cost (B9 proposal). FIFO is only for aging,
// never for cost attribution. Gross realized P&L remains in quote currency.
// The caller must apply and validate the lot changes in the same transaction.
func (p Position) Project(eventID int64, m Movement) (Projection, error) {
	next, err := p.project(eventID, m)
	return next.Projection, err
}

type movementProjection struct {
	Projection
	closed amount.Decimal
	opened Lot
}

func (p Position) project(eventID int64, m Movement) (movementProjection, error) {
	if !p.Valid() || p.Revision == math.MaxInt64 || eventID <= 0 || !m.Window.ValidFor(p.Key) || !instant(m.At) || m.Quantity.Sign()*m.Value.Sign() != -1 || !bounded(m.Quantity, m.Value) {
		return movementProjection{}, ErrInvalid
	}
	next := movementProjection{Projection: p.balances()}
	next.Revision++
	next.Net, _ = p.Net.Add(m.Quantity)
	opened, cost := m.Quantity.Abs(), m.Value.Abs()
	if p.Net.Sign()*m.Quantity.Sign() < 0 {
		closed := opened.Min(p.Net.Abs())
		oldCost := share(p.OpenCost, closed, p.Net.Abs())
		newCost := share(cost, closed, opened)
		pnl, _ := newCost.Sub(oldCost)
		if p.Net.Sign() < 0 {
			pnl = pnl.Neg()
		}
		next.Realized, _ = p.Realized.Add(pnl)
		next.OpenCost, _ = p.OpenCost.Sub(oldCost)
		opened, _ = opened.Sub(closed)
		cost, _ = cost.Sub(newCost)
		next.closed = closed
	}
	if next.Net.Sign() != p.Net.Sign() {
		next.ExcessSince = time.Time{}
	}
	if opened.Sign() != 0 {
		wait := m.Window.LongWait
		if next.Net.Sign() < 0 {
			wait = m.Window.ShortWait
		}
		due := m.At.Add(wait)
		if !instant(due) || due.Before(m.At) {
			return movementProjection{}, ErrInvalid
		}
		next.opened = Lot{eventID, opened, m.At, due}
		next.OpenCost, _ = next.OpenCost.Add(cost)
	}
	next.Average = amount.Decimal{}
	if next.Net.Sign() != 0 {
		next.Average, _ = next.OpenCost.Div(next.Net.Abs(), amount.MaxScale, amount.HalfEven)
	}
	if !next.validBalances() {
		return movementProjection{}, ErrInvalid
	}
	return next, nil
}

// Apply projects balances and retains every surviving event and deadline.
// Only a full position can reproduce chronological FIFO in memory.
func (p Position) Apply(eventID int64, m Movement) (Position, error) {
	if p.summary != nil {
		return Position{}, ErrInvalid
	}
	change, err := p.project(eventID, m)
	if err != nil {
		return Position{}, err
	}
	next := p
	next.Revision, next.Net, next.ExcessSince = change.Revision, change.Net, change.ExcessSince
	next.Average, next.OpenCost, next.Realized = change.Average, change.OpenCost, change.Realized
	if next.Net.Sign() != p.Net.Sign() {
		next.RouteBlocked = false
	}
	next.Lots = slices.Clone(p.Lots)
	if change.closed.Sign() != 0 {
		next.Lots = reduce(next.Lots, change.closed)
	}
	if change.opened.Quantity.Sign() != 0 {
		next.Lots = append(next.Lots, change.opened)
	}
	// Even when the new net fits, a partially closed lot can exceed the
	// storage precision after subtracting earlier fractional quantities.
	if !next.validLots() {
		return Position{}, ErrInvalid
	}
	return next, nil
}

// Mark uses the executable close side. Missing or crossed prices cannot
// be interpreted as a zero loss. The result is exact in quote currency.
func (p Position) Mark(bid, ask amount.Decimal) (amount.Decimal, error) {
	if !p.Valid() || !bounded(bid, ask) {
		return amount.Decimal{}, ErrInvalid
	}
	return p.markValidated(bid, ask)
}

// Mark and Resolve both validate the position and price precision first.
func (p Position) markValidated(bid, ask amount.Decimal) (amount.Decimal, error) {
	if bid.Sign() <= 0 || bid.Cmp(ask) > 0 {
		return amount.Decimal{}, ErrInvalid
	}
	if p.Net.Sign() < 0 {
		x, _ := p.Net.Mul(ask)
		return x.Add(p.OpenCost)
	}
	x, _ := p.Net.Mul(bid)
	return x.Sub(p.OpenCost)
}

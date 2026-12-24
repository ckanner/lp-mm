package capacity

import (
	"errors"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Valuation is the observed price of one unit of the counter currency in the
// risk currency. An order stores the one it was admitted with. Its release and
// its reconciliation read that copy and never a later price.
type Valuation struct {
	From, Into, Rate, Source  string
	Revision, FromUS, UntilUS int64
}

// Live reports whether the rate may be used at this moment.
func (v Valuation) Live(now time.Time) bool {
	return v.FromUS > 0 && !now.IsZero() && now.UnixMicro() >= v.FromUS && now.UnixMicro() < v.UntilUS
}

func (v Valuation) Convert(value amount.Decimal, now time.Time) (amount.Decimal, error) {
	rate, e1 := parse(v.Rate)
	scale, e2 := amount.FiatScale(v.Into)
	_, e3 := parse(value.String())
	if errors.Join(e1, e2, e3) != nil || !asset.MatchString(v.From) || (v.From == v.Into && rate != one) ||
		v.Source == "" || v.Revision < 1 || !v.Live(now) {
		return amount.Decimal{}, ErrPolicy
	}
	cash, _ := value.Mul(rate)
	n, _ := cash.Round(scale, amount.Ceiling)
	x, err := amount.ParsePositive(n.String(), scale)
	if err != nil {
		return amount.Decimal{}, ErrPolicy
	}
	return x, nil
}

type Global struct{ Currency, Zone, Single, Day string }
type Direction struct{ Asset, Long, Short, Threshold string }
type Demand struct {
	Pair, Side     string
	Quantity, Cash amount.Decimal
	Valuation      Valuation
	VenueAvailable bool
}
type Limits struct {
	Global
	Direction
	Net, Daily string
}
type Decision struct{ Notional, Threshold, NetAfter, DayAfter amount.Decimal }

func (g Global) Valid() bool {
	scale, err := amount.FiatScale(g.Currency)
	_, e1 := amount.ParsePositive(g.Single, scale)
	_, e2 := amount.ParsePositive(g.Day, scale)
	return errors.Join(err, e1, e2) == nil && g.Zone != "" && len(g.Zone) <= 64
}
func (d Direction) Valid() bool {
	_, e1 := amount.Parse(d.Long, amount.MaxScale)
	_, e2 := amount.Parse(d.Short, amount.MaxScale)
	_, e3 := parse(d.Threshold)
	return errors.Join(e1, e2, e3) == nil && asset.MatchString(d.Asset)
}

func (l Limits) Check(d Demand, now time.Time) (Decision, error) {
	base, counter, _ := strings.Cut(d.Pair, "/")
	scale, _ := amount.FiatScale(l.Currency)
	net, e1 := amount.ParseSigned(l.Net, amount.MaxScale)
	daily, e2 := amount.Parse(l.Daily, scale)
	quantity, e3 := parse(d.Quantity.String())
	n, e4 := d.Valuation.Convert(d.Cash, now)
	if errors.Join(e1, e2, e3, e4) != nil || !l.Global.Valid() || !l.Direction.Valid() ||
		d.Valuation.Into != l.Currency || d.Valuation.From != counter || base != l.Asset || base == counter || (d.Side != Buy && d.Side != Sell) {
		return Decision{}, ErrPolicy
	}
	threshold, _ := parse(l.Threshold)
	if quantity.Cmp(threshold) > 0 && !d.VenueAvailable {
		return Decision{}, ErrMarket
	}
	single, _ := parse(l.Single)
	total, _ := parse(l.Day)
	dayAfter, _ := daily.Add(n)
	if n.Cmp(single) > 0 || dayAfter.Cmp(total) > 0 {
		return Decision{}, ErrLimit
	}
	// Customer exposure (long positive) nets across pairs with the same
	// base. A zero grant blocks that side even if the order reduces exposure.
	grant, _ := amount.Parse(l.Long, amount.MaxScale)
	direction := net
	if d.Side == Sell {
		grant, _ = amount.Parse(l.Short, amount.MaxScale)
		direction = net.Neg()
	}
	after, _ := direction.Add(quantity)
	if grant.Sign() == 0 || after.Cmp(grant) > 0 {
		return Decision{}, ErrLimit
	}
	if d.Side == Sell {
		after = after.Neg()
	}
	return Decision{Notional: n, Threshold: threshold, NetAfter: after, DayAfter: dayAfter}, nil
}

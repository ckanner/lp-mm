// Package convert computes what a customer gets for one currency of the wallet in
// the other. A rate is always USD for one USDT. Nothing here knows a price of its
// own: without an observed one there is no quote.
package convert

import (
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// Side is what the customer does with the first currency of the pair.
type Side string

const (
	Buy  Side = "BUY"
	Sell Side = "SELL"
)

// RateScale is the most decimal places that a rate has when it is sent.
const RateScale = 12

var (
	ErrInvalid = errors.New("invalid conversion")
	// ErrLimit is an amount outside the terms, and ErrTooSmall one that yields nothing.
	ErrLimit    = errors.New("amount outside the limits")
	ErrTooSmall = errors.New("nothing remains for the customer")
	// ErrDigits is a price with more decimal places than the terms were checked for. It is
	// not cut, for then it would be another price.
	ErrDigits = errors.New("price with too many decimal places")
	// ErrDepth is a book that does not hold the quantity.
	ErrDepth = errors.New("not enough depth")
)

// Terms are what a version of the policy fixes about the amounts.
type Terms struct {
	Spread, Fee, Min, Max amount.Decimal
	PriceScale            int
}

// Amounts of one conversion. Gross is what the rate gives, and the fee comes off it.
type Amounts struct {
	Rate, Gross, Fee, Net amount.Decimal
}

// scales of what the customer gives and gets.
func (s Side) scales() (paid, got int, err error) {
	switch s {
	case Buy:
		return amount.CashScale("USD"), amount.CashScale("USDT"), nil
	case Sell:
		return amount.CashScale("USDT"), amount.CashScale("USD"), nil
	}
	return 0, 0, ErrInvalid
}

// Reference is the end of the observed range at which the platform could trade
// itself: whoever buys pays the highest ask, and whoever sells gets the lowest bid.
func Reference(s Side, seen market.Peg) (amount.Decimal, error) {
	if _, _, err := s.scales(); err != nil || !seen.Valid() {
		return amount.Decimal{}, ErrInvalid
	}
	if s == Buy {
		return seen.Ask, nil
	}
	return seen.Bid, nil
}

// Convert gives what one payment yields at this price. Everything is rounded once
// and in favour of the platform.
func (t Terms) Convert(s Side, paid, reference amount.Decimal) (Amounts, error) {
	in, out, err := s.scales()
	if err != nil || reference.Sign() <= 0 {
		return Amounts{}, ErrInvalid
	}
	if _, err = paid.Round(in, amount.Exact); err != nil {
		return Amounts{}, ErrInvalid
	}
	if paid.Cmp(t.Min) < 0 || paid.Cmp(t.Max) > 0 {
		return Amounts{}, ErrLimit
	}
	if _, err = reference.Round(t.PriceScale, amount.Exact); err != nil {
		return Amounts{}, ErrDigits
	}
	spread := t.Spread
	if s == Sell {
		spread = spread.Neg()
	}
	margin, e1 := reference.Mul(spread)
	rate, e2 := reference.Add(margin)
	if errors.Join(e1, e2) != nil || rate.Sign() <= 0 {
		return Amounts{}, ErrInvalid
	}
	if _, err = rate.Round(RateScale, amount.Exact); err != nil {
		return Amounts{}, ErrDigits
	}
	// Dividing and rounding are one step, for a quotient need not end.
	var gross amount.Decimal
	if s == Buy {
		gross, err = paid.Div(rate, out, amount.Floor)
	} else if gross, err = paid.Mul(rate); err == nil {
		gross, err = gross.Round(out, amount.Floor)
	}
	share, e1 := gross.Mul(t.Fee)
	fee, e2 := share.Round(out, amount.Ceiling)
	net, e3 := gross.Sub(fee)
	if errors.Join(err, e1, e2, e3) != nil {
		return Amounts{}, ErrInvalid
	}
	if net.Sign() <= 0 {
		return Amounts{}, ErrTooSmall
	}
	return Amounts{Rate: rate, Gross: gross, Fee: fee, Net: net}, nil
}

// Average is the price of the whole quantity over the levels that it would use up,
// rounded against the platform's own order, so that a hedge is never thought to be
// cheaper than it is. The levels are those that the platform would hit.
func Average(s Side, levels []market.Level, quantity amount.Decimal, scale int) (amount.Decimal, error) {
	if _, _, err := s.scales(); err != nil || quantity.Sign() <= 0 {
		return amount.Decimal{}, ErrInvalid
	}
	mode := amount.Ceiling
	if s == Sell {
		mode = amount.Floor
	}
	var worth amount.Decimal
	left := quantity
	for _, l := range levels {
		part := left.Min(l.Quantity)
		value, e1 := part.Mul(l.Price)
		sum, e2 := worth.Add(value)
		rest, e3 := left.Sub(part)
		if errors.Join(e1, e2, e3) != nil {
			return amount.Decimal{}, ErrInvalid
		}
		if worth, left = sum, rest; left.Sign() == 0 {
			return worth.Div(quantity, scale, mode)
		}
	}
	return amount.Decimal{}, ErrDepth
}

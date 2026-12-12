// Package capacity evaluates a locked institution snapshot. It cannot create a
// cash balance. The only inputs eligible for leverage are verified deposits.
package capacity

import (
	"errors"
	"regexp"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

const (
	Credit  = "CREDIT"
	Deposit = "DEPOSIT"
	Buy     = "BUY"
	Sell    = "SELL"
)

var (
	ErrPolicy = errors.New("invalid settlement policy or evidence")
	ErrFrozen = errors.New("new obligations suspended")
	ErrOver   = errors.New("insufficient settlement capacity")
	ErrNear   = errors.New("settlement warning line reached")
	ErrLimit  = errors.New("directional, single or daily limit reached")
	ErrMarket = errors.New("no venue for quantity above threshold")
	asset     = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
	name      = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$")
	one, _    = amount.Parse("1", 0)
)

type Discount struct{ Rate, Factor string }
type Policy struct {
	Mode, Currency, CreditLine, Absolute, Near string
	Rating, Multiplier                         string
	Conversions                                map[string]Discount
	Frozen                                     bool
	FromUS, UntilUS                            int64
}

// Lot is a projection of one verified deposit net of allocations and
// withdrawal locks, never a total supplied by the trading client.
type Lot struct {
	Reference, Currency, Principal, Paid, Frozen string
	Verified                                     bool
}

type State struct {
	Eligible, Ceiling, Used, Near, Deficit, Available amount.Decimal
}

func parse(x string) (amount.Decimal, error) { return amount.ParsePositive(x, amount.MaxScale) }

func (p Policy) Validate() error {
	s, e := amount.FiatScale(p.Currency)
	absolute, e1 := amount.ParsePositive(p.Absolute, s)
	near, e2 := amount.ParsePositive(p.Near, s)
	if errors.Join(e, e1, e2) != nil || near.Cmp(absolute) > 0 || p.FromUS <= 0 || p.UntilUS <= p.FromUS {
		return ErrPolicy
	}
	if p.Mode == Credit {
		if _, err := amount.ParsePositive(p.CreditLine, s); err != nil || len(p.Conversions) != 0 || p.Rating != "" || p.Multiplier != "" {
			return ErrPolicy
		}
		return nil
	}
	if _, err := parse(p.Multiplier); err != nil || p.Mode != Deposit || p.CreditLine != "" || !name.MatchString(p.Rating) || len(p.Conversions) == 0 {
		return ErrPolicy
	}
	for c, d := range p.Conversions {
		fx, e1 := parse(d.Rate)
		factor, e2 := parse(d.Factor)
		if errors.Join(e1, e2) != nil || !asset.MatchString(c) || factor.Cmp(one) > 0 || (p.Currency == c && fx != one) {
			return ErrPolicy
		}
	}
	return nil
}

func (p Policy) value(l Lot, scale int) (amount.Decimal, error) {
	d, ok := p.Conversions[l.Currency]
	principal, e1 := parse(l.Principal)
	paid, e2 := amount.Parse(l.Paid, amount.MaxScale)
	frozen, e3 := amount.Parse(l.Frozen, amount.MaxScale)
	if errors.Join(e1, e2, e3) != nil || !ok {
		return amount.Decimal{}, ErrPolicy
	}
	// Each operand is bounded to 38 digits and 18 places. The arithmetic
	// context holds four such factors. Round down once per lot, after FX.
	net, _ := principal.Sub(paid)
	net, _ = net.Sub(frozen)
	if net.Sign() < 0 {
		return amount.Decimal{}, ErrPolicy
	}
	rate, _ := parse(d.Rate)
	factor, _ := parse(d.Factor)
	value, _ := net.Mul(rate)
	value, _ = value.Mul(factor)
	return value.Round(scale, amount.Floor)
}

// Assess returns the deficit even when a downgrade or a freeze stops business.
// Claim must always be used to decide on new demand.
func (p Policy) Assess(used string, lots []Lot, now time.Time) (State, error) {
	scale, _ := amount.FiatScale(p.Currency)
	u, err := amount.Parse(used, scale)
	if err != nil || p.Validate() != nil {
		return State{}, ErrPolicy
	}
	absolute, _ := parse(p.Absolute)
	near, _ := parse(p.Near)
	c, _ := parse(p.CreditLine)
	var eligible amount.Decimal
	if p.Mode == Deposit {
		seen := make(map[string]bool)
		for _, l := range lots {
			if !l.Verified {
				continue
			}
			if l.Reference == "" || seen[l.Reference] {
				return State{}, ErrPolicy
			}
			seen[l.Reference] = true
			cash, err := p.value(l, scale)
			if err != nil {
				return State{}, err
			}
			eligible, _ = eligible.Add(cash)
		}
		// Refuse an aggregate which cannot be saved without loss.
		if _, err := amount.Parse(eligible.String(), scale); err != nil {
			return State{}, ErrPolicy
		}
		mult, _ := parse(p.Multiplier)
		c, _ = eligible.Mul(mult)
		c, _ = c.Round(scale, amount.Floor)
	}
	c = c.Min(absolute)
	delta, _ := u.Sub(c)
	head, _ := c.Min(near).Sub(u)
	state := State{Eligible: eligible, Used: u, Ceiling: c, Near: near, Deficit: delta.Max(amount.Decimal{}), Available: head.Max(amount.Decimal{})}
	if now.IsZero() || now.UnixMicro() < p.FromUS || now.UnixMicro() >= p.UntilUS || p.Frozen {
		state.Available = amount.Decimal{}
		return state, ErrFrozen
	}
	return state, nil
}

func (s State) Claim(n amount.Decimal) error {
	if n.Sign() <= 0 {
		return ErrPolicy
	}
	after, err := s.Used.Add(n)
	if err != nil || after.Cmp(s.Ceiling) > 0 {
		return ErrOver
	}
	if after.Cmp(s.Near) > 0 || n.Cmp(s.Available) > 0 {
		return ErrNear
	}
	return nil
}

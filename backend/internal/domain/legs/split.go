// Package legs allocates one confirmed customer cash amount across the exact
// instruments approved for that quote. A bridge is an accounting conversion,
// never an execution instruction, a venue fill, or a real currency transfer.
package legs

import (
	"errors"
	"math/big"
	"regexp"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

var (
	ErrInvalid = errors.New("invalid locked customer fill")
	ratioText  = regexp.MustCompile(`^[1-9][0-9]{0,151}(/[1-9][0-9]{0,151})?$`)
)

type Cash struct {
	Currency string
	Amount   amount.Decimal // positive, from the desk's perspective
}
type Leg struct {
	Instrument, Base, Quote          string
	Quantity, Price, Value, Residual amount.Decimal
	Source                           pricing.Reference
}
type Bridge struct {
	Asset                         string
	Quantity, Rate, USD, Residual amount.Decimal
}
type Allocation struct {
	Plan                    catalog.Plan
	Side                    string
	Quantity, Price, Amount amount.Decimal
	Receivable, Payable     Cash
	Legs                    []Leg
	Anchor                  Bridge
	CashRounding            amount.Decimal // desk-signed residual in customer quote units
}

func positive(n amount.Decimal, scale int) bool {
	_, err := amount.ParsePositive(n.String(), scale)
	return err == nil
}

func match(ref pricing.Reference, instrument string) bool {
	if instrument == "" {
		return ref == (pricing.Reference{})
	}
	return ref.Pair == instrument && ref.Valid() && ref.Session > 0 && ref.Version > 0 && ref.PolicyRevision > 0 && ratioText.MatchString(string(ref.Rate))
}

// Pro-rate a volume-weighted original leg without first rounding its unit
// rate. This can be non-terminating on partial use of a quote. Only the
// internal bridge is rounded to 18 places, ties to even.
func prorate(q amount.Decimal, rate pricing.Ratio) (amount.Decimal, error) {
	r, _ := new(big.Rat).SetString(string(rate)) // match checked the grammar
	x, _ := new(big.Rat).SetString(q.String())
	x.Mul(x, r)
	factor := new(big.Int).Exp(big.NewInt(10), big.NewInt(amount.MaxScale), nil)
	n := new(big.Int).Mul(x.Num(), factor)
	count, rem := new(big.Int), new(big.Int)
	count.QuoRem(n, x.Denom(), rem)
	cmp := rem.Lsh(rem, 1).Cmp(x.Denom())
	if cmp > 0 || cmp == 0 && count.Bit(0) == 1 {
		count.Add(count, big.NewInt(1))
	}
	raw := new(big.Rat).SetFrac(count, factor).FloatString(amount.MaxScale)
	return amount.ParsePositive(strings.TrimSuffix(strings.TrimRight(raw, "0"), "."), amount.MaxScale)
}

func signed(d amount.Decimal, negative bool) amount.Decimal {
	if negative {
		return d.Neg()
	}
	return d
}

func build(ref pricing.Reference, qty, value amount.Decimal) (Leg, error) {
	base, quote, _ := strings.Cut(ref.Pair, "/")
	rate, err := value.Abs().Div(qty.Abs(), amount.MaxScale, amount.HalfEven)
	if err != nil || !positive(rate, amount.MaxScale) || !positive(qty.Abs(), 18) || !positive(value.Abs(), 18) {
		return Leg{}, ErrInvalid
	}
	// Each component has at most 38 digits. Product and sum fit the exact
	// workspace. Keep the residual, even if it is smaller than a cash unit.
	product, _ := qty.Mul(rate)
	residual, _ := value.Add(product)
	return Leg{Instrument: ref.Pair, Base: base, Quote: quote, Quantity: qty, Price: rate, Value: value, Residual: residual, Source: ref}, nil
}

// Split uses the accepted tier's immutable unit price and this fill quantity,
// never the entire cumulative quantity. Selecting the tier is owned by T12.
func Split(p catalog.Plan, side string, tier pricing.Level, q amount.Decimal) (Allocation, error) {
	if !p.Valid() || (side != pricing.Buy && side != pricing.Sell) || !positive(q, p.QuantityScale) || !positive(tier.Quantity, p.QuantityScale) ||
		q.Cmp(tier.Quantity) > 0 || !positive(tier.Price, p.PriceScale) || !match(tier.Spot, p.Spot) || !match(tier.FX, p.FX) {
		return Allocation{}, ErrInvalid
	}
	buy := side == pricing.Buy
	mode := amount.Floor
	if buy {
		mode = amount.Ceiling
	}
	full, _ := tier.Quantity.Mul(tier.Price)
	all, _ := full.Round(p.AmountScale, mode)
	raw, _ := q.Mul(tier.Price)
	cash, _ := raw.Round(p.AmountScale, mode)
	if all != tier.Amount || !positive(all, p.AmountScale) || !positive(cash, p.AmountScale) {
		return Allocation{}, ErrInvalid
	}
	base, quote, _ := strings.Cut(p.Pair, "/")
	a := Allocation{Plan: p, Side: side, Quantity: q, Price: tier.Price, Amount: cash,
		Receivable: Cash{Currency: quote, Amount: cash}, Payable: Cash{Currency: base, Amount: q}}
	if !buy {
		a.Receivable, a.Payable = a.Payable, a.Receivable
	}
	difference, _ := cash.Sub(raw)
	a.CashRounding = signed(difference, !buy)
	stable, usd := cash, cash
	if p.AnchorAsset != "" {
		var err error
		switch {
		case p.Spot == "":
			stable = q
		case p.FX == "":
			stable, err = cash.Div(p.AnchorRate, amount.MaxScale, amount.HalfEven)
		default:
			stable, err = prorate(q, tier.Spot.Rate)
		}
		if err != nil || !positive(stable, 18) {
			return Allocation{}, ErrInvalid
		}
		bridgeValue, _ := stable.Mul(p.AnchorRate)
		if p.FX != "" {
			usd, _ = bridgeValue.Round(amount.MaxScale, amount.HalfEven)
			if !positive(usd, 18) {
				return Allocation{}, ErrInvalid
			}
		}
		residual, _ := usd.Sub(bridgeValue)
		a.Anchor = Bridge{Asset: p.AnchorAsset, Rate: p.AnchorRate, Quantity: signed(stable, buy), USD: signed(usd, !buy), Residual: signed(residual, !buy)}
	}
	if p.Spot != "" {
		x, err := build(tier.Spot, signed(q, buy), signed(stable, !buy))
		if err != nil {
			return Allocation{}, err
		}
		a.Legs = append(a.Legs, x)
	}
	if p.FX != "" {
		qty, value := signed(cash, !buy), signed(usd, buy)
		if p.FXOp == catalog.Multiply {
			qty, value = value, qty
		}
		x, err := build(tier.FX, qty, value)
		if err != nil {
			return Allocation{}, err
		}
		a.Legs = append(a.Legs, x)
	}
	return a, nil
}

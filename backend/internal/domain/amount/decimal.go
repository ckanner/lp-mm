// Package amount provides an exact decimal scalar for quantities, prices and
// amounts. Callers attach the instrument or currency and select its scale.
package amount

import (
	"errors"
	"strings"

	"github.com/cockroachdb/apd/v3"
)

// Input bounds limit parsing work. Intermediate values accommodate four
// multiplied inputs. These limits do not replace instrument or credit limits.
const (
	MaxDigits  = 38
	MaxScale   = 18
	workDigits = 4 * MaxDigits
	workScale  = 4 * MaxScale
)

var (
	ErrSyntax      = errors.New("invalid decimal text")
	ErrScale       = errors.New("invalid decimal scale")
	ErrRange       = errors.New("decimal out of range")
	ErrNonPositive = errors.New("expected a positive decimal")
	ErrZeroDivisor = errors.New("division by zero")
	ErrInexact     = errors.New("explicit rounding required")
	ErrRounding    = errors.New("invalid rounding mode")
	ErrCurrency    = errors.New("unknown fiat currency")
)

// Decimal is immutable. Equal numbers have identical comparable values, and
// the zero value is zero. A private byte string holds the unsigned coefficient
// without trailing decimal zeros. Every apd operation uses fresh operands.
type Decimal struct {
	magnitude string
	exponent  int32
	negative  bool
}

// Parse accepts unsigned fixed-point text, including zero. Check the supplied
// scale before normalization so that even "10.00" fails for an integral amount.
func Parse(text string, scale int) (Decimal, error) {
	if scale < 0 || scale > MaxScale {
		return Decimal{}, ErrScale
	}
	if len(text) > MaxDigits+1 {
		return Decimal{}, ErrRange
	}
	whole, fraction, dot := strings.Cut(text, ".")
	if whole == "" || whole[0] < '0' || whole[0] > '9' || (len(whole) > 1 && whole[0] == '0') || (dot && fraction == "") {
		return Decimal{}, ErrSyntax
	}
	if len(whole)+len(fraction) > MaxDigits {
		return Decimal{}, ErrRange
	}
	if len(fraction) > scale {
		return Decimal{}, ErrScale
	}
	x := apd.Decimal{Exponent: -int32(len(fraction))}
	// Base 10 excludes separators and prefixes. The leading-digit check
	// above forbids either sign even though SetString accepts it.
	if _, ok := x.Coeff.SetString(whole+fraction, 10); !ok {
		return Decimal{}, ErrSyntax
	}
	return normalized(&x)
}

// ParsePositive is intended for client-supplied order quantities and prices.
func ParsePositive(text string, scale int) (Decimal, error) {
	d, err := Parse(text, scale)
	if err == nil && d.Sign() == 0 {
		return Decimal{}, ErrNonPositive
	}
	return d, err
}

// ParseSigned allows negative internal values such as a signed position.
// Never use it for unsigned order input.
func ParseSigned(text string, scale int) (Decimal, error) {
	text, negative := strings.CutPrefix(text, "-")
	d, err := Parse(text, scale)
	if negative {
		d = d.Neg()
	}
	return d, err
}

// FiatScale returns the cash amount scale (PAIR-08). Price and quantity
// scales come from their own instrument configuration.
func FiatScale(currency string) (int, error) {
	switch currency {
	case "JPY":
		return 0, nil
	case "USD", "EUR", "GBP", "CAD", "CHF", "AUD", "HKD", "SGD":
		return 2, nil
	default:
		return 0, ErrCurrency
	}
}

// CashScale is the precision for a new human-entered cash amount. Unknown
// currencies have no approved input scale. Existing facts, quotes and prices
// use their own scale and must never be rounded by this table.
func CashScale(currency string) int {
	if n, e := FiatScale(currency); e == nil {
		return n
	}
	switch currency {
	case "BTC":
		return 8
	case "USDT":
		return 6
	case "ETH":
		return MaxScale
	}
	return -1
}

func normalized(x *apd.Decimal) (Decimal, error) {
	x.Reduce(x)
	if x.Exponent < -workScale || x.NumDigits()+int64(max(x.Exponent, 0)) > workDigits {
		return Decimal{}, ErrRange
	}
	return Decimal{string(x.Coeff.Bytes()), x.Exponent, x.Negative}, nil
}

func (d Decimal) number() *apd.Decimal {
	x := &apd.Decimal{Negative: d.negative, Exponent: d.exponent}
	x.Coeff.SetBytes([]byte(d.magnitude))
	return x
}

// String returns the shortest plain decimal representation. Keep original
// validated request text separately when the wire format must preserve zeros.
func (d Decimal) String() string { return d.number().Text('f') }

// WithinInputBounds checks whether the canonical value fits ParseSigned at
// MaxScale. Intermediate results can exceed either bound. Count the leading
// zero for values below one, and integer zeros implied by positive exponents.
func (d Decimal) WithinInputBounds() bool {
	exp := int64(d.exponent)
	whole := max(1, d.number().NumDigits()+exp)
	fraction := max(0, -exp)
	return fraction <= MaxScale && whole+fraction <= MaxDigits
}

// Fixed pads to the requested scale without rounding. Call Round explicitly
// before formatting if the business rule requires a loss of precision.
func (d Decimal) Fixed(scale int) (string, error) {
	if scale < 0 || scale > workScale {
		return "", ErrScale
	}
	fraction := max(0, -int(d.exponent))
	if fraction > scale {
		return "", ErrInexact
	}
	s := d.String()
	if fraction == 0 && scale > 0 {
		s += "."
	}
	return s + strings.Repeat("0", scale-fraction), nil
}

func (d Decimal) Sign() int {
	if d.magnitude == "" {
		return 0
	}
	if d.negative {
		return -1
	}
	return 1
}

func (d Decimal) Cmp(b Decimal) int { return d.number().Cmp(b.number()) }
func (d Decimal) Abs() Decimal {
	d.negative = false
	return d
}

func (d Decimal) Neg() Decimal {
	d.negative = d.magnitude != "" && !d.negative
	return d
}

func (d Decimal) Min(b Decimal) Decimal {
	if d.Cmp(b) < 0 {
		return d
	}
	return b
}

func (d Decimal) Max(b Decimal) Decimal {
	if d.Cmp(b) > 0 {
		return d
	}
	return b
}

func (d Decimal) Add(b Decimal) (Decimal, error) { return d.calculate(b, (*apd.Context).Add) }
func (d Decimal) Sub(b Decimal) (Decimal, error) { return d.calculate(b, (*apd.Context).Sub) }
func (d Decimal) Mul(b Decimal) (Decimal, error) { return d.calculate(b, (*apd.Context).Mul) }

type operation func(*apd.Context, *apd.Decimal, *apd.Decimal, *apd.Decimal) (apd.Condition, error)

func (d Decimal) calculate(b Decimal, op operation) (Decimal, error) {
	// Precision 0 disables implicit rounding. Any condition fails closed.
	ctx := apd.Context{Precision: 0, MaxExponent: workDigits - 1, MinExponent: -workScale, Traps: apd.DefaultTraps}
	var result apd.Decimal
	if flags, err := op(&ctx, &result, d.number(), b.number()); err != nil || flags != 0 {
		return Decimal{}, ErrRange
	}
	return normalized(&result)
}

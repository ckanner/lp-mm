package amount

import "github.com/cockroachdb/apd/v3"

// Rounding defaults to rejecting any discarded nonzero fraction.
type Rounding uint8

const (
	Exact   Rounding = iota
	Floor            // toward negative infinity
	Ceiling          // toward positive infinity
	TowardZero
	HalfEven
)

func (d Decimal) Round(scale int, mode Rounding) (Decimal, error) {
	return d.divide(apd.New(1, 0), scale, mode)
}

// Div rounds d/b once at the requested decimal place. The scaled integer
// remainder resolves exact ties even for non-terminating decimal quotients.
func (d Decimal) Div(b Decimal, scale int, mode Rounding) (Decimal, error) {
	if b.Sign() == 0 {
		return Decimal{}, ErrZeroDivisor
	}
	return d.divide(b.number(), scale, mode)
}

func (d Decimal) divide(y *apd.Decimal, scale int, mode Rounding) (Decimal, error) {
	if scale < 0 || scale > workScale {
		return Decimal{}, ErrScale
	}
	directions := [...]apd.Rounder{Floor: apd.RoundFloor, Ceiling: apd.RoundCeiling, TowardZero: apd.RoundDown, HalfEven: apd.RoundHalfEven}
	if int(mode) >= len(directions) {
		return Decimal{}, ErrRounding
	}

	x := d.number()
	shift := int64(x.Exponent-y.Exponent) + int64(scale)
	if shift != 0 {
		target := &x.Coeff
		if shift < 0 {
			target = &y.Coeff
			shift = -shift
		}
		var factor apd.BigInt
		factor.Exp(apd.NewBigInt(10), apd.NewBigInt(shift), nil)
		target.Mul(target, &factor)
	}

	q := apd.Decimal{Negative: x.Negative != y.Negative, Exponent: -int32(scale)}
	var rem apd.BigInt
	q.Coeff.QuoRem(&x.Coeff, &y.Coeff, &rem)
	if rem.Sign() != 0 {
		if mode == Exact {
			return Decimal{}, ErrInexact
		}
		rem.Mul(&rem, apd.NewBigInt(2))
		if directions[mode].ShouldAddOne(&q.Coeff, q.Negative, rem.Cmp(&y.Coeff)) {
			q.Coeff.Add(&q.Coeff, apd.NewBigInt(1))
		}
	}
	return normalized(&q)
}

package pricing

import (
	"math/big"
	"regexp"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Level.UnitCost is a cumulative VWAP. The dealer's price ladder uses a
// marginal rate per band, otherwise a weighted preview counts early tiers
// twice. Adjacent bands can overlap when different venues win at different
// sizes. Coalesce those bands, retaining actual executable endpoints only.
type Band struct {
	End      Level
	Marginal amount.Decimal
}

var positiveRatio = regexp.MustCompile("^[1-9][0-9]{0,151}(/[1-9][0-9]{0,151})?$")

func (l Ladder) Depth() []Band {
	buy := l.Side == Buy
	if !buy && l.Side != Sell || l.Plan.PriceScale < 0 || l.Plan.PriceScale > amount.MaxScale {
		return nil
	}
	var out []Band
	for _, end := range l.Levels {
		if !positiveRatio.MatchString(string(end.UnitCost)) || end.Quantity.Sign() <= 0 {
			return nil
		}
		for {
			size := rat(end.Quantity)
			rate, _ := new(big.Rat).SetString(string(end.UnitCost))
			cost := new(big.Rat).Mul(rate, size)
			var last amount.Decimal
			if len(out) > 0 {
				prior := out[len(out)-1]
				last = prior.Marginal
				used := rat(prior.End.Quantity)
				price, _ := new(big.Rat).SetString(string(prior.End.UnitCost))
				size.Sub(size, used)
				if size.Sign() <= 0 {
					return nil
				}
				cost.Sub(cost, price.Mul(price, used))
			}
			if cost.Sign() <= 0 {
				out = out[:len(out)-1]
				continue
			}
			value, e := decimal(ticks(cost.Quo(cost, size), l.Plan.PriceScale, buy), l.Plan.PriceScale)
			if e != nil {
				return nil
			}
			if len(out) > 0 && (buy && value.Cmp(last) < 0 || !buy && value.Cmp(last) > 0) {
				out = out[:len(out)-1]
				continue
			}
			out = append(out, Band{End: end, Marginal: value})
			break
		}
	}
	return out
}

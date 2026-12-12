package recon

import (
	"math/big"
	"regexp"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

var ratio = regexp.MustCompile(`^[1-9][0-9]{0,151}(/[1-9][0-9]{0,151})?$`)

// Reconstruct an exact cost independently from the pricing engine. Validate
// the rounded price by an interval instead of repeating its rounding code.
func Rate(p catalog.Plan, side string, x pricing.Level, manual bool) bool {
	if !p.Valid() || side != pricing.Buy && side != pricing.Sell || x.Price.Sign() <= 0 || x.BaseBPS.Sign() < 0 || x.ExtraBPS.Sign() < 0 {
		return false
	}
	unit := big.NewRat(1, 1)
	if p.AnchorAsset != "" {
		unit, _ = new(big.Rat).SetString(p.AnchorRate.String())
	}
	for i, ref := range []pricing.Reference{x.Spot, x.FX} {
		name := p.Spot
		if i == 1 {
			name = p.FX
		}
		if name == "" {
			continue
		}
		if ref.Pair != name || !ratio.MatchString(string(ref.Rate)) {
			return false
		}
		rate, _ := new(big.Rat).SetString(string(ref.Rate))
		if i == 1 && p.FXOp == catalog.Divide {
			rate.Inv(rate)
		}
		unit.Mul(unit, rate)
	}
	if unit.RatString() != string(x.UnitCost) {
		return false
	}
	price, _ := new(big.Rat).SetString(x.Price.String())
	if manual {
		return side == pricing.Buy && price.Cmp(unit) >= 0 || side == pricing.Sell && price.Cmp(unit) <= 0
	}
	b, _ := new(big.Rat).SetString(x.BaseBPS.String())
	extra, _ := new(big.Rat).SetString(x.ExtraBPS.String())
	b.Add(b, extra)
	b.Quo(b, big.NewRat(10000, 1))
	if side == pricing.Sell {
		b.Neg(b)
	}
	raw := unit.Mul(unit, b.Add(b, big.NewRat(1, 1)))
	gap := price.Sub(price, raw)
	if side == pricing.Sell {
		gap.Neg(gap)
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(p.PriceScale)), nil)
	return gap.Sign() >= 0 && gap.Cmp(new(big.Rat).SetFrac(big.NewInt(1), scale)) < 0
}

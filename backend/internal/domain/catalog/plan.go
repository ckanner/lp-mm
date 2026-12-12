package catalog

import (
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Valid verifies an already resolved route when it crosses a module boundary.
// It does not grant a new permission or replace Resolve at the time of use.
func (p Plan) Valid() bool {
	if !p.Key.Valid() || p.Revision <= 0 || min(p.QuantityScale, p.PriceScale, p.AmountScale) < 0 || max(p.QuantityScale, p.PriceScale, p.AmountScale) > amount.MaxScale {
		return false
	}
	base, quote, _ := strings.Cut(p.Pair, "/")
	scale, fiatErr := amount.FiatScale(quote)
	if p.AnchorAsset == "" {
		return fiatErr != nil && p.Spot == p.Pair && p.FX == "" && p.FXOp == NoFX && p.AnchorRate.Sign() == 0 && p.FiatRevision == 0
	}
	_, anchorFiat := amount.FiatScale(p.AnchorAsset)
	_, rateErr := amount.ParsePositive(p.AnchorRate.String(), amount.MaxScale)
	expected, ok := conversion(quote, p.FX)
	return fiatErr == nil && scale == p.AmountScale && asset.MatchString(p.AnchorAsset) && anchorFiat != nil && rateErr == nil &&
		p.FiatRevision > 0 && expected == p.FXOp && ok &&
		((base == p.AnchorAsset && p.Spot == "") || (base != p.AnchorAsset && p.Spot == base+"/"+p.AnchorAsset))
}

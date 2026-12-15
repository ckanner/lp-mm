package cex

import (
	"encoding/json"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

type trialFilter struct {
	symbolFilter
	MaxPosition                        string
	MultiplierUp, MultiplierDown       string
	BidMultiplierUp, BidMultiplierDown string
	AskMultiplierUp, AskMultiplierDown string
	AvgPriceMins                       *int
	MaxNumOrders                       int64
}
type trialWeight struct {
	RateLimitType, Interval string
	IntervalNum, Limit      int64
	Count                   *int64
}
type trialLimits struct {
	ExchangeFilters, SymbolFilters []trialFilter
	AssetFilters                   []struct{ FilterType, Asset, Limit string }
	RateLimits                     json.RawMessage
}
type trialSymbol struct {
	Symbol, Status, BaseAsset, QuoteAsset             string
	IsSpotTradingAllowed                              bool
	BaseCommissionPrecision, QuoteCommissionPrecision int
	OrderTypes                                        []string
	PermissionSets                                    [][]string
	Filters                                           []trialFilter
}
type trialExchange struct {
	Symbols         []trialSymbol
	RateLimits      []trialWeight
	ExchangeFilters []trialFilter
}

// SymbolRules remains the default static route gate. This rehearsal
// evaluates additional constraints only against a pre-approved grid.
func (x *trialExchange) read(in PreflightInput) bool {
	if len(in.ExchangeInfo) > maxBytes || !decode(in.ExchangeInfo, x, false) || len(x.Symbols) != 1 || x.ExchangeFilters == nil || len(x.RateLimits) == 0 {
		return false
	}
	s := x.Symbols[0]
	if s.Symbol != "BTCUSDT" || s.BaseAsset != "BTC" || s.QuoteAsset != "USDT" || s.Status != "TRADING" ||
		!s.IsSpotTradingAllowed || !slices.Contains(s.OrderTypes, "LIMIT") ||
		s.BaseCommissionPrecision < 1 || s.BaseCommissionPrecision > amount.MaxScale ||
		s.QuoteCommissionPrecision < 1 || s.QuoteCommissionPrecision > amount.MaxScale {
		return false
	}
	p := in.Price
	if p.NoReference != (p.Reference.Sign() == 0) || !trialAmount(p.Reference) || !trialAmount(p.Average) || !trialAmount(p.Last) ||
		!executionBand(in) {
		return false
	}
	return enoughQuota(x.RateLimits, 5, 120) && openLimit(x.ExchangeFilters, in.Usage.AllOpen)
}

// Static exchange limits need not carry a running count. An updated
// account window, when present, must explicitly report usage, including zero.
func (f trialLimits) remainingQuota() bool {
	if f.RateLimits == nil {
		return true
	}
	var rows []trialWeight
	if !decode(f.RateLimits, &rows, true) || len(rows) == 0 {
		return false
	}
	for _, row := range rows {
		if row.Count == nil {
			return false
		}
	}
	return enoughQuota(rows, 3, 60)
}

func enoughQuota(limits []trialWeight, requests, weight int64) bool {
	for _, r := range limits {
		needed := map[string]int64{"REQUEST_WEIGHT": weight, "ORDERS": 2, "RAW_REQUESTS": requests}[r.RateLimitType]
		var used int64
		if r.Count != nil {
			used = *r.Count
		}
		if needed == 0 || r.IntervalNum <= 0 || used < 0 || r.Limit < needed || used > r.Limit-needed ||
			!slices.Contains([]string{"SECOND", "MINUTE", "HOUR", "DAY"}, r.Interval) {
			return false
		}
	}
	return true
}

func openLimit(filters []trialFilter, current int64) bool {
	seen := map[string]bool{}
	for _, f := range filters {
		if seen[f.FilterType] {
			return false
		}
		seen[f.FilterType] = true
		switch f.FilterType {
		case "EXCHANGE_MAX_NUM_ORDERS":
			if current >= f.MaxNumOrders {
				return false
			}
		case "EXCHANGE_MAX_NUM_ALGO_ORDERS", "EXCHANGE_MAX_NUM_ICEBERG_ORDERS", "EXCHANGE_MAX_NUM_ORDER_LISTS":
			// Never algo, iceberg or order list.
		default:
			return false
		}
	}
	return true
}

func inBand(price, base amount.Decimal, down, up string) bool {
	lo, e1 := amount.ParsePositive(down, amount.MaxScale)
	hi, e2 := amount.ParsePositive(up, amount.MaxScale)
	low, _ := lo.Mul(base)
	high, _ := hi.Mul(base)
	return e1 == nil && e2 == nil && price.Cmp(low) >= 0 && price.Cmp(high) <= 0
}

func priceBand(in PreflightInput, f trialFilter) bool {
	if f.AvgPriceMins == nil || *f.AvgPriceMins < 0 {
		return false
	}
	p := in.Price
	basis := p.Reference
	if p.NoReference {
		basis = p.Last
		if *f.AvgPriceMins != 0 {
			if *f.AvgPriceMins != p.Minutes {
				return false
			}
			basis = p.Average
		}
	}
	if f.FilterType == "PERCENT_PRICE" {
		f.BidMultiplierUp, f.AskMultiplierUp = f.MultiplierUp, f.MultiplierUp
		f.BidMultiplierDown, f.AskMultiplierDown = f.MultiplierDown, f.MultiplierDown
	}
	return inBand(in.Book.Asks[0].Price, basis, f.BidMultiplierDown, f.BidMultiplierUp) &&
		inBand(in.Book.Bids[0].Price, basis, f.AskMultiplierDown, f.AskMultiplierUp)
}

// An inactive rule must still be well-formed.
func orderedBounds(down, up string) bool {
	lo, e1 := amount.ParsePositive(down, amount.MaxScale)
	hi, e2 := amount.ParsePositive(up, amount.MaxScale)
	return e1 == nil && e2 == nil && lo.Cmp(hi) <= 0
}

// Matching-time price ranges are distinct from order-admission bands. A
// confirmed null reference deactivates PRICE_RANGE, never a missing snapshot.
func executionBand(in PreflightInput) bool {
	var raw struct {
		SymbolRules []struct {
			Symbol string
			Rules  []struct{ RuleType, BidLimitMultDown, BidLimitMultUp, AskLimitMultDown, AskLimitMultUp string }
		}
	}
	if len(in.ExecutionRules) > maxBytes || !decode(in.ExecutionRules, &raw, true) || len(raw.SymbolRules) != 1 {
		return false
	}
	s := raw.SymbolRules[0]
	if s.Symbol != "BTCUSDT" || s.Rules == nil || len(s.Rules) > 1 {
		return false
	}
	if len(s.Rules) == 0 {
		return true
	}
	r := s.Rules[0]
	return r.RuleType == "PRICE_RANGE" && orderedBounds(r.BidLimitMultDown, r.BidLimitMultUp) && orderedBounds(r.AskLimitMultDown, r.AskLimitMultUp) && (in.Price.NoReference ||
		inBand(in.Book.Asks[0].Price, in.Price.Reference, r.BidLimitMultDown, r.BidLimitMultUp) &&
			inBand(in.Book.Bids[0].Price, in.Price.Reference, r.AskLimitMultDown, r.AskLimitMultUp))
}

func symbolLimits(filters []trialFilter, in PreflightInput, position amount.Decimal, required bool) bool {
	rules := in.Route.Rules
	seen := map[string]bool{}
	for _, f := range filters {
		if seen[f.FilterType] {
			return false
		}
		seen[f.FilterType] = true
		switch f.FilterType {
		case "PRICE_FILTER":
			grid, err := symbolGrid(f.MinPrice, f.MaxPrice, f.TickSize)
			if err != nil || grid != rules.Price {
				return false
			}
		case "LOT_SIZE":
			grid, err := symbolGrid(f.MinQty, f.MaxQty, f.StepSize)
			if err != nil || grid != rules.Quantity {
				return false
			}
		case "MIN_NOTIONAL", "NOTIONAL":
			minimum, err := amount.ParsePositive(f.MinNotional, amount.MaxScale)
			if err != nil || minimum != rules.MinNotional || seen["NOTIONAL"] && seen["MIN_NOTIONAL"] {
				return false
			}
			var maximum amount.Decimal
			if f.FilterType == "NOTIONAL" {
				maximum, err = amount.ParsePositive(f.MaxNotional, amount.MaxScale)
			}
			if err != nil || maximum != rules.MaxNotional {
				return false
			}
		case "MAX_NUM_ORDERS":
			if in.Usage.SymbolOpen >= f.MaxNumOrders {
				return false
			}
		case "MAX_POSITION":
			limit, err := amount.ParsePositive(f.MaxPosition, amount.MaxScale)
			if err != nil || position.Cmp(limit) > 0 {
				return false
			}
		case "PERCENT_PRICE", "PERCENT_PRICE_BY_SIDE":
			if !priceBand(in, f) {
				return false
			}
		case "MARKET_LOT_SIZE", "ICEBERG_PARTS", "MAX_NUM_ALGO_ORDERS", "MAX_NUM_ICEBERG_ORDERS", "TRAILING_DELTA", "MAX_NUM_ORDER_LISTS", "MAX_NUM_ORDER_AMENDS":
			// Not applicable to an ordinary LIMIT IOC.
		default:
			return false
		}
	}
	return !required || seen["PRICE_FILTER"] && seen["LOT_SIZE"] && (seen["MIN_NOTIONAL"] || seen["NOTIONAL"])
}
func (x trialExchange) allows(in PreflightInput, f trialLimits, position amount.Decimal, plan TrialEstimate) bool {
	position, _ = position.Add(plan.FundingBuy)
	if f.ExchangeFilters == nil || f.SymbolFilters == nil || f.AssetFilters == nil || !openLimit(f.ExchangeFilters, in.Usage.AllOpen) ||
		!symbolLimits(x.Symbols[0].Filters, in, position, true) || !symbolLimits(f.SymbolFilters, in, position, false) {
		return false
	}
	sale, _ := plan.MinSell.Mul(in.Book.Bids[0].Price)
	maxima := map[string]amount.Decimal{"BTC": plan.FundingBuy.Max(plan.MinSell), "USDT": plan.BuyCost.Max(sale)}
	for _, v := range f.AssetFilters {
		need, ok := maxima[v.Asset]
		bound, err := amount.ParsePositive(v.Limit, amount.MaxScale)
		if !ok || err != nil || v.FilterType != "MAX_ASSET" || need.Cmp(bound) > 0 {
			return false
		}
		delete(maxima, v.Asset)
	}
	return true
}

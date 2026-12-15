package cex

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type symbolFilter struct {
	FilterType                   string
	MinPrice, MaxPrice, TickSize string
	MinQty, MaxQty, StepSize     string
	MinNotional, MaxNotional     string
}

// SymbolRules consumes the one-symbol /api/v3/exchangeInfo response for a
// LIMIT IOC candidate. It never enables a route. Dynamic bands, account caps
// and exchange-wide filters need fresh, approved independent inputs; without
// them the symbol is unavailable. An unbounded tick or lot is also refused.
func SymbolRules(raw []byte, pair string) (spot.Rules, error) {
	return symbolRules(raw, pair, false)
}

// Testnet-only dynamic filters must be checked with /order/test for the
// exact IOC before dispatch. Standalone SymbolRules still rejects them.
func symbolRules(raw []byte, pair string, requiresTrial bool) (spot.Rules, error) {
	var reply struct {
		ExchangeFilters []json.RawMessage
		Symbols         []struct {
			Symbol, Status, BaseAsset, QuoteAsset string
			IsSpotTradingAllowed                  bool
			OrderTypes                            []string
			Filters                               []symbolFilter
		}
	}
	var none spot.Rules
	base, quote, _ := strings.Cut(pair, "/")
	if len(raw) > maxBytes || !decode(raw, &reply, false) || len(reply.Symbols) != 1 || !asset.MatchString(base) || !asset.MatchString(quote) || base == quote {
		return none, venue.ErrInvalid
	}
	s := reply.Symbols[0]
	if s.Symbol != base+quote || s.BaseAsset != base || s.QuoteAsset != quote {
		return none, venue.ErrConflict
	}
	if s.Status != "TRADING" || !s.IsSpotTradingAllowed || !slices.Contains(s.OrderTypes, "LIMIT") || reply.ExchangeFilters == nil || len(reply.ExchangeFilters) > 0 {
		return none, venue.ErrUnavailable
	}
	rules := spot.Rules{Pair: pair}
	seen := make(map[string]bool)
	var err error
	for _, f := range s.Filters {
		if seen[f.FilterType] {
			return none, venue.ErrInvalid
		}
		seen[f.FilterType] = true
		switch f.FilterType {
		case "PRICE_FILTER":
			rules.Price, err = symbolGrid(f.MinPrice, f.MaxPrice, f.TickSize)
		case "LOT_SIZE":
			rules.Quantity, err = symbolGrid(f.MinQty, f.MaxQty, f.StepSize)
		case "MIN_NOTIONAL", "NOTIONAL":
			if rules.MinNotional.Sign() != 0 {
				return none, venue.ErrInvalid
			}
			rules.MinNotional, err = amount.ParsePositive(f.MinNotional, amount.MaxScale)
			if err == nil && f.FilterType == "NOTIONAL" {
				rules.MaxNotional, err = amount.ParsePositive(f.MaxNotional, amount.MaxScale)
				if rules.MaxNotional.Cmp(rules.MinNotional) < 0 {
					return none, venue.ErrInvalid
				}
			}
		case "PERCENT_PRICE", "PERCENT_PRICE_BY_SIDE", "MAX_POSITION", "MAX_NUM_ORDERS":
			if !requiresTrial {
				return none, venue.ErrUnavailable
			}
		case "MARKET_LOT_SIZE", "ICEBERG_PARTS", "MAX_NUM_ALGO_ORDERS", "MAX_NUM_ICEBERG_ORDERS", "TRAILING_DELTA", "MAX_NUM_ORDER_LISTS", "MAX_NUM_ORDER_AMENDS":
			// None apply to a plain, non-amendable LIMIT IOC request.
			continue
		default:
			return none, venue.ErrUnavailable
		}
		if err != nil {
			return none, venue.ErrInvalid
		}
	}
	if !seen["PRICE_FILTER"] || !seen["LOT_SIZE"] || rules.MinNotional.Sign() == 0 {
		return none, venue.ErrInvalid
	}
	return rules, nil
}

func symbolGrid(minimum, maximum, step string) (spot.Grid, error) {
	lo, e1 := amount.ParsePositive(minimum, amount.MaxScale)
	hi, e2 := amount.ParsePositive(maximum, amount.MaxScale)
	size, e3 := amount.ParsePositive(step, amount.MaxScale)
	if e1 != nil || e2 != nil || e3 != nil || hi.Cmp(lo) < 0 || size.Cmp(hi) > 0 {
		return spot.Grid{}, venue.ErrInvalid
	}
	return spot.Grid{Min: lo, Max: hi, Step: size}, nil
}

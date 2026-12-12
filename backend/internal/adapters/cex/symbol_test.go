package cex

import (
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"strings"
	"testing"
)

const instrumentInfo = `{"exchangeFilters":[],"symbols":[{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","status":"TRADING","orderTypes":["LIMIT","MARKET"],"isSpotTradingAllowed":true,"filters":[
{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.01"},
{"filterType":"LOT_SIZE","minQty":"0.00010000","maxQty":"10","stepSize":"0.00010000"},
{"filterType":"NOTIONAL","minNotional":"10","maxNotional":"100000"},
{"filterType":"MARKET_LOT_SIZE"}]}]}`

func TestBinanceSymbolRules(t *testing.T) {
	const pair = "BTC/USDT"
	raw := []byte(instrumentInfo)
	r, err := SymbolRules(raw, pair)
	if err != nil || r.Pair != pair || r.Price.Step.String() != "0.01" || r.Quantity.Step.String() != "0.0001" || r.MinNotional.String() != "10" || r.MaxNotional.String() != "100000" {
		t.Fatal(r, err)
	}
	minOnly := strings.Replace(instrumentInfo, `"NOTIONAL"`, `"MIN_NOTIONAL"`, 1)
	minOnly = strings.Replace(minOnly, `,"maxNotional":"100000"`, "", 1)
	r, err = SymbolRules([]byte(minOnly), pair)
	if err != nil || r.MaxNotional.Sign() != 0 || r.MinNotional.String() != "10" {
		t.Fatal(r, err)
	}
	for _, tc := range []struct {
		from, to string
		want     error
	}{
		{"BTCUSDT", "ETHUSDT", venue.ErrConflict},
		{`"BTC"`, `"ETH"`, venue.ErrConflict},
		{"TRADING", "BREAK", venue.ErrUnavailable},
		{"true", "false", venue.ErrUnavailable},
		{`"LIMIT"`, `"LIMIT_MAKER"`, venue.ErrUnavailable},
		{`"exchangeFilters":[]`, `"exchangeFilters":[{}]`, venue.ErrUnavailable},
		{"MARKET_LOT_SIZE", "PERCENT_PRICE_BY_SIDE", venue.ErrUnavailable},
		{`"MARKET_LOT_SIZE"`, `"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.1"`, venue.ErrInvalid},
		{"MARKET_LOT_SIZE", "MIN_NOTIONAL", venue.ErrInvalid},
		{`"100000"`, `"9"`, venue.ErrInvalid},
		{`"tickSize":"0.01"`, `"tickSize":"0"`, venue.ErrInvalid},
		{`"tickSize":"0.01"`, `"tickSize":"0.001","ticksize":"0.01"`, venue.ErrInvalid},
		{`"maxQty":"10"`, `"maxQty":10`, venue.ErrInvalid},
		{"LOT_SIZE", "MAX_NUM_ALGO_ORDERS", venue.ErrInvalid},
		{"NOTIONAL", "ICEBERG_PARTS", venue.ErrInvalid},
	} {
		x, e := SymbolRules([]byte(strings.Replace(instrumentInfo, tc.from, tc.to, 1)), pair)
		if !errors.Is(e, tc.want) || x.Pair != "" {
			t.Fatal(tc, x, e)
		}
	}
}

package pricing_test

import (
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"testing"
)

func TestMarginalDeskBands(t *testing.T) {
	band := func(size, rate string) pricing.Level {
		return pricing.Level{Quantity: n(size), UnitCost: pricing.Ratio(rate)}
	}
	for _, tc := range []struct {
		side string
		rows []pricing.Level
		want []string
	}{
		{pricing.Buy, []pricing.Level{band("1", "100"), band("2", "101"), band("3", "308/3")}, []string{"100", "102", "106"}},
		{pricing.Sell, []pricing.Level{band("1", "100"), band("2", "99")}, []string{"100", "98"}},
		{pricing.Buy, []pricing.Level{band("1", "101"), band("2", "100")}, []string{"100"}},
		{pricing.Sell, []pricing.Level{band("1", "100"), band("2", "101")}, []string{"101"}},
		{pricing.Buy, []pricing.Level{band("1", "101"), band("2", "49")}, []string{"49"}},
		{pricing.Buy, []pricing.Level{band("1", "1/3")}, []string{"0.34"}},
		{pricing.Sell, []pricing.Level{band("1", "1/3")}, []string{"0.33"}},
		{pricing.Sell, []pricing.Level{band("1", "1/300")}, nil},
		{pricing.Buy, []pricing.Level{band("1", "0")}, nil},
		{pricing.Buy, []pricing.Level{band("1", "1/0")}, nil},
		{pricing.Buy, []pricing.Level{band("0", "100")}, nil},
		{pricing.Sell, []pricing.Level{band("1", "1"), band("1", "1")}, nil},
		{"bad", []pricing.Level{band("1", "1")}, nil},
	} {
		p := plan()
		p.PriceScale = 2
		got := (pricing.Ladder{Plan: p, Side: tc.side, Levels: tc.rows}).Depth()
		if len(got) != len(tc.want) {
			t.Fatal(tc, got)
		}
		for i, want := range tc.want {
			if got[i].Marginal.String() != want {
				t.Fatal(tc, got)
			}
		}
		if len(got) > 0 && got[len(got)-1].End != tc.rows[len(tc.rows)-1] {
			t.Fatal("lost final cap")
		}
	}
}

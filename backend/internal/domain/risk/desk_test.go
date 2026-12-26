package risk_test

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func TestDesks(t *testing.T) {
	for instrument, want := range map[string]risk.Desk{
		market.StableDollar: risk.ConversionDesk,
		// Whatever else there is falls under the limit of the institutions.
		"BTC/USDT": risk.TradingDesk, "USD/USDT": risk.TradingDesk, "USDT/EUR": risk.TradingDesk, "USDC/USD": risk.TradingDesk, "": risk.TradingDesk,
	} {
		if got := risk.DeskOf(instrument); got != want || !got.Valid() {
			t.Fatal(instrument, got)
		}
	}
	if risk.Desk("").Valid() || risk.Desk("OTHER").Valid() {
		t.Fatal("a desk that nobody has")
	}
}

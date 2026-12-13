package orders

import "testing"

func TestSettlementSupported(t *testing.T) {
	for _, test := range []struct {
		pair, stable string
		want         bool
	}{
		{"BTC/USDT", "USDT", true}, {"ETH/USDT", "USDT", true}, {"BTC/USD", "USDT", true},
		{"USDT/USD", "USDT", true}, {"USDT/EUR", "USDT", true}, {"ETH/JPY", "USDT", true},
		{"USDC/USD", "USDC", false}, {"RLUSD/USD", "RLUSD", false},
		{"RLUSD/USDT", "USDT", false}, {"BTC/USDC", "USDC", false},
		{"BTC/USD", "RLUSD", false}, {"BTC/USDC", "USDT", false},
		{"USD/USDT", "USDT", false}, {"BTC/JPY", "USD", false}, {"BTC", "USDT", false},
	} {
		if SettlementSupported(test.pair, test.stable) != test.want {
			t.Fatal("unexpected payment capability", test)
		}
	}
}

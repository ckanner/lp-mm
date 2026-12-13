package address

import (
	"strings"
	"testing"
)

const (
	btc = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"
	eth = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
)

func TestAddresses(t *testing.T) {
	for _, v := range []string{btc, "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"} {
		if !Valid("BTC", "BITCOIN", v, "") {
			t.Fatal(v)
		}
	}
	if !Valid("USDT", "ETHEREUM", eth, "") || !Valid("ETH", "ETHEREUM", eth, "") {
		t.Fatal("ERC-55")
	}
	for _, v := range []string{btc[:41] + "0", btc[:40] + "!x", "tb" + btc[2:], strings.ToUpper(btc)} {
		if Valid("BTC", "BITCOIN", v, "") {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"0x123", strings.ToUpper(eth), strings.ToLower(eth), eth[:41] + "z", "0x" + strings.Repeat("0", 40)} {
		if Valid("ETH", "ETHEREUM", v, "") {
			t.Fatal(v)
		}
	}
	if Valid("BTC", "ETHEREUM", eth, "") || Valid("BTC", "BITCOIN", btc, "memo") {
		t.Fatal("unapproved chain or tag")
	}
}

func TestHasProfile(t *testing.T) {
	for _, asset := range []string{"BTC", "ETH", "USDT"} {
		if !HasProfile(asset) {
			t.Fatal("missing address support", asset)
		}
	}
	for _, asset := range []string{"", "USD", "USDC", "RLUSD", "eth"} {
		if HasProfile(asset) {
			t.Fatal("no implicit network", asset)
		}
	}
}

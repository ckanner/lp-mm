package address

import (
	"strings"
	"testing"
)

// Vectors come from an independent Python encoder, except the published
// contract and mint addresses of USDT.
func TestWalletTron(t *testing.T) {
	good := "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"
	for _, v := range []string{good, "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", "TZJozAg1ruapycCicgz31GxvYJ1FraLjZa"} {
		if !ValidWallet("USDT", "TRC20", v) {
			t.Fatal("rejected", v)
		}
	}
	for name, v := range map[string]string{
		"empty": "", "short": good[:33], "long": good + "1", "checksum": good[:33] + "k",
		"transposed":                          "TJZozAg1ruapycCicgz31GxvYJ1FraLjZa",
		"other version with a valid checksum": "TZQ9596PFNVSh3tEsypax47Hdff4DKLkmj",
		"burn address":                        "T9yD14Nj9j7xAB4dbGeiX9h8unkKHxuWwb",
		"case":                                strings.ToLower(good), "alphabet": "0" + good[1:], "blank": " " + good[1:],
		"wrong chain": eth, "bitcoin": "1BvBMSEYstWetqTFn5Au4m4GFg7xJaNVN2",
	} {
		if ValidWallet("USDT", "TRC20", v) {
			t.Fatal("accepted", name)
		}
	}
}

func TestWalletSolana(t *testing.T) {
	for _, v := range []string{
		"Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB", "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi",
		"112QftUJC9yYkE7xr4ikuFmaHKhLCxkpK5RL1J2QqC2", "JEKNVnkbo3jma5nREBBJCDoXFVeKkD56V3xKrvRmWxFG",
		"8mPivtqM4qrHPdTRfGBQTpxwqp1utW1jm22yzSuyAAcN", // Off the curve, like every program derived account.
	} {
		if !ValidWallet("USDT", "SOL", v) {
			t.Fatal("rejected", v)
		}
	}
	for name, v := range map[string]string{
		"31 bytes": "tVojvhToWjQ8Xvo4UPx2Xz9eRy7auyYMmZBjc2XfN", "33 bytes": "JJEfe6DcPM2ziB2vfUWDV6aHVerXRGkv3TcyvJUNGHZz",
		"extra leading zero": "1" + "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi",
		"system program":     strings.Repeat("1", 32), "alphabet": "l" + strings.Repeat("2", 42),
		"unbounded": strings.Repeat("z", 1<<20), "empty": "", "tron": "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj",
	} {
		if ValidWallet("USDT", "SOL", v) {
			t.Fatal("accepted", name)
		}
	}
}

// The wallet rails must not leak into the profile that institutional
// receipts, registry entries and order routes consult.
func TestWalletDoesNotWidenProfiles(t *testing.T) {
	if !ValidWallet("USDT", "ERC20", eth) || ValidWallet("USDT", "ERC20", strings.ToLower(eth)) {
		t.Fatal("ERC-55")
	}
	if ValidWallet("ETH", "ERC20", eth) || ValidWallet("USDT", "ETHEREUM", eth) || ValidWallet("USDC", "SOL", "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi") {
		t.Fatal("unapproved asset or network")
	}
	approved := map[[2]string]bool{{"BTC", "BITCOIN"}: true, {"ETH", "ETHEREUM"}: true, {"USDT", "ETHEREUM"}: true}
	for _, asset := range []string{"BTC", "ETH", "USDT", "TRX", "SOL", "USD"} {
		for _, network := range []string{"BITCOIN", "ETHEREUM", "ERC20", "TRC20", "SOL", "TRON", "SOLANA"} {
			if Supported(asset, network) != approved[[2]string{asset, network}] {
				t.Fatal("institutional profile changed", asset, network)
			}
		}
	}
	if HasProfile("TRX") || HasProfile("SOL") || Valid("USDT", "TRC20", "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj", "") {
		t.Fatal("institutional profile changed")
	}
}

// The hexadecimal form of the USDT contract on TRON is published too.
func TestWalletSpelling(t *testing.T) {
	const contract, raw = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	for _, c := range [][3]string{
		{"TRC20", raw, contract}, {"TRC20", strings.ToUpper(raw), contract}, {"TRC20", "0x" + raw, contract}, {"TRC20", contract, contract},
		{"TRC20", "42" + raw[2:], "42" + raw[2:]}, {"TRC20", raw[:40], raw[:40]}, {"TRC20", raw[:41] + "g", raw[:41] + "g"},
		{"ERC20", eth, strings.ToLower(eth)}, {"SOL", "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB", "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB"},
		{"SOL", raw, raw}, {"USD_ABA", "Ada", "Ada"},
	} {
		if got := Spelling(c[0], c[1]); got != c[2] {
			t.Error(c, got)
		}
	}
}

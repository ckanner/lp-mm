// Package address checks the local whitelist of supported address formats.
package address

import (
	"encoding/hex"
	"strings"

	"golang.org/x/crypto/sha3"
)

// These are the only two address profiles supported in local exercises.
// A new asset, network or required tag needs an explicit profile.
func Supported(asset, chain string) bool {
	return asset == "BTC" && chain == "BITCOIN" || (asset == "ETH" || asset == "USDT") && chain == "ETHEREUM"
}

// HasProfile reports whether any implemented address format accepts the asset.
// It does not select a network for a payment or replace recipient validation.
func HasProfile(asset string) bool {
	return Supported(asset, "BITCOIN") || Supported(asset, "ETHEREUM")
}

func Valid(asset, chain, address, tag string) bool {
	if tag != "" || !Supported(asset, chain) {
		return false
	}
	if chain == "BITCOIN" {
		return bitcoinV0(address)
	}
	raw, ok := strings.CutPrefix(address, "0x")
	if !ok || len(raw) != 40 || strings.Trim(raw, "0") == "" {
		return false
	}
	if _, err := hex.DecodeString(raw); err != nil {
		return false
	}
	// ERC-55 hashes the lower-case hexadecimal ASCII, without the prefix.
	h := sha3.NewLegacyKeccak256()
	_, _ = h.Write([]byte(strings.ToLower(raw)))
	checksum := h.Sum(nil)
	for i, c := range raw {
		if c >= 'A' && (c <= 'F') != (checksum[i/2]&(0x80>>uint(4*(i%2))) != 0) {
			return false
		}
	}
	return true
}

// BIP-173 v0 only. Require canonical lower-case, a 20- or 32-byte program,
// zero padding in the last five-bit group, and the original Bech32 residue.
func bitcoinV0(v string) bool {
	if !strings.HasPrefix(v, "bc1q") || len(v) != 42 && len(v) != 62 {
		return false
	}
	sum := uint32(1)
	update := func(word uint32) {
		high := sum >> 25
		sum = (sum&0x1ffffff)<<5 ^ word
		for i, g := range [...]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3} {
			if high&(1<<i) != 0 {
				sum ^= g
			}
		}
	}
	for _, c := range [...]uint32{3, 3, 0, 2, 3} {
		update(c)
	} // expanded "bc"
	for i := 3; i < len(v); i++ {
		n := strings.IndexByte("qpzry9x8gf2tvdw0s3jn54khce6mua7l", v[i])
		if n < 0 || len(v) == 62 && i == 55 && n&15 != 0 {
			return false
		}
		update(uint32(n))
	}
	return sum == 1
}

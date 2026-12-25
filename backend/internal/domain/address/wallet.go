package address

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"slices"
	"strings"
)

// ValidWallet checks a USDT deposit or payout address on a wallet rail. It is
// separate from Supported and HasProfile on purpose: those also decide which
// networks the institutional receipt and registry pages offer.
func ValidWallet(asset, network, address string) bool {
	if asset != "USDT" {
		return false
	}
	switch network {
	case "ERC20":
		return Valid("USDT", "ETHEREUM", address, "")
	case "TRC20":
		return tron(address)
	case "SOL":
		return solana(address)
	}
	return false
}

// A TRON account is Base58Check over the version byte 0x41 and 20 bytes. Several
// version bytes also start with T, so the text prefix alone proves nothing.
func tron(v string) bool {
	raw, ok := base58(v, 25)
	if !ok || len(v) != 34 || raw[0] != 0x41 || zero(raw[1:21]) {
		return false
	}
	sum := tronSum(raw[:21])
	return bytes.Equal(raw[21:], sum[:4])
}

// Solana has no checksum. Points off the Ed25519 curve are accepted: program
// derived accounts such as multisig vaults are legitimate receivers, and being
// on the curve would not prove that anybody controls the key.
func solana(v string) bool {
	raw, ok := base58(v, 32)
	return ok && !zero(raw)
}

// Spelling gives a chain address the one form in which it is stored and compared. On
// ERC20 the letter case is a checksum only. A TRON node also reports an account in
// hexadecimal. The owner behind a token account of SOL is known to the provider alone.
func Spelling(network, address string) string {
	switch network {
	case "ERC20":
		return strings.ToLower(address)
	case "TRC20":
		if raw, err := hex.DecodeString(strings.TrimPrefix(address, "0x")); err == nil && len(raw) == 21 && raw[0] == 0x41 {
			sum := tronSum(raw)
			return encode58(append(raw, sum[:4]...))
		}
	}
	return address
}

func tronSum(raw []byte) [sha256.Size]byte {
	first := sha256.Sum256(raw)
	return sha256.Sum256(first[:])
}

func zero(raw []byte) bool { return len(bytes.Trim(raw, "\x00")) == 0 }

const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// encode58 is for bytes that do not start with zero.
func encode58(raw []byte) string {
	var out []byte
	var digit big.Int
	radix := big.NewInt(58)
	for n := new(big.Int).SetBytes(raw); n.Sign() > 0; {
		n.DivMod(n, radix, &digit)
		out = append(out, alphabet[digit.Int64()])
	}
	slices.Reverse(out)
	return string(out)
}

// base58 accepts only the canonical text of exactly size bytes. Each leading 1
// stands for one zero byte.
func base58(v string, size int) ([]byte, bool) {
	if len(v) > 44 {
		return nil, false
	}
	var n, digit big.Int
	radix := big.NewInt(58)
	for i := range len(v) {
		at := strings.IndexByte(alphabet, v[i])
		if at < 0 {
			return nil, false
		}
		n.Mul(&n, radix)
		n.Add(&n, digit.SetInt64(int64(at)))
	}
	ones := len(v) - len(strings.TrimLeft(v, "1"))
	raw := append(make([]byte, ones), n.Bytes()...)
	return raw, len(raw) == size
}

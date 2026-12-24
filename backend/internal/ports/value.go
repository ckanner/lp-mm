// Package ports holds the plain values shared by the external channel ports.
// Nothing here opens a connection: an adapter extracts bytes and headers, and
// passes them in.
package ports

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unique"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// ErrInvalid proves only that this one call sent nothing. If an earlier call
// with the same number ended unknown, that outcome is still open: query the
// original before anything is released. ErrConflict says that the number already
// belongs to different content, so the original has to be queried as well.
// ErrUnknown, and every error a caller does not recognize, leaves the outcome
// open: query the original number, keep the funds reserved and never send again
// under a new one.
var (
	ErrInvalid  = errors.New("invalid channel request")
	ErrConflict = errors.New("request number belongs to different content")
	ErrUnknown  = errors.New("no authoritative channel outcome")
	ErrTimeout  = fmt.Errorf("%w: reply timed out", ErrUnknown)
	ErrUpstream = fmt.Errorf("%w: provider error", ErrUnknown)
	// An empty query is no proof of failure. The request may still be in flight.
	ErrNotFound = fmt.Errorf("%w: no record found", ErrUnknown)
)

const hidden = "[redacted]"

// Redacted keeps the struct that embeds it out of fmt, slog and JSON output.
// An adapter that has to transmit or store the content names every field in a
// wire type of its own.
type Redacted struct{}

func (Redacted) Format(s fmt.State, _ rune)   { _, _ = io.WriteString(s, hidden) }
func (Redacted) String() string               { return hidden }
func (Redacted) GoString() string             { return hidden }
func (Redacted) LogValue() slog.Value         { return slog.StringValue(hidden) }
func (Redacted) MarshalJSON() ([]byte, error) { return []byte(`"` + hidden + `"`), nil }

// Secret holds a token, a key or personal data. Only Reveal returns the text.
// It stays hidden even inside unexported fields, where fmt cannot call a method
// and prints a pointer instead. Equal texts compare equal.
type Secret struct {
	Redacted
	text unique.Handle[string]
}

func NewSecret(text string) Secret {
	if text == "" {
		return Secret{}
	}
	return Secret{text: unique.Make(text)}
}

func (s Secret) Reveal() string {
	if s == (Secret{}) {
		return ""
	}
	return s.text.Value()
}

// UsableKey reports whether the text can serve as an HMAC-SHA256 key.
func (s Secret) UsableKey() bool {
	text := s.Reveal()
	return len(text) >= sha256.Size && strings.Trim(text, "\x00") != ""
}

// Canonical joins the parts for comparison. They are length-prefixed, so moving
// a character from one part to its neighbour gives another text. The result is
// as sensitive as its parts and stays hidden like them.
func Canonical(parts ...string) Secret {
	var out strings.Builder
	for _, part := range parts {
		_, _ = fmt.Fprintf(&out, "%d:%s", len(part), part)
	}
	return NewSecret(out.String())
}

// PlainName folds what banks change on the way: letter case and blanks.
func PlainName(name string) string { return strings.ToUpper(strings.Join(strings.Fields(name), " ")) }

// Digest is the plain SHA-256 of a raw webhook body. Never apply it to single
// values: a digest of a bank account can be tried out. Facts use keyed seals.
type Digest [sha256.Size]byte

func (d Digest) String() string { return hex.EncodeToString(d[:]) }

// Money is an unsigned amount in one asset. An asset never converts into
// another, so a gas cost keeps its own currency.
type Money struct {
	Asset string
	Value amount.Decimal
}

// Scale is the precision of one asset on its channel. Gas assets have no cash
// input scale in domain/amount because no customer ever enters them.
func Scale(asset string) (int, bool) {
	switch asset {
	case "USD":
		return 2, true
	case "USDT", "TRX":
		return 6, true
	case "SOL":
		return 9, true
	case "ETH":
		return 18, true
	}
	return 0, false
}

func ParseMoney(asset, text string) (Money, error) {
	scale, ok := Scale(asset)
	value, err := amount.Parse(text, scale)
	if !ok || err != nil {
		return Money{}, ErrInvalid
	}
	return Money{Asset: asset, Value: value}, nil
}

// Valid admits zero. A payment additionally needs Value.Sign() > 0.
func (m Money) Valid() bool {
	_, err := ParseMoney(m.Asset, m.Value.String())
	return err == nil
}

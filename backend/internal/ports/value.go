// Package ports holds the plain values shared by the external channel ports.
// Nothing here opens a connection: an adapter extracts bytes and headers, and
// passes them in.
package ports

import (
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Only ErrInvalid proves that nothing was sent. ErrConflict says that another
// request already owns the number. ErrUnknown, and every error a caller does
// not recognize, leaves the outcome open: query the original number, keep the
// funds reserved and never send again under a new one.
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

// Redacted keeps the struct that embeds it out of fmt and slog output.
type Redacted struct{}

func (Redacted) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, hidden) }
func (Redacted) LogValue() slog.Value       { return slog.StringValue(hidden) }

// Secret stays hidden even inside unexported fields and JSON, where fmt and
// slog cannot call a method. Only Reveal returns the text.
type Secret struct {
	Redacted
	text *string
}

func NewSecret(text string) Secret { return Secret{text: &text} }

func (s Secret) Reveal() string {
	if s.text == nil {
		return ""
	}
	return *s.text
}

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

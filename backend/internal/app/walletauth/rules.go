// Package walletauth decides how a customer of the wallet proves who they are.
// It shares nothing with the login of the institutions: neither the accounts
// nor the cookies nor the rules. Storage, hashing and mail stand behind small
// interfaces, and the database clock decides every deadline.
package walletauth

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Refusal is an answer of the shared problem table. It names no reason that the
// customer must not learn. The security log has the real one.
type Refusal struct {
	Code    string
	RetryAt time.Time
}

func (r Refusal) Error() string { return "wallet request refused: " + r.Code }

// Unavailable promises that nothing was accepted. After Unknown the caller has
// to look for the outcome.
var (
	ErrUnavailable     = Refusal{Code: "UNAVAILABLE"}
	ErrUnknown         = Refusal{Code: "RESULT_UNKNOWN"}
	ErrInvalid         = Refusal{Code: "INVALID_REQUEST"}
	ErrUnauthenticated = Refusal{Code: "UNAUTHENTICATED"}
	ErrCredentials     = Refusal{Code: "INVALID_CREDENTIALS"}
	ErrConflict        = Refusal{Code: "CONFLICT"}
	ErrToken           = Refusal{Code: "TOKEN_INVALID"}
	ErrWeak            = Refusal{Code: "PASSWORD_WEAK"}
)

func Limited(until time.Time) Refusal { return Refusal{Code: "RATE_LIMITED", RetryAt: until} }
func Locked(until time.Time) Refusal  { return Refusal{Code: "ACCOUNT_LOCKED", RetryAt: until} }

// Rules are the limits of the wallet. The counters run in one window and the
// lock lasts as long as the window, so its end always starts a new count.
type Rules struct {
	Window             time.Duration
	Pair, Email, Peer  int           // Attempts of one window.
	Familiar           time.Duration // How long a source stays known to an account.
	Resend, Link       time.Duration
	Full, Idle, Rescue time.Duration
}

func Standard() Rules {
	return Rules{
		Window: 15 * time.Minute, Pair: 5, Email: 50, Peer: 30, Familiar: 90 * 24 * time.Hour,
		Resend: time.Minute, Link: 30 * time.Minute,
		Full: 12 * time.Hour, Idle: 30 * time.Minute, Rescue: 30 * time.Minute,
	}
}

func (r Rules) Valid() bool {
	return min(r.Pair, r.Email, r.Peer) > 0 && min(r.Window, r.Familiar, r.Resend, r.Link, r.Full, r.Idle, r.Rescue) > 0 &&
		r.Link <= 24*time.Hour && max(r.Full, r.Rescue) <= 30*24*time.Hour
}

// The contract bounds the length above. A password that repeats the address is
// the first one that anybody would try.
func strong(password, email ports.Secret) bool {
	text := password.Reveal()
	return utf8.RuneCountInString(strings.TrimSpace(text)) >= 8 && !strings.EqualFold(text, email.Reveal())
}

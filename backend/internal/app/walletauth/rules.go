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
	// The limit that an amount broke, both or neither.
	Limit, Currency string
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
	ErrReused          = Refusal{Code: "PASSWORD_REUSED"}
	ErrForbidden       = Refusal{Code: "FORBIDDEN"}
	ErrMissing         = Refusal{Code: "NOT_FOUND"}
	ErrTaken           = Refusal{Code: "EMAIL_TAKEN"}
	ErrUnverified      = Refusal{Code: "EMAIL_UNVERIFIED"}
	ErrCodeMissing     = Refusal{Code: "OTP_REQUIRED"}
	ErrCode            = Refusal{Code: "OTP_INVALID"}
	ErrNoFundPassword  = Refusal{Code: "FUND_PASSWORD_REQUIRED"}
	ErrFundPassword    = Refusal{Code: "FUND_PASSWORD_INVALID"}
	ErrNoFactor        = Refusal{Code: "TOTP_REQUIRED"}
	ErrDocument        = Refusal{Code: "ATTACHMENT_INVALID"}
)

func Limited(until time.Time) Refusal { return Refusal{Code: "RATE_LIMITED", RetryAt: until} }
func Locked(until time.Time) Refusal  { return Refusal{Code: "ACCOUNT_LOCKED", RetryAt: until} }
func Cooling(until time.Time) Refusal { return Refusal{Code: "SECURITY_COOLDOWN", RetryAt: until} }

// Tiers bound one source, and what one person may have more of: a /64, a /56 and
// a /48 of IPv6, or one IPv4 address and its /24, which has the last bound.
type Tiers struct{ Own, Near, Wide int }

func (t Tiers) valid() bool { return t.Own > 0 && t.Own <= t.Near && t.Near <= t.Wide }

// Rules are the limits of the wallet. The counters run in one window and the
// lock lasts as long as the window, so its end always starts a new count.
//
// A pair is one address tried from one source. Its wide bound is well below the
// bound of the address, so no single network can use up the attempts that all
// others have. A source may fail for several addresses, because many customers
// can share it. A proof is asked from somebody who already has the password or a
// session, so all sources share its count.
//
// Guess bounds the looks at a second secret, for the customer and not for the
// identity: a code of the authenticator, or the fund password. Nothing but the
// secret itself gives one of them back. With three codes that are right at any
// moment, ten looks a day find one with a chance of 1 in 1100 in thirty days,
// and twice that for whoever uses both sides of the end of a day.
//
// Letters bound what one network can have sent to one address in a day. All
// networks together are slowed down and never refused for the day: the letters
// come from strangers as well, and the customer has no other way back in. A
// network that asks for the first time waits for the usual interval only, until
// the address has got Fresh letters. The slowest interval is half the life of a
// link, so a customer who has to wait has one that still works.
//
// Numbers bounds two mistakes of somebody who is signed in, each with a count of its
// own: a number that has other content already, and a link for another payout
// target. Either would let a thief of the session try out account numbers. Targets
// are the letters about payout targets that one customer gets in a day, one in each
// Resend. The business has not confirmed these three yet.
type Rules struct {
	Window             time.Duration
	Pair, Peer         Tiers // Attempts of one window.
	Email, Proof       int
	Guess, Numbers     Daily
	Targets            int
	Letters, Fresh     int           // To one address in a day.
	Slow               time.Duration // The longest interval between them.
	Device             time.Duration // How long a browser stays known to an account.
	Resend, Link       time.Duration
	Full, Idle, Rescue time.Duration
	Enrol, Cooldown    time.Duration
	Review             time.Duration // How long a request for recovery can be approved.
}

// Daily bounds one window and one day.
type Daily struct{ Window, Day int }

const Day = 24 * time.Hour

func Standard() Rules {
	return Rules{
		Window: 15 * time.Minute, Pair: Tiers{5, 10, 20}, Peer: Tiers{30, 60, 120}, Email: 50, Proof: 5, Guess: Daily{5, 10}, Numbers: Daily{5, 10}, Targets: 10, Letters: 10, Fresh: 40, Slow: 15 * time.Minute, Device: 90 * Day,
		Resend: time.Minute, Link: 30 * time.Minute,
		Full: 12 * time.Hour, Idle: 30 * time.Minute, Rescue: 30 * time.Minute,
		Enrol: 10 * time.Minute, Cooldown: Day, Review: 7 * Day,
	}
}

func (r Rules) Valid() bool {
	return r.Pair.valid() && r.Peer.valid() && 2*r.Pair.Wide < r.Email && min(r.Proof, r.Guess.Window, r.Letters, r.Numbers.Window, r.Targets) > 0 && r.Guess.Window <= r.Guess.Day && r.Numbers.Window <= r.Numbers.Day && r.Letters <= r.Fresh && r.Resend <= r.Slow && 2*r.Slow <= r.Link && min(r.Window, r.Device, r.Resend, r.Link, r.Full, r.Idle, r.Rescue, r.Enrol, r.Review) > 0 &&
		r.Link <= Day && max(r.Full, r.Rescue) <= 30*Day && r.Device <= 180*Day && r.Review <= 7*Day &&
		r.Cooldown >= Day && r.Cooldown <= 30*Day && r.Cooldown%time.Hour == 0
}

// Gap is the interval before the nth letter of the day to one address. From the
// limit on it doubles, unless a network asks for the first time.
func (r Rules) Gap(n int, first bool) time.Duration {
	if first && n <= r.Fresh {
		return r.Resend
	}
	gap := r.Resend
	for ; n > r.Letters && gap < r.Slow; n-- {
		gap *= 2
	}
	return min(gap, r.Slow)
}

// The contract bounds the length above. A password that repeats the address is
// the first one that anybody would try.
func strong(password, email ports.Secret) bool {
	text := password.Reveal()
	return utf8.RuneCountInString(strings.TrimSpace(text)) >= 8 && !strings.EqualFold(text, email.Reveal())
}

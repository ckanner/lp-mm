// Package walletpolicy knows what two people decide about the wallet: the limits of
// withdrawals that nobody looks at, what a withdrawal costs, the two switches, and what a
// reconciliation allows. It knows neither the database nor the time.
package walletpolicy

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// ErrContent means that a policy is incomplete, says too much, or contradicts itself.
var ErrContent = errors.New("invalid wallet policy")

// Columns is what a version says: every column that somebody decides, as text. Null
// means that there is no value, which is not zero.
type Columns map[string]*string

// Text is the one writing of a content, for the records.
func (c Columns) Text() string {
	raw, _ := json.Marshal(c) // Texts always fit, and the names come in order.
	return string(raw)
}

// Equal says whether both say the same. Both have the shortest writing of their numbers.
func (c Columns) Equal(other Columns) bool {
	return maps.EqualFunc(c, other, func(a, b *string) bool {
		return (a == nil) == (b == nil) && (a == nil || *a == *b)
	})
}

// Kind is one kind of policy. The database has a trigger for each, with the same name
// and the same stop.
type Kind struct {
	Name string
	// Keys are the series, each with versions of its own.
	Keys []string
	// Stop is what one person may write, over the content that applies. Nil means that
	// nobody can stop anything here.
	Stop  Columns
	check func(key string, r *reading)
}

const (
	Limits  = "WITHDRAW_LIMITS"
	Fees    = "WITHDRAW_FEES"
	Control = "WALLET_CONTROL"
	Recon   = "RECON_LIMITS"
)

func text(s string) *string { return &s }

// Kinds is everything that can be published.
var Kinds = []Kind{
	{Limits, []string{"USD", "USDT"}, Columns{"single_limit": text("0"), "client_day_limit": text("0"), "global_hour_limit": text("0"), "global_day_limit": text("0")}, limits},
	{Fees, []string{"USD_ABA", "USD_SWIFT/SHA", "USD_SWIFT/OUR", "ERC20", "TRC20", "SOL"}, nil, fees},
	{Control, []string{"WITHDRAWAL", "PAYOUT"}, Columns{"halted": text("true")}, control},
	{Recon, []string{"WALLET"}, nil, recon},
}

// Find gives the kind that has this series.
func Find(name, key string) (Kind, bool) {
	for _, k := range Kinds {
		if k.Name == name && slices.Contains(k.Keys, key) {
			return k, true
		}
	}
	return Kind{}, false
}

// Check gives the content in its shortest writing, or refuses it. It has to name every
// column and no other.
func (k Kind) Check(key string, in Columns) (Columns, error) {
	r := reading{in: in, out: Columns{}}
	k.check(key, &r)
	if r.bad || len(r.out) != len(in) {
		return nil, ErrContent
	}
	return r.out, nil
}

// Stopped is the content that applies after one person has stopped it. Everything that
// the stop does not name stays.
func (k Kind) Stopped(now Columns) Columns {
	out := maps.Clone(now)
	maps.Copy(out, k.Stop)
	return out
}

type reading struct {
	in, out Columns
	bad     bool
}

func (r *reading) must(ok bool) { r.bad = r.bad || !ok }

func (r *reading) maybe(name string, scale int) *amount.Decimal {
	raw, there := r.in[name]
	r.must(there)
	if raw == nil {
		r.out[name] = nil
		return nil
	}
	n, err := amount.Parse(*raw, scale)
	r.must(err == nil)
	r.out[name] = text(n.String())
	return &n
}

func (r *reading) number(name string, scale int) amount.Decimal {
	n := r.maybe(name, scale)
	if n == nil {
		r.bad = true
		return amount.Decimal{}
	}
	return *n
}

const cooldownHours = 720

// limits are those of one currency. Without a limit for one person every withdrawal
// that needs a person needs two.
func limits(currency string, r *reading) {
	scale := amount.CashScale(currency)
	single, day := r.number("single_limit", scale), r.number("client_day_limit", scale)
	hour, total := r.number("global_hour_limit", scale), r.number("global_day_limit", scale)
	r.must(single.Cmp(day) <= 0 && day.Cmp(total) <= 0 && single.Cmp(hour) <= 0 && hour.Cmp(total) <= 0)
	hours, err := strconv.Atoi(r.number("target_cooldown_hours", 0).String())
	r.must(err == nil && hours <= cooldownHours)
	r.maybe("review_single_limit", scale)
}

const rateScale = 8

// fees are those of one rail. The smallest amount leaves something after its fee, and
// so does every larger one.
func fees(rail string, r *reading) {
	currency := "USDT"
	if rail == "USD_ABA" || rail == "USD_SWIFT/SHA" || rail == "USD_SWIFT/OUR" {
		currency = "USD"
	}
	scale := amount.CashScale(currency)
	fixed, rate := r.number("fixed_fee", scale), r.number("fee_rate", rateScale)
	least, most := r.number("min_amount", scale), r.number("max_amount", scale)
	fee, err := Fee(currency, least, fixed, rate)
	one, _ := amount.Parse("1", 0) // One is a number.
	r.must(err == nil && rate.Cmp(one) < 0 && fee.Cmp(least) < 0 && least.Cmp(most) <= 0)
}

// Fee is what the customer pays for a withdrawal, rounded up to the smallest unit. The
// database has the same rule, withdraw_fee.
func Fee(currency string, requested, fixed, rate amount.Decimal) (amount.Decimal, error) {
	share, tooLong := requested.Mul(rate)
	sum, tooMuch := fixed.Add(share)
	fee, err := sum.Round(amount.CashScale(currency), amount.Ceiling)
	return fee, errors.Join(tooLong, tooMuch, err)
}

// zoneName is the writing that the database takes.
var zoneName = regexp.MustCompile("^(UTC|[A-Z][A-Za-z_]{1,31}(/[A-Z][A-Za-z0-9_+-]{1,31}){1,2})$")

// recon says how the outside is compared with the books: when a day ends, how long its
// result may change, and how old or how late something may be. Without a number nothing
// may. The shortest day has 23 hours, and two days are never open at once.
func recon(_ string, r *reading) {
	zone := r.in["zone"]
	r.out["zone"] = zone
	known := zone != nil && zoneName.MatchString(*zone)
	if known {
		_, err := time.LoadLocation(*zone)
		known = err == nil
	}
	r.must(known)
	r.seconds("window_seconds", 23*60*60)
	r.seconds("statement_seconds", math.MaxInt32)
	r.seconds("health_seconds", math.MaxInt32)
	r.seconds("kyt_pending_seconds", math.MaxInt32)
	r.seconds("confirming_lag_seconds", math.MaxInt32)
	r.seconds("payout_listed_seconds", math.MaxInt32)
	r.seconds("cost_listed_seconds", math.MaxInt32)
	r.seconds("return_listed_seconds", math.MaxInt32)
	r.seconds("booked_ahead_seconds", math.MaxInt32)
	r.seconds("platform_unclaimed_seconds", math.MaxInt32)
}

func (r *reading) seconds(name string, most int64) {
	n := r.maybe(name, 0)
	if n == nil {
		return
	}
	span, err := strconv.ParseInt(n.String(), 10, 64)
	r.must(err == nil && span > 0 && span <= most)
}

func control(_ string, r *reading) {
	halted := r.in["halted"]
	r.must(halted != nil && (*halted == "true" || *halted == "false"))
	r.out["halted"] = halted
}

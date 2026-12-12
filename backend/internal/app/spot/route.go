// Package spot checks one venue's approved spot contract. It does not select
// a venue, own orders, retry requests, or substitute for durable reservations.
package spot

import (
	"context"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Grid is an inclusive zero-based tick or lot grid. Never round into a trade.
type Grid struct{ Min, Max, Step amount.Decimal }

func (g Grid) accepts(v amount.Decimal) bool {
	_, err := v.Div(g.Step, 0, amount.Exact)
	return err == nil && positive(g.Min) && positive(g.Max) && positive(g.Step) &&
		positive(v) && v.Cmp(g.Min) >= 0 && v.Cmp(g.Max) <= 0
}

var code = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
var clientID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,36}$")

func scalar(v amount.Decimal) bool {
	_, err := amount.Parse(v.String(), amount.MaxScale)
	return err == nil
}

func positive(v amount.Decimal) bool { return v.Sign() > 0 && scalar(v) }

// Rules describes a single approved symbol. The maximum notional is optional.
// Minima, grid steps and maxima for quantity and price are mandatory here.
type Rules struct {
	Pair                     string
	Quantity, Price          Grid
	MinNotional, MaxNotional amount.Decimal
}

func (r Rules) Accepts(o venue.Order) bool {
	base, quote, _ := strings.Cut(r.Pair, "/")
	cost, err := o.Quantity.Mul(o.Limit)
	return code.MatchString(base) && code.MatchString(quote) && base != quote && o.Key.Pair == r.Pair &&
		clientID.MatchString(o.Key.ClientID) && (o.Side == venue.Buy || o.Side == venue.Sell) &&
		r.Quantity.accepts(o.Quantity) && r.Price.accepts(o.Limit) && err == nil && positive(cost) &&
		positive(r.MinNotional) && cost.Cmp(r.MinNotional) >= 0 &&
		(r.MaxNotional.Sign() == 0 || (positive(r.MaxNotional) && cost.Cmp(r.MaxNotional) <= 0))
}

// Route is a fresh decision supplied by the caller for one operation. Account
// includes the environment and reset batch. SendAfter and ReadAfter come from
// separate quota allocations. A venue-wide ban must advance both deadlines.
// Reconnecting a transport neither enables the route nor renews the window.
type Route struct {
	Venue, Account                     string
	Rules                              Rules
	Enabled, AuthoritativeHistory      bool
	Starts, Ends, SendAfter, ReadAfter time.Time
	MaxAge                             time.Duration
	Now                                func() time.Time
}

func (r Route) allows(key venue.Key, read bool) bool {
	if !r.AuthoritativeHistory || r.Now == nil || r.Venue == "" || r.Account == "" ||
		key.Venue != r.Venue || key.Account != r.Account || key.Pair != r.Rules.Pair {
		return false
	}
	now := r.Now()
	if read {
		return !now.IsZero() && !now.Before(r.ReadAfter)
	}
	return r.Enabled && !r.Starts.IsZero() && !now.Before(r.Starts) && now.Before(r.Ends) && !now.Before(r.SendAfter)
}

// ValidBook checks the shape of a complete snapshot. Session persistence,
// staleness on handoff, and replacement of old versions belong to T08.
func ValidBook(b venue.Book) bool {
	return b.Pair != "" && b.Session > 0 && b.Session <= math.MaxInt64 && b.Version > 0 && b.Version <= math.MaxInt64 &&
		!b.At.IsZero() && sorted(b.Bids, -1) && sorted(b.Asks, 1) && b.Bids[0].Price.Cmp(b.Asks[0].Price) < 0
}

func sorted(levels []venue.Level, dir int) bool {
	for i, l := range levels {
		if !positive(l.Price) || !positive(l.Quantity) || (i > 0 && l.Price.Cmp(levels[i-1].Price) != dir) {
			return false
		}
	}
	return len(levels) > 0
}

func (r Route) fresh(b venue.Book) bool {
	age := r.Now().Sub(b.At)
	return b.Pair == r.Rules.Pair && ValidBook(b) && age >= 0 && age < r.MaxAge
}

// Depth only obtains a candidate snapshot. A quote needs its durable version.
func (r Route) Depth(ctx context.Context, src venue.MarketData) (venue.Book, error) {
	key := venue.Key{Venue: r.Venue, Account: r.Account, Pair: r.Rules.Pair}
	if !r.allows(key, false) {
		return venue.Book{}, venue.ErrUnavailable
	}
	b, err := src.Depth(ctx, r.Rules.Pair)
	if err != nil {
		return venue.Book{}, err
	}
	if !r.allows(key, false) || !r.fresh(b) {
		return venue.Book{}, venue.ErrUnavailable
	}
	return b, nil
}

// FeeReserve is a conservative, explicitly denominated requirement. Never
// assume a fee is charged in the quote asset or spend frozen funds.
type FeeReserve struct {
	Asset  string
	Amount amount.Decimal
}

// Preflight is called before reserving capacity or claiming a send. The caller
// supplies the latest persisted snapshot and this account's available balances.
func (r Route) Preflight(o venue.Order, b venue.Book, balances []venue.Balance, fee FeeReserve) error {
	if !r.allows(o.Key, false) || !r.fresh(b) {
		return venue.ErrUnavailable
	}
	cost, err := o.Quantity.Mul(o.Limit)
	if err != nil || !r.Rules.Accepts(o) || !scalar(fee.Amount) || (fee.Amount.Sign() > 0 && !code.MatchString(fee.Asset)) {
		return venue.ErrInvalid
	}
	base, quote, _ := strings.Cut(o.Key.Pair, "/")
	asset, needed, levels := base, o.Quantity, b.Bids
	if o.Side == venue.Buy {
		asset, levels = quote, b.Asks
		needed = cost
	}
	left := o.Quantity
	for _, level := range levels {
		cmp := level.Price.Cmp(o.Limit)
		if (o.Side == venue.Buy && cmp > 0) || (o.Side == venue.Sell && cmp < 0) {
			break
		}
		left, err = left.Sub(left.Min(level.Quantity))
		if err != nil || left.Sign() == 0 {
			break
		}
	}
	free := make(map[string]amount.Decimal, len(balances))
	for _, balance := range balances {
		if _, duplicate := free[balance.Asset]; duplicate || !code.MatchString(balance.Asset) ||
			!scalar(balance.Available) || !scalar(balance.Frozen) {
			return venue.ErrInvalid
		}
		free[balance.Asset] = balance.Available
	}
	if err != nil || left.Sign() != 0 {
		return venue.ErrUnavailable
	}
	free[asset], err = free[asset].Sub(needed)
	if err != nil || free[asset].Sign() < 0 || free[fee.Asset].Cmp(fee.Amount) < 0 {
		return venue.ErrUnavailable
	}
	return nil
}

// SendOnce is only for the winner of a committed send claim. A transport
// failure never authorizes another write, even after the quota window resets.
func (r Route) SendOnce(ctx context.Context, out venue.Sender, o venue.Order) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: o}
	if !r.allows(o.Key, false) {
		return unknown, venue.ErrUnavailable
	}
	if !r.Rules.Accepts(o) {
		return unknown, venue.ErrInvalid
	}
	e, err := out.SendOnce(ctx, o)
	if err != nil {
		return unknown, err
	}
	if e.Order != o || !ValidStatus(e) {
		return unknown, venue.ErrUnknown
	}
	return e, nil
}

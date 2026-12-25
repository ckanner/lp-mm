// Package hedge plans a single bounded immediate-or-cancel spot order.
// Risk decisions are signed from the desk, inventory holds are unsigned.
// The contract must explicitly identify how approved fees are deducted.
package hedge

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var token = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")
var one, _ = amount.Parse("1", 0)

// Intent identifies a durable wake-up. A later re-evaluation after terminal
// evidence needs a new trigger. Clock time and market version are not keys.
type Intent struct {
	risk.Key
	Trigger string
}

func (i Intent) Valid() bool { return i.Key.Valid() && token.MatchString(i.Trigger) }
func (i Intent) ClientID() string {
	h := sha256.Sum256([]byte(i.Entity + "\x00" + i.Instrument + "\x00" + i.Trigger))
	return "H-" + hex.EncodeToString(h[:17])
}

// FeeBasis is a versioned server-side approval. Neither the zero value
// nor a third-asset discount authorizes a send without an approved profile.
type FeeBasis string

const (
	QuoteFee   FeeBasis = "QUOTE"
	ReceiptFee FeeBasis = "RECEIVED"
)

func (b FeeBasis) Valid() bool { return b == QuoteFee || b == ReceiptFee }

// Route is the current approved configuration supplied by the operator port.
// The application overwrites Route.Now with the locked primary clock.
type Route struct {
	FeeBasis FeeBasis
	spot.Route
	Revision, Session           int64
	Trading, Inventory, Expense string
	FeeRate                     amount.Decimal
	SendInterval                time.Duration
}

func (r Route) Valid(k risk.Key) bool {
	base, _, _ := strings.Cut(k.Instrument, "/")
	_, fiat := amount.FiatScale(base)
	_, rate := amount.Parse(r.FeeRate.String(), amount.MaxScale)
	return k.Valid() && fiat != nil && r.Rules.Pair == k.Instrument && r.Revision > 0 && r.Session > 0 &&
		token.MatchString(r.Venue) && token.MatchString(r.Account) && token.MatchString(r.Trading) &&
		token.MatchString(r.Inventory) && token.MatchString(r.Expense) && r.Trading != r.Inventory && r.Trading != r.Expense && r.Inventory != r.Expense &&
		r.FeeBasis.Valid() && rate == nil && r.FeeRate.Cmp(one) < 0 && r.SendInterval >= time.Microsecond && r.SendInterval%time.Microsecond == 0
}

type Offer struct {
	Route
	Book       market.Snapshot
	Balances   []venue.Balance
	StockUntil time.Time
}

type Plan struct {
	FeeBasis FeeBasis
	Intent
	Order                                           venue.Order
	PositionRevision, ConfigRevision, RouteRevision int64
	Session, Version, PolicyRevision                int64
	Trading, Inventory, Expense                     string
	Mode                                            risk.Mode
	FeeRate, FeeCap, Effective                      amount.Decimal
	At                                              time.Time
}

type Charge struct {
	Asset  string
	Amount amount.Decimal
}

// Charges returns principal plus the explicit fee cap. Partial fills reduce
// principal only by their confirmed quantity. Unknowns do not release a cent.
func (p Plan) Charges(remaining, feeLeft amount.Decimal) []Charge {
	base, quote, _ := strings.Cut(p.Instrument, "/")
	if p.FeeBasis == ReceiptFee {
		feeLeft = amount.Decimal{}
	}
	if p.Order.Side == venue.Buy {
		principal, _ := remaining.Mul(p.Order.Limit)
		total, _ := principal.Add(feeLeft)
		return []Charge{{quote, total}}
	}
	out := []Charge{{base, remaining}}
	if feeLeft.Sign() > 0 {
		out = append(out, Charge{quote, feeLeft})
	}
	return out
}

func asLevels(rows []market.Level) []venue.Level {
	out := make([]venue.Level, len(rows))
	for i, r := range rows {
		out[i] = venue.Level(r)
	}
	return out
}

// Debit side uses ask depth. A sell consumes bids. The worst individual
// level, not the weighted average alone, must fit inside the risk limit.
func walk(rows []market.Level, quantity amount.Decimal) (last, cost amount.Decimal) {
	left := quantity
	for _, row := range rows {
		n := row.Quantity.Min(left)
		part, _ := n.Mul(row.Price)
		cost, _ = cost.Add(part)
		left, _ = left.Sub(n)
		if left.Sign() == 0 {
			return row.Price, cost
		}
	}
	return amount.Decimal{}, amount.Decimal{}
}

func (x Offer) quote(i Intent, d risk.Decision, minQty amount.Decimal, fixed *Plan) (Plan, bool) {
	r, b := x.Route, x.Book
	if !r.Valid(i.Key) || b.Source != (market.Source{Venue: r.Venue, Pair: i.Instrument}) ||
		b.Session != r.Session || b.PolicyRevision <= 0 || !d.At.Before(b.ValidUntil) || !b.Complete(1000) {
		return Plan{}, false
	}
	r.Now = func() time.Time { return d.At }
	buy := d.Sendable.Sign() > 0
	side, levels := venue.Sell, b.Bids
	var factor amount.Decimal
	if buy {
		side, levels = venue.Buy, b.Asks
		factor, _ = one.Add(r.FeeRate)
	} else {
		factor, _ = one.Sub(r.FeeRate)
	}
	quantity := d.Sendable.Abs()
	step := r.Rules.Quantity.Step
	n, err := quantity.Div(step, 0, amount.Floor)
	if err != nil || step.Sign() <= 0 {
		return Plan{}, false
	}
	aligned, _ := n.Mul(step)
	if fixed == nil && r.Rules.MaxNotional.Sign() > 0 {
		// The venue account may cap one order below the whole exposure. Send
		// what fits at any price in the book. The position stays due, and the
		// next round takes the rest under a new ID after this one is booked.
		worst, _ := levels[0].Price.Max(levels[len(levels)-1].Price).Mul(step)
		lots, _ := r.Rules.MaxNotional.Div(worst, 0, amount.Floor)
		fits, _ := lots.Mul(step)
		aligned = aligned.Min(fits)
	}
	if fixed != nil {
		if fixed.PolicyRevision != b.PolicyRevision || fixed.PositionRevision != d.Revision || fixed.ConfigRevision != d.ConfigRevision || fixed.RouteRevision != r.Revision ||
			fixed.Trading != r.Trading || fixed.Inventory != r.Inventory || fixed.Expense != r.Expense || fixed.FeeRate != r.FeeRate || fixed.FeeBasis != r.FeeBasis ||
			fixed.Mode != d.Mode || fixed.Order.Quantity.Cmp(reducible(d)) > 0 {
			return Plan{}, false
		}
		aligned = fixed.Order.Quantity
	}
	if aligned.Cmp(minQty) < 0 {
		return Plan{}, false
	}
	limit, gross := walk(levels, aligned)
	if limit.Sign() <= 0 {
		return Plan{}, false
	}
	if fixed != nil {
		limit = fixed.Order.Limit
	}
	protected, _ := limit.Mul(factor)
	inBase := buy && r.FeeBasis == ReceiptFee
	if inBase {
		// Protect the cost per net unit including commission withheld
		// from received base. Round upward for the buyer.
		factor, _ = one.Sub(r.FeeRate)
		protected, _ = limit.Div(factor, amount.MaxScale, amount.Ceiling)
	}
	if buy && protected.Cmp(d.LimitPrice) > 0 || !buy && protected.Cmp(d.LimitPrice) < 0 {
		return Plan{}, false
	}
	order := venue.Order{Key: venue.Key{Venue: r.Venue, Account: r.Account, Pair: i.Instrument, ClientID: i.ClientID()}, Side: side, Quantity: aligned, Limit: limit}
	// Sell proceeds can improve above our limit; reserve against the best bid.
	feePrice := limit
	if !buy {
		feePrice = b.Bids[0].Price
	}
	notional, _ := feePrice.Mul(aligned)
	if inBase {
		notional = aligned
	}
	cap, _ := notional.Mul(r.FeeRate)
	cap, _ = cap.Round(amount.MaxScale, amount.Ceiling)
	if fixed != nil {
		if fixed.Order != order || cap.Cmp(fixed.FeeCap) > 0 {
			return Plan{}, false
		}
		cap = fixed.FeeCap
	}
	_, quote, _ := strings.Cut(i.Instrument, "/")
	reserve := spot.FeeReserve{Asset: quote, Amount: cap}
	if r.FeeBasis == ReceiptFee {
		if cap.Cmp(notional) >= 0 {
			return Plan{}, false
		}
		reserve = spot.FeeReserve{}
	}
	book := venue.Book{Pair: b.Pair, At: b.At, Session: uint64(b.Session), Version: uint64(b.Version), Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)}
	if r.Preflight(order, book, x.Balances, reserve) != nil {
		return Plan{}, false
	}
	net, _ := gross.Mul(factor)
	if inBase {
		net, _ = gross.Div(factor, amount.MaxScale, amount.Ceiling)
	}
	return Plan{Intent: i, Order: order, PositionRevision: d.Revision, ConfigRevision: d.ConfigRevision, RouteRevision: r.Revision,
		Session: b.Session, Version: b.Version, PolicyRevision: b.PolicyRevision, Trading: r.Trading, Inventory: r.Inventory, Expense: r.Expense,
		Mode: d.Mode, FeeBasis: r.FeeBasis, FeeRate: r.FeeRate, FeeCap: cap, Effective: net, At: d.At}, true
}

func better(p, best Plan) bool {
	if q := p.Order.Quantity.Cmp(best.Order.Quantity); q != 0 {
		return q > 0
	}
	if price := p.Effective.Cmp(best.Effective); price != 0 {
		return (price < 0) == (p.Order.Side == venue.Buy)
	}
	a, b := p.Order.Key, best.Order.Key
	return a.Venue < b.Venue || a.Venue == b.Venue && a.Account < b.Account
}

// reducible is the most one saved order may still take off the position: the
// net size, less what other unconfirmed orders can already take off it.
func reducible(d risk.Decision) amount.Decimal {
	other := d.Pending.Sell
	if d.Net.Sign() < 0 {
		other = d.Pending.Buy
	}
	left, _ := d.Net.Abs().Sub(other)
	return left
}

func eligible(i Intent, d risk.Decision, minimum amount.Decimal) bool {
	return i.Valid() && i.Key == d.Key && d.Revision > 0 && d.ConfigRevision > 0 && minimum.Sign() > 0 &&
		d.Reason == "ELIGIBLE" && (d.Mode == risk.Normal || d.Mode == risk.Forced || d.Mode == risk.Stop || d.Mode == risk.Expired) &&
		d.Sendable.Sign() != 0 && d.LimitPrice.Sign() > 0 && !d.At.IsZero()
}

// Pick ranks fully covered executable quantities, then exact fee-adjusted
// totals, then stable venue/account names. Never combine two venues' depth.
func Pick(i Intent, d risk.Decision, minimum amount.Decimal, offers []Offer) (Plan, error) {
	if !eligible(i, d, minimum) {
		return Plan{}, venue.ErrUnavailable
	}
	var best Plan
	for _, x := range offers {
		if p, ok := x.quote(i, d, minimum, nil); ok && better(p, best) {
			best = p
		}
	}
	if best.Order.Quantity.Sign() == 0 {
		return Plan{}, venue.ErrUnavailable
	}
	return best, nil
}

// Recheck only considers the exact persisted order, after removing this
// plan's own pending quantity and restoring its own holds in the input. A dollar
// limit moves the band with the price, so the quantity due can shrink by a hair
// between the two steps. The order stands while a reduction on the same side is
// still due and it cannot carry the position past zero. It answers one risk mode
// only: a stop sells everything, and what it asked for ends when it is lifted.
func Recheck(p Plan, d risk.Decision, minimum amount.Decimal, x Offer) bool {
	if !eligible(p.Intent, d, minimum) {
		return false
	}
	_, ok := x.quote(p.Intent, d, minimum, &p)
	return ok
}

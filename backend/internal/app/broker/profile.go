// Package broker models one deliberately narrow, local FX execution profile.
// A real account's dictionary, credit units and certification remain C2 inputs.
package broker

import (
	"regexp"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var token = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,47}$")

// The fixture has one pair per dedicated execution account and FIX session.
// The BROKER position and collateral subaccounts never share a bank balance.
type Account struct {
	fx.Binding
	Entity, Alias, Trading, Position, Collateral, Expense string
}

func (a Account) Valid() bool {
	seen := map[string]bool{}
	for _, k := range []string{a.Trading, a.Position, a.Collateral, a.Expense} {
		if !token.MatchString(k) || seen[k] {
			return false
		}
		seen[k] = true
	}
	return a.Binding.Valid() && token.MatchString(a.Entity) && token.MatchString(a.Alias)
}

type Session struct {
	Account
	Generation int64
}

func (s Session) Valid() bool { return s.Generation > 0 && s.Account.Valid() }

func cash(asset string, x amount.Decimal) bool {
	n, _ := amount.FiatScale(asset)
	_, e := amount.ParseSigned(x.String(), n)
	return e == nil
}
func instant(t time.Time) bool {
	return t.UnixMicro() > 0 && t.Year() <= 9999 && t.Nanosecond()%1000 == 0
}

// A normalized, separately obtained broker statement. Credit is remaining
// base currency capacity. Deposit, Used and cash fees are quote currency.
// At is the authoritative cutoff, never the later local response time.
type Statement struct {
	Account
	Proof                              string
	At, Until                          time.Time
	Base, Quote, Deposit, Used, Credit amount.Decimal
}

func (x Statement) Valid() bool {
	base, quote, _ := strings.Cut(x.Pair, "/")
	return x.Account.Valid() && token.MatchString(x.Proof) && instant(x.At) && instant(x.Until) && x.At.Before(x.Until) &&
		cash(base, x.Base) && cash(quote, x.Quote) && cash(quote, x.Deposit) && cash(quote, x.Used) && cash(base, x.Credit) &&
		x.Credit.Sign() >= 0 && x.Used.Sign() >= 0 && x.Used.Cmp(x.Deposit) <= 0
}

// The sample uses a fixed margin and commission ceiling per base unit.
// This avoids mistaking a minimum sell price for a maximum settlement cost.
type Request struct {
	Intent                    hedge.Intent
	Risk                      risk.Input
	Marks                     map[string]amount.Decimal
	MarketSession, Revision   int64
	Rules                     spot.Rules
	MarginPerBase, FeePerBase amount.Decimal
	Interval                  time.Duration
}

func (r Request) Valid(s Session) bool {
	_, e1 := amount.ParsePositive(r.MarginPerBase.String(), amount.MaxScale)
	_, e2 := amount.Parse(r.FeePerBase.String(), amount.MaxScale)
	return s.Valid() && r.Intent.Valid() && r.Intent.Entity == s.Entity && r.Intent.Instrument == s.Pair &&
		r.MarketSession > 0 && r.Revision > 0 && r.Rules.Pair == s.Pair && e1 == nil && e2 == nil && r.Interval >= time.Microsecond && r.Interval%time.Microsecond == 0
}

type Plan struct {
	Order       venue.Order
	Margin, Fee amount.Decimal
}

// Select only an executable, fee-inclusive protected price. Insufficient
// visible size or a precision mismatch excludes this route, without rounding.
func (r Request) Select(a Account, d risk.Decision, b market.Snapshot) (Plan, bool) {
	if !a.Valid() || d.Key != r.Intent.Key || !r.Intent.Valid() || d.Entity != a.Entity || d.Instrument != a.Pair ||
		d.Sendable.Sign() == 0 || b.Source != a.Source || b.Session != r.MarketSession || !b.Complete(20) || d.At.Before(b.At) || !d.At.Before(b.ValidUntil) {
		return Plan{}, false
	}
	p := Plan{Order: venue.Order{Key: venue.Key{Venue: a.Venue, Account: a.Alias, Pair: a.Pair, ClientID: r.Intent.ClientID()}, Side: venue.Sell, Quantity: d.Sendable.Abs()}}
	levels := b.Bids
	if d.Sendable.Sign() > 0 {
		p.Order.Side, levels = venue.Buy, b.Asks
	}
	left := p.Order.Quantity
	for _, l := range levels {
		target, _ := l.Price.Sub(r.FeePerBase)
		if p.Order.Side == venue.Buy {
			target, _ = l.Price.Add(r.FeePerBase)
		}
		if p.Order.Side == venue.Buy && target.Cmp(d.LimitPrice) > 0 || p.Order.Side == venue.Sell && target.Cmp(d.LimitPrice) < 0 {
			return Plan{}, false
		}
		left, _ = left.Sub(l.Quantity)
		if left.Sign() <= 0 {
			p.Order.Limit = l.Price
			break
		}
	}
	base, quote, _ := strings.Cut(a.Pair, "/")
	p.Margin, _ = p.Order.Quantity.Mul(r.MarginPerBase)
	p.Fee, _ = p.Order.Quantity.Mul(r.FeePerBase)
	value, _ := p.Order.Quantity.Mul(p.Order.Limit)
	return p, r.Rules.Accepts(p.Order) && cash(base, p.Order.Quantity) && cash(quote, value) && p.Margin.Sign() > 0 && p.Fee.Sign() >= 0 && cash(quote, p.Margin) && cash(quote, p.Fee)
}

// Covered excludes frozen collateral and pending credit. It fails closed
// when an observation is missing or the latest checkpoint failed to match.
func (p Plan) Covered(credit, free string) bool {
	qty, e1 := amount.Parse(credit, amount.MaxScale)
	available, e2 := amount.Parse(free, amount.MaxScale)
	required, _ := p.Margin.Add(p.Fee)
	return e1 == nil && e2 == nil && p.Order.Quantity.Sign() > 0 && qty.Cmp(p.Order.Quantity) >= 0 && available.Cmp(required) >= 0
}

package risk

import (
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

type Pending struct{ Buy, Sell amount.Decimal } // unsigned, all unconfirmed portions exactly once

type Mode string

const (
	Hold      Mode = "HOLD"
	Normal    Mode = "NORMAL"
	Expired   Mode = "EXPIRED"
	Forced    Mode = "FORCED"
	Stop      Mode = "STOP"
	Reconcile Mode = "RECONCILE"
	Halted    Mode = "HALTED"
)

type Limit struct {
	Band, MaxQuantity, MaxUSD amount.Decimal
}
type Config struct {
	Revision                         int64
	Long, Short                      Limit
	BandsSet                         bool
	Minimum, MaxGrossUSD, MaxLossUSD amount.Decimal
	NormalTolerance, ForcedTolerance amount.Decimal // fractions, e.g. 0.01 for 1%
	MaxExcess                        time.Duration
}
type Input struct {
	Position Position
	Pending  Pending
	Config   Config
	At       time.Time
	// Bid/Ask include fees and executable depth. USDPerBase is the observed
	// notional mark, USDPerQuote converts floating P&L. OtherUSD excludes Key.
	USDPerBase                      Mark
	Bid, Ask, USDPerQuote, OtherUSD amount.Decimal
	Threshold, Quantity             amount.Decimal // per-instruction guard from T11
	VenueAvailable, Halted          bool
}
type Decision struct {
	Key
	Revision, ConfigRevision, ControlID int64
	Net, Target, Sendable, LimitPrice   amount.Decimal // signed hedge target and signed new quantity
	Pending                             Pending
	At, DueAt, ExcessSince              time.Time
	Mode                                Mode
	Reason                              string
	BlockBuy, BlockSell                 bool // desk base directions; reverse for customer sides
	StopLatched, Alarm, BandFallback    bool
	BandTightened                       bool // a dollar limit is worth less than its approved band
	RouteBlocked                        bool
}

var one, _ = amount.Parse("1", 0)

func (l Limit) valid() bool {
	return bounded(l.MaxQuantity, l.MaxUSD, l.Band) && l.MaxQuantity.Sign() > 0 && l.MaxUSD.Sign() > 0 && l.MaxQuantity.Cmp(l.Band) >= 0
}

// fit takes the band down to what the dollar limit is worth at this price. A
// quantity approved at an older price must not leave a position without the
// hedge that reduces it.
func (l Limit) fit(rate amount.Decimal) (Limit, bool) {
	usd, _ := l.Band.Mul(rate)
	if usd.Cmp(l.MaxUSD) <= 0 {
		return l, false
	}
	l.Band, _ = l.MaxUSD.Div(rate, amount.MaxScale, amount.Floor)
	return l, true
}

// Fit prices both bands, each at its own side. It reports whether the market
// has taken one of them below its approval.
func (c Config) Fit(m Mark) (Config, bool) {
	var long, short bool
	c.Long, long = c.Long.fit(m.Long)
	c.Short, short = c.Short.fit(m.Short)
	return c, long || short
}

// validate checks only what the limits say about themselves. No price can
// make an approved policy invalid.
func (c Config) validate() (Config, bool, error) {
	fallback := !c.BandsSet || c.Long.Band.Sign() < 0 || c.Short.Band.Sign() < 0 || !bounded(c.Long.Band, c.Short.Band)
	if fallback {
		c.Long.Band, c.Short.Band = amount.Decimal{}, amount.Decimal{}
	}
	if c.Revision <= 0 || !bounded(c.Minimum, c.MaxGrossUSD, c.MaxLossUSD, c.NormalTolerance, c.ForcedTolerance) ||
		!c.Long.valid() || !c.Short.valid() || c.Minimum.Sign() <= 0 || c.MaxLossUSD.Sign() <= 0 || c.MaxGrossUSD.Sign() <= 0 ||
		c.MaxExcess <= 0 || c.MaxExcess%time.Microsecond != 0 || c.NormalTolerance.Sign() < 0 || c.NormalTolerance.Cmp(c.ForcedTolerance) >= 0 || c.ForcedTolerance.Cmp(one) >= 0 {
		return Config{}, false, ErrPolicy
	}
	return c, fallback, nil
}

// USDGate applies RISK-07 only to fiat paths. The caller supplies the signed
// change in USD exposure; a quote that crosses zero may add risk on the far side.
func USDGate(net, delta, long, short amount.Decimal) (blocked, alarm bool, err error) {
	if long.Sign() <= 0 || short.Sign() <= 0 || !bounded(net, delta, long, short) {
		return true, true, ErrPolicy
	}
	high, low := net.Cmp(long) >= 0, net.Cmp(short.Neg()) <= 0
	return high && delta.Sign() > 0 || low && delta.Sign() < 0 || (high || low) && delta.Abs().Cmp(net.Abs()) > 0, high || low, nil
}

// Allows checks the actual signed desk movement. A halt on both sides rejects
// all new acceptance. Single-side restrictions retain true reducing flow.
func (d Decision) Allows(change amount.Decimal) bool {
	if (d.BlockBuy || d.BlockSell) && change.Abs().Cmp(d.Net.Abs()) > 0 {
		return false
	}
	return change.Sign() > 0 && !d.BlockBuy || change.Sign() < 0 && !d.BlockSell
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func (d *Decision) blockIncrease() {
	d.BlockBuy = d.BlockBuy || d.Net.Sign() >= 0
	d.BlockSell = d.BlockSell || d.Net.Sign() <= 0
}

func (d *Decision) target(p Position, c Config, band amount.Decimal) {
	n := p.Net.Abs()
	excess, _ := n.Sub(n.Min(band))
	var expired amount.Decimal
	if p.summary != nil {
		d.DueAt, expired = p.summary.due(d.At, band)
	}
	for _, lot := range p.Lots {
		// Without a band, every unit is already targeted. No artificial second
		// escalation timer for instruments that never requested a holding period.
		if band.Sign() == 0 && lot.DueAt.Equal(lot.OpenedAt) {
			continue
		}
		d.DueAt = earlier(d.DueAt, lot.DueAt)
		if !d.At.Before(lot.DueAt) {
			expired, _ = expired.Add(lot.Quantity)
		}
	}
	d.Target = excess.Max(expired).Min(n)
	if d.Target.Sign() != 0 {
		d.Mode = Normal
	}
	if expired.Sign() != 0 {
		d.Mode = Expired
	}
	if excess.Cmp(c.Minimum) >= 0 {
		d.ExcessSince = p.ExcessSince
		if d.ExcessSince.IsZero() {
			d.ExcessSince = d.At
		}
		deadline := d.ExcessSince.Add(c.MaxExcess)
		d.DueAt = earlier(d.DueAt, deadline)
		if !d.At.Before(deadline) {
			d.Mode = Forced
		}
	}
	if d.StopLatched {
		d.Mode = Stop
		d.Target = n
		d.Alarm = true
		d.BlockBuy, d.BlockSell = true, true
	}
	if p.Net.Sign() > 0 {
		d.Target = d.Target.Neg()
	}
}

func (d *Decision) guard(in Input, l Limit) {
	n := d.Net.Abs()
	usd, _ := n.Mul(in.USDPerBase.For(d.Net))
	remaining, _ := in.Config.MaxGrossUSD.Sub(usd)
	if n.Cmp(l.MaxQuantity) >= 0 || usd.Cmp(l.MaxUSD) >= 0 || in.OtherUSD.Cmp(remaining) >= 0 {
		d.blockIncrease()
		d.Alarm = true
	}
	if in.Quantity.Sign() > 0 && (in.Threshold.Sign() <= 0 || in.Quantity.Cmp(in.Threshold) > 0 && !in.VenueAvailable) {
		d.BlockBuy, d.BlockSell = true, true
	}
}

func (d *Decision) route(in Input, priced bool) {
	same, opposite := d.Pending.Sell, d.Pending.Buy
	if d.Net.Sign() < 0 {
		same, opposite = opposite, same
	}
	if in.Halted {
		d.Mode = Halted
		d.Reason = "HALTED"
		d.Alarm = true
		d.BlockBuy, d.BlockSell = true, true
		return
	}
	if opposite.Sign() != 0 || same.Cmp(d.Net.Abs()) > 0 {
		d.Mode = Reconcile
		d.Reason = "PENDING_CONFLICT"
		d.Alarm = true
		d.BlockBuy, d.BlockSell = true, true
		return
	}
	remaining, _ := d.Target.Abs().Sub(same)
	if remaining.Sign() <= 0 {
		d.Reason = "IN_BAND"
		if same.Sign() != 0 {
			d.Reason = "PENDING"
		}
		if d.Net.Sign() == 0 {
			d.Reason = "FLAT"
		}
		return
	}
	tol := in.Config.NormalTolerance
	force := d.Mode == Forced || d.Mode == Stop
	if force {
		tol = in.Config.ForcedTolerance
	}
	factor, _ := one.Sub(tol)
	if d.Target.Sign() > 0 {
		factor, _ = one.Add(tol)
	}
	d.LimitPrice, _ = in.Position.Average.Mul(factor)
	switch {
	case remaining.Cmp(in.Config.Minimum) < 0:
		d.Reason = "BELOW_MINIMUM"
	case !priced || !in.VenueAvailable:
		d.Reason = "NO_MARKET"
	case d.Target.Sign() > 0 && in.Ask.Cmp(d.LimitPrice) > 0 || d.Target.Sign() < 0 && in.Bid.Cmp(d.LimitPrice) < 0:
		d.Reason = "PRICE_PROTECTION"
	default:
		d.Reason = "ELIGIBLE"
		d.Sendable = remaining
		if d.Target.Sign() < 0 {
			d.Sendable = remaining.Neg()
		}
		return
	}
	if force || d.Mode == Expired {
		d.Alarm = true
		d.blockIncrease()
	}
}

// Decide is a deterministic projection. New reservations require locking and
// re-evaluating this snapshot, including all unconfirmed orders, in one transaction.
func Decide(in Input) (Decision, error) {
	return Resolve(in, nil)
}

// Resolve runs the final executable-route check before recording a decision.
// A pricing-only call must never clear a failed emergency execution just
// because the public book has a qualifying price.
func Resolve(in Input, executable func(Decision) bool) (Decision, error) {
	p := in.Position
	if !p.Valid() || !instant(in.At) || in.At.Before(p.ExcessSince) || !bounded(in.Bid, in.Ask, in.USDPerQuote, in.Quantity, in.Threshold, in.Pending.Buy, in.Pending.Sell) ||
		in.USDPerQuote.Sign() <= 0 || in.OtherUSD.Sign() < 0 || in.Quantity.Sign() < 0 || in.Pending.Buy.Sign() < 0 || in.Pending.Sell.Sign() < 0 {
		return Decision{}, ErrInvalid
	}
	if p.summary != nil && in.At.Before(p.summary.LastOpened) {
		return Decision{}, ErrInvalid
	}
	for _, lot := range p.Lots {
		if in.At.Before(lot.OpenedAt) {
			return Decision{}, ErrInvalid
		}
	}
	c, fallback, err := in.Config.validate()
	if err != nil || !in.USDPerBase.Valid() || c.Revision < p.ConfigRevision {
		return Decision{}, ErrPolicy
	}
	c, tightened := c.Fit(in.USDPerBase)
	d := Decision{Key: p.Key, Revision: p.Revision, ConfigRevision: c.Revision, At: in.At, Net: p.Net, Pending: in.Pending, Mode: Hold, StopLatched: p.Stopped, BandFallback: fallback, BandTightened: tightened, Alarm: fallback || tightened}
	l := c.Long
	if p.Net.Sign() < 0 {
		l = c.Short
	}
	d.guard(in, l)
	pnl, markErr := p.markValidated(in.Bid, in.Ask)
	if markErr == nil {
		value, _ := pnl.Mul(in.USDPerQuote)
		d.StopLatched = d.StopLatched || value.Cmp(c.MaxLossUSD.Neg()) <= 0
	} else if in.VenueAvailable {
		d.BlockBuy, d.BlockSell, d.Alarm = true, true, true
	}
	d.target(p, c, l.Band)
	d.route(in, markErr == nil)
	// A genuine reduction can remove the entire expired/excess quantity.
	// Pending, stale or halted paths alone do not prove resolution.
	d.RouteBlocked = p.RouteBlocked && d.Net.Sign() != 0 && d.Reason != "IN_BAND"
	if d.Sendable.Sign() != 0 && executable != nil {
		failed := !executable(d)
		d.RouteBlocked = failed && (d.Mode == Forced || d.Mode == Stop || d.Mode == Expired || d.RouteBlocked)
		if failed {
			d.Sendable, d.Reason = amount.Decimal{}, "NO_EXECUTABLE_ROUTE"
		}
	}
	if d.RouteBlocked {
		d.Alarm = true
		d.blockIncrease()
		if d.Sendable.Sign() != 0 {
			d.Sendable, d.Reason = amount.Decimal{}, "NO_EXECUTABLE_ROUTE"
		}
	}
	return d, nil
}

// Approved rejects even the protective zero-band fallback when importing
// operator settings. A fallback is never evidence of signed permissions.
// A signature carries no price. Fit meets the USD limits with the current one.
func (c Config) Approved() bool {
	_, fallback, err := c.validate()
	return err == nil && !fallback
}

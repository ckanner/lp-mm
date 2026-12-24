package orders

import (
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// SettlementSupported checks local payment capabilities for a new quote or
// acceptance, including the bridge asset. It must not constrain old receipts
// or apply the cash input scale to an instrument's exact trade quantities.
// Account, product, source and payee approvals remain separate checks.
func SettlementSupported(pair, stable string) bool {
	base, quote, _ := strings.Cut(pair, "/")
	_, fiatErr := amount.FiatScale(quote)
	return amount.CashScale(base) >= 0 && address.HasProfile(base) &&
		amount.CashScale(stable) >= 0 && address.HasProfile(stable) &&
		(quote == stable || fiatErr == nil)
}

func (c Control) Valid(k risk.Key, now time.Time) bool {
	return !c.At.IsZero() && !now.Before(c.At) && now.Before(c.Until) && !c.Halted && c.Config.Revision > 0 &&
		c.Window.ValidFor(k) && c.USDPerBase.Valid() && c.USDPerQuote.Sign() > 0
}

var unit, _ = amount.Parse("1", 0)

// BookMark values one unit of the base in US dollars from a book and the
// USDT/USD range observed next to it. The bid is rounded down and the ask up.
// Neither a missing range nor another quote currency is ever taken as one.
func BookMark(b market.Snapshot) (risk.Mark, bool) {
	base, quote, _ := strings.Cut(b.Pair, "/")
	low, high := unit, unit
	m := risk.Mark{Source: b.Origin, Version: b.Version, At: b.At}
	switch {
	case base == "USD":
		return risk.Mark{Long: unit, Short: unit, Source: m.Source, Version: m.Version, At: m.At}, true
	case quote == "USDT" && b.Peg.Valid():
		low, high = b.Peg.Bid, b.Peg.Ask
		m.Source += "+" + b.Peg.Sources
		if b.Peg.At.Before(m.At) {
			m.At = b.Peg.At
		}
	case quote != "USD":
		return risk.Mark{}, false
	}
	if len(b.Bids) == 0 || len(b.Asks) == 0 {
		return risk.Mark{}, false
	}
	bid, _ := b.Bids[0].Price.Mul(low)
	ask, _ := b.Asks[0].Price.Mul(high)
	m.Long, _ = bid.Round(amount.MaxScale, amount.Floor)
	m.Short, _ = ask.Round(amount.MaxScale, amount.Ceiling)
	return m, m.Valid()
}

// DollarBook is the observed USDT/USD range beside a book, as a market of its
// own: the lowest bid, the highest ask, and the sources and clock of both.
func DollarBook(b market.Snapshot) market.Snapshot {
	return market.Snapshot{Origin: b.Peg.Sources, Source: market.Source{Venue: b.Venue, Pair: market.StableDollar}, Version: b.Peg.Version, At: b.Peg.At, ValidUntil: b.Peg.Until,
		Bids: []market.Level{{Price: b.Peg.Bid}}, Asks: []market.Level{{Price: b.Peg.Ask}}}
}

// CounterRate is what one unit of the counter currency costs in US dollars, as
// observed for this very decision, with its source, version and lifetime. Only
// the dollar itself needs no market. Every other currency without a current
// rate leaves a valuation that no check accepts.
func CounterRate(p catalog.Plan, stable catalog.Observation, controls map[string]Control) capacity.Valuation {
	_, counter, _ := strings.Cut(p.Pair, "/")
	if p.FX != "" {
		c := controls[p.FX]
		rate := c.USDPerBase.Short // EUR/USD
		if p.FXOp == catalog.Multiply {
			rate = c.USDPerQuote // USD/JPY
		}
		return capacity.Valuation{From: counter, Into: "USD", Rate: rate.String(), Source: c.USDPerBase.Source, Revision: c.USDPerBase.Version, FromUS: c.At.UnixMicro(), UntilUS: c.Until.UnixMicro()}
	}
	v := capacity.Valuation{From: counter, Into: "USD", Rate: stable.High.String(), Source: stable.Origin, Revision: stable.Version, FromUS: stable.At.UnixMicro(), UntilUS: stable.Until.UnixMicro()}
	if counter == "USD" {
		v.Rate, v.Source, v.Revision = unit.String(), counter, 1
	}
	return v
}

// SpendsQuote identifies the desk's execution side. For EUR/USD a customer
// buying BTC pays EUR; hedging that foreign leg sells EUR at broker bids.
func SpendsQuote(p catalog.Plan, side, pair string) bool {
	return (side == pricing.Buy) != (pair == p.FX && p.FXOp == catalog.Divide)
}
func LimitBook(b market.Snapshot, spend amount.Decimal, quote bool) (market.Snapshot, bool) {
	if _, err := amount.ParsePositive(spend.String(), amount.MaxScale); err != nil {
		return market.Snapshot{}, false
	}
	levels := b.Bids
	if quote {
		levels = b.Asks
	}
	var capped []market.Level
	for _, l := range levels {
		cost := l.Quantity
		if quote {
			cost, _ = l.Price.Mul(l.Quantity)
		}
		if spend.Cmp(cost) < 0 {
			l.Quantity = spend
			if quote {
				l.Quantity, _ = spend.Div(l.Price, amount.MaxScale, amount.Floor)
			}
			if l.Quantity.Sign() > 0 {
				capped = append(capped, l)
			}
			break
		}
		capped = append(capped, l)
		spend, _ = spend.Sub(cost)
	}
	if quote {
		b.Asks = capped
	} else {
		b.Bids = capped
	}
	return b, len(capped) > 0
}

type Gate struct {
	Plan     catalog.Plan
	Policy   Policy
	Limits   capacity.Limits
	Capacity capacity.State
	At       time.Time
	Books    []market.Snapshot
	Controls map[string]risk.Input
	NetUSD   amount.Decimal
	// Valuation is the counter currency's observed dollar price at At.
	Valuation capacity.Valuation
}

// Cover the promised quantity against fresh available depth. The original
// customer price and the original leg rates are never replaced.
func (g Gate) covered(l legs.Leg) bool {
	for _, b := range g.Books {
		if b.Source != l.Source.Source || b.Origin != l.Source.Origin || !g.At.Before(b.ValidUntil) {
			continue
		}
		levels := b.Bids
		if l.Quantity.Sign() < 0 {
			levels = b.Asks
		}
		quote := l.Instrument == g.Plan.FX && g.Plan.FXOp == catalog.Multiply
		need := l.Quantity.Abs()
		if quote {
			need = l.Value.Abs()
		}
		for _, x := range levels {
			size := x.Quantity
			if quote {
				size, _ = x.Price.Mul(x.Quantity)
			}
			if size.Cmp(need) >= 0 {
				return true
			}
			need, _ = need.Sub(size)
		}
	}
	return false
}

func (g Gate) Check(a legs.Allocation) error {
	if a.Anchor.Asset != "" {
		long, e1 := amount.ParsePositive(g.Policy.LongUSD, 18)
		short, e2 := amount.ParsePositive(g.Policy.ShortUSD, 18)
		blocked, _, e3 := risk.USDGate(g.NetUSD, a.Anchor.USD, long, short)
		next, _ := g.NetUSD.Add(a.Anchor.USD)
		if e1 != nil || e2 != nil || e3 != nil || blocked ||
			next.Cmp(long) > 0 && next.Cmp(g.NetUSD) > 0 ||
			next.Cmp(short.Neg()) < 0 && next.Cmp(g.NetUSD) < 0 {
			return ErrLimit
		}
	}
	// Each input contains the entire pre-trade portfolio except its own
	// instrument. Combine every leg's change once against the tightest limit.
	var change, headroom amount.Decimal
	for i, l := range a.Legs {
		in, ok := g.Controls[l.Instrument]
		if !ok || !g.covered(l) {
			return ErrUnavailable
		}
		in.At = g.At
		d, err := risk.Decide(in)
		if err != nil || !d.Allows(l.Quantity) {
			return ErrLimit
		}
		next, _ := d.Net.Add(l.Quantity)
		limit := in.Config.Long
		if next.Sign() < 0 {
			limit = in.Config.Short
		}
		before, _ := d.Net.Abs().Mul(in.USDPerBase.For(d.Net))
		after, _ := next.Abs().Mul(in.USDPerBase.For(next))
		if (next.Cmp(d.Net) > 0 && next.Sign() > 0 || next.Cmp(d.Net) < 0 && next.Sign() < 0) &&
			(next.Abs().Cmp(limit.MaxQuantity) > 0 || after.Cmp(limit.MaxUSD) > 0) {
			return ErrLimit
		}
		delta, _ := after.Sub(before)
		change, _ = change.Add(delta)
		gross, _ := before.Add(in.OtherUSD)
		left, _ := in.Config.MaxGrossUSD.Sub(gross)
		if i == 0 || left.Cmp(headroom) < 0 {
			headroom = left
		}
	}
	if change.Sign() > 0 && change.Cmp(headroom) > 0 {
		return ErrLimit
	}
	return nil
}
func (g Gate) Demand(a legs.Allocation) capacity.Demand {
	return capacity.Demand{Pair: a.Plan.Pair, Side: a.Side, Quantity: a.Quantity, Cash: a.Amount, Valuation: g.Valuation, VenueAvailable: len(a.Legs) > 0}
}
func (g Gate) Enabled(a legs.Allocation) error {
	if err := g.Check(a); err != nil {
		return err
	}
	d, err := g.Limits.Check(g.Demand(a), g.At)
	if err != nil || g.Capacity.Claim(d.Notional) != nil {
		return ErrLimit
	}
	return nil
}

func (g Gate) Build(r pricing.Rules, req Request) (pricing.Ladder, error) {
	q, err := req.Pricing(g.Plan)
	if err != nil {
		return pricing.Ladder{}, err
	}
	r, q, err = Cap(r, g.Plan, q, g.Valuation, g.Limits, g.Capacity)
	if err != nil {
		return pricing.Ladder{}, err
	}
	ladder, err := pricing.Build(g.Plan, r, g.Books, g.At, q)
	if err != nil {
		return pricing.Ladder{}, ErrUnavailable
	}
	var allowed []pricing.Level
	for _, level := range ladder.Levels {
		a, e := legs.Split(g.Plan, q.Side, level, level.Quantity)
		if e == nil {
			e = g.Enabled(a)
		}
		if e != nil {
			if level.Quantity == ladder.ExactQuantity {
				return pricing.Ladder{}, e
			}
			continue
		}
		allowed = append(allowed, level)
	}
	if len(allowed) == 0 {
		return pricing.Ladder{}, ErrLimit
	}
	ladder.Levels = allowed
	return ladder, nil
}

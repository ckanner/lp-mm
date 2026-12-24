package orders

import (
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

var bpsUnit, _ = amount.Parse("10000", 0)

func bps(raw string) (*amount.Decimal, error) {
	if raw == "" {
		return nil, nil
	}
	v, e := amount.Parse(raw, amount.MaxScale)
	if e != nil || v.Cmp(bpsUnit) >= 0 {
		return nil, ErrInvalid
	}
	return &v, nil
}
func (p Policy) Rules(k catalog.Key, revision int64) (pricing.Rules, error) {
	pairBPS, e1 := bps(p.PairBPS)
	global, e2 := bps(p.GlobalBPS)
	_, e3 := bps(p.ManualBPS)
	if e1 != nil || e2 != nil || e3 != nil || !k.Valid() || revision <= 0 || len(p.Tiers) < 1 || len(p.Tiers) > 5 || p.TTL < time.Millisecond || p.TTL%time.Millisecond != 0 ||
		p.SettleWithin <= 0 || p.SettleWithin%time.Microsecond != 0 || p.ClientAccount == p.TradingAccount || !catalog.ValidSubject(p.ClientAccount) || !catalog.ValidSubject(p.TradingAccount) ||
		pairBPS == nil && global == nil && len(p.CustomerBPS) == 0 {
		return pricing.Rules{}, ErrInvalid
	}
	seen := map[market.Source]bool{}
	for _, v := range p.Routes {
		source := market.Source{Venue: v.Venue, Pair: v.Pair}
		if !source.Valid() || seen[source] || !catalog.ValidSubject(v.Account) || !catalog.ValidSubject(v.Inventory) {
			return pricing.Rules{}, ErrInvalid
		}
		seen[source] = true
	}
	r := pricing.Rules{Key: k, Revision: revision, PairBPS: pairBPS, GlobalBPS: global, CustomerBPS: map[string]amount.Decimal{}}
	for venue, raw := range p.CustomerBPS {
		x, err := bps(raw)
		if err != nil || x == nil || !catalog.ValidSubject(venue) {
			return pricing.Rules{}, ErrInvalid
		}
		r.CustomerBPS[venue] = *x
	}
	var prev pricing.Tier
	for _, v := range p.Tiers {
		q, err := amount.ParsePositive(v.Through, amount.MaxScale)
		extra, err2 := amount.Parse(v.ExtraBPS, amount.MaxScale)
		if err != nil || err2 != nil || q.Cmp(prev.Through) <= 0 || extra.Cmp(prev.ExtraBPS) < 0 || extra.Cmp(bpsUnit) >= 0 {
			return pricing.Rules{}, ErrInvalid
		}
		prev = pricing.Tier{Through: q, ExtraBPS: extra}
		r.Tiers = append(r.Tiers, prev)
	}

	// Reject a schedule that would make a participating venue fail the
	// pricing engine. A client override has priority over both defaults.
	for _, route := range p.Routes {
		if route.Disabled {
			continue
		}
		basis := r.PairBPS
		if x, ok := r.CustomerBPS[route.Venue]; ok {
			basis = &x
		}
		if basis == nil {
			basis = r.GlobalBPS
		}
		if basis != nil && !pricing.SpreadFits(*basis, prev.ExtraBPS) {
			return pricing.Rules{}, ErrInvalid
		}
	}
	return r, nil
}

// WithinSingle values the deepest operations tier at the dollar price observed
// for the base plus the approved buffer. Without a price nothing is within the
// limit. All tiers must increase. The limit itself has to be in dollars too,
// and the conversion that a trade would use has to be current.
func (p Policy) WithinSingle(pair string, price amount.Decimal, buffer, single, currency string, at time.Time) bool {
	if len(p.Tiers) == 0 || len(p.Tiers) > 4 || p.Valuation.Into != currency || currency != "USD" || price.Sign() <= 0 || !p.Valuation.Live(at) {
		return false
	}
	_, quote, _ := strings.Cut(pair, "/")
	cap, e := amount.ParsePositive(single, amount.MaxScale)
	extra, err := amount.Parse(buffer, amount.MaxScale)
	if e != nil || err != nil || p.Valuation.From != quote {
		return false
	}
	var last amount.Decimal
	for _, t := range p.Tiers {
		qty, e := amount.ParsePositive(t.Through, amount.MaxScale)
		if e != nil || qty.Cmp(last) <= 0 {
			return false
		}
		last = qty
	}
	factor, _ := bpsUnit.Add(extra)
	notional, _ := price.Mul(last)
	raised, _ := notional.Mul(factor)
	allowed, _ := cap.Mul(bpsUnit)
	return raised.Cmp(allowed) <= 0
}

func (r Request) Pricing(p catalog.Plan) (pricing.Request, error) {
	if r.Pair != p.Pair || r.Side != pricing.Buy && r.Side != pricing.Sell || r.Quantity != "" && r.Amount != "" {
		return pricing.Request{}, ErrInvalid
	}
	q := pricing.Request{Side: r.Side}
	if r.Quantity != "" {
		x, e := amount.ParsePositive(r.Quantity, p.QuantityScale)
		if e != nil {
			return pricing.Request{}, ErrInvalid
		}
		q.Quantity = &x
	}
	if r.Amount != "" {
		x, e := amount.ParsePositive(r.Amount, p.AmountScale)
		if e != nil {
			return pricing.Request{}, ErrInvalid
		}
		q.Amount = &x
	}
	return q, nil
}

func directionRoom(p catalog.Plan, side string, l capacity.Limits) amount.Decimal {
	a, _ := amount.ParseSigned(l.Net, 18)
	direction := l.Long
	if side == pricing.Sell {
		a = a.Neg()
		direction = l.Short
	}
	grant, _ := amount.Parse(direction, 18)
	if grant.Sign() <= 0 {
		return amount.Decimal{}
	}
	room, _ := grant.Sub(a)
	room, _ = room.Round(p.QuantityScale, amount.Floor)
	return room
}

// DirectionLimited explains a refused request using the same signed room
// and quantity grid as Cap. An amount budget does not specify a base size.
func (g Gate) DirectionLimited(r pricing.Rules, req Request) bool {
	q, err := req.Pricing(g.Plan)
	if err != nil {
		return false
	}
	room := directionRoom(g.Plan, q.Side, g.Limits)
	if room.Sign() <= 0 {
		return true
	}
	if q.Quantity != nil {
		return q.Quantity.Cmp(room) > 0
	}
	return q.Amount == nil && len(r.Tiers) > 0 && r.Tiers[0].Through.Cmp(room) > 0
}

// The normalized direction cap removes unreachable size before exact budget
// search. The final rounded cash of every returned tier is checked again.
func Cap(r pricing.Rules, p catalog.Plan, q pricing.Request, v capacity.Valuation, l capacity.Limits, s capacity.State) (pricing.Rules, pricing.Request, error) {
	room := directionRoom(p, q.Side, l)
	if len(r.Tiers) == 0 || room.Sign() <= 0 || s.Available.Sign() <= 0 {
		return pricing.Rules{}, pricing.Request{}, ErrLimit
	}
	ceiling := room.Min(r.Tiers[len(r.Tiers)-1].Through)
	r.Caps = pricing.BaseCaps{Single: ceiling, Customer: ceiling, Daily: ceiling, Settlement: ceiling}
	day, _ := amount.Parse(l.Day, 18)
	daily, _ := amount.Parse(l.Daily, 18)
	single, _ := amount.Parse(l.Single, 18)
	left, _ := day.Sub(daily)
	rate, err := amount.ParsePositive(v.Rate, 18)
	if err != nil || left.Sign() <= 0 {
		return pricing.Rules{}, pricing.Request{}, ErrLimit
	}
	cash, _ := s.Available.Min(single).Min(left).Div(rate, p.AmountScale, amount.Floor)
	if q.Amount != nil && q.Amount.Cmp(cash) > 0 {
		q.Amount = &cash
	}
	return r, q, nil
}

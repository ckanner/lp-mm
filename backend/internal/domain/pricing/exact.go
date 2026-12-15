package pricing

import (
	"math/big"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// All ratios are exact. The only quantization steps are the quoted price,
// then the actual customer amount. Never divide at a guessed working scale.
func rat(d amount.Decimal) *big.Rat { x, _ := new(big.Rat).SetString(d.String()); return x }
func power(scale int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
}
func ticks(value *big.Rat, scale int, ceil bool) *big.Int {
	numerator := new(big.Int).Mul(value.Num(), power(scale))
	count, rem := new(big.Int), new(big.Int)
	count.QuoRem(numerator, value.Denom(), rem)
	if ceil && rem.Sign() != 0 {
		count.Add(count, big.NewInt(1))
	}
	return count
}
func decimal(units *big.Int, scale int) (amount.Decimal, error) {
	raw := units.String()
	if scale > 0 {
		raw = strings.Repeat("0", max(0, 1+scale-len(raw))) + raw
		at := len(raw) - scale
		raw = raw[:at] + "." + raw[at:]
	}
	return amount.ParsePositive(raw, scale)
}

// consume converts an exact base or quote amount against actual available
// quantities. The final partial level alone can involve a division.
func consume(levels []market.Level, need *big.Rat, byQuote bool) (*big.Rat, bool) {
	left := new(big.Rat).Set(need)
	total := new(big.Rat)
	for _, row := range levels {
		price, available := rat(row.Price), rat(row.Quantity)
		if byQuote {
			available.Mul(available, price)
		}
		if left.Cmp(available) < 0 {
			available.Set(left)
		}
		left.Sub(left, available)
		if byQuote {
			available.Quo(available, price)
		} else {
			available.Mul(available, price)
		}
		total.Add(total, available)
		if left.Sign() == 0 {
			return total, true
		}
	}
	return nil, false
}

func ref(b *market.Snapshot, rate *big.Rat) Reference {
	return Reference{Origin: b.Origin, Source: b.Source, Session: b.Session, Version: b.Version, PolicyRevision: b.PolicyRevision,
		At: b.At, ValidUntil: b.ValidUntil, Rate: Ratio(rate.RatString())}
}

func (e *engine) fxLevels(b *market.Snapshot) []market.Level {
	if (e.side == Buy) == (e.plan.FXOp == catalog.Divide) {
		return b.Bids
	}
	return b.Asks
}

// BUY requires asks on the crypto and USD/foreign legs. For foreign/USD the
// desk sells the incoming currency to obtain USD, so BUY consumes FX bids.
func (e *engine) cost(r route, q *big.Rat) (Level, *big.Rat) {
	level := Level{SpreadSource: r.scope, BaseBPS: r.base}
	value := new(big.Rat).Set(q)
	if r.spot != nil {
		side := r.spot.Asks
		if e.side == Sell {
			side = r.spot.Bids
		}
		total, ok := consume(side, q, false)
		if !ok {
			return Level{}, nil
		}
		level.Spot = ref(r.spot, new(big.Rat).Quo(total, q))
		value = total
	}
	if e.plan.AnchorAsset != "" {
		value.Mul(value, rat(e.plan.AnchorRate))
	}
	if r.fx != nil {
		divide := e.plan.FXOp == catalog.Divide
		cash, ok := consume(e.fxLevels(r.fx), value, divide)
		if !ok {
			return Level{}, nil
		}
		rate := new(big.Rat).Quo(cash, value)
		if divide {
			rate.Inv(rate)
		}
		level.FX = ref(r.fx, rate)
		value = cash
	}
	unit := new(big.Rat).Quo(value, q)
	level.UnitCost = Ratio(unit.RatString())
	return level, unit
}

type priced struct {
	level        Level
	rank         string
	price, gross *big.Int
}

func (e *engine) best(q amount.Decimal) priced {
	var extra amount.Decimal
	for _, tier := range e.rules.Tiers {
		if tier.Through.Cmp(q) >= 0 {
			extra = tier.ExtraBPS
			break
		}
	}
	quantity := rat(q)
	var chosen priced
	for _, r := range e.routes {
		level, cost := e.cost(r, quantity)
		if cost == nil {
			continue
		}
		level.Quantity, level.ExtraBPS = q, extra
		spread := new(big.Rat).Add(rat(level.BaseBPS), rat(extra))
		if e.side == Sell {
			spread.Neg(spread)
		}
		factor := spread.Quo(spread, big.NewRat(10000, 1))
		factor.Add(factor, big.NewRat(1, 1))
		price := ticks(cost.Mul(cost, factor), e.plan.PriceScale, e.side == Buy)
		if price.Sign() <= 0 {
			continue
		}
		if chosen.price != nil {
			cmp := price.Cmp(chosen.price)
			if (cmp == 0 && r.rank >= chosen.rank) || (e.side == Buy && cmp > 0) || (e.side == Sell && cmp < 0) {
				continue
			}
		}
		agreed := new(big.Rat).SetFrac(price, power(e.plan.PriceScale))
		gross := ticks(agreed.Mul(agreed, quantity), e.plan.AmountScale, e.side == Buy)
		// The FX exposure uses the final rounded customer amount. It can
		// exceed pre-spread cost, so check that side's depth a second time.
		if r.fx != nil {
			money := new(big.Rat).SetFrac(gross, power(e.plan.AmountScale))
			if _, ok := consume(e.fxLevels(r.fx), money, e.plan.FXOp == catalog.Multiply); !ok {
				continue
			}
		}
		chosen = priced{level: level, rank: r.rank, price: price, gross: gross}
	}
	return chosen
}

func (e *engine) price(q amount.Decimal) (Level, bool) {
	if q.Cmp(e.ceiling) > 0 {
		return Level{}, false
	}
	x := e.best(q)
	if x.price == nil {
		return Level{}, false
	}
	price, e1 := decimal(x.price, e.plan.PriceScale)
	total, e2 := decimal(x.gross, e.plan.AmountScale)
	if e1 != nil || e2 != nil {
		return Level{}, false
	}
	x.level.Price, x.level.Amount = price, total
	return x.level, true
}

// highest returns the greatest quantity tick for a monotone predicate.
func highest(upper *big.Int, ok func(*big.Int) bool) *big.Int {
	lo, hi, one := new(big.Int), new(big.Int).Set(upper), big.NewInt(1)
	for lo.Cmp(hi) < 0 {
		mid := new(big.Int).Add(hi, lo)
		mid.Add(mid, one).Rsh(mid, 1)
		if ok(mid) {
			lo.Set(mid)
		} else {
			hi.Sub(mid, one)
		}
	}
	return lo
}

// affordable searches quantity ticks, not floats. BUY totals are monotonic,
// but SELL payouts need not be near a tick change: the displayed bid falls as
// size grows. For SELL first find the deepest valid tick, then use its bid as
// a lower bound on all smaller-size bids. A rounded payout <= B implies
// q * priceTicks * 10^cashScale < (B+1) * 10^(priceScale+quantityScale).
// Each refinement proves all skipped ticks unaffordable. Exhausting the
// bounded work budget declines the request rather than estimating a price.
func (e *engine) affordable(budget amount.Decimal) (amount.Decimal, bool) {
	p := e.plan
	maximum := ticks(rat(budget), p.AmountScale, false)
	hi := ticks(rat(e.ceiling), p.QuantityScale, false)
	one := big.NewInt(1)
	lo := highest(hi, func(mid *big.Int) bool {
		q, _ := decimal(mid, p.QuantityScale) // fixed-scale ceiling bounds these ticks
		x := e.best(q)
		return x.price != nil && (e.side == Sell || x.gross.Cmp(maximum) <= 0)
	})
	for tries := 0; tries < 128 && lo.Sign() > 0; tries++ {
		q, _ := decimal(lo, p.QuantityScale)
		x := e.best(q)
		if x.gross.Sign() == 0 {
			// A sharply discounted bid can round down to zero. All lesser
			// quantities need at least the price required to pay one unit at lo.
			lo = highest(lo, func(mid *big.Int) bool {
				test, _ := decimal(mid, p.QuantityScale)
				bid := e.best(test)
				payout := new(big.Int).Mul(bid.price, lo)
				return payout.Mul(payout, power(p.AmountScale)).Cmp(power(p.PriceScale+p.QuantityScale)) >= 0
			})
			continue
		}
		if x.gross.Cmp(maximum) <= 0 {
			return q, true
		}
		top := new(big.Int).Add(maximum, one)
		top.Mul(top, power(p.PriceScale+p.QuantityScale)).Sub(top, one)
		lo.Quo(top, new(big.Int).Mul(x.price, power(p.AmountScale)))
	}
	return amount.Decimal{}, false
}

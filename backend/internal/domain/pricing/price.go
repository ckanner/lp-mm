// Package pricing computes a draft price ladder from already authorized inputs.
// It never creates an order, claims a limit, or grants a right to trade.
package pricing

import (
	"errors"
	"math/big"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

var (
	ErrInvalid = errors.New("invalid pricing inputs")
	ErrNoQuote = errors.New("no executable band")
)

const (
	Buy           = "BUY"
	Sell          = "SELL"
	CustomerVenue = "CUSTOMER_VENUE"
	PairDefault   = "PAIR"
	GlobalDefault = "GLOBAL"
)

// BaseCaps are all quantities in the instrument's base asset. The caller
// converts approved single-trade, institutional and daily headroom using
// locked valuation inputs. A missing or zero cap fails closed.
type BaseCaps struct {
	Single, Customer, Daily, Settlement amount.Decimal
}
type Tier struct{ Through, ExtraBPS amount.Decimal }
type Rules struct {
	Key                catalog.Key
	Revision           int64
	CustomerBPS        map[string]amount.Decimal // keyed by spot venue, or FX venue on FX-only paths
	PairBPS, GlobalBPS *amount.Decimal
	Tiers              []Tier
	Caps               BaseCaps
}

type Request struct {
	Side             string
	Quantity, Amount *amount.Decimal
}

// Ratio is a canonical integer or reduced numerator/denominator. This private
// audit value preserves non-terminating costs; wire prices remain decimals.
type Ratio string
type Reference struct {
	market.Source
	Origin                           string `json:",omitempty"`
	Session, Version, PolicyRevision int64
	At, ValidUntil                   time.Time
	Rate                             Ratio
}
type Level struct {
	Quantity, Price, Amount amount.Decimal
	BaseBPS, ExtraBPS       amount.Decimal
	SpreadSource            string
	Spot, FX                Reference
	UnitCost                Ratio
}
type Ladder struct {
	Plan          catalog.Plan
	RuleRevision  int64
	Side          string
	Levels        []Level
	ExactQuantity amount.Decimal // Zero only when the client did not specify a size.
}

type route struct {
	spot, fx    *market.Snapshot
	base        amount.Decimal
	scope, rank string
}
type engine struct {
	plan    catalog.Plan
	rules   Rules
	side    string
	routes  []route
	ceiling amount.Decimal
}

func scalar(d amount.Decimal, scale int, zero bool) bool {
	fixed, _ := d.Fixed(scale)
	_, err := amount.Parse(fixed, scale)
	return err == nil && (zero || d.Sign() > 0)
}

// SpreadFits applies the same upper bound at configuration, inspection
// and quotation. The last tier has the highest validated adjustment.
func SpreadFits(base, adjustment amount.Decimal) bool {
	return scalar(base, 18, true) && scalar(adjustment, 18, true) && new(big.Rat).Add(rat(base), rat(adjustment)).Cmp(big.NewRat(10000, 1)) < 0
}

func (r Rules) basis(venue string) (amount.Decimal, string) {
	if b, ok := r.CustomerBPS[venue]; ok && venue != "" {
		return b, CustomerVenue
	}
	if r.PairBPS != nil {
		return *r.PairBPS, PairDefault
	}
	if r.GlobalBPS != nil {
		return *r.GlobalBPS, GlobalDefault
	}
	return amount.Decimal{}, ""
}

// An already persisted source still has to be fresh when this computation
// starts. An ambiguous duplicate source cannot be resolved by slice order.
func sources(pair string, books []market.Snapshot, now time.Time) ([]*market.Snapshot, error) {
	if pair == "" {
		return []*market.Snapshot{nil}, nil
	}
	seen := make(map[market.Source]bool)
	var selected []*market.Snapshot
	for i := range books {
		b := &books[i]
		if b.Pair != pair || !b.Complete(1000) || b.PolicyRevision <= 0 || b.At.IsZero() || b.At.After(now) || !now.Before(b.ValidUntil) {
			continue
		}
		if seen[b.Source] {
			return nil, ErrInvalid
		}
		seen[b.Source] = true
		selected = append(selected, b)
	}
	return selected, nil
}

func (e *engine) prepare(books []market.Snapshot, now time.Time) error {
	p, r := e.plan, e.rules
	if !p.Valid() || p.Key != r.Key || r.Revision <= 0 || len(r.Tiers) < 1 || len(r.Tiers) > 5 || now.IsZero() || (e.side != Buy && e.side != Sell) {
		return ErrInvalid
	}
	var prev Tier
	for _, row := range r.Tiers {
		if !scalar(row.Through, p.QuantityScale, false) || !scalar(row.ExtraBPS, 18, true) || row.Through.Cmp(prev.Through) <= 0 || row.ExtraBPS.Cmp(prev.ExtraBPS) < 0 {
			return ErrInvalid
		}
		prev = row
	}
	e.ceiling = prev.Through
	for _, limit := range []amount.Decimal{r.Caps.Single, r.Caps.Customer, r.Caps.Daily, r.Caps.Settlement} {
		if !scalar(limit, p.QuantityScale, false) {
			return ErrNoQuote
		}
		e.ceiling = e.ceiling.Min(limit)
	}
	spot, err := sources(p.Spot, books, now)
	if err != nil {
		return err
	}
	fx, err := sources(p.FX, books, now)
	if err != nil {
		return err
	}
	for _, a := range spot {
		for _, b := range fx {
			var name, fxName string
			if b != nil {
				name, fxName = b.Venue, b.Venue
			}
			if a != nil {
				name = a.Venue
			}
			base, scope := r.basis(name)
			if scope == "" {
				continue
			}
			if !SpreadFits(base, prev.ExtraBPS) {
				return ErrInvalid
			}
			e.routes = append(e.routes, route{spot: a, fx: b, base: base, scope: scope, rank: name + "|" + fxName})
		}
	}
	if len(e.routes) == 0 {
		return ErrNoQuote
	}
	return nil
}

// Build applies the explicit local B2 policy: use the actual weighted depth,
// retain the requested quantity, and replace the deepest ordinary tier if
// necessary. The exact tier never extends the approved cumulative maximum.
func Build(p catalog.Plan, r Rules, books []market.Snapshot, now time.Time, q Request) (Ladder, error) {
	e := engine{plan: p, rules: r, side: q.Side}
	if err := e.prepare(books, now); err != nil {
		return Ladder{}, err
	}
	if q.Quantity != nil && q.Amount != nil {
		return Ladder{}, ErrInvalid
	}
	if q.Amount != nil {
		if !scalar(*q.Amount, p.AmountScale, false) {
			return Ladder{}, ErrInvalid
		}
		x, ok := e.affordable(*q.Amount)
		if !ok {
			return Ladder{}, ErrNoQuote
		}
		q.Quantity = &x
	}
	var levels []Level
	var exact amount.Decimal
	for _, row := range r.Tiers {
		if row.Through.Cmp(e.ceiling) > 0 {
			break
		}
		if item, ok := e.price(row.Through); ok {
			levels = append(levels, item)
		}
	}
	if q.Quantity != nil {
		if !scalar(*q.Quantity, p.QuantityScale, false) {
			return Ladder{}, ErrInvalid
		}
		exact = *q.Quantity
		item, ok := e.price(*q.Quantity)
		if !ok {
			return Ladder{}, ErrNoQuote
		}
		idx, exists := slices.BinarySearchFunc(levels, item.Quantity, func(a Level, b amount.Decimal) int { return a.Quantity.Cmp(b) })
		if !exists {
			if len(levels) == 5 {
				levels = levels[:4]
			}
			levels = slices.Insert(levels, idx, item)
		}
	}
	if len(levels) == 0 {
		return Ladder{}, ErrNoQuote
	}
	return Ladder{Plan: p, RuleRevision: r.Revision, Side: q.Side, Levels: levels, ExactQuantity: exact}, nil
}

// Package catalog validates an explicitly configured route. Validation can reject
// a missing leg but can never invent a spot or FX order to complete a route.
package catalog

import (
	"cmp"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var (
	ErrInvalid  = errors.New("invalid instrument definition")
	ErrDisabled = errors.New("instrument or currency disabled")
	ErrClosed   = errors.New("outside trading hours")
	ErrEvidence = errors.New("missing or expired settlement evidence")
	ErrLimit    = errors.New("holding exceeds approved amount")
	ErrDepegged = errors.New("anchor outside approved band")
	token       = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$")
	asset       = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
)

type Key struct{ Entity, Institution, Pair string }

// ValidSubject is shared by the fiat switch and instrument entitlements.
func ValidSubject(id string) bool { return token.MatchString(id) }

func (k Key) Valid() bool {
	base, quote, _ := strings.Cut(k.Pair, "/")
	_, fiatBase := amount.FiatScale(base)
	return ValidSubject(k.Entity) && ValidSubject(k.Institution) &&
		asset.MatchString(base) && asset.MatchString(quote) && base != quote && fiatBase != nil
}

// Windows are half-open UTC instants in Unix microseconds. The approved calendar
// provider resolves local holidays and DST before publishing a version.
type Window struct{ Start, End int64 }
type Calendar struct {
	Always   bool
	Sessions []Window
}

func (c Calendar) Valid() bool {
	if c.Always {
		return len(c.Sessions) == 0
	}
	var end int64
	for _, w := range c.Sessions {
		if w.Start <= 0 || w.Start < end || w.Start >= w.End {
			return false
		}
		end = w.End
	}
	return len(c.Sessions) > 0
}

func (c Calendar) Open(at time.Time) bool {
	if !c.Valid() || at.IsZero() {
		return false
	}
	for _, w := range c.Sessions {
		if w.Start <= at.UnixMicro() && at.UnixMicro() < w.End {
			return true
		}
	}
	return c.Always
}

// Fifty basis points on either side of one dollar, from plan 08. A product may
// carry its own band. The client has not signed this default off yet.
const DefaultLower, DefaultUpper = "0.995", "1.005"

// Stable describes approval for this asset and this route only. Source is an
// independent risk observation. Rate is the configured USD anchor, never a
// tradable exchange leg. Direct spot routes do not use an anchor. They still
// refuse a depegged settlement asset, by default outside the band above.
type Stable struct {
	Asset, Source, HoldingLimit                string
	Approved, SettlementApproved, PermitAnchor bool
	Rate, Lower, Upper                         string
}

type Product struct {
	Enabled, PrecisionSet                  bool
	Spot, FX                               string
	QuantityScale, PriceScale, AmountScale int
	Hours                                  Calendar
	Settlement                             Stable
}

type Version struct {
	Key
	Revision, FiatRevision int64
	FiatEnabled            bool
	Product                Product
}

// Price is the lowest USD bid seen for the asset and High the highest ask. Both
// must stay within the band. A zero High is a single observed price.
type Observation struct {
	InventoryKnown         bool
	Entity, Asset, Source  string
	At, Until              time.Time
	Inventory, Price, High amount.Decimal
	// Origin and Version name the public books behind the two prices. All of
	// them are required. One price alone never stands for the other side.
	Origin  string
	Version int64
}

type Conversion string

const (
	NoFX     Conversion = ""
	Divide   Conversion = "DIVIDE"
	Multiply Conversion = "MULTIPLY"
)

type Plan struct {
	Key
	Revision, FiatRevision                 int64
	Spot, FX, AnchorAsset                  string
	FXOp                                   Conversion
	AnchorRate, PegLower, PegUpper         amount.Decimal
	QuantityScale, PriceScale, AmountScale int
}

// FX direction is checked against PAIR-04. In particular the caller must
// explicitly provide the approved FX symbol, even when there is only one choice.
func conversion(quote, fx string) (Conversion, bool) {
	switch quote {
	case "USD":
		return NoFX, fx == ""
	case "EUR", "GBP", "AUD":
		return Divide, fx == quote+"/USD"
	case "JPY", "CAD", "CHF", "HKD", "SGD":
		return Multiply, fx == "USD/"+quote
	default:
		return NoFX, false
	}
}

type policy struct {
	op                        Conversion
	rate, lower, upper, limit amount.Decimal
}

func (p Product) check(k Key) (policy, error) {
	if !k.Valid() {
		return policy{}, ErrInvalid
	}
	if !p.Enabled {
		return policy{}, ErrDisabled
	}
	s := p.Settlement
	base, quote, _ := strings.Cut(k.Pair, "/")
	_, fiatAsset := amount.FiatScale(s.Asset)
	limit, err := amount.ParsePositive(s.HoldingLimit, amount.MaxScale)
	if !s.Approved || !s.SettlementApproved || !asset.MatchString(s.Asset) || fiatAsset == nil || !token.MatchString(s.Source) || err != nil ||
		!p.PrecisionSet || min(p.QuantityScale, p.PriceScale, p.AmountScale) < 0 || max(p.QuantityScale, p.PriceScale, p.AmountScale) > amount.MaxScale || !p.Hours.Valid() {
		return policy{}, ErrInvalid
	}
	if (base == s.Asset && p.Spot != "") || (base != s.Asset && p.Spot != base+"/"+s.Asset) {
		return policy{}, ErrInvalid
	}
	if quote == s.Asset {
		low, e1 := amount.ParsePositive(cmp.Or(s.Lower, DefaultLower), amount.MaxScale)
		high, e2 := amount.ParsePositive(cmp.Or(s.Upper, DefaultUpper), amount.MaxScale)
		if p.FX != "" || s.PermitAnchor || s.Rate != "" || errors.Join(e1, e2) != nil || low.Cmp(high) > 0 {
			return policy{}, ErrInvalid
		}
		return policy{lower: low, upper: high, limit: limit}, nil
	}
	op, ok := conversion(quote, p.FX)
	scale, err := amount.FiatScale(quote)
	if !ok || err != nil || scale != p.AmountScale || !s.PermitAnchor || (op != NoFX && p.Hours.Always) {
		return policy{}, ErrInvalid
	}
	rate, e1 := amount.ParsePositive(s.Rate, amount.MaxScale)
	low, e2 := amount.ParsePositive(s.Lower, amount.MaxScale)
	high, e3 := amount.ParsePositive(s.Upper, amount.MaxScale)
	if errors.Join(e1, e2, e3) != nil || low.Cmp(rate) > 0 || rate.Cmp(high) > 0 {
		return policy{}, ErrInvalid
	}
	return policy{op: op, rate: rate, lower: low, upper: high, limit: limit}, nil
}

// A disabled revision is a tombstone: an operator can always withdraw an
// enabled product without copying or editing the previous economics.
func (p Product) Validate(k Key) error {
	_, err := p.check(k)
	if err == ErrDisabled && p.Spot == "" && p.FX == "" && p.Settlement == (Stable{}) && !p.PrecisionSet &&
		p.PriceScale == 0 && p.QuantityScale == 0 && p.AmountScale == 0 && !p.Hours.Always && len(p.Hours.Sessions) == 0 {
		return nil
	}
	return err
}

func (v Version) Resolve(now time.Time, m Observation) (Plan, error) {
	p := v.Product
	a, err := p.check(v.Key)
	if err != nil {
		return Plan{}, err
	}
	if v.Revision <= 0 || (a.rate.Sign() != 0 && (!v.FiatEnabled || v.FiatRevision <= 0)) {
		return Plan{}, ErrDisabled
	}
	if !p.Hours.Open(now) {
		return Plan{}, ErrClosed
	}
	s := p.Settlement
	if m.Entity != v.Entity || m.Asset != s.Asset || m.Source != s.Source || m.At.IsZero() || m.At.After(now) || !now.Before(m.Until) ||
		!m.InventoryKnown || m.Inventory.Sign() < 0 || m.Price.Sign() <= 0 || m.High.Cmp(m.Price) < 0 ||
		m.Origin == "" || m.Version <= 0 {
		return Plan{}, ErrEvidence
	}
	if m.Inventory.Cmp(a.limit) > 0 {
		return Plan{}, ErrLimit
	}
	if m.Price.Cmp(a.lower) < 0 || m.High.Cmp(a.upper) > 0 {
		return Plan{}, ErrDepegged
	}
	plan := Plan{Key: v.Key, Revision: v.Revision, Spot: p.Spot, FX: p.FX, FXOp: a.op, PegLower: a.lower, PegUpper: a.upper,
		QuantityScale: p.QuantityScale, PriceScale: p.PriceScale, AmountScale: p.AmountScale}
	if a.rate.Sign() != 0 {
		plan.AnchorAsset, plan.AnchorRate, plan.FiatRevision = s.Asset, a.rate, v.FiatRevision
	}
	return plan, nil
}

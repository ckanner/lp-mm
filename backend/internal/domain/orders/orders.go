// Package orders evaluates immutable quote levels and exposes only customer
// projections. Authentication, live inputs and transaction locks are supplied
// by trusted server-side code.
package orders

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

const (
	Customer = "CUSTOMER"
	Trader   = "TRADER"
)

var (
	ErrForbidden   = errors.New("not authorized")
	ErrExpired     = errors.New("quote expired")
	ErrMissing     = errors.New("not found in authorized scope")
	ErrInvalid     = errors.New("invalid trading input")
	ErrUnavailable = errors.New("no executable quote")
	ErrLimit       = errors.New("trading limit reached")
	// ErrInventory says why nothing is executable: no venue account has reported
	// its balances, or the last report is out of date.
	ErrInventory = fmt.Errorf("venue inventory unknown: %w", ErrUnavailable)
	ErrClosed    = errors.New("market closed")
	id           = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
	ratio        = regexp.MustCompile("^[1-9][0-9]{0,151}(/[1-9][0-9]{0,151})?$")
)

type Control struct {
	Config      risk.Config
	Window      risk.Window
	USDPerBase  risk.Mark
	USDPerQuote amount.Decimal
	At, Until   time.Time
	Halted      bool
}
type BrokerLimit struct {
	Base, Quote amount.Decimal
	At, Until   time.Time
}
type Scope struct {
	Entity, Institution, Actor, Subject, Channel      string
	AuthorizationRevision                             int64
	CanQuote, CanTrade, CanAdjust, CanRead, CanExport bool
	Live                                              map[market.Source]int64
	Observations                                      map[string]catalog.Observation
	Controls                                          map[string]Control
	BrokerLimits                                      map[market.Source]BrokerLimit
	// DepositOnly refuses new obligations against a credit line.
	DepositOnly bool
	// InventoryUnknown refuses every new quote and order.
	InventoryUnknown bool
}

func (s Scope) Valid() bool {
	return catalog.ValidSubject(s.Entity) && catalog.ValidSubject(s.Institution) && catalog.ValidSubject(s.Actor) && catalog.ValidSubject(s.Subject) &&
		s.AuthorizationRevision > 0 && (s.Channel == Trader || s.Channel == Customer && !s.CanAdjust)
}
func ValidID(s string) bool { return id.MatchString(s) }

type Request struct{ Pair, Side, Quantity, Amount string }
type Override struct{ QuoteID, Quantity, Price, Reason string }
type Intent struct{ ClientOrderID, QuoteID, Quantity, SeenPrice string }
type Level struct{ Quantity, Price string }
type Quote struct {
	QuoteID, Pair, Side, UsedQuantity, MaxQuantity, RemainingQuantity string
	Revision                                                          int64
	ExpiresAt, ServerTime                                             time.Time
	Levels                                                            []Level
}
type Receipt struct {
	ClientOrderID, OrderID, FillID, QuoteID, Pair, Side, Quantity, Price, Amount, UsedQuantity, RemainingQuantity string
	Revision                                                                                                      int64
	FilledAt                                                                                                      time.Time
	RemainingLevels                                                                                               []Level
	Replay, Mismatch                                                                                              bool
}
type Filter struct {
	Pair, Cursor string
	From, Until  time.Time
	Limit        int32
}
type Page struct {
	Items []Receipt
	Next  string
}
type Conflict struct {
	Code    string
	Current Quote
}

func (c *Conflict) Error() string { return c.Code }

type Tier struct{ Through, ExtraBPS string }
type Route struct {
	Venue, Pair, Account, Inventory string
	Disabled                        bool `json:",omitempty"`
}
type Policy struct {
	ClientAccount, TradingAccount, GlobalBPS, PairBPS, ManualBPS, LongUSD, ShortUSD string
	CustomerBPS                                                                     map[string]string
	Tiers                                                                           []Tier
	Routes                                                                          []Route
	TTL, SettleWithin                                                               time.Duration
	SingleUse                                                                       bool
}

type Terms struct {
	ID, Pair, Side    string
	Levels            []pricing.Level
	Revision          int64
	Used              amount.Decimal
	ExpiresAt         time.Time
	Closed, SingleUse bool
}

func (t Terms) Project(now time.Time) Quote {
	maxQ := t.Levels[len(t.Levels)-1].Quantity
	q := Quote{QuoteID: t.ID, Pair: t.Pair, Side: t.Side, Revision: t.Revision, UsedQuantity: t.Used.String(), MaxQuantity: maxQ.String(), RemainingQuantity: "0",
		ExpiresAt: t.ExpiresAt, ServerTime: now, Levels: []Level{}}
	if !t.Closed {
		for _, l := range t.Levels {
			rem, _ := l.Quantity.Sub(t.Used)
			if rem.Sign() > 0 {
				q.RemainingQuantity = rem.String()
				q.Levels = append(q.Levels, Level{rem.String(), l.Price.String()})
			}
		}
	}
	return q
}
func (t Terms) Select(p catalog.Plan, in Intent, now time.Time) (legs.Allocation, Terms, error) {
	if !now.Before(t.ExpiresAt) {
		return legs.Allocation{}, Terms{}, ErrExpired
	}
	q, e1 := amount.ParsePositive(in.Quantity, p.QuantityScale)
	price, e2 := amount.ParsePositive(in.SeenPrice, p.PriceScale)
	if e1 != nil || e2 != nil || !ValidID(in.ClientOrderID) || t.ID != in.QuoteID || p.Pair != t.Pair {
		return legs.Allocation{}, Terms{}, ErrInvalid
	}
	total, _ := t.Used.Add(q)
	for _, l := range t.Levels {
		if t.Closed || l.Quantity.Cmp(total) < 0 {
			continue
		}
		if price != l.Price {
			return legs.Allocation{}, Terms{}, &Conflict{Code: "PRICE_CHANGED", Current: t.Project(now)}
		}
		a, err := legs.Split(p, t.Side, l, q)
		if err != nil {
			return legs.Allocation{}, Terms{}, ErrInvalid
		}
		t.Revision++
		t.Used = total
		t.Closed = t.SingleUse || total == t.Levels[len(t.Levels)-1].Quantity
		return a, t, nil
	}
	return legs.Allocation{}, Terms{}, &Conflict{Code: "INSUFFICIENT_REMAINING", Current: t.Project(now)}
}

// Adjust compares both exact weighted venue cost and relative deviation
// against a fresh system quote for exactly the requested size.
func Adjust(p catalog.Plan, side string, system pricing.Level, newPrice, maxBPS string) (pricing.Level, error) {
	price, e1 := amount.ParsePositive(newPrice, p.PriceScale)
	deviation, e2 := amount.Parse(maxBPS, amount.MaxScale)
	if e1 != nil || e2 != nil || !ratio.MatchString(string(system.UnitCost)) || system.Price.Sign() <= 0 || system.Quantity.Sign() <= 0 ||
		(side != pricing.Buy && side != pricing.Sell) {
		return pricing.Level{}, ErrInvalid
	}
	rate, _ := new(big.Rat).SetString(string(system.UnitCost))
	proposed, _ := new(big.Rat).SetString(price.String())
	delta, _ := price.Sub(system.Price)
	left, _ := delta.Abs().Mul(bpsUnit)
	right, _ := system.Price.Mul(deviation)
	if left.Cmp(right) > 0 || side == pricing.Buy && proposed.Cmp(rate) < 0 || side == pricing.Sell && proposed.Cmp(rate) > 0 {
		return pricing.Level{}, ErrLimit
	}
	system.Price = price
	raw, _ := price.Mul(system.Quantity)
	mode := amount.Floor
	if side == pricing.Buy {
		mode = amount.Ceiling
	}
	system.Amount, _ = raw.Round(p.AmountScale, mode)
	return system, nil
}

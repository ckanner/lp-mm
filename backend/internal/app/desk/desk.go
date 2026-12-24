// Package desk describes the authenticated platform use cases. The browser
// selects a target and an intent, never an institution, permission or quote feed.
package desk

import (
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"time"
)

type Task uint8

const (
	Pairs Task = iota + 1
	Quote
	Revisit
	Place
	Lookup
	History
	Order
	Confirmation
	LadderView
	Override
	Positions
	Control
	Halt
	Inspect
	Depth
)

type Input struct {
	Task              Task
	Target, Reference string
	Quote             orders.Request
	Intent            orders.Intent
	Filter            orders.Filter
	Manual            orders.Override
}

// Access is derived here even for callers bypassing the HTTP router.
func (i Input) Access() (id.Access, error) {
	var action id.Action
	switch i.Task {
	case Pairs, Revisit, Lookup, History, Order:
		action = id.Read
	case Confirmation:
		action = id.Export
	case Quote:
		action = id.Quote
	case Place:
		action = id.Trade
	case LadderView, Override:
		action = id.Manual
	case Positions, Control, Inspect, Depth:
		action = id.Desk
	case Halt:
		action = id.Halt
	default:
		return id.Access{}, id.ErrDenied
	}
	global := action == id.Desk || action == id.Halt
	if global && i.Target != "" || !global && !id.ValidID(i.Target) {
		return id.Access{}, id.ErrInvalid
	}
	return id.Access{Action: action, Account: i.Target}, nil
}

// Inputs are supplied only by the local trusted feed. Empty, retired or
// expired entries stop new business. Replay and queries do not depend on them.
type Inputs struct {
	Live         map[market.Source]int64
	Observations map[string]catalog.Observation
	Controls     map[string]orders.Control
	BrokerLimits map[market.Source]orders.BrokerLimit
	// DepositOnly is set while institution credit is switched off.
	DepositOnly bool
	// InventoryUnknown is set while no venue account reports current balances.
	InventoryUnknown bool
}

func (x Inputs) Scope(p id.Session, target string) orders.Scope {
	current, err := p.Authorize(id.Platform, id.Access{Action: id.Read, Account: target})
	if err != nil || current != target || p.Revision <= 0 {
		return orders.Scope{}
	}
	s := orders.Scope{Entity: p.Organization, Institution: target, Subject: target, Actor: p.Principal,
		AuthorizationRevision: p.Revision, Channel: orders.Customer,
		CanRead: true, CanExport: true, CanTrade: p.Role != id.CustomerReader, CanQuote: p.Role != id.CustomerReader}
	if p.Role == id.Trader {
		s.Channel = orders.Trader
		s.CanAdjust = true
	}
	return x.WithMarket(s)
}

// WithMarket attaches observations without changing any identity or permission.
func (x Inputs) WithMarket(s orders.Scope) orders.Scope {
	s.Live, s.Observations, s.Controls, s.BrokerLimits, s.DepositOnly = x.Live, x.Observations, x.Controls, x.BrokerLimits, x.DepositOnly
	s.InventoryUnknown = x.InventoryUnknown
	return s
}

type Pair struct {
	Base, Counter           string
	Quantity, Price, Amount uint32
}
type Point struct{ Quantity, Price, Indicative string }
type Ladder struct {
	Pair, Source, Serial, MaxDeviationBPS string
	At, Until                             time.Time
	Buy, Sell                             []Point
	ManualAllowed                         bool
}
type Output struct {
	Depth      market.Snapshot
	ServerTime time.Time
	Pairs      []Pair
	Quote      orders.Quote
	Receipt    orders.Receipt
	Page       orders.Page
	Ladder     Ladder
	Risk       operations.Risk
	Progress   hedge.ProgressSnapshot
}

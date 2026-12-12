// Package venue describes observable venue facts. A recovery worker can
// depend on OrderLookup alone, without permission to submit another order.
package venue

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var (
	ErrUnavailable = errors.New("venue unavailable")
	ErrInvalid     = errors.New("invalid venue input")
	ErrDuplicate   = errors.New("client ID already submitted")
	ErrConflict    = errors.New("client ID belongs to another intent")
	ErrUnknown     = errors.New("no authoritative order evidence")
)

// Sender must respect context cancellation and its deadline through
// connection acquisition, queues and the transport write. Never retry.
type Sender interface {
	SendOnce(context.Context, Order) (Evidence, error)
}

type OrderLookup interface {
	Lookup(context.Context, Key) (Evidence, error)
	Fills(context.Context, Key) ([]Fill, error)
}

type Canceler interface {
	Cancel(context.Context, Key) (Evidence, error)
}

type MarketData interface {
	Depth(context.Context, string) (Book, error)
}

type AccountReader interface {
	Balances(context.Context) ([]Balance, error)
}

type Key struct {
	Venue, Account, Pair, ClientID string
}

type Side string

const (
	Buy  Side = "BUY"
	Sell Side = "SELL"
)

// Order is always an immediate-or-cancel limit order. ClientID is assigned
// and stored by the caller before its sole authorized send attempt.
type Order struct {
	Key             Key
	Side            Side
	Quantity, Limit amount.Decimal
}

type State string

const (
	Unknown  State = ""
	Accepted State = "ACCEPTED"
	Partial  State = "PARTIAL"
	Filled   State = "FILLED"
	Canceled State = "CANCELED"
	Rejected State = "REJECTED"
)

// Terminal describes only the order state. Consumers must still reconcile
// the cumulative fill quantity against authoritative trade details.
func (s State) Terminal() bool { return s == Filled || s == Canceled || s == Rejected }

// A direct business refusal can predate creation of an exchange order.
// Keep its local proof separate from every external order and trade ID.
// The adapter constructs this value only from the bound submit response.
type Refusal struct {
	order    Order
	code     string
	received time.Time
	digest   [32]byte
}

type Evidence struct {
	Refusal Refusal
	Order   Order
	OrderID string
	State   State
	Filled  amount.Decimal
	Reason  string
	At      time.Time
}

type Fill struct {
	Key                  Key
	OrderID, TradeID     string
	Quantity, Price, Fee amount.Decimal
	FeeAsset             string
	At                   time.Time
}

type Level struct {
	Price, Quantity amount.Decimal
}

type Book struct {
	Pair             string
	Session, Version uint64
	At               time.Time
	Bids, Asks       []Level
}

type Balance struct {
	Asset             string
	Available, Frozen amount.Decimal
}

// DirectRefusal binds the digest of an authenticated submit response to the
// exact request. Timeouts, duplicate IDs and lookup errors are never refusals.
func DirectRefusal(o Order, code string, at time.Time, digest [32]byte) Evidence {
	return Evidence{Order: o, State: Rejected, At: at, Reason: code, Refusal: Refusal{order: o, code: code, received: at, digest: digest}}
}

// Proof returns a non-routable evidence reference for a direct refusal only.
func (e Evidence) Proof() string {
	d := e.Refusal
	if d.digest == ([32]byte{}) || e.State != Rejected || e.OrderID != "" || e.Filled.Sign() != 0 || e.At.IsZero() ||
		e.At != d.received || e.Order != d.order || e.Reason != d.code || (d.code != "INSUFFICIENT_FUNDS" && d.code != "MIN_NOTIONAL") {
		return ""
	}
	return "declined-" + hex.EncodeToString(d.digest[:])
}

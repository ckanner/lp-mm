package hedge

import (
	"errors"
	"math"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type Channel string

const (
	Push   Channel = "PUSH"
	Query  Channel = "QUERY"
	Manual Channel = "MANUAL"
)

type Outcome string

const (
	Acknowledged Outcome = "ACK"
	Applied      Outcome = "APPLIED"
	Duplicate    Outcome = "DUPLICATE"
	Verify       Outcome = "VERIFY"
	Alert        Outcome = "ALERT"
)

// Manual evidence requires the current review version and an explicit
// operator authorization. Receivers pass the same original venue facts
// irrespective of transport; receipt IDs are never fill de-duplication keys.
type Report struct {
	Intent
	Channel                   Channel
	Actor, Reference          string
	Sequence, ExpectedVersion int64
	Authorized                bool
	Evidence                  venue.Evidence
	Fills                     []venue.Fill
}

func (r Report) Valid() bool {
	if !r.Intent.Valid() || !token.MatchString(r.Actor) || !token.MatchString(r.Reference) || r.Sequence < 0 || r.Sequence == math.MaxInt64 {
		return false
	}
	switch r.Channel {
	case Push:
		return r.Sequence > 0
	case Query:
		return true
	case Manual:
		return r.Authorized && r.ExpectedVersion >= 0
	default:
		return false
	}
}

type Progress struct {
	Version, Sequence int64
	Remote            string
	Announced         amount.Decimal
	Terminal          venue.State
	Review            bool
}
type Prior struct {
	Progress
	State  venue.State
	Filled amount.Decimal
	Fills  []venue.Fill
}

type Usage struct {
	Asset       string
	Held, Spent amount.Decimal
}
type Assessment struct {
	Progress
	Outcome Outcome
	Reason  string
	State   venue.State
	Filled  amount.Decimal
	Fresh   []venue.Fill
	Usage   []Usage
}

func stop(prev Prior, kind Outcome, reason string) Assessment {
	a := Assessment{Progress: prev.Progress, Outcome: kind, Reason: reason, State: prev.State, Filled: prev.Filled}
	a.Review = a.Review || kind == Alert
	return a
}

func (a *Assessment) usage(p Plan, cost, fee amount.Decimal) {
	o := p.Order
	left, _ := o.Quantity.Sub(a.Filled)
	cap, _ := p.FeeCap.Sub(fee)
	if a.State.Terminal() {
		left, cap = amount.Decimal{}, amount.Decimal{}
	}
	byAsset := make(map[string]amount.Decimal)
	for _, c := range p.Charges(left, cap) {
		byAsset[c.Asset] = c.Amount
	}
	base, _, _ := strings.Cut(p.Instrument, "/")
	for _, c := range p.Charges(o.Quantity, p.FeeCap) {
		spent := fee
		if p.FeeBasis == ReceiptFee {
			spent = amount.Decimal{}
		}
		if c.Asset == base {
			spent = a.Filled
		} else if o.Side == venue.Buy {
			spent, _ = spent.Add(cost)
		}
		a.Usage = append(a.Usage, Usage{Asset: c.Asset, Held: byAsset[c.Asset], Spent: spent})
	}
}

// Assess combines known history with either a cumulative query or the newest
// delta. A terminal summary is retained across a missing-details response,
// without releasing any unresolved units. Unordered push gaps require a query.
func Assess(p Plan, prev Prior, r Report) Assessment {
	e := r.Evidence
	if !r.Valid() || r.Intent != p.Intent || r.Channel == Manual && r.ExpectedVersion != prev.Version {
		return stop(prev, Alert, "STALE_AUTHORITY")
	}
	// The largest total ever named for this order stays on record, even if this
	// report is refused below. No smaller one can settle the order after that.
	// Another venue number is another order, and its total says nothing here.
	same := e.Order == p.Order && spot.ValidStatus(e) && token.MatchString(e.OrderID) && (prev.Remote == "" || prev.Remote == e.OrderID)
	seen := prev.Announced
	if same {
		prev.Announced = seen.Max(e.Filled)
	}
	if prev.Review && r.Channel != Manual {
		return stop(prev, Alert, "REVIEW_REQUIRED")
	}
	// An empty original-ID lookup advances only the review version. It
	// must never close the order, mask a conflict or alter a prior fill.
	if r.Channel == Query && e == (venue.Evidence{Order: p.Order}) && len(r.Fills) == 0 {
		return stop(prev, Verify, "NO_EVIDENCE")
	}
	// Once an order has ended, a person with verified evidence can still add
	// fills that the venue reported too late. No automatic channel can.
	booked := seen
	if prev.State.Terminal() {
		booked = prev.Filled
	}
	late := r.Channel == Manual && e.State.Terminal() && e.Filled.Cmp(booked) > 0
	if !same || prev.Terminal == venue.Rejected && prev.Remote == "" && !late {
		return stop(prev, Alert, "ORDER_CONFLICT")
	}
	if r.Channel == Push && r.Sequence > prev.Sequence+1 {
		return stop(prev, Verify, "SEQUENCE_GAP")
	}
	if e.Filled.Cmp(prev.Filled) < 0 || e.Filled.Cmp(seen) < 0 {
		return stop(prev, Verify, "QUANTITY_REGRESSION")
	}
	if prev.Terminal.Terminal() && !late && (e.State.Terminal() && e.State != prev.Terminal || e.Filled != booked) {
		return stop(prev, Alert, "TERMINAL_CONFLICT")
	}
	if r.Channel == Push && r.Sequence <= prev.Sequence && (e.Filled != prev.Filled || e.State != prev.State) {
		return stop(prev, Verify, "OLD_SEQUENCE")
	}
	// The venue calls an ended order open again. The same quantity does not
	// make that a repeat, because the rest could still trade.
	if prev.Terminal.Terminal() && !e.State.Terminal() {
		return stop(prev, Verify, "STATE_REGRESSION")
	}
	// Normalize zero-fee denominations so two equivalent channels agree.
	known := make(map[string]bool, len(prev.Fills))
	base, quote, _ := strings.Cut(p.Instrument, "/")
	asset := quote
	if p.FeeBasis == ReceiptFee && p.Order.Side == venue.Buy {
		asset = base
	}
	all := make([]venue.Fill, 0, len(prev.Fills)+len(r.Fills))
	for _, f := range prev.Fills {
		known[f.TradeID] = true
	}
	for _, chunk := range [][]venue.Fill{prev.Fills, r.Fills} {
		for _, f := range chunk {
			if !token.MatchString(f.TradeID) || f.At.UnixMicro() <= 0 || f.At.Nanosecond()%1000 != 0 || f.Fee.Sign() != 0 && f.FeeAsset != asset {
				return stop(prev, Alert, "INVALID_FILL")
			}
			if f.Fee.Sign() == 0 {
				f.FeeAsset = ""
			}
			all = append(all, f)
		}
	}
	unique, err := spot.Reconcile(p.Order, e, all)
	if err != nil && !errors.Is(err, venue.ErrUnknown) {
		return stop(prev, Alert, "FILL_CONFLICT")
	}
	a := stop(prev, Verify, "MISSING_DETAILS")
	a.Remote, a.Announced = e.OrderID, e.Filled
	if e.State.Terminal() {
		a.Terminal = e.State
	}
	if err != nil {
		return a
	}
	a.Sequence = max(r.Sequence, prev.Sequence)
	a.Review = false
	a.State, a.Filled = e.State, e.Filled
	var cost, fees amount.Decimal
	for _, f := range unique {
		value, _ := f.Quantity.Mul(f.Price)
		if _, err := amount.ParsePositive(value.String(), amount.MaxScale); err != nil {
			return stop(prev, Alert, "INEXACT_CASH")
		}
		if p.FeeBasis == ReceiptFee {
			received := value
			if asset == base {
				received = f.Quantity
			}
			allowance, _ := received.Mul(p.FeeRate)
			if f.Fee.Cmp(received) >= 0 || f.Fee.Cmp(allowance) > 0 {
				return stop(prev, Alert, "FEE_LIMIT")
			}
		}
		cost, _ = cost.Add(value)
		fees, _ = fees.Add(f.Fee)
		if !known[f.TradeID] {
			a.Fresh = append(a.Fresh, f)
		}
	}
	if fees.Cmp(p.FeeCap) > 0 {
		return stop(prev, Alert, "FEE_LIMIT")
	}
	if a.State == prev.State && a.Filled == prev.Filled {
		a.Outcome, a.Reason = Duplicate, "UNCHANGED"
		return a
	}
	if a.State == venue.Accepted {
		a.Outcome, a.Reason = Acknowledged, "ORDER_RECEIVED"
		return a
	}
	a.Outcome, a.Reason = Applied, "CONFIRMED"
	if a.State == venue.Rejected {
		a.Reason = "VENUE_REJECTED"
		if token.MatchString(e.Reason) {
			a.Reason = e.Reason
		}
	}
	a.usage(p, cost, fees)
	return a
}

// Declined handles the synchronous response to the original send only.
// It cannot be called by the query, subscription or manual report paths.
func Declined(p Plan, permit Permit, e venue.Evidence) (Assessment, error) {
	if permit.Order != p.Order || permit.Intent != p.Intent || permit.RouteRevision != p.RouteRevision ||
		permit.OrderID <= 0 || permit.ControlID <= 0 || permit.Claimed.IsZero() || e.At.Before(permit.Claimed) || !e.At.Before(permit.Deadline) ||
		e.Order != permit.Order || e.Proof() == "" || permit.direct == nil || permit.direct.proof != e.Proof() || !permit.direct.open.CompareAndSwap(true, false) {
		return Assessment{}, venue.ErrConflict
	}
	a := Assessment{Progress: Progress{Terminal: venue.Rejected}, State: venue.Rejected, Reason: e.Reason, Outcome: Applied}
	a.usage(p, amount.Decimal{}, amount.Decimal{})
	return a, nil
}

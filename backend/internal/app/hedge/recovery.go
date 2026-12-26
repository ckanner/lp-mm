package hedge

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Scope names the desk and the accounts at venues that one hedger answers for. It
// looks up what was sent from its accounts and leaves the rest to others. But an
// unresolved order for its own desk is an obstacle wherever it was sent.
type Scope struct {
	Entity   string
	Desk     risk.Desk
	Accounts []Account
}

type Account struct{ Venue, Name string }

func (s Scope) Valid() bool {
	return token.MatchString(s.Entity) && s.Desk.Valid() && len(s.Accounts) > 0 &&
		!slices.ContainsFunc(s.Accounts, func(a Account) bool { return !token.MatchString(a.Venue) || !token.MatchString(a.Name) })
}

// Keys are the accounts in one word each. No name contains a space.
func (s Scope) Keys() []string {
	keys := make([]string, len(s.Accounts))
	for i, a := range s.Accounts {
		keys[i] = a.Venue + " " + a.Name
	}
	return keys
}

type Unsent struct {
	ID int64
	Intent
}

// A Probe is an exclusive, expiring right to query one original order.
// The stable identifier stays unchanged across process restarts.
type Probe struct {
	Intent
	ID, OrderID, Attempt       int64
	Worker                     string
	Order                      venue.Order
	Dispatched, Started, Until time.Time
}
type ProbePolicy struct {
	Lease, Initial, Maximum, EscalateAfter time.Duration
	EscalateAttempts                       int64
}

func (p ProbePolicy) Valid() bool {
	return p.Lease >= time.Microsecond && p.Initial >= time.Microsecond && p.Maximum >= p.Initial &&
		p.Lease%time.Microsecond == 0 && p.Initial%time.Microsecond == 0 && p.Maximum%time.Microsecond == 0 &&
		p.EscalateAfter > 0 && p.EscalateAttempts > 0
}
func (p ProbePolicy) delay(attempt int64) time.Duration {
	wait := p.Initial
	for attempt > 1 && wait < p.Maximum {
		if wait > p.Maximum/2 {
			return p.Maximum
		}
		wait *= 2
		attempt--
	}
	return wait
}

type ProbeReason string

const (
	Received    ProbeReason = "RECEIVED"
	Empty       ProbeReason = "NO_EVIDENCE"
	Unavailable ProbeReason = "UNAVAILABLE"
	Conflict    ProbeReason = "CONFLICT"
)

type Observation struct {
	Reason    ProbeReason
	Evidence  venue.Evidence
	Fills     []venue.Fill
	Delay     time.Duration
	Escalated bool
}

func (p Probe) Report(o Observation) (Report, error) {
	if p.ID <= 0 || p.OrderID <= 0 || p.Attempt <= 0 || !p.Valid() || !token.MatchString(p.Worker) ||
		p.Order.Key.ClientID != p.ClientID() || p.Order.Key.Pair != p.Instrument || o.Delay < time.Microsecond ||
		o.Delay%time.Microsecond != 0 || o.Evidence.Order != p.Order {
		return Report{}, venue.ErrInvalid
	}
	switch o.Reason {
	case Received:
		if o.Evidence.State == venue.Unknown {
			return Report{}, venue.ErrInvalid
		}
	case Empty, Unavailable, Conflict:
		if len(o.Fills) != 0 || o.Evidence != (venue.Evidence{Order: p.Order}) {
			return Report{}, venue.ErrInvalid
		}
	default:
		return Report{}, venue.ErrInvalid
	}
	return Report{Intent: p.Intent, Channel: Query, Actor: p.Worker, Reference: "probe:" + strconv.FormatInt(p.ID, 10),
		Evidence: o.Evidence, Fills: o.Fills}, nil
}

type ProbeResult struct {
	Probe
	Assessment Assessment
	Reason     ProbeReason
	Manual     bool
	Next       time.Time
}
type ProbeStore interface {
	ClaimProbe(context.Context, Scope, string, time.Duration) (Probe, error)
	FinishProbe(context.Context, Probe, Observation) (ProbeResult, error)
}
type Recovery struct {
	Store   ProbeStore
	Resolve func(venue.Key) (spot.Route, venue.OrderLookup, error)
	Policy  ProbePolicy
}

// RunOne never borrows a Sender. A lost lease, process exit or lost commit
// can at most cause another read. An empty queue returns a zero ProbeResult.
func (r Recovery) RunOne(ctx context.Context, scope Scope, worker string) (ProbeResult, error) {
	if r.Store == nil || r.Resolve == nil || !r.Policy.Valid() || !scope.Valid() || !token.MatchString(worker) {
		return ProbeResult{}, venue.ErrInvalid
	}
	p, err := r.Store.ClaimProbe(ctx, scope, worker, r.Policy.Lease)
	if err != nil || p.ID == 0 {
		return ProbeResult{}, err
	}
	var e venue.Evidence
	var fills []venue.Fill
	route, reader, err := r.Resolve(p.Order.Key)
	if err == nil && reader != nil {
		// Leave time for the local commit. A timeout does not authorize
		// another send or a release of any unconfirmed quantity.
		read, cancel := context.WithTimeout(ctx, r.Policy.Lease/2)
		e, fills, err = route.Recover(read, reader, p.Order)
		cancel()
	}
	o := Observation{Delay: r.Policy.delay(p.Attempt), Evidence: venue.Evidence{Order: p.Order}}
	switch {
	case err == nil && reader != nil:
		o.Reason, o.Evidence, o.Fills = Received, e, fills
	case errors.Is(err, venue.ErrConflict):
		o.Reason = Conflict
	case errors.Is(err, venue.ErrUnknown):
		o.Reason = Empty
	default:
		o.Reason = Unavailable
	}
	o.Escalated = o.Reason == Conflict || p.Attempt >= r.Policy.EscalateAttempts || p.Started.Sub(p.Dispatched) >= r.Policy.EscalateAfter
	return r.Store.FinishProbe(ctx, p, o)
}

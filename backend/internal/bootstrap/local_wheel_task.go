package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Each generation can reconstruct its next job from durable state. It
// carries no prepared order, venue key, authority or transmit permission.
type wheelSweep struct {
	w        *localWheel
	id       string
	recovery hedge.Recovery
	retry    time.Time
}

type probeReader struct{ venue.OrderLookup }

func (w *localWheel) newSweep() *wheelSweep {
	recovery := hedge.Recovery{Store: w.db,
		Policy: hedge.ProbePolicy{Lease: 3 * time.Second, Initial: 4 * time.Second, Maximum: 30 * time.Second, EscalateAfter: time.Minute, EscalateAttempts: 3},
		Resolve: func(k venue.Key) (spot.Route, venue.OrderLookup, error) {
			if k.Venue != w.route.Venue || k.Account != w.route.Account || k.Pair != symbol {
				return spot.Route{}, nil, venue.ErrConflict
			}
			return w.route, probeReader{w.sim}, nil
		},
	}
	return &wheelSweep{w: w, id: fmt.Sprintf("wheel-%d", w.note.Rebuilds+1), recovery: recovery}
}

func (s *wheelSweep) recover(ctx context.Context) error {
	w := s.w
	result, err := s.recovery.RunOne(ctx, issuer, s.id)
	if err != nil {
		return err
	}
	if result.Reason == hedge.Empty {
		w.note.Empty++
		if result.Attempt == 1 {
			// Replace the logical worker after committing the initial miss.
			// The next lease must be issued under a new worker identity.
			w.note.Rebuilds++
			w.task = w.newSweep()
		}
	}
	if result.Assessment.State == venue.Rejected || result.Assessment.State == venue.Canceled {
		// No automatic replacement of a definitive negative outcome.
		w.stopped = true
	}
	w.note.Open, err = w.db.HasOpenProbes(ctx, issuer)
	return err
}

func wheelKey() risk.Key { return risk.Key{Entity: issuer, Instrument: symbol} }

// Process at most one probe and one plan per pass. Even an empty claim
// cannot prove that a lease, a backoff or a manual escalation has ended.
func (s *wheelSweep) step(ctx context.Context, at time.Time) (bool, error) {
	w := s.w
	if err := s.recover(ctx); err != nil {
		return false, err
	}
	w.note.Pending = w.note.Open
	if w.note.Open || s != w.task {
		w.view.Store(nil)
		w.checkStock = true
		// Public depth can continue to age or change. Never advance the
		// inventory CAS while the dispatch still has unverified fills.
		if !w.stopped && !w.lost.Load() && (w.reopen || at.Sub(w.book.At) >= 5*time.Second) {
			return true, w.market(ctx)
		}
		return true, nil
	}
	queued, err := w.db.UnsentHedges(ctx, issuer, 0, 2)
	if err != nil {
		return false, err
	}
	if len(queued) > 1 || len(queued) == 1 && queued[0].Key != wheelKey() {
		return false, errIsolation
	}
	w.note.Pending = len(queued) == 1
	if w.note.Pending {
		w.view.Store(nil)
		// The single writer never samples a reserved wallet. A plan
		// appearing during stock recovery is not authority to write.
		if w.checkStock {
			return false, errIsolation
		}
	}
	// A verified, never-dispatched hold can outlive its stock sample or
	// its authority. Withdraw under the PG plan lock before refreshing.
	if w.note.Pending && (!at.Before(w.stockUntil) || !at.Before(w.route.Ends)) {
		return true, s.withdraw(ctx, queued[0].Intent)
	}
	if w.stopped || w.lost.Load() || !at.Before(w.route.Ends) {
		if !w.note.Pending && w.checkStock {
			return true, w.inventory(ctx)
		}
		return true, nil
	}
	fresh := w.reopen || at.Sub(w.book.At) >= 5*time.Second
	if fresh {
		if err = w.market(ctx); err != nil {
			return false, err
		}
	}
	if !w.note.Pending && (fresh || w.view.Load() == nil) {
		if err = w.inventory(ctx); err != nil {
			return false, err
		}
	}
	if w.stopped || at.Before(s.retry) {
		return true, nil
	}
	if w.note.Pending {
		return true, s.dispatch(ctx, queued[0].Intent)
	}
	due, err := w.db.DueRisk(ctx, issuer, at, postgres.RiskWake{}, 2)
	if err != nil || len(due) == 0 {
		return false, err
	}
	if len(due) != 1 || due[0].Key != wheelKey() || due[0].At.After(at) {
		return false, errIsolation
	}
	return s.reserve(ctx, at)
}

func (w *localWheel) request(i hedge.Intent) postgres.HedgeRequest {
	c := w.base.Controls[symbol]
	return postgres.HedgeRequest{Intent: i, Marks: map[string]amount.Decimal{symbol: c.USDPerBase},
		Risk:   risk.Input{Config: c.Config, Bid: w.book.Bids[0].Price, Ask: w.book.Asks[0].Price, USDPerBase: c.USDPerBase, USDPerQuote: c.USDPerQuote, VenueAvailable: true},
		Routes: []hedge.Route{{Route: w.route, Revision: 1, Session: w.book.Session, Trading: "desk", Inventory: "inventory", Expense: "expense", FeeBasis: hedge.QuoteFee, SendInterval: time.Millisecond}}}
}

func (w *localWheel) authorized(c hedge.Control) bool {
	return c.Entity == issuer && !c.Halted && c.Revision == 1 && c.Writer == w.writer && !w.lost.Load()
}

func (s *wheelSweep) reserve(ctx context.Context, at time.Time) (bool, error) {
	w := s.w
	var result postgres.HedgeResult
	var i hedge.Intent
	prev := w.view.Swap(nil)
	err := w.db.decide(ctx, func(f wheelFacts) error {
		p, err := f.LockPosition(ctx, wheelKey())
		if err != nil {
			return err
		}
		c, err := f.ExecutionState(ctx, issuer)
		if err != nil || !w.authorized(c) {
			return err
		}
		i = hedge.Intent{Key: p.Key, Trigger: fmt.Sprintf("sim-%d-%d", p.Revision, p.ControlID)}
		result, err = f.ReserveHedge(ctx, w.request(i))
		return err
	})
	if err != nil {
		return false, err
	}
	if result.Replay {
		// Re-read the committed queue on the next pass. A replay itself
		// confers no permission to transmit, even if it has a plan ID.
		return true, nil
	}
	if result.ID == 0 {
		w.view.Store(prev)
		blocked := !i.Valid() || result.Decision.Alarm || result.Reason == "NO_EXECUTABLE_ROUTE" || !result.Decision.DueAt.IsZero() && !result.Decision.DueAt.After(at)
		if blocked {
			s.retry = at.Add(time.Second)
		}
		return blocked, nil
	}
	w.note.Pending = true
	return true, s.dispatch(ctx, i)
}

type wheelWire struct{ w *localWheel }

func (x wheelWire) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	return x.w.route.SendOnce(ctx, x.w.sim, o)
}

func (s *wheelSweep) dispatch(ctx context.Context, i hedge.Intent) error {
	w := s.w
	req := w.request(i)
	claim := func(ctx context.Context, _ hedge.Intent) (hedge.Permit, error) { return w.db.AcquireHedge(ctx, req) }
	d := w.gate.Bind(w.check, claim, wheelWire{w}, time.Now)
	before := w.sim.Stats().Writes
	_, err := d.Dispatch(ctx, i)
	if err != nil && !errors.Is(err, venue.ErrUnknown) {
		if errors.Is(err, venue.ErrUnavailable) {
			return s.recheck(ctx, i)
		}
		return err
	}
	// The dispatch committed, even if the final gate prevented writing.
	// Only a new probe may book or release anything from this point on.
	w.note.Open, w.checkStock = true, true
	if w.sim.Stats().Writes != before {
		if errors.Is(err, venue.ErrUnavailable) {
			w.sim.Reconnect()
			w.note.Reconnects++
			w.reopen = true
		}
		return w.market(ctx)
	}
	return nil
}

// Before a claim, throttling and stale plans can both be unavailable.
// Withdraw only after a fresh primary read proves a broken fence. The
// withdrawal itself locks the exact plan and rejects any committed order.
func (s *wheelSweep) recheck(ctx context.Context, i hedge.Intent) error {
	w := s.w
	c, err := w.db.ExecutionState(ctx, issuer)
	if err != nil {
		return err
	}
	if w.authorized(c) {
		err = w.check(ctx, c, worker, hedge.Permit{Intent: i})
		if !errors.Is(err, venue.ErrUnavailable) {
			s.retry = time.Now().Add(time.Second)
			return err
		}
	}
	return s.withdraw(ctx, i)
}

func (s *wheelSweep) withdraw(ctx context.Context, i hedge.Intent) error {
	w := s.w
	err := w.db.decide(ctx, func(f wheelFacts) error {
		_, err := f.WithdrawHedge(ctx, i, worker, "STALE_PLAN")
		return err
	})
	w.note.Pending = err != nil
	return err
}

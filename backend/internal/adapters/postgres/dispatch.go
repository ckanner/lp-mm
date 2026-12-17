package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Lock the immutable identity before checking dispatch/withdrawal records.
// A joined status read in the same statement could predate a waiting winner.
func (f *Facts) lockHedge(ctx context.Context, i hedge.Intent) (int64, hedge.Plan, error) {
	var none hedge.Plan
	if !i.Valid() {
		return 0, none, ErrInvalid
	}
	r, err := f.q.LockHedgePlan(ctx, db.LockHedgePlanParams{EntityID: i.Entity, Instrument: i.Instrument, TriggerRef: i.Trigger})
	if err != nil {
		return 0, none, err
	}
	p := hedge.Plan{Intent: i, PositionRevision: r.PositionRevision, ConfigRevision: r.ConfigRevision, RouteRevision: r.RouteRevision,
		Trading: r.TradingAccount, Inventory: r.InventoryAccount, Expense: r.ExpenseAccount, Mode: risk.Mode(r.Mode), FeeBasis: hedge.FeeBasis(r.FeeBasis),
		Session: r.Generation, Version: r.SequenceNo, PolicyRevision: r.PolicyRevision, At: time.UnixMicro(r.PlannedUs).UTC()}
	p.Order = venue.Order{Key: venue.Key{Venue: r.Venue, Account: r.VenueAccount, ClientID: r.ClientOrderID, Pair: i.Instrument}, Side: venue.Side(r.Side)}
	for _, x := range []struct {
		text string
		dst  *amount.Decimal
	}{{r.Qty, &p.Order.Quantity}, {r.Price, &p.Order.Limit}, {r.Rate, &p.FeeRate}, {r.Fee, &p.FeeCap}} {
		if *x.dst, err = amount.Parse(x.text, amount.MaxScale); err != nil {
			return 0, none, ErrInvalid
		}
	}
	if !p.FeeBasis.Valid() || i.ClientID() != p.Order.Key.ClientID || !validOrder(i.Entity, p.Order) {
		return 0, none, ErrInvalid
	}
	return r.ID, p, nil
}

func (f *Facts) lockHedgeInventory(ctx context.Context, p hedge.Plan) error {
	for _, asset := range assetOrder(p.Instrument) {
		_, err := f.q.LockHedgeStock(ctx, db.LockHedgeStockParams{EntityID: p.Entity, Venue: p.Order.Key.Venue,
			VenueAccount: p.Order.Key.Account, Asset: asset, Trading: p.Trading, Expense: p.Expense})
		if err != nil {
			return err
		}
	}
	return nil
}

// WithdrawHedge removes a never-submitted plan only. Unknown and sent orders
// can release balances only through the reconciled report path.
func (f *Facts) WithdrawHedge(ctx context.Context, i hedge.Intent, actor, reason string) (Result, error) {
	return f.record(func() (Result, error) {
		if !identifier.MatchString(actor) || !kind.MatchString(reason) {
			return Result{}, ErrInvalid
		}
		id, p, err := f.lockHedge(ctx, i)
		if err != nil {
			return Result{}, err
		}
		if _, err = f.lockPosition(ctx, i.Key, true); err != nil {
			return Result{}, err
		}
		if err = f.lockHedgeInventory(ctx, p); err != nil {
			return Result{}, err
		}
		key, err := f.q.WithdrawHedge(ctx, db.WithdrawHedgeParams{Entity: i.Entity, PlanID: id, Actor: actor, Reason: reason})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchWithdrawal(ctx, db.MatchWithdrawalParams{EntityID: i.Entity, PlanID: id, Actor: actor, Reason: reason}))
		}
		if err == nil {
			_, err = f.q.WakeHedgePosition(ctx, db.WakeHedgePositionParams{EntityID: i.Entity, Instrument: i.Instrument})
		}
		return Result{ID: key}, err
	})
}

func sendDeadline(x hedge.Offer) time.Time {
	deadline := x.Book.ValidUntil
	for _, end := range []time.Time{x.StockUntil, x.Ends, x.Book.At.Add(x.MaxAge)} {
		if end.Before(deadline) {
			deadline = end
		}
	}
	return deadline
}

// AcquireHedge is a commit boundary, never a method on an open transaction.
// No disconnection, lease expiry or subsequent retry re-grants this claim.
func (s *Store) AcquireHedge(ctx context.Context, r HedgeRequest) (hedge.Permit, error) {
	var permit hedge.Permit
	err := s.WithinFacts(ctx, func(f *Facts) error {
		id, p, err := f.lockHedge(ctx, r.Intent)
		if err != nil {
			return err
		}
		if _, err = changed(f.q.CheckUnsent(ctx, db.CheckUnsentParams{EntityID: p.Entity, ID: id})); err != nil {
			return err
		}
		position, err := f.lockPosition(ctx, p.Key, true)
		if err != nil {
			return err
		}
		var chosen hedge.Offer
		d, err := f.hedgeInputs(ctx, &r, position, id, func(d risk.Decision, offers []hedge.Offer) bool {
			for _, x := range offers {
				if hedge.Recheck(p, d, r.Risk.Config.Minimum, x) {
					chosen = x
					return true
				}
			}
			return false
		})
		if err != nil {
			return err
		}
		if d.Sendable.Sign() != 0 {
			permit, err = f.authorizeHedge(ctx, id, p, d, chosen)
			return err
		}
		// Persist the locked risk evaluation even when the plan is no longer safe.
		return nil
	})
	if err != nil {
		return hedge.Permit{}, err
	}
	if permit.OrderID == 0 {
		return hedge.Permit{}, venue.ErrUnavailable
	}
	return permit, nil
}

func (f *Facts) authorizeHedge(ctx context.Context, id int64, p hedge.Plan, d risk.Decision, x hedge.Offer) (hedge.Permit, error) {
	var none hedge.Permit
	next, err := f.q.TakeHedgeSlot(ctx, db.TakeHedgeSlotParams{Entity: p.Entity, Venue: x.Venue, Account: x.Account,
		AtUs: d.At.UnixMicro(), IntervalUs: x.SendInterval.Microseconds()})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, venue.ErrUnavailable
	}
	if err != nil {
		return none, err
	}
	orderID, err := f.q.EnqueueHedgeOrder(ctx, db.EnqueueHedgeOrderParams{EntityID: p.Entity, ID: id})
	if err != nil {
		return none, err
	}
	sent, err := f.ClaimVenueSend(ctx, p.Entity, p.Order)
	if err != nil {
		return none, err
	}
	if sent.ID != orderID {
		return none, ErrConflict
	}
	deadline := sendDeadline(x)
	_, err = changed(f.q.RegisterDispatch(ctx, db.RegisterDispatchParams{Entity: p.Entity, PlanID: id, OrderID: orderID, ActionID: d.ControlID,
		Generation: x.Book.Session, Seq: x.Book.Version, Deadline: deadline.UnixMicro(), NextUs: next}))
	if err != nil {
		return none, err
	}
	return hedge.Permit{Intent: p.Intent, Order: p.Order, OrderID: orderID, ControlID: d.ControlID, RouteRevision: p.RouteRevision, Claimed: d.At, Deadline: deadline}, nil
}

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

var _ spot.Windows = (*Store)(nil)

// The caller must reject all provisional results, including a lost COMMIT.
// These operations never touch a financial hold or perform network I/O.
func windowRows(n, expected int64, err error) error {
	if err != nil {
		return classify(err)
	}
	if n != expected {
		return ErrConflict
	}
	return nil
}

// ApproveVenueWindow imports one complete, independently approved window.
// AdvanceVenueEgress serializes concurrent first imports as well as ordinary
// changes. Check its revision inside the transaction, before publishing it.
func (s *Store) ApproveVenueWindow(ctx context.Context, a spot.WindowApproval) error {
	if !a.Valid() {
		return ErrInvalid
	}
	accounts, _ := json.Marshal(a.Accounts) // Plain strings and integer limits.
	return s.WithinFacts(ctx, func(f *Facts) error {
		revision, err := f.q.AdvanceVenueEgress(ctx, db.AdvanceVenueEgressParams{Venue: a.Venue, Egress: a.Egress})
		if err = windowRows(revision, a.Revision, err); err != nil {
			return err
		}
		n, err := f.q.OpenVenueBatch(ctx, db.OpenVenueBatchParams{Venue: a.Venue, Egress: a.Egress, Batch: a.Batch})
		if err = windowRows(n, 1, err); err != nil {
			return err
		}
		n, err = f.q.InstallVenueWindow(ctx, db.InstallVenueWindowParams{
			Venue: a.Venue, Egress: a.Egress, Batch: a.Batch, Starts: a.FromUS, Ends: a.UntilUS,
			Raw: a.Raw, Weight: a.Weight, ReserveRaw: a.ReserveRaw, ReserveWeight: a.ReserveWeight})
		if err = windowRows(n, 1, err); err != nil {
			return err
		}
		if err = f.q.BindVenueUIDs(ctx, db.BindVenueUIDsParams{Venue: a.Venue, Accounts: accounts}); err != nil {
			return err
		}
		n, err = f.q.InstallVenueAccounts(ctx, db.InstallVenueAccountsParams{
			Venue: a.Venue, Egress: a.Egress, Batch: a.Batch, Revision: a.Revision, Accounts: accounts})
		return windowRows(n, int64(len(a.Accounts)), err)
	})
}

// Only the stable egress row is locked first. Read time, remaining budgets,
// current ticket and account identity in a new snapshot after the wait.
func (s *Store) withVenueWindow(ctx context.Context, p spot.WindowScope, ref string, dispatch bool, apply func(*db.Queries, db.ReadVenueWindowRow) error) error {
	if !p.Valid() {
		return ErrInvalid
	}
	var denied bool
	err := s.WithinFacts(ctx, func(f *Facts) error {
		r, err := f.q.LockVenueEgress(ctx, db.LockVenueEgressParams{Venue: p.Venue, Egress: p.Egress})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && r != p.Revision {
			return ErrCapacity
		}
		if err != nil {
			return err
		}
		w, err := f.q.ReadVenueWindow(ctx, db.ReadVenueWindowParams{Ref: ref, Venue: p.Venue, Egress: p.Egress,
			Revision: p.Revision, Batch: p.Batch, Entity: p.Entity, Account: p.Account, Uid: p.UID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCapacity
		}
		if err != nil {
			return err
		}
		// Commit the clock observation on expiry. Only completion and
		// retirement can update a closed window; neither can issue a permit.
		if dispatch && !w.Active {
			denied = true
			return nil
		}
		return apply(f.q, w)
	})
	if err == nil && denied {
		return ErrCapacity
	}
	return err
}

func (s *Store) ClaimVenueWindow(ctx context.Context, p spot.WindowScope, use spot.WindowUse) (int64, error) {
	c, ok := use.Cost()
	if !ok {
		return 0, ErrInvalid
	}
	var ticket int64
	var rejection error
	err := s.withVenueWindow(ctx, p, use.Reference, true, func(q *db.Queries, w db.ReadVenueWindowRow) error {
		// Before any debit, commit only the observed clock on a business
		// refusal. SQL errors during the debit still roll the whole claim back.
		if w.LiveTicket != 0 {
			rejection = ErrCapacity
			return nil
		}
		if w.DuplicateRef {
			rejection = ErrConflict
			return nil
		}
		if c.Raw > w.RawLeft || c.Weight > w.WeightLeft || c.Orders > w.OrdersLeft {
			rejection = ErrCapacity
			return nil
		}
		var next int64
		if !c.Protected {
			if w.AtUs < w.NextUs || w.RawLeft-c.Raw < w.ReserveRaw || w.WeightLeft-c.Weight < w.ReserveWeight {
				rejection = ErrCapacity
				return nil
			}
			next = w.AtUs + w.GapUs
		}
		id, err := q.ClaimVenueTicket(ctx, db.ClaimVenueTicketParams{
			Venue: p.Venue, Egress: p.Egress, Revision: p.Revision, Batch: p.Batch, Account: p.Account, Uid: p.UID,
			Kind: use.Kind, Reference: use.Reference, RawCost: c.Raw, WeightCost: c.Weight, OrdersCost: c.Orders,
			ClaimedUs: w.AtUs, NextUs: next})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && id <= 0 {
			return ErrConflict
		}
		ticket = id
		return err
	})
	if err != nil {
		return 0, err
	}
	return ticket, rejection
}

func (s *Store) CheckVenueWindow(ctx context.Context, p spot.WindowScope, ticket int64) error {
	if ticket < 0 {
		return ErrInvalid
	}
	return s.withVenueWindow(ctx, p, "", true, func(_ *db.Queries, w db.ReadVenueWindowRow) error {
		if ticket > 0 && (ticket != w.LiveTicket || !w.OwnsTicket) {
			return ErrConflict
		}
		return nil
	})
}

// ConfirmVenueWrite holds the egress lock while rechecking the exact
// committed SENDING order and operator epoch on the same primary. No
// callback, connection handoff or transport is permitted inside the lock.
func (s *Store) ConfirmVenueWrite(ctx context.Context, p spot.WindowScope, ticket int64, a hedge.WriteApproval) error {
	v := a.Permit
	k := v.Order.Key
	if ticket <= 0 || v.OrderID <= 0 || !validHedgeWrite(a.Control, a.Node, v) || v.Entity != p.Entity ||
		k.Venue != p.Venue || k.Account != p.ManagedAccount() || k.Pair != v.Instrument || k.ClientID != v.ClientID() {
		return ErrInvalid
	}
	var fresh bool
	err := s.withVenueWindow(ctx, p, "", true, func(q *db.Queries, w db.ReadVenueWindowRow) error {
		if w.LiveTicket != ticket || !w.OwnsTicket || w.NewReference != k.ClientID {
			return ErrConflict
		}
		if err := checkHedgeWrite(ctx, q, a.Control, a.Node, v); err != nil {
			return err
		}
		var err error
		fresh, err = q.FinalVenueTime(ctx, db.FinalVenueTimeParams{Venue: p.Venue, Egress: p.Egress, Revision: p.Revision})
		return err
	})
	if err == nil && !fresh {
		return ErrCapacity
	}
	return err
}

// CheckVenueInbound validates the stream owner without claiming REST quota.
// Valid incoming messages are read-only, including during a cooldown. Only
// the first observed expiry needs a durable fence against clock rollback.
func (s *Store) CheckVenueInbound(ctx context.Context, p spot.WindowScope) error {
	if !p.Valid() {
		return ErrInvalid
	}
	var allowed bool
	err := s.WithinFacts(ctx, func(f *Facts) error {
		row, err := f.q.VenueInboundAllowed(ctx, db.VenueInboundAllowedParams{
			Venue: p.Venue, Egress: p.Egress, Revision: p.Revision, Batch: p.Batch, Entity: p.Entity, Account: p.Account, Uid: p.UID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCapacity
		}
		if err != nil {
			return err
		}
		allowed = row.Allowed
		if row.ExpiredUs > 0 {
			return f.q.ObserveVenueExpiry(ctx, db.ObserveVenueExpiryParams{
				Venue: p.Venue, Egress: p.Egress, Revision: p.Revision, ExpiredUs: row.ExpiredUs})
		}
		return nil
	})
	if err == nil && !allowed {
		return ErrCapacity
	}
	return err
}

// A late reply still contributes its ban, but can no longer certify a live
// result. A missing or unrepresentable deadline stops this egress indefinitely.
func (s *Store) FinishVenueWindow(ctx context.Context, p spot.WindowScope, ticket, delayMS int64) (bool, error) {
	if ticket <= 0 || delayMS < -1 {
		return false, ErrInvalid
	}
	var live bool
	err := s.withVenueWindow(ctx, p, "", false, func(q *db.Queries, w db.ReadVenueWindowRow) error {
		if ticket != w.LiveTicket || !w.OwnsTicket {
			return ErrConflict
		}
		var until int64
		switch {
		case delayMS == -1 || delayMS > (math.MaxInt64-w.ObservedUs)/1000:
			until = math.MaxInt64
		case delayMS > 0:
			until = w.ObservedUs + delayMS*1000
		}
		live = w.Active
		n, err := q.ReleaseVenueTicket(ctx, db.ReleaseVenueTicketParams{
			Venue: p.Venue, Egress: p.Egress, Revision: p.Revision, Ticket: ticket, Deadline: until})
		return windowRows(n, 1, err)
	})
	return live && err == nil, err
}

// Retirement is allowed during a cooldown or after expiry. Keep any live
// ticket outstanding until the owner finishes it, even if that never happens.
func (s *Store) RetireVenueBatch(ctx context.Context, p spot.WindowScope) error {
	return s.withVenueWindow(ctx, p, "", false, func(q *db.Queries, _ db.ReadVenueWindowRow) error {
		n, err := q.RetireVenueBatch(ctx, db.RetireVenueBatchParams{Venue: p.Venue, Egress: p.Egress, Batch: p.Batch})
		return windowRows(n, 1, err)
	})
}

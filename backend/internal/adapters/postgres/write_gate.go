package postgres

import (
	"context"
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// CheckHedgeWrite fences both admission (OrderID zero) and the final
// confirmed claim. This must use the primary and a fresh transaction.
func (s *Store) CheckHedgeWrite(ctx context.Context, c hedge.Control, node string, p hedge.Permit) error {
	if !validHedgeWrite(c, node, p) {
		return ErrInvalid
	}
	return s.WithinFacts(ctx, func(f *Facts) error { return checkHedgeWrite(ctx, f.q, c, node, p) })
}

func validHedgeWrite(c hedge.Control, node string, p hedge.Permit) bool {
	return !c.Halted && c.Entity == p.Entity && p.Valid() && validKeys(c.ID, c.Writer, node) && c.Revision >= 1 && p.OrderID >= 0
}

func checkHedgeWrite(ctx context.Context, q *db.Queries, c hedge.Control, node string, p hedge.Permit) error {
	o := p.Order
	_, err := q.CheckHedgeWrite(ctx, db.CheckHedgeWriteParams{
		Entity: c.Entity, Command: c.ID, Revision: c.Revision, Writer: c.Writer, NodeID: node, Instrument: p.Instrument, TriggerRef: p.Trigger,
		OrderID: p.OrderID, ActionID: p.ControlID, Deadline: p.Deadline.UnixMicro(), Claimed: p.Claimed.UnixMicro(), RouteRevision: p.RouteRevision,
		Venue: o.Key.Venue, Account: o.Key.Account, ClientID: o.Key.ClientID, Side: string(o.Side), Qty: o.Quantity.String(), Price: o.Limit.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return venue.ErrUnavailable
	}
	return err
}

package postgres

import (
	"context"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// OriginalOrder is scoped before it is handed to a venue recovery adapter.
// No transaction or row lock remains open during the external lookup.
func (s *Store) OriginalOrder(entity string) func(context.Context, venue.Key) (venue.Order, error) {
	return func(ctx context.Context, k venue.Key) (venue.Order, error) {
		var o venue.Order
		err := s.WithinFacts(ctx, func(f *Facts) error {
			r, err := f.q.ReadOriginalOrder(ctx, db.ReadOriginalOrderParams{EntityID: entity, Venue: k.Venue, VenueAccount: k.Account, Pair: k.Pair, ClientOrderID: k.ClientID})
			if err != nil {
				return err
			}
			qty, e1 := amount.ParsePositive(r.Qty, amount.MaxScale)
			price, e2 := amount.ParsePositive(r.Price, amount.MaxScale)
			o = venue.Order{Key: k, Side: venue.Side(r.Side), Quantity: qty, Limit: price}
			if e1 != nil || e2 != nil || !validOrder(entity, o) {
				return ErrInvalid
			}
			return nil
		})
		if err != nil {
			return venue.Order{}, err
		}
		return o, nil
	}
}

package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// ObserveRouteStock applies one paired balance read atomically. Both assets
// share the same cut and CAS. A stale asset invalidates the whole observation.
func (s *Store) ObserveRouteStock(ctx context.Context, pair [2]Stock, expected int64) error {
	a, b := pair[0], pair[1]
	if a.Entity != b.Entity || a.Venue != b.Venue || a.Account != b.Account ||
		a.LedgerKey != b.LedgerKey || a.Asset >= b.Asset || !a.Observed.Equal(b.Observed) || !a.Expires.Equal(b.Expires) {
		return venue.ErrInvalid
	}
	return s.WithinFacts(ctx, func(f *Facts) error {
		for _, item := range pair {
			if _, err := f.ObserveStock(ctx, item, expected); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReserveRoute never hands the caller provisional facts on a commit error.
func (s *Store) ReserveRoute(ctx context.Context, req HedgeRequest) (HedgeResult, error) {
	var out HedgeResult
	if err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		out, err = f.ReserveHedge(ctx, req)
		return err
	}); err != nil {
		return HedgeResult{}, err
	}
	return out, nil
}

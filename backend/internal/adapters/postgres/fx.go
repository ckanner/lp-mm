package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
)

// BindFX attaches a freshly opened, policy-authorized market generation.
// An old connection and a new sender cannot reset another session's cursor.
func (s *Store) BindFX(ctx context.Context, b fx.Binding, generation int64) (int64, error) {
	if !b.Valid() || generation <= 0 {
		return 0, market.ErrInvalid
	}
	var next int64
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		next, err = f.q.BindFX(ctx, db.BindFXParams{Sender: b.Sender, Target: b.Target, Venue: b.Venue, Symbol: b.Pair, Generation: generation})
		return marketError(err)
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}

// RecordFX advances the expected inbound sequence, appends receipt metadata
// and publishes the matching full snapshot in a single committed transaction.
func (s *Store) RecordFX(ctx context.Context, e fx.Event) error {
	if !e.Valid() {
		return market.ErrInvalid
	}
	return s.WithinFacts(ctx, func(f *Facts) error {
		_, err := f.q.RecordFX(ctx, db.RecordFXParams{SequenceNo: e.Sequence, NextIn: e.Next, Kind: e.Kind,
			SentUs: e.SentAt.UnixMicro(), Venue: e.Venue, Symbol: e.Pair, Generation: e.Generation, Sender: e.Sender, Target: e.Target})
		if err != nil {
			return marketError(err)
		}
		switch e.Kind {
		case fx.Snapshot:
			b := e.Book()
			b.Origin = brokerOrigin
			_, err = f.publishBook(ctx, b)
			return err
		case fx.Logout:
			return f.q.CloseMarket(ctx, db.CloseMarketParams{Venue: e.Venue, Symbol: e.Pair, Generation: e.Generation})
		default:
			return nil
		}
	})
}

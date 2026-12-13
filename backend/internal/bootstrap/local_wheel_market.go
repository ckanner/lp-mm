package bootstrap

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Sample the remaining depth, not the startup template. A disconnected
// simulator gets a new PG generation. Never reuse a pre-disconnect quote.
func (w *localWheel) market(ctx context.Context) error {
	// A fill may already have consumed this book. A failed refresh
	// cannot make its previous price reusable at the next inventory cut.
	w.book.At = time.Time{}
	if w.reopen {
		id, err := w.db.OpenFeed(ctx, feed())
		if err != nil {
			return err
		}
		w.book = market.Snapshot{Session: id}
		w.reopen = false
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	depth, err := w.sim.Depth(ctx, symbol)
	if err != nil {
		return err
	}
	if len(depth.Bids) == 0 || len(depth.Asks) == 0 {
		// This finite venue has no replenishment feed. Expire its authority
		// explicitly while preserving original-ID query access.
		if err = w.db.CloseFeed(ctx, feed(), w.book.Session); err != nil {
			return err
		}
		w.stopped = true
		w.view.Store(nil)
		return nil
	}
	// A monotonic venue clock may lead a host clock which moved back.
	// Never backdate the changed levels. PG still rejects future cuts.
	if depth.At.After(at) {
		at = depth.At
	}
	b := market.Snapshot{Source: feed(), Session: w.book.Session, Version: w.book.Version + 1, At: at}
	for _, l := range depth.Bids {
		b.Bids = append(b.Bids, market.Level(l))
	}
	for _, l := range depth.Asks {
		b.Asks = append(b.Asks, market.Level(l))
	}
	if err = w.db.PublishBook(ctx, b); err != nil {
		// The commit outcome may be uncertain. Fence the old generation
		// before publishing any further sequence numbers.
		w.reopen = true
		return err
	}
	w.book = b
	return nil
}

func wheelWallet(wallets []venue.Balance) ([]postgres.Stock, error) {
	rows := balances()
	if len(wallets) != len(rows) {
		return nil, errIsolation
	}
	for i, wallet := range wallets {
		if wallet.Asset != rows[i].Asset || wallet.Frozen.Sign() != 0 || wallet.Available.Sign() < 0 {
			return nil, errIsolation
		}
		rows[i].Available = wallet.Available
	}
	return rows, nil
}

// A wallet refresh is allowed only outside a reservation/dispatch and after
// both ledger assets agree. Never turn a frozen or expected credit into cash.
func (w *localWheel) inventory(ctx context.Context) error {
	if w.stockAttempt != nil {
		applied, err := w.db.ConfirmStockPair(ctx, *w.stockAttempt, w.stockRevision)
		if err != nil {
			return err
		}
		if applied {
			// Recover only the CAS, never the lost observation's authority.
			w.stockRevision++
			w.stockAttempt = nil
		}
		// A still-committing transaction may be invisible at the read
		// cut. Retain its identity until a new CAS succeeds or supersedes it.
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	wallets, err := w.sim.Balances(ctx)
	if err != nil {
		return err
	}
	rows, err := wheelWallet(wallets)
	if err != nil {
		return err
	}
	err = w.db.change(ctx, func(ctx context.Context, f localFacts) error {
		if err := checkVenueLedger(ctx, f, rows); err != nil {
			return err
		}
		return observeLocal(ctx, f, rows, at, w.stockRevision)
	})
	if err != nil {
		if errors.Is(err, postgres.ErrCommitUnknown) {
			attempt := [2]postgres.Stock(rows)
			w.stockAttempt = &attempt
			w.view.Store(nil)
			w.checkStock = true
		}
		return err
	}
	w.stockAttempt = nil
	w.stockRevision++
	w.stockUntil = rows[0].Expires
	w.checkStock = false
	if !w.stopped && !w.lost.Load() {
		var s venueInventory
		s.visible.Store(&rows[1])
		in := s.desk(w.base)
		in.Live = map[market.Source]int64{feed(): w.book.Session}
		w.view.Store(&in)
	}
	return nil
}

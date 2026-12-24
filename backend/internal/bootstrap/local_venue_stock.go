package bootstrap

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Join an in-progress observation before acquiring a send permit. No
// inventory observation occurs between that permit and a reviewed fill.
// Never reuse the independent book counter for a stock CAS after a pause.
type venueInventory struct {
	mu       sync.Mutex
	revision int64
	frozen   bool
	reader   venue.AccountReader
	visible  atomic.Pointer[postgres.Stock]
}

// Desk.Snapshot can run inside an existing transaction. Never wait there
// for an observation holding another database connection. Issued views
// are immutable and the original authorization window can only shrink.
func (s *venueInventory) desk(in desk.Inputs) desk.Inputs {
	in.Observations = maps.Clone(in.Observations)
	x := in.Observations["USDT"]
	x.InventoryKnown, x.Inventory = false, amount.Decimal{}
	if stock := s.visible.Load(); stock != nil {
		x.InventoryKnown, x.Inventory = true, stock.Available
		if stock.Observed.After(x.At) {
			x.At = stock.Observed
		}
		if stock.Expires.Before(x.Until) {
			x.Until = stock.Expires
		}
	}
	in.Observations["USDT"] = x
	return in
}

func (s *venueInventory) freeze() *postgres.Stock {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frozen = true
	return s.visible.Swap(nil)
}

// No plan was created. Restore only the very same observation, including
// its original expiry. An uncertain commit must leave the view unknown.
func (s *venueInventory) restore(previous *postgres.Stock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visible.Store(previous)
	s.frozen = false
}

func (s *venueInventory) committed(rows []postgres.Stock) {
	s.revision++
	s.visible.Store(&rows[1])
}

func (v *venuePeer) observe(ctx context.Context, source localSource, at time.Time) error {
	s := &v.stock
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen {
		return nil
	}
	rows := balances()
	if s.reader != nil {
		var err error
		at = time.Now().UTC().Truncate(time.Microsecond)
		rows, err = venueBalances(ctx, s.reader)
		if err != nil {
			return err
		}
	}
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		return observeLocal(ctx, f, rows, at, s.revision)
	})
	if err == nil {
		s.committed(rows)
	}
	return err
}

// Only this isolated wallet has exactly one verified USDT hold.
// SQL deducts that same local hold. Add it once to prevent a double debit.
// Do not add unrelated frozen funds to the spendable amount at any venue.
func venueBalances(ctx context.Context, reader venue.AccountReader) ([]postgres.Stock, error) {
	wallets, err := reader.Balances(ctx)
	if err != nil {
		return nil, err
	}
	d := materials().SyntheticDeal
	if len(wallets) != 2 ||
		wallets[0] != (venue.Balance{Asset: "BTC", Available: fixed(d.Free[0])}) ||
		wallets[1] != (venue.Balance{Asset: "USDT", Available: fixed(d.Free[1]), Frozen: fixed(d.Held)}) {
		return nil, errIsolation
	}
	rows := balances()
	for i, w := range wallets {
		// Both operands were checked against the exact bounded amounts above.
		rows[i].Available, _ = w.Available.Add(w.Frozen)
	}
	return rows, nil
}

// A local read-only service scope, never linked to any browser identity.
// Compare the posted inventory with the independent simulation before
// recording its first post-review observation in the same transaction.
func checkVenueLedger(ctx context.Context, f venueFacts, rows []postgres.Stock) error {
	reader := ops.Operator{Entity: issuer, Actor: venueActor, Role: "ops-reader", Revision: 1, AllAccounts: true, AllParties: true, Grants: []string{"BALANCE_READ"}}
	page, err := f.ReadBalances(ctx, reader, books.BalanceQuery{Tab: "balances", Category: "VENUE"})
	if err != nil {
		return err
	}
	if page.Entity != issuer || page.Tab != "balances" || page.NextCursor != "" {
		return errIsolation
	}
	for _, s := range rows {
		matches := 0
		for _, line := range page.Items {
			if line.LedgerKey == s.LedgerKey && line.Currency == s.Asset {
				if line.Category != "VENUE" || line.Venue != s.Venue || line.Amount != s.Available.String() {
					return errIsolation
				}
				matches++
			}
		}
		if matches != 1 {
			return errIsolation
		}
	}
	return nil
}

func (v *venuePeer) confirm(ctx context.Context, source localSource, issuedMS int64) (string, error) {
	if v.sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 2, FillQueries: 1}) {
		return "", errIsolation
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	rows, err := venueBalances(ctx, v.sim)
	if err != nil {
		return "", err
	}
	s := &v.stock
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := false
	err = source.change(ctx, func(ctx context.Context, f localFacts) error {
		current, err := f.ExternalReview(ctx, issuer, v.sending.ExternalID)
		if err != nil || !v.reviewed(current) || current.LastReportAt.UnixMilli() > issuedMS || current.LastReportAt.After(at) {
			return err
		}
		if err = checkVenueLedger(ctx, f, rows); err != nil {
			return err
		}
		ok = true
		return observeLocal(ctx, f, rows, at, s.revision)
	})
	if err != nil {
		return "", err
	}
	if !ok {
		return "DENIED", nil
	}
	s.committed(rows)
	s.reader, s.frozen = v.sim, false
	v.next = ""
	if v.recon != nil {
		v.recon.started = true
		v.next, v.afterMS = "RECON_CUT", time.Now().UnixMilli()
	}
	return "CHECKED", nil
}

package bootstrap

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// What the one venue account needs to hedge and to agree with the ledger. The
// testnet worker uses it in every build, the simulated venue only in its own.
const venueActor = "local-venue"

type wheelFacts interface {
	LockPosition(context.Context, risk.Key) (risk.Position, error)
	ReserveHedge(context.Context, postgres.HedgeRequest) (postgres.HedgeResult, error)
	ExecutionState(context.Context, string) (hedge.Control, error)
	WithdrawHedge(context.Context, hedge.Intent, string, string) (postgres.Result, error)
}

func (s localStore) decide(ctx context.Context, run func(wheelFacts) error) error {
	return s.WithinFacts(ctx, func(f *postgres.Facts) error { return run(f) })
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

type probeReader struct{ venue.OrderLookup }

func wheelKey() risk.Key { return risk.Key{Entity: issuer, Instrument: symbol} }

// A local read-only service scope, never linked to any browser identity.
// Compare the posted inventory with the balances of the venue account before
// recording their observation in the same transaction.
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

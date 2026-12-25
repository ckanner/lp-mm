//go:build simulation

package bootstrap

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// The simulated venue, its rehearsals and everything that serves only them
// exist in the test program alone, which is built with the tag simulation. What
// a release does in their place is in release.go.

// Not even the test program has a price, balance, payment or address of its own.
// The harness links them in for a disposable installation (scripts/local_demo.py),
// next to the origin under which its book is stored.
var syntheticBook string

func syntheticMode() bool { return syntheticBook != "" && market.SyntheticOrigin != "" }

type simulatedSites struct {
	wheel   *localWheel
	observe func(string, string, ops.Signal) bool
	version int64
}

type simulatedInput struct {
	// rehearsal is set only by the harness. It alone brings payment proofs.
	rehearsal bool
	peer      *materialPeer
}

type syntheticMaterials struct {
	SyntheticBids, SyntheticAsks    []string
	SyntheticPeg                    string
	SyntheticStock                  [2]string
	SyntheticVenue, SyntheticWallet string
	SyntheticDeal                   rehearsedDeal
}

// rehearsedDeal is the one customer order of the scripted rehearsals, its hedge
// and the partial reply of the simulated venue.
type rehearsedDeal struct {
	Lot, Spot, Price, Cost, Amount, Delivered string
	Filled, Open, Spent, Held                 string
	Free                                      [2]string
	Stated                                    string
}

// Empty for malformed input. An empty amount never validates.
func materials() (m syntheticMaterials) {
	_ = json.Unmarshal([]byte(syntheticBook), &m)
	return m
}

// The directory names the harness's venue only when its book is complete.
func syntheticName() string {
	if !syntheticMode() {
		return ""
	}
	return materials().SyntheticVenue
}

func syntheticStock() [2]string { return materials().SyntheticStock }

func (x *localScenario) prepareRehearsal() error {
	if x.rehearsal = syntheticMode(); !x.rehearsal {
		return nil
	}
	return x.prepare([]registry.Command{wallet()})
}

func (x *localScenario) rehearse(ctx context.Context, f localFacts, at time.Time) error {
	if !x.rehearsal {
		return nil
	}
	// Statements use the next whole millisecond. Let the DB clock cross
	// that boundary before import. The DB still rejects any future proof.
	time.Sleep(time.Millisecond)
	return x.preloadStatements(ctx, f, at)
}

func (r persistentService) syntheticInventory() localJob {
	return localJob{period: 5 * time.Second, work: r.publishPersistent}
}

// A malformed book yields empty levels, which publication refuses.
func localBook(session, version int64, at time.Time) market.Snapshot {
	raw := materials()
	levels := func(rows []string) []market.Level {
		var out []market.Level
		for _, row := range rows {
			price, quantity, _ := strings.Cut(row, ":")
			out = append(out, market.Level{Price: fixed(price), Quantity: fixed(quantity)})
		}
		return out
	}
	bid, ask, _ := strings.Cut(raw.SyntheticPeg, ":")
	return market.Snapshot{Source: feed(), Origin: market.SyntheticOrigin, Session: session, Version: version, At: at,
		Bids: levels(raw.SyntheticBids), Asks: levels(raw.SyntheticAsks),
		Peg: market.Peg{Bid: fixed(bid), Ask: fixed(ask), At: at, Until: at.Add(time.Minute), Version: version, Sources: market.SyntheticOrigin}}
}

// A persistent simulator renews the last observed amounts, never the original
// funding. A mismatched pair, stale CAS or required external refresh fails
// closed. Spending remains subject to locked balances and outstanding holds.
const persistentInventory = `SELECT b.revision,trim_scale(b.available)::text,trim_scale(q.available)::text,clock_timestamp(),
 (SELECT halted FROM execution_controls WHERE entity_id=b.entity_id ORDER BY revision DESC LIMIT 1)
 FROM hedge_inventory b JOIN hedge_inventory q USING(entity_id,venue,venue_account,ledger_key,revision)
 WHERE b.entity_id=$1 AND b.venue=$2 AND b.venue_account=$3 AND b.ledger_key=$4
 AND b.asset=$5 AND q.asset=$6 AND NOT b.refresh_required AND NOT q.refresh_required`

func (r persistentService) publishPersistent(ctx context.Context, _ time.Time) error {
	var now time.Time
	pair := balances()
	var revision int64
	var halted bool
	var amounts [2]string
	err := pgx.BeginTxFunc(ctx, r.db.trading, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		b := pair[0]
		return tx.QueryRow(ctx, persistentInventory, b.Entity, b.Venue, b.Account, b.LedgerKey, b.Asset, pair[1].Asset).Scan(&revision, &amounts[0], &amounts[1], &now, &halted)
	})
	// A simulated refresh would otherwise invalidate a signed approval
	// every five seconds. Never freeze real venue observations.
	if err != nil || halted {
		return err
	}
	for i, v := range amounts {
		pair[i].Available, err = amount.Parse(v, amount.MaxScale)
		if err != nil || pair[i].Available.Sign() < 0 || revision < 1 {
			return errIsolation
		}
	}
	at := now.UTC().Truncate(time.Microsecond)
	if err = r.source.change(ctx, func(c context.Context, f localFacts) error { return observeLocal(c, f, pair, at, revision) }); err != nil {
		return err
	}
	return r.source.PublishBook(ctx, localBook(r.inputs.Live[feed()], revision+1, at))
}

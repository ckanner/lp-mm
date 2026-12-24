package bootstrap

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// synthetic is accepted as a market only by a binary that carries its own book.
const synthetic = "synthetic"

// No price, balance, payment or address is compiled into the program. The test
// harness links them in for a disposable installation (scripts/local_demo.py),
// next to the origin under which its book is stored. Both stay empty in every
// release, which deploy/release.py checks in the built file.
var syntheticBook string

func syntheticMode() bool { return syntheticBook != "" && market.SyntheticOrigin != "" }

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

// Empty in a release and for malformed input. An empty amount never validates.
func materials() (m syntheticMaterials) {
	_ = json.Unmarshal([]byte(syntheticBook), &m)
	return m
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

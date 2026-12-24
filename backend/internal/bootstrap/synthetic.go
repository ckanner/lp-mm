package bootstrap

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// synthetic is accepted as a market only by a binary that carries its own book.
const synthetic = "synthetic"

// No price is compiled into the program. The test harness links one in for a
// disposable installation (scripts/local_demo.py), next to the origin under
// which it is stored. Both stay empty in every release, which
// deploy/release.py checks in the built file.
var syntheticBook string

func syntheticMode() bool { return syntheticBook != "" && market.SyntheticOrigin != "" }

// A malformed book yields empty levels, which publication refuses.
func localBook(session, version int64, at time.Time) market.Snapshot {
	var raw struct {
		SyntheticBids, SyntheticAsks []string
		SyntheticPeg                 string
	}
	_ = json.Unmarshal([]byte(syntheticBook), &raw)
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

package postgres

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// routeBook is private to the snapshot reader. Raw market data never enters
// a checkup fingerprint, rule result, cursor or diagnostic message.
type routeBook struct {
	Route                                                           checkup.Route
	WithinDepth, Stock                                              bool
	Source                                                          board.Source
	UntilUS, Revision, Generation, SequenceNo, OpenedUS, CapturedUS int64
	Definition, Levels                                              json.RawMessage
}

// The caller has selected the exact approved source at its own cut. Only a
// managed quote applies the fee to the book; hedge offers carry it separately.
func prepareQuoteBook(r *board.Runtime, s board.Source, b *market.Snapshot, us int64) bool {
	return r.Fence(s, b, us) && s.Charge(b)
}

func (c routeBook) inspect(us int64) (usable, invalid bool) {
	if c.Revision <= 0 || c.OpenedUS <= 0 || c.Route.Disabled {
		return false, false
	}
	b, err := decodeMarketBook(market.Source{Venue: c.Route.Venue, Pair: c.Route.Pair}, db.ReadMarketBookRow{
		Revision: c.Revision, Generation: c.Generation, SequenceNo: c.SequenceNo,
		CapturedUs: c.CapturedUS, OpenedUs: c.OpenedUS, DbTime: us, Definition: c.Definition, Levels: c.Levels,
	})
	if err != nil {
		return false, errors.Is(err, market.ErrInvalid)
	}
	// The view has already selected the active approval. Fence also intersects
	// its expiry with the feed's expiry and the selected schedule's deadline.
	authority := board.Runtime{Approval: board.Approval{UntilUS: c.UntilUS}}
	// As in lockBooks, a spot route needs a registered spending side.
	// FX legs instead draw on broker limits. This configuration check does
	// not promise that either amount is sufficient for a particular order.
	base, _, _ := strings.Cut(c.Route.Pair, "/")
	_, fiatErr := amount.FiatScale(base)
	return (fiatErr == nil || c.Stock) && c.WithinDepth && c.Source.Account == c.Route.Account && c.Source.Inventory == c.Route.Inventory && prepareQuoteBook(&authority, c.Source, &b, us), false
}

// A missing or malformed book can only take a route out of service. Return
// fatal decoder errors separately, keyed to the exact route in lockBooks.
// Each customer's policy then determines whether it can select that route.
func checkRouteBooks(routes []checkup.Source, books []json.RawMessage, us int64) checkup.BookFailures {
	var invalid checkup.BookFailures
	fees := map[market.Source]string{}
	for _, raw := range books {
		var c routeBook
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		live, bad := c.inspect(us)
		if bad {
			invalid = append(invalid, checkup.BookFailure{Route: c.Route, Stock: c.Stock})
		} else if live {
			fees[market.Source{Venue: c.Source.Venue, Pair: c.Source.Instrument}] = c.Source.FeeRate
		}
	}
	for i := range routes {
		r := &routes[i]
		rate, ok := fees[market.Source{Venue: r.Venue, Pair: r.Instrument}]
		r.Available = r.Available && r.Enabled && ok && rate == r.FeeRate
	}
	return invalid
}

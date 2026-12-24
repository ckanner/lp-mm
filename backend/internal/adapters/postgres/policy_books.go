package postgres

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// routeBook is private to the snapshot reader. Raw market data never enters
// a checkup fingerprint, rule result, cursor or diagnostic message.
type routeBook struct {
	Route                                                           checkup.Route
	WithinDepth                                                     bool
	Stock                                                           map[string]string
	Source                                                          board.Source
	UntilUS, Revision, Generation, SequenceNo, OpenedUS, CapturedUS int64
	Definition, Levels                                              json.RawMessage
}

// The caller has selected the exact approved source at its own cut. Only a
// managed quote applies the fee to the book; hedge offers carry it separately.
func prepareQuoteBook(r *board.Runtime, s board.Source, b *market.Snapshot, us int64) bool {
	return r.Fence(s, b, us) && s.Charge(b)
}

func (c routeBook) decode(us int64) (market.Snapshot, error) {
	if c.Revision <= 0 || c.OpenedUS <= 0 || c.Route.Disabled {
		return market.Snapshot{}, market.ErrUnavailable
	}
	return decodeMarketBook(market.Source{Venue: c.Route.Venue, Pair: c.Route.Pair}, db.ReadMarketBookRow{
		Revision: c.Revision, Generation: c.Generation, SequenceNo: c.SequenceNo,
		CapturedUs: c.CapturedUS, OpenedUs: c.OpenedUS, DbTime: us, Definition: c.Definition, Levels: c.Levels,
	})
}

func (c routeBook) inspect(us int64) (usable, invalid bool) {
	b, err := c.decode(us)
	if err != nil {
		return false, errors.Is(err, market.ErrInvalid)
	}
	// The view has already selected the active approval. Fence also intersects
	// its expiry with the feed's expiry and the selected schedule's deadline.
	authority := board.Runtime{Approval: board.Approval{UntilUS: c.UntilUS}}
	if !c.WithinDepth || c.Source.Account != c.Route.Account || c.Source.Inventory != c.Route.Inventory || !prepareQuoteBook(&authority, c.Source, &b, us) {
		return false, false
	}
	// The spot hedge spends base at bids for a customer sell, quote
	// at (fee-adjusted) asks for a buy. At least one side must retain
	// depth. FX uses separate broker limits supplied only at quote time.
	base, quote, _ := strings.Cut(c.Route.Pair, "/")
	_, fiatErr := amount.FiatScale(base)
	return fiatErr == nil || c.hasDepth(b, base, false) || c.hasDepth(b, quote, true), false
}

func (c routeBook) hasDepth(b market.Snapshot, asset string, quote bool) bool {
	// A registered but unusable side is null in the private snapshot.
	free, _ := amount.Parse(c.Stock[asset], amount.MaxScale)
	_, ok := orders.LimitBook(b, free, quote)
	return ok
}

// quotePrices is the dollar price of one unit of each base at the cut, taken
// from the asks of the retained live books and the USDT/USD range beside them.
// The highest source wins. An asset without a current price is absent.
func quotePrices(books []json.RawMessage, us int64) map[string]amount.Decimal {
	prices := map[string]amount.Decimal{}
	raise := func(asset string, m risk.Mark) {
		if m.Short.Cmp(prices[asset]) > 0 {
			prices[asset] = m.Short
		}
	}
	for _, raw := range books {
		var c routeBook
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		b, err := c.decode(us)
		if err != nil {
			continue
		}
		base, quote, _ := strings.Cut(b.Pair, "/")
		if m, ok := liveMark(b, us); ok {
			raise(base, m)
			if quote == "USDT" {
				raise(quote, risk.Mark{Short: b.Peg.Ask})
			}
		}
	}
	return prices
}

// liveMark is the dollar mark of a book that is itself still live. Its USDT/USD
// range ends on its own clock.
func liveMark(b market.Snapshot, us int64) (risk.Mark, bool) {
	m, ok := orders.BookMark(b)
	return m, ok && (!strings.HasSuffix(b.Pair, "/USDT") || time.UnixMicro(us).Before(b.Peg.Until))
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
			invalid = append(invalid, checkup.BookFailure{Route: c.Route, Stock: len(c.Stock) > 0})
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

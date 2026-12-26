package postgres

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func TestQuoteRejectionCodes(t *testing.T) {
	spot := liveRoute{source: market.Source{Venue: "alpha", Pair: "BTC/USDT"}, expired: true}
	fx := liveRoute{source: market.Source{Venue: "broker", Pair: "EUR/USD"}}
	other := liveRoute{source: market.Source{Venue: "beta", Pair: spot.source.Pair}}
	routes := []liveRoute{spot, fx}
	stale := missingRoute(spot.source.Pair, routes)
	if !errors.Is(stale, orders.ErrUnavailable) || stale.Error() != orders.ErrUnavailable.Error() || desk.Rejection(stale) != "NO_QUOTE" {
		t.Fatal("audit detail leaked into public rejection")
	}
	for _, tc := range []struct {
		task desk.Task
		err  error
		code string
	}{
		{desk.Quote, stale, "QUOTE_BOOK_STALE"},
		{desk.Quote, missingRoute(fx.source.Pair, routes), "QUOTE_NO_ROUTE"},
		{desk.Quote, missingRoute(spot.source.Pair, append(routes, other)), "QUOTE_NO_ROUTE"},
		{desk.Place, stale, "NO_QUOTE"},
		{desk.Override, stale, "NO_QUOTE"},
		{desk.Quote, orders.ErrClosed, "QUOTE_MARKET_CLOSED"},
		{desk.Place, orders.ErrClosed, "MARKET_CLOSED"},
		{desk.Quote, orders.ErrExpired, "QUOTE_EXPIRED"},
		{desk.Quote, orders.ErrLimit, "LIMIT_EXCEEDED"},
		{desk.Quote, errors.New("QUOTE_BOOK_STALE"), ""},
		{desk.Quote, quoteRefusal{orders.ErrUnavailable, "UNRECOGNIZED"}, "NO_QUOTE"},
		{desk.Quote, errors.Join(orders.ErrUnavailable, errors.New("arbitrary detail")), "NO_QUOTE"},
	} {
		if got := rejectionCode(tc.task, tc.err); got != tc.code {
			t.Fatalf("task %v got %q want %q", tc.task, got, tc.code)
		}
	}
}

func TestQuoteRejectionFacts(t *testing.T) {
	m := orderFixture(t)
	check := func(steps []sqlStep, want error, code string) {
		t.Helper()
		orderRun(t, steps, func(f *Facts) error {
			_, err := f.RequestQuote(t.Context(), m.scope, m.req)
			if got := rejectionCode(desk.Quote, err); got != code || !errors.Is(err, want) || err.Error() != want.Error() {
				t.Fatalf("got %q want %q, public %v", got, code, err)
			}
			return err
		}, want)
	}
	ctrl := m.scope.Controls[m.source.Pair]
	ctrl.Halted = true
	m.scope.Controls[m.source.Pair] = ctrl
	check(untilStep(m.gates(), "OtherRiskPositions"), orders.ErrUnavailable, "NO_QUOTE")
	ctrl.Halted = false
	ctrl.Until = sampleTime
	m.scope.Controls[m.source.Pair] = ctrl
	check(untilStep(m.gates(), "OtherRiskPositions"), orders.ErrUnavailable, "QUOTE_RISK_VALUATION")
	// A conversion is noted beside the decision and never stops it.
	m = orderFixture(t)
	holding := func(pair string) []sqlStep {
		steps := m.gates()
		return append(steps[:len(steps)-1], rowOf("OtherRiskPositions", [][]any{{pair, "-0.01"}}))
	}
	orderRun(t, append(holding(market.StableDollar), rowOf("CreateQuote", "Q1"), countOf("OrderAudit", 1)), func(f *Facts) error {
		_, err := f.RequestQuote(t.Context(), m.scope, m.req)
		return err
	}, nil)
	// Any other position without a market does. Only the quote stops, with the
	// reason in the audit.
	check(holding("ETH/USDT"), orders.ErrUnavailable, "QUOTE_RISK_VALUATION")
	m = orderFixture(t)
	m.req.Quantity = "4"
	check(m.gates(), orders.ErrUnavailable, "QUOTE_DIRECTION_LIMIT")
	m.req.Quantity = "2" // Ladder ends at 1, direction grant ends at 3.
	check(m.gates(), orders.ErrUnavailable, "NO_QUOTE")
	// Nothing values a euro without its own live rate. A number in a signed
	// file is no substitute, so no book is read and no credit is taken.
	m = orderFixture(t)
	m.req.Pair = "BTC/EUR"
	m.product.FX, m.product.Settlement.PermitAnchor = "EUR/USD", true
	m.product.Settlement.Rate, m.product.Settlement.Lower, m.product.Settlement.Upper = "1", "0.99", "1.01"
	m.product.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: orderUS - 1, End: orderUS + 1000000}}}
	steps := m.gates()
	steps[2].values[2], steps[2].values[3] = int64(1), true
	leg := slices.Concat(orderPosition(), []sqlStep{rowOf("PendingHedges", "0", "0")})
	at := slices.IndexFunc(steps, func(x sqlStep) bool { return x.name == "LockHedgeSource" })
	steps = slices.Concat(steps[:at], leg, untilStep(steps[at:], "SettlementHeld"))
	check(steps, orders.ErrUnavailable, "QUOTE_RISK_VALUATION")
	frame, _ := frameFixture(t)
	withPolicy := func() []sqlStep {
		steps := m.gates()
		for _, s := range steps {
			if s.name == "LockRiskPosition" || s.name == "LockQuoteGuard" {
				s.values[len(s.values)-1] = string(asJSON(frame.Profile))
			}
		}
		return steps
	}
	// The generation is fresh under the feed TTL, but the independently
	// approved trading TTL ends exactly at the database decision time.
	m = orderFixture(t)
	frame.Profile.Sources[0].TTLMS = "500"
	steps = untilStep(withPolicy(), "HedgeFreeStock")
	row := steps[len(steps)-1]
	if row.name != "ReadMarketBook" {
		t.Fatal(row.name)
	}
	row.values[3] = sampleTime.Add(-500 * time.Millisecond).UnixMicro()
	row.values[4] = row.values[3]
	check(append(steps, rowOf("OtherRiskPositions")), orders.ErrUnavailable, "QUOTE_BOOK_STALE")
	row.values[3] = orderUS + 1 // Not yet valid is not an expired frame.
	check(append(steps, rowOf("OtherRiskPositions")), orders.ErrUnavailable, "QUOTE_NO_ROUTE")
}

// Expiry on one source must not veto a second live source for the same leg.
func TestQuoteRejectionFallback(t *testing.T) {
	m := orderFixture(t)
	backup := market.Source{Venue: "beta", Pair: m.source.Pair}
	routes := []liveRoute{
		{source: m.source, session: 7, spending: "USDT", quote: true},
		{source: backup, session: 7, spending: "USDT", quote: true},
	}
	old := orderBook()
	old.values[3] = sampleTime.Add(-time.Second).UnixMicro()
	old.values[4] = old.values[3]
	runSQL(t, []sqlStep{old, orderBook(), rowOf("HedgeFreeStock", "10000", nextHour)}, func(f *Facts) error {
		books, err := f.readBooks(t.Context(), m.scope, routes, sampleTime)
		if !routes[0].expired || routes[1].expired || len(books) != 1 || books[0].Source != backup {
			t.Fatal("expired primary affected an independent live source")
		}
		return err
	}, nil)
}

// A stable product has no spot book. Its own upper price bounds the ladder.
func TestAnchorLadderPrice(t *testing.T) {
	m := orderFixture(t)
	g := orderGate{authority: &board.Runtime{Approval: board.Approval{Marks: []board.Mark{{Pair: m.source.Pair, BufferBPS: "0"}}}},
		stable: catalog.Observation{Price: decimalValue(t, "0.9"), High: decimalValue(t, "1.1")}}
	g.At, g.Policy, g.Plan.Pair = sampleTime, m.policy, m.source.Pair
	g.Limits.Currency, g.Limits.Single = "USD", "1.1"
	if !g.withinSingle() {
		t.Fatal("ladder at the limit refused")
	}
	g.Limits.Single = "1"
	if g.withinSingle() {
		t.Fatal("ladder valued at the lower price")
	}
}

func TestAllLegControlsBeforePortfolio(t *testing.T) {
	m := orderFixture(t)
	first := riskInput(t)
	second := first
	second.Position.Instrument = "EUR/USD"
	controls := m.scope.Controls
	stale := controls[m.source.Pair]
	stale.Window.Key = second.Position.Key
	stale.Until = sampleTime
	controls[second.Position.Instrument] = stale
	g := orderGate{controls: controls, Gate: orders.Gate{At: sampleTime,
		Controls: map[string]risk.Input{m.source.Pair: first, second.Position.Instrument: second}}}
	check := func(want string) {
		t.Helper()
		orderRun(t, nil, func(f *Facts) error {
			err := f.prepareControls(t.Context(), &g, nil)
			if got := rejectionCode(desk.Quote, err); got != want {
				t.Fatal(got, want)
			}
			return err
		}, orders.ErrUnavailable)
	}
	check("QUOTE_RISK_VALUATION")
	// The coin's own observation has a clock too. At its end a conversion is
	// unpriced, whatever the product itself settles in. That does not concern the
	// institutions: only a position of their own without a price stops them.
	coin := orderGate{controls: m.scope.Controls, observations: m.scope.Observations, Gate: orders.Gate{At: sampleTime, Controls: map[string]risk.Input{m.source.Pair: first}}}
	o := coin.observations["USDT"]
	for _, x := range [][2]time.Time{{sampleTime.Add(-time.Second), sampleTime}, {sampleTime.Add(time.Microsecond), sampleTime.Add(time.Second)}} {
		o.At, o.Until = x[0], x[1]
		coin.observations["USDT"] = o
		for held, want := range map[string]string{market.StableDollar: "", "ETH/USD": "QUOTE_RISK_VALUATION"} {
			var fails error
			if want != "" {
				fails = orders.ErrUnavailable
			}
			orderRun(t, []sqlStep{rowOf("OtherRiskPositions", [][]any{{held, "1"}})}, func(f *Facts) error {
				err := f.prepareControls(t.Context(), &coin, nil)
				if got := rejectionCode(desk.Quote, err); got != want || coin.marks[market.StableDollar].Valid() {
					t.Fatal(held, got)
				}
				return err
			}, fails)
		}
	}
	// Until then the conversion has its price, and only under its own pair.
	o.At, o.Until = sampleTime, sampleTime.Add(time.Microsecond)
	coin.observations["USDT"] = o
	orderRun(t, []sqlStep{rowOf("OtherRiskPositions", [][]any{{market.StableDollar, "1"}})}, func(f *Facts) error {
		err := f.prepareControls(t.Context(), &coin, nil)
		if got := coin.marks[market.StableDollar]; !got.Valid() || got.Long != o.Price || got.Short != o.High {
			t.Fatal(got)
		}
		return err
	}, nil)
	halted := controls[m.source.Pair]
	halted.Halted = true
	controls[m.source.Pair] = halted
	check("NO_QUOTE")
}

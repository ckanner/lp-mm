//go:build integration

package integration

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// The gate runs on a USDT/USD range read before the transaction. The lease
// reads it again from the committed book just before the commit. Everything
// else about these quotes and orders is in order.
func TestPegLease(t *testing.T) {
	ctx := t.Context()
	d, _ := opsSchema(t) // The lease also asks for confirmed hedges.
	extendSchema(t, d, "00011_identity")
	s, _ := configureOrders(t, d)
	buyer := consoleClient()
	buyer.Role = id.Customer
	user := consoleSubject(t, d, buyer, true)
	ticket := user.login(t)
	dealer := consoleSubject(t, d, id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: buyer.Accounts}, true)
	dealerTicket := dealer.login(t)
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	generation := s.Live[src]
	trading := postgres.Desk{Trading: postgres.New(d.a), LeasedFeed: &src, Snapshot: func(string) desk.Inputs {
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls}
	}}
	// This session plays the worker which owns the feed.
	execute(t, d.b, "SELECT pg_advisory_lock(7101072)")
	execute(t, d.b, "SELECT pg_advisory_lock($1::bigint)", -generation)

	version := int64(1)
	publish := func(bid, ask string, at, until time.Duration) {
		t.Helper()
		version++
		now := orderClock(t, d)
		b := market.Snapshot{Origin: market.SyntheticOrigin, Source: src, Session: generation, Version: version, At: now,
			Bids: []market.Level{{Price: units(t, "69990"), Quantity: units(t, "1")}}, Asks: []market.Level{{Price: units(t, "70000"), Quantity: units(t, "1")}}}
		if bid != "" {
			b.Peg = market.Peg{Bid: units(t, bid), Ask: units(t, ask), At: now.Add(at), Until: now.Add(until), Version: version, Sources: "kraken"}
		}
		requireOK(t, postgres.New(d.a).PublishBook(ctx, b))
	}
	quote := desk.Input{Task: desk.Quote, Target: buyer.Account, Quote: orders.Request{Pair: src.Pair, Side: "BUY", Quantity: "0.05"}}
	run := func(in desk.Input, want error) desk.Output {
		t.Helper()
		who, pass := user, ticket
		if in.Task == desk.LadderView || in.Task == desk.Override {
			who, pass = dealer, dealerTicket
		}
		r := who.request
		r.RequestID = rand.Text()
		out, err := trading.Run(ctx, r, who.Rules, pass, in)
		if !errors.Is(err, want) || want != nil && desk.Rejection(err) != "NO_QUOTE" {
			t.Fatalf("task %v: want %v, got %v", in.Task, want, err)
		}
		return out
	}
	const minute = time.Minute
	publish("0.9988", "0.9989", 0, minute)
	q := run(quote, nil).Quote
	place := desk.Input{Task: desk.Place, Target: buyer.Account, Reference: "peg-1", Intent: orders.Intent{ClientOrderID: "peg-1", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}}
	// The trader's ladder and a manual price depend on the same range.
	ladder := desk.Input{Task: desk.LadderView, Target: buyer.Account, Quote: orders.Request{Pair: src.Pair, Quantity: "0.05"}}
	manual := func(quote string) desk.Input {
		return desk.Input{Task: desk.Override, Target: buyer.Account, Manual: orders.Override{QuoteID: quote, Quantity: "0.05", Price: "70050", Reason: "requested"}}
	}
	if v := run(ladder, nil).Ladder; len(v.Buy) == 0 || len(v.Sell) == 0 {
		t.Fatal("no ladder while the range is usable", v)
	}
	for _, tc := range []struct {
		name, bid, ask string
		at, until      time.Duration
	}{
		{"every source lost", "", "", 0, 0}, {"expired", "0.9988", "0.9989", -minute, -time.Microsecond},
		{"below the band", "0.9949", "0.9989", 0, minute}, {"above the band", "0.9988", "1.0051", 0, minute},
	} {
		publish(tc.bid, tc.ask, tc.at, tc.until)
		t.Log(tc.name)
		run(quote, orders.ErrUnavailable)
		if v := run(ladder, orders.ErrUnavailable).Ladder; len(v.Buy) != 0 || len(v.Sell) != 0 {
			t.Fatal("prices beside the refusal", v)
		}
		run(manual(q.QuoteID), orders.ErrUnavailable)
		run(place, orders.ErrUnavailable)
	}
	expect(t, d.b, "(SELECT count(*) FROM order_quotes)=1 AND NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM customer_trades)")
	publish("0.995", "1.005", 0, minute)
	run(ladder, nil)
	if base := run(quote, nil).Quote; run(manual(base.QuoteID), nil).Quote.QuoteID == base.QuoteID {
		t.Fatal("the manual price replaced its quote")
	}
	done := run(place, nil).Receipt
	// A committed order is answered from its receipt whatever the rate does.
	publish("", "", 0, 0)
	if again := run(place, nil).Receipt; !again.Replay || again.OrderID != done.OrderID || done.OrderID == "" {
		t.Fatal(done, again)
	}

	visible := func(want bool) {
		t.Helper()
		expect(t, d.b, "EXISTS(SELECT FROM ("+postgres.LeasedMarketHeads()+") h WHERE h.venue='alpha' AND h.generation=$1)=$2", generation, want)
	}
	visible(true)
	t.Cleanup(func() { market.SyntheticOrigin = "fixture" })
	market.SyntheticOrigin = ""
	visible(false) // A release does not read the book of a test installation.
	for origin, want := range map[string]bool{`'"local"'`: false, `'""'`: false, `'null'`: false, `'"multi"'`: false, `'"kraken"'`: true} {
		execute(t, d.a, "UPDATE market_books SET levels=jsonb_set(levels,'{Origin}',"+origin+")")
		visible(want)
	}
	execute(t, d.a, "UPDATE market_books SET levels=levels-'Origin'")
	visible(false)
}

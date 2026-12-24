//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (d *boardBench) depthState(t *testing.T, blocked bool) {
	t.Helper()
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	route := false
	for _, v := range report.Items {
		if v.Code == "NO_ROUTE" && v.Severity == "RED" && v.Instrument == btcRisk.Instrument {
			route = true
		}
	}
	if route != blocked || report.Complete == blocked {
		t.Errorf("CHK-03: blocked=%t, NO_ROUTE=%t, complete=%t, red=%d", blocked, route, report.Complete, report.Red)
	}
	a := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if len(a) != 1 || len(a[0].Legs) != 1 || a[0].Blocked != blocked || a[0].Legs[0].Blocked != blocked || (len(a[0].Legs[0].Venues) == 0) != blocked {
		t.Errorf("VIEW-03: blocked=%t, got %+v", blocked, a)
	}
}

// SQL bounds raw data by feed depth. Exceeding a narrower customer cap
// never permits a quote, but the decoder still needs the bounded feed.
func (d *boardBench) boundedRouteBooks(t *testing.T, withinDepth, withLevels bool) {
	t.Helper()
	q := db.New(d.a)
	check, e := q.InspectSettings(t.Context(), d.op.Entity)
	requireOK(t, e)
	pair, e := q.PolicyBoardFrame(t.Context(), db.PolicyBoardFrameParams{Entity: d.op.Entity, PairDepth: true})
	requireOK(t, e)
	for _, raw := range [][]byte{check.Snapshot, pair.Snapshot} {
		var snap struct {
			RouteBooks []struct {
				WithinDepth bool
				Levels      json.RawMessage
			}
		}
		requireOK(t, json.Unmarshal(raw, &snap))
		if len(snap.RouteBooks) != 1 || snap.RouteBooks[0].WithinDepth != withinDepth {
			t.Fatalf("within signed depth expected=%t", withinDepth)
		}
		levels := snap.RouteBooks[0].Levels
		if (len(levels) > 0 && string(levels) != "null") != withLevels {
			t.Fatalf("bounded raw levels expected=%t", withLevels)
		}
	}
}

func TestBoardDepthStock(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	d.depthState(t, false)
	execute(t, d.a, "DELETE FROM hedge_inventory WHERE entity_id='issuer' AND venue='alpha'")
	d.depthState(t, true)
	for _, side := range []string{"BUY", "SELL"} {
		orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: side}, orders.ErrUnavailable)
	}
}

func TestBoardDepthSignal(t *testing.T) {
	d := boardSetup(t)
	calendar := d.approval.Sources[0].Schedules
	selected := calendar["normal"]
	calendar["full"] = selected
	id := ops.ResourceID("issuer", "SCHEDULE", "", "", btcRisk.Instrument+"@alpha@demo")
	d.approval.Choices[id] = []string{"normal", "full", "pause"}
	selected.MaxLevels = 1
	calendar["normal"] = selected
	requireOK(t, d.importPolicy(t, d.approval))
	orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	d.boundedRouteBooks(t, false, true)
	d.depthState(t, true)

	// Switching only the selected schedule changes the effective cap. A
	// separate, still-open alternative must not re-enable a paused route.
	d.edit(t, "SCHEDULE", "full", true)
	d.depthState(t, false)
	orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	d.edit(t, "SCHEDULE", "pause", true)
	d.depthState(t, true)
	d.edit(t, "SCHEDULE", "normal", true)
	d.depthState(t, true)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 2, "69990", [2]string{"70000", "1"})
	d.depthState(t, false)
	orderQuote(t, d.database, d.scope, orders.Request{Pair: key.Pair, Side: "BUY"}, nil)
	d.edit(t, "SOURCE_ENABLED", "false", true)
	d.depthState(t, true)
	d.edit(t, "SOURCE_ENABLED", "true", true)
	d.depthState(t, false)
}

func TestBoardDepthSides(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	calendar := d.approval.Sources[0].Schedules
	selected := calendar["normal"]
	selected.MaxLevels = 1
	calendar["normal"] = selected
	requireOK(t, d.importPolicy(t, d.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	store := postgres.New(d.a)
	bid := market.Level{Price: units(t, "69990"), Quantity: units(t, "1")}
	ask := market.Level{Price: units(t, "70000"), Quantity: units(t, "1")}
	book := market.Snapshot{Origin: market.SyntheticOrigin, Peg: evenPeg(t, orderClock(t, d.database)), Source: key, Session: d.scope.Live[key], Version: 2, At: orderClock(t, d.database), Asks: []market.Level{ask}, Bids: []market.Level{bid, {Price: units(t, "69980"), Quantity: bid.Quantity}}}
	requireOK(t, store.PublishBook(ctx, book))
	d.boundedRouteBooks(t, false, true)
	d.depthState(t, true)
	orderQuote(t, d.database, d.scope, orders.Request{Pair: key.Pair, Side: "SELL"}, orders.ErrUnavailable)
	book.Bids = book.Bids[:1]
	book.Version++
	requireOK(t, store.PublishBook(ctx, book))
	d.depthState(t, false)
	// A rejected replacement rolls back the head and keeps sequence 3 usable.
	book.Version++
	book.Asks = nil
	if e := store.PublishBook(ctx, book); !errors.Is(e, market.ErrInvalid) {
		t.Fatal("empty side accepted", e)
	}
	for _, price := range []string{"70000", "70001", "70002", "70003", "70004", "70005"} {
		book.Asks = append(book.Asks, market.Level{Price: units(t, price), Quantity: ask.Quantity})
	}
	if e := store.PublishBook(ctx, book); !errors.Is(e, market.ErrInvalid) {
		t.Fatal("oversized feed replacement accepted", e)
	}
	d.depthState(t, false)
	expect(t, d.a, "(SELECT sequence_no=3 FROM market_heads WHERE venue='alpha' AND pair='BTC/USDT')")
	requireOK(t, store.CloseFeed(ctx, key, book.Session))
	d.depthState(t, true)
	session, e := store.OpenFeed(ctx, key)
	requireOK(t, e)
	d.depthState(t, true)
	publishOrderBook(t, d.database, key, session, 1, "69990", [2]string{"70000", "1"})
	d.depthState(t, false)
}

func TestBoardDepthCut(t *testing.T) {
	d := boardSetup(t)
	d.approval.Sources[0].TTLMS = "30000"
	requireOK(t, d.importPolicy(t, d.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 2, "69990", [2]string{"70000", "1"})
	d.depthState(t, false)
	// Simulate an incomplete restore: matching only venue and pair, generation,
	// or sequence cannot reattach an older book. No order is sent.
	for _, sql := range []string{
		"sequence_no=1",
		"sequence_no=2,generation=generation+1",
		"generation=generation-1,levels=jsonb_set(levels,'{Bids}','[]'::jsonb)",
		`levels=jsonb_set(jsonb_set(levels,'{Bids}','[{"Price":"69990","Quantity":"1"}]'::jsonb),'{Asks}','{}'::jsonb)`,
	} {
		execute(t, d.a, "UPDATE market_books SET "+sql+" WHERE venue='alpha' AND pair='BTC/USDT'")
		d.boundedRouteBooks(t, false, false)
		d.depthState(t, true)
	}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 3, "69990", [2]string{"70000", "1"})
	d.depthState(t, false)
	// The feed accepts one minute. The board admits only thirty seconds.
	execute(t, d.a, "UPDATE market_heads SET captured_us=captured_us-35000000,opened_us=opened_us-35000000 WHERE venue='alpha' AND pair='BTC/USDT'")
	d.depthState(t, true)
	orderQuote(t, d.database, d.scope, orders.Request{Pair: key.Pair, Side: "BUY"}, orders.ErrUnavailable)
}

// A restored book can fit the entity's schedule but exceed the feed cap.
// Replacing it with a valid snapshot must clear both readouts.
func TestBoardDepthFeed(t *testing.T) {
	d := boardSetup(t)
	calendar := d.approval.Sources[0].Schedules
	selected := calendar["normal"]
	selected.MaxLevels = 8
	calendar["normal"] = selected
	requireOK(t, d.importPolicy(t, d.approval))
	d.depthState(t, false)
	execute(t, d.a, `UPDATE market_books SET levels=jsonb_set(levels,'{Asks}',(
  SELECT jsonb_agg(jsonb_build_object('Price',n::text,'Quantity','1') ORDER BY n) FROM generate_series(70000,70005) n
 )) WHERE venue='alpha' AND pair='BTC/USDT'`)
	d.boundedRouteBooks(t, false, false)
	d.depthState(t, true)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 2, "69990", [2]string{"70000", "1"})
	d.depthState(t, false)
}

// An exchange can publish a valid book whose last ask rounds down to zero
// only when the approved fee is taken out of the received asset.
func TestBoardDepthCharge(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	source := &d.approval.Sources[0]
	source.FeeBasis, source.FeeRate = "RECEIVED", "0.001"
	requireOK(t, d.importPolicy(t, d.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 2, "69990", [2]string{"70000", "1"}, [2]string{"70001", "0.000000000000000001"})
	book, e := postgres.New(d.a).LoadBook(ctx, key, d.scope.Live[key])
	requireOK(t, e)
	if len(book.Asks) != 2 || source.Charge(&book) {
		t.Fatal("fixture must fail only after applying fees")
	}
	req := orders.Request{Pair: key.Pair, Side: "BUY"}
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	d.boundedRouteBooks(t, true, true)
	d.depthState(t, true)
	expect(t, d.a, "NOT EXISTS(SELECT FROM order_quotes)")
	// The same prices and fee remain executable one base unit above the boundary.
	publishOrderBook(t, d.database, key, d.scope.Live[key], 3, "69990", [2]string{"70000", "1"}, [2]string{"70001", "0.000000000000000002"})
	d.depthState(t, false)
	orderQuote(t, d.database, d.scope, req, nil)
}

// Restored rows may meet every time, version, and depth check while prices
// are crossed, orders are reversed, or a decimal can no longer be decoded.
func TestBoardDepthRestored(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	req := orders.Request{Pair: key.Pair, Side: "BUY"}
	for i, fields := range []string{
		`jsonb_set(levels,'{Bids,0,Price}','"70001"')`,
		`jsonb_set(levels,'{Asks,1,Price}','"69999"')`,
		`jsonb_set(levels,'{Asks,0,Quantity}','"0"')`,
		`jsonb_set(levels,'{Bids,0,Price}','69990')`,
		`levels||'{"unexpected":true}'::jsonb`,
	} {
		execute(t, d.a, "UPDATE market_books SET levels="+fields+" WHERE venue='alpha' AND pair='BTC/USDT'")
		orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
		d.boundedRouteBooks(t, true, true)
		d.depthState(t, true)
		publishOrderBook(t, d.database, key, d.scope.Live[key], int64(i+2), "69990", [2]string{"70000", "1"}, [2]string{"70001", "1"})
		d.depthState(t, false)
	}
	orderQuote(t, d.database, d.scope, req, nil)
}

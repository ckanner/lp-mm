//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func checkOrder(t *testing.T, c *pgx.Conn, state, filled, held string) {
	t.Helper()
	expect(t, c, `(SELECT count(*) FROM venue_orders)=1
		AND (SELECT state=$1 AND filled=$2::text::numeric AND in_flight=$3::text::numeric
			AND pair='BTC/USDT' AND client_order_id='H-7016' AND side='BUY'
			AND quantity=0.1 AND limit_price=70000
			AND (external_id IS NULL OR external_id='sim-17-1')
			FROM venue_orders)
		AND (SELECT coalesce(sum(quantity),0) FROM venue_fills)=$2::text::numeric`,
		state, filled, held)
}

func latestTask(t *testing.T, c *pgx.Conn) int64 {
	t.Helper()
	var id int64
	requireOK(t, c.QueryRow(t.Context(), "SELECT max(id) FROM hedge_tasks WHERE entity_id='issuer' AND asset='BTC'").Scan(&id))
	return id
}

func readyToSend(t *testing.T) (*database, *simvenue.Simulator, postgres.VenuePlan) {
	t.Helper()
	d := newExecution(t)
	cfg := simvenue.Fixture(17)
	cfg.Mode = simvenue.PartialDisconnect
	cfg.EmptyLookups = 2
	s, err := simvenue.New(cfg)
	requireOK(t, err)
	customer := fixedTrade(t, "A")
	book, err := s.Depth(t.Context(), customer.Pair)
	requireOK(t, err)
	if len(book.Asks) == 0 || book.Asks[0].Price.String() != "70000" || book.Asks[0].Quantity.Cmp(customer.Quantity) < 0 {
		t.Fatal("unusable simulator book")
	}
	t.Logf("book seed=%d pair=%s session=%d version=%d ask=%s size=%s", cfg.Seed, book.Pair, book.Session, book.Version, book.Asks[0].Price, book.Asks[0].Quantity)
	id, again := d.contend(t, submit(customer), submit(customer), false)
	if again.check(t, nil, true) != id {
		t.Fatal("lost original trade on concurrent replay")
	}
	key := venue.Key{Venue: cfg.Venue, Account: cfg.Account, Pair: book.Pair, ClientID: "H-7016"}
	plan := postgres.VenuePlan{Entity: "issuer", TradingAccount: "trading", InventoryAccount: "venue", TaskID: latestTask(t, d.b),
		Order: venue.Order{Key: key, Side: venue.Buy, Quantity: customer.Quantity, Limit: book.Asks[0].Price}}
	apply(t.Context(), d.a, enqueue(plan)).check(t, nil, false)
	checkOrder(t, d.b, "PENDING_SEND", "0", "0.1")
	wrong := plan.Order
	wrong.Limit = units(t, "70001")
	apply(t.Context(), d.a, acquire(wrong)).check(t, postgres.ErrConflict, false)
	return d, s, plan
}

func TestExecutionOneSendPermit(t *testing.T) {
	d, s, plan := readyToSend(t)
	_, second := d.contend(t, acquire(plan.Order), acquire(plan.Order), false)
	second.check(t, postgres.ErrConflict, false)
	checkOrder(t, d.b, "SENDING", "0", "0.1")
	for _, sql := range []string{
		"UPDATE venue_orders SET state='PENDING_SEND',sending_at=NULL",
		"UPDATE venue_orders SET client_order_id='H-2'",
		"DELETE FROM venue_orders",
	} {
		_, err := d.b.Exec(t.Context(), sql)
		code(t, err, "LP003")
	}
	_, err := d.b.Exec(t.Context(), "UPDATE venue_orders SET state='FILLED',filled=quantity,external_id='no-evidence'")
	code(t, err, "LP005")
	checkOrder(t, d.a, "SENDING", "0", "0.1")
	if s.Stats().Sends != 0 {
		t.Fatal("storage wrote to the venue")
	}
}

// Only a lookup port is available during recovery. The order identity is read
// from the primary with a new session after the original process was killed.
func recoveredReport(t *testing.T, d *database, reader venue.OrderLookup) (postgres.VenueReport, venue.Key) {
	t.Helper()
	key := savedOrder(t, d.a, "SENDING").Key
	for range 2 {
		e, err := reader.Lookup(t.Context(), key)
		requireOK(t, err)
		if e.State != venue.Unknown || e.Order.Key != key {
			t.Fatal("expected an empty lookup for the original key")
		}
		checkOrder(t, d.b, "SENDING", "0", "0.1")
	}
	return readEvidence(t, reader, key), key
}

func readEvidence(t *testing.T, reader venue.OrderLookup, key venue.Key) postgres.VenueReport {
	t.Helper()
	e, err := reader.Lookup(t.Context(), key)
	requireOK(t, err)
	fills, err := reader.Fills(t.Context(), key)
	requireOK(t, err)
	return postgres.VenueReport{Entity: "issuer", Actor: "worker", TradingAccount: "trading", InventoryAccount: "venue", Evidence: e, Fills: fills}
}

// Report validation must reject missing or extra fills before the caller can
// act on a provisional result. The deferred constraint is a second defense.
func rejectMismatchedTotal(t *testing.T, c *pgx.Conn, report postgres.VenueReport) {
	t.Helper()
	ctx := t.Context()
	err := postgres.New(c).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, conflict := f.ConfirmVenueOrder(ctx, report)
		if !errors.Is(conflict, postgres.ErrConflict) {
			t.Errorf("accepted mismatched fills inside transaction: %v", conflict)
		}
		return conflict
	})
	if !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
}

func recoverPartial(t *testing.T) (*database, *simvenue.Simulator, postgres.VenuePlan, postgres.VenueReport) {
	t.Helper()
	d, s, plan := readyToSend(t)
	crashAfterWrite(t, d, s, plan.Order)
	requireOK(t, d.a.Close(t.Context()))
	d.a = connect(t, d.cfg)
	checkOrder(t, d.b, "SENDING", "0", "0.1")
	apply(t.Context(), d.a, acquire(plan.Order)).check(t, postgres.ErrConflict, false)
	apply(t.Context(), d.a, enqueue(plan)).check(t, postgres.ErrConflict, false)
	s.Reconnect()
	partial, key := recoveredReport(t, d, s)
	if key != plan.Order.Key || partial.Evidence.State != venue.Partial || len(partial.Fills) != 1 ||
		partial.Fills[0].Quantity.String() != "0.04" {
		t.Fatalf("wrong recovered trade %+v", partial)
	}
	// A terminal/cumulative report without all the details cannot release anything.
	missing := partial
	missing.Fills = nil
	rejectMismatchedTotal(t, d.a, missing)
	checkOrder(t, d.b, "SENDING", "0", "0.1")
	id, again := d.contend(t, confirm(partial), confirm(partial), false)
	if again.check(t, nil, true) != id {
		t.Fatal("concurrent report changed identity")
	}
	checkOrder(t, d.b, "PARTIAL", "0.04", "0.06")
	// A fresh task and a fresh client ID still cannot place a duplicate order.
	next := plan
	next.TaskID = latestTask(t, d.b)
	next.Order.Key.ClientID = "H-new"
	next.Order.Quantity = units(t, "0.06")
	apply(t.Context(), d.a, enqueue(next)).check(t, postgres.ErrConflict, false)
	// New detail under an unchanged cumulative quantity must roll back even
	// though the prior status appears to match.
	unproved := partial
	spurious := partial.Fills[0]
	spurious.TradeID = "extra"
	unproved.Fills = []venue.Fill{spurious}
	rejectMismatchedTotal(t, d.a, unproved)
	checkOrder(t, d.b, "PARTIAL", "0.04", "0.06")
	checkBooks(t, d.b, books{positions: 2, net: "-0.06", tradingCash: "-4207"})
	checkVenue(t, s, key, simvenue.Stats{Depths: 1, Sends: 1, Writes: 1, Lookups: 3, FillQueries: 1}, "10.04", "993000", "4200")
	return d, s, next, partial
}

func checkVenue(t *testing.T, s *simvenue.Simulator, key venue.Key, want simvenue.Stats, btc, usdt, frozen string) {
	t.Helper()
	if got := s.Stats(); got != want {
		t.Fatalf("venue calls %+v want %+v", got, want)
	}
	b, err := s.Balances(t.Context())
	requireOK(t, err)
	if len(b) != 2 || b[0].Asset != "BTC" || b[0].Available.String() != btc || b[0].Frozen.Sign() != 0 ||
		b[1].Asset != "USDT" || b[1].Available.String() != usdt || b[1].Frozen.String() != frozen {
		t.Fatalf("unexpected venue ledger %+v", b)
	}
	var kinds []string
	for _, event := range s.Trace() {
		if event.Key.ClientID != "" && event.Key != key {
			t.Fatalf("unrelated order %+v", event)
		}
		kinds = append(kinds, event.Kind)
	}
	data, err := json.Marshal(kinds)
	requireOK(t, err)
	t.Logf("venue key=%+v calls=%+v available BTC=%s USDT=%s frozen USDT=%s events=%s", key, want, btc, usdt, frozen, data)
	raw, err := json.Marshal(s.Trace())
	requireOK(t, err)
	t.Logf("simulator trace=%s", raw)
}

func TestG0Disconnect(t *testing.T) {
	if schema := os.Getenv("LPMM_G0_SENDER"); schema != "" {
		senderProcess(t, schema)
		return
	}
	recoverPartial(t)
}

func TestG0LateOutcomes(t *testing.T) {
	for _, state := range []venue.State{venue.Filled, venue.Canceled} {
		t.Run(string(state), func(t *testing.T) {
			d, s, next, partial := recoverPartial(t)
			key := partial.Evidence.Order.Key
			if state == venue.Filled {
				requireOK(t, s.Complete(key))
			} else {
				_, err := s.Cancel(t.Context(), key)
				requireOK(t, err)
			}
			final := readEvidence(t, s, key)
			if final.Evidence.State != state {
				t.Fatalf("wrong terminal state %s", final.Evidence.State)
			}
			if state == venue.Filled {
				incomplete := final
				incomplete.Fills = partial.Fills
				apply(t.Context(), d.a, confirm(incomplete)).check(t, postgres.ErrConflict, false)
				checkOrder(t, d.b, "PARTIAL", "0.04", "0.06")
			}
			dup, err := s.Redeliver(key, partial.Fills[0].TradeID)
			requireOK(t, err)
			final.Fills = append(final.Fills, dup)
			id := apply(t.Context(), d.a, confirm(final)).check(t, nil, false)
			if apply(t.Context(), d.b, confirm(final)).check(t, nil, true) != id {
				t.Fatal("terminal replay changed order ID")
			}
			apply(t.Context(), d.a, confirm(partial)).check(t, postgres.ErrConflict, false)
			conflict := final
			dup.Price = units(t, "69999")
			conflict.Fills = []venue.Fill{dup}
			apply(t.Context(), d.a, confirm(conflict)).check(t, postgres.ErrConflict, false)
			apply(t.Context(), d.a, acquire(partial.Evidence.Order)).check(t, postgres.ErrConflict, false)
			stats := simvenue.Stats{Depths: 1, Sends: 1, Writes: 1, Lookups: 4, FillQueries: 2}
			next.TaskID = latestTask(t, d.b)
			if state == venue.Filled {
				apply(t.Context(), d.a, enqueue(next)).check(t, postgres.ErrConflict, false)
				checkOrder(t, d.b, "FILLED", "0.1", "0")
				checkBooks(t, d.b, books{positions: 3, net: "0", tradingCash: "-7"})
				checkVenue(t, s, key, stats, "10.1", "993000", "0")
			} else {
				// The task requests a fresh evaluation, not an automatic retry.
				// Only 0.06 could be planned; reject 0.1 and roll back the probe.
				oversized := next
				oversized.Order.Quantity = units(t, "0.1")
				apply(t.Context(), d.a, enqueue(oversized)).check(t, postgres.ErrConflict, false)
				dryRun(t, d, enqueue(next))
				checkOrder(t, d.b, "CANCELED", "0.04", "0")
				checkBooks(t, d.b, books{positions: 2, residualTasks: 1, net: "-0.06", tradingCash: "-4207"})
				stats.Cancels = 1
				checkVenue(t, s, key, stats, "10.04", "997200", "0")
			}
		})
	}
}

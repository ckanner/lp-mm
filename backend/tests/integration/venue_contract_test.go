//go:build integration

package integration

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// The same V01–V12 observations run against the native simulator and a
// separate TCP HTTP/WebSocket codec. Neither result is external acceptance.
func TestSpotContract(t *testing.T) {
	for _, target := range []struct {
		name string
		wire bool
	}{{"simulator", false}, {"loopback", true}} {
		t.Run(target.name, func(t *testing.T) {
			spotCases(t, func(t *testing.T, m simvenue.Mode, alias string, hidden int) trial {
				return startTrial(t, target.wire, m, alias, hidden)
			})
		})
	}
}

// The caller supplies only the transport. All adapters must produce the same
// durable order, reservation, fill, de-duplication and restart evidence.
func spotCases(t *testing.T, start func(*testing.T, simvenue.Mode, string, int) trial, direct ...func(*testing.T, trial)) {
	t.Helper()
	for _, tc := range []struct {
		id   string
		mode simvenue.Mode
		run  func(*testing.T, trial)
	}{
		{"V01", simvenue.Match, protectedOrder},
		{"V02", simvenue.Match, authoritativeDetails},
		{"V03", simvenue.PartialDisconnect, cancelRemainder},
		{"V04", simvenue.Reject, explicitRefusal},
		{"V05", simvenue.Match, invalidOrders},
		{"V06", simvenue.PartialDisconnect, frozenBalances},
		{"V07", simvenue.LostReply, independentQuotas},
		{"V08", simvenue.Match, bookRecovery},
		{"V09", simvenue.Match, manualDisable},
		{"V10", simvenue.LostReply, disconnectRecovery},
		{"V11", simvenue.Match, func(t *testing.T, x trial) { tradeScopes(t, x, start(t, simvenue.Match, "other", 0)) }},
		{"V12", simvenue.PartialDisconnect, rebuildHistory},
	} {
		t.Run(tc.id, func(t *testing.T) {
			hidden := 0
			if tc.id == "V10" {
				hidden = 1
			}
			x := start(t, tc.mode, "desk", hidden)
			if tc.id == "V04" && len(direct) > 0 {
				direct[0](t, x)
			} else {
				tc.run(t, x)
			}
			stats := x.s.Stats()
			if stats.Sends > 1 || stats.Writes > 1 {
				t.Fatal("implicit resubmission", stats)
			}
			t.Logf("local %s key=%+v calls=%+v", tc.id, x.o.Key, stats)
		})
	}
}

func (x trial) inputs(t *testing.T) (venue.Book, []venue.Balance) {
	t.Helper()
	book, err := x.r.Depth(t.Context(), x.api)
	requireOK(t, err)
	wallets, err := x.api.Balances(t.Context())
	requireOK(t, err)
	requireOK(t, x.r.Preflight(x.o, book, wallets, spot.FeeReserve{}))
	return book, wallets
}

func (x trial) permit(t *testing.T, d *database, id string) {
	t.Helper()
	ctx := t.Context()
	x.inputs(t)
	customer := fixedTrade(t, id)
	customer.Pair = x.o.Key.Pair
	trade := apply(ctx, d.a, submit(customer)).check(t, nil, false)
	var task int64
	requireOK(t, d.b.QueryRow(ctx, `SELECT h.id FROM hedge_tasks h JOIN position_events p
		ON h.entity_id=p.entity_id AND h.position_id=p.id WHERE p.customer_trade_id=$1`, trade).Scan(&task))
	plan := postgres.VenuePlan{Entity: "issuer", TradingAccount: "trading", InventoryAccount: "venue", TaskID: task, Order: x.o}
	apply(ctx, d.a, enqueue(plan)).check(t, nil, false)
	apply(ctx, d.a, acquire(x.o)).check(t, nil, false)
	apply(ctx, d.b, acquire(x.o)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT state='SENDING' AND quantity=0.1 AND limit_price=70000 AND side='BUY' AND in_flight=0.1
		FROM venue_orders WHERE task_id=$1 AND client_order_id=$2 AND venue_account=$3)`, task, x.o.Key.ClientID, x.o.Key.Account)
	if x.s.Stats().Writes != 0 {
		t.Fatal("send preceded reservation")
	}
}

func (x trial) send(t *testing.T, want venue.State) venue.Evidence {
	t.Helper()
	e, err := x.r.SendOnce(t.Context(), x.api, x.o)
	if err == nil && want == venue.Filled && e.State == venue.Accepted {
		if e.OrderID == "" || e.Order != x.o || e.Filled.Sign() != 0 {
			t.Fatal("acknowledgement", e)
		}
		ack := e
		e, err = x.api.Lookup(t.Context(), x.o.Key)
		if e.OrderID != ack.OrderID {
			t.Fatal("acknowledgement points to a different order", e, ack)
		}
	}
	if e.Order != x.o || e.State != want || x.s.Stats().Writes != 1 ||
		(want == venue.Unknown && !errors.Is(err, venue.ErrUnavailable)) || (want != venue.Unknown && err != nil) {
		t.Fatalf("send %+v %v stats=%+v", e, err, x.s.Stats())
	}
	return e
}

func (x trial) recover(t *testing.T, want venue.State) postgres.VenueReport {
	t.Helper()
	e, details, err := x.r.Recover(t.Context(), x.api, x.o)
	if err != nil || e.Order != x.o || e.State != want || e.OrderID == "" || e.At.IsZero() {
		t.Fatal(e, details, err)
	}
	return postgres.VenueReport{Entity: "issuer", TradingAccount: "trading", InventoryAccount: "venue", Actor: "worker", Evidence: e, Fills: details}
}

func protectedOrder(t *testing.T, x trial) {
	d := newExecution(t)
	x.permit(t, d, "A")
	x.send(t, venue.Filled)
	r := x.recover(t, venue.Filled)
	apply(t.Context(), d.a, confirm(r)).check(t, nil, false)
	expect(t, d.b, `(SELECT state='FILLED' AND filled=0.1 AND in_flight=0 FROM venue_orders)
		AND (SELECT count(*) FROM venue_fills)=1 AND (SELECT sum(delta) FROM position_events)=0`)
}

func authoritativeDetails(t *testing.T, x trial) {
	sent := x.send(t, venue.Filled)
	r := x.recover(t, venue.Filled)
	if r.Evidence.OrderID != sent.OrderID || r.Evidence.Filled != x.o.Quantity || len(r.Fills) != 1 {
		t.Fatal("order evidence incomplete", r)
	}
	f := r.Fills[0]
	if f.OrderID != sent.OrderID || f.TradeID == "" || f.Quantity != x.o.Quantity || f.Price != x.o.Limit ||
		f.Fee.Sign() != 0 || f.FeeAsset != "USDT" || !f.At.Equal(sent.At) {
		t.Fatal(f)
	}
}

func cancelRemainder(t *testing.T, x trial) {
	d := newExecution(t)
	x.permit(t, d, "A")
	x.send(t, venue.Unknown)
	x.s.Reconnect()
	partial := x.recover(t, venue.Partial)
	apply(t.Context(), d.a, confirm(partial)).check(t, nil, false)
	expect(t, d.b, "(SELECT filled=0.04 AND in_flight=0.06 FROM venue_orders)")
	cancel, err := x.api.Cancel(t.Context(), x.o.Key)
	if err != nil || cancel.State != venue.Canceled || cancel.Filled != units(t, "0.04") {
		t.Fatal(cancel, err)
	}
	expect(t, d.b, "(SELECT in_flight=0.06 FROM venue_orders)")
	full := x.recover(t, venue.Canceled)
	apply(t.Context(), d.a, confirm(full)).check(t, nil, false)
	apply(t.Context(), d.b, confirm(full)).check(t, nil, true)
	expect(t, d.b, `(SELECT filled=0.04 AND in_flight=0 FROM venue_orders)
		AND (SELECT count(*) FROM venue_fills)=1 AND (SELECT count(*) FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)=1`)
}

func explicitRefusal(t *testing.T, x trial) {
	d := newExecution(t)
	x.permit(t, d, "A")
	e := x.send(t, venue.Rejected)
	if e.Reason == "" || e.Filled.Sign() != 0 {
		t.Fatal("unproven refusal", e)
	}
	result := x.recover(t, venue.Rejected)
	apply(t.Context(), d.a, confirm(result)).check(t, nil, false)
	expect(t, d.b, `(SELECT state='REJECTED' AND in_flight=0 FROM venue_orders)
		AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT count(*) FROM journals)=1`)
}

func invalidOrders(t *testing.T, x trial) {
	for _, change := range []func(*venue.Order){
		func(o *venue.Order) { o.Quantity = units(t, "0.00001") },
		func(o *venue.Order) { o.Quantity = units(t, "0.0001") }, // 7 USDT below 10
		func(o *venue.Order) { o.Quantity = units(t, "0.10001") },
		func(o *venue.Order) { o.Limit = units(t, "70000.001") },
		func(o *venue.Order) { o.Side = "SIDEWAYS" },
	} {
		bad := x.o
		change(&bad)
		if _, err := x.r.SendOnce(t.Context(), x.api, bad); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal(bad, err)
		}
	}
	if x.s.Stats().Sends != 0 {
		t.Fatal("invalid order reached venue")
	}
	x.o.Side, x.o.Limit, x.o.Quantity = venue.Sell, units(t, "69999"), units(t, "0.0002")
	x.inputs(t)
	x.send(t, venue.Filled)
	x.recover(t, venue.Filled)
}

func frozenBalances(t *testing.T, x trial) {
	book, before := x.inputs(t)
	if err := x.r.Preflight(x.o, book, before, spot.FeeReserve{Asset: "BNB", Amount: units(t, "1")}); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	x.send(t, venue.Unknown)
	x.s.Reconnect()
	b, err := x.api.Balances(t.Context())
	if err != nil || len(b) != 2 || b[0].Available != units(t, "10.04") || b[1].Available != units(t, "993000") ||
		b[1].Frozen != units(t, "4200") {
		t.Fatal(b, err)
	}
	b[1].Available = units(t, "3000") // 3000 free + 4200 frozen cannot pay 7000.
	if err := x.r.Preflight(x.o, book, b, spot.FeeReserve{}); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
}

func independentQuotas(t *testing.T, x trial) {
	x.send(t, venue.Unknown)
	x.s.Reconnect()
	x.r.SendAfter = x.r.Now().Add(time.Second)
	other := x.o
	other.Key.ClientID = "different"
	if _, err := x.r.SendOnce(t.Context(), x.api, other); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	x.recover(t, venue.Filled)
	if x.s.Stats().Sends != 1 {
		t.Fatal("trade replayed during query budget")
	}
}

func bookRecovery(t *testing.T, x trial) {
	book, b := x.inputs(t)
	old := book
	old.At = x.r.Now().Add(-x.r.MaxAge)
	if err := x.r.Preflight(x.o, old, b, spot.FeeReserve{}); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	deep := x.o
	deep.Quantity = units(t, "3")
	if err := x.r.Preflight(deep, book, b, spot.FeeReserve{}); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("insufficient protected depth", err)
	}
	x.s.Reconnect()
	fresh, _ := x.inputs(t)
	if fresh.Session <= book.Session || fresh.Version == 0 {
		t.Fatal("new snapshot needed", fresh)
	}
}

func manualDisable(t *testing.T, x trial) {
	for _, change := range []func(*spot.Route){
		func(r *spot.Route) { r.Enabled = false }, func(r *spot.Route) { r.Ends = r.Now() }, func(r *spot.Route) { r.AuthoritativeHistory = false },
	} {
		r := x.r
		change(&r)
		x.s.Reconnect()
		if _, err := r.Depth(t.Context(), x.api); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
		if _, err := r.SendOnce(t.Context(), x.api, x.o); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
	}
	if x.s.Stats().Sends != 0 || x.s.Stats().Depths != 0 {
		t.Fatal("reconnect overrode manual restriction")
	}
}

func disconnectRecovery(t *testing.T, x trial) {
	d := newExecution(t)
	x.permit(t, d, "A")
	x.send(t, venue.Unknown)
	x.s.Reconnect()
	if e, _, err := x.r.Recover(t.Context(), x.api, x.o); e.State != venue.Unknown || !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(e, err)
	}
	expect(t, d.b, "(SELECT state='SENDING' AND in_flight=0.1 FROM venue_orders)")
	r := x.recover(t, venue.Filled)
	apply(t.Context(), d.a, confirm(r)).check(t, nil, false)
	apply(t.Context(), d.b, confirm(r)).check(t, nil, true)
	expect(t, d.b, "(SELECT count(*) FROM venue_fills)=1 AND (SELECT count(*) FROM journals)=2")
}

func tradeScopes(t *testing.T, first, second trial) {
	d := newExecution(t)
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=14014")
	for i, x := range []trial{first, second} {
		x.permit(t, d, strconv.Itoa(i))
		x.send(t, venue.Filled)
		r := x.recover(t, venue.Filled)
		apply(t.Context(), d.a, confirm(r)).check(t, nil, false)
		// A second channel repeats the same authoritative fill. Reusing its
		// identity with a different economic value must instead cause conflict.
		r.Fills = append(r.Fills, r.Fills[0])
		apply(t.Context(), d.b, confirm(r)).check(t, nil, true)
		r.Fills[1].Price = units(t, "69999")
		apply(t.Context(), d.a, confirm(r)).check(t, postgres.ErrConflict, false)
	}
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT trade_id)=1 AND count(DISTINCT venue_account)=2 FROM venue_fills)
		AND (SELECT count(*) FROM journals)=4 AND (SELECT sum(delta) FROM position_events)=0`)
}

func rebuildHistory(t *testing.T, x trial) {
	x.inputs(t)
	x.send(t, venue.Unknown)
	requireOK(t, x.s.Complete(x.o.Key))
	x.s.Reconnect()
	r := x.recover(t, venue.Filled)
	if len(r.Fills) != 2 || r.Fills[0].Quantity != units(t, "0.04") || r.Fills[1].Quantity != units(t, "0.06") ||
		r.Fills[0].TradeID == r.Fills[1].TradeID || r.Fills[0].Fee.Sign() != 0 || r.Fills[1].Fee.Sign() != 0 {
		t.Fatal(r)
	}
	b, err := x.api.Balances(t.Context())
	if err != nil || len(b) != 2 || b[0].Available != units(t, "10.1") || b[1].Available != units(t, "993000") ||
		b[0].Frozen.Sign()+b[1].Frozen.Sign() != 0 {
		t.Fatal(b, err)
	}
}

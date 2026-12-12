//go:build integration && pgrestart

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// F09/F10 stop a disposable postmaster, not just a transaction or socket.
// The server and both test schemas are owned by this test alone.
func TestFaultsPrimaryCrash(t *testing.T) {
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	customer, _ := orderSchema(t)
	scope, _ := configureOrders(t, customer)
	q := orderQuote(t, customer, scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "interrupted", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}

	venueDB, _ := recoverySchema(t)
	stockFixture(t, venueDB, "100")
	hedgePosition(t, venueDB, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, venueDB, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, venueDB.a, reserveHedge(r, &plan)).check(t, nil, false)
	sim := hedgeSimulator(t, simvenue.Match)
	e, err := dispatchFixture(venueDB.a, r, sim).Dispatch(ctx, r.Intent)
	requireOK(t, err)
	fills, err := sim.Fills(ctx, e.Order.Key)
	requireOK(t, err)
	rep := hedge.Report{Intent: r.Intent, Actor: "receiver", Channel: hedge.Push, Sequence: 1, Reference: "observed", Evidence: e, Fills: fills}
	execute(t, customer.b, "BEGIN; LOCK TABLE order_receipts IN SHARE MODE")
	execute(t, venueDB.b, "BEGIN; LOCK TABLE hedge_reports IN SHARE MODE")
	finished := make(chan error, 2)
	for _, d := range []*database{customer, venueDB} {
		pid := int32(d.a.PgConn().PID())
		go func() {
			if d == customer {
				finished <- apply(ctx, d.a, executeOrder(scope, x, &orders.Receipt{})).err
				return
			}
			_, err := postgres.New(d.a).RecordHedgeReport(ctx, rep)
			finished <- err
		}()
		for {
			var blocked bool
			requireOK(t, d.b.QueryRow(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))
            AND (SELECT count(DISTINCT relation)=2 FROM pg_locks WHERE pid=$1 AND granted AND mode='RowExclusiveLock'
                AND relation IN ('journals'::regclass,'risk_events'::regclass))`, pid).Scan(&blocked))
			if blocked {
				break
			}
			select {
			case e := <-finished:
				t.Fatalf("writer returned before postmaster crash: %v", e)
			default:
			}
		}
	}
	before := time.Now()
	requireOK(t, ctl("stop", "-m", "immediate"))
	requireOK(t, ctl("start"))
	for range 2 {
		if err := <-finished; err == nil {
			t.Fatal("uncommitted transaction survived crash")
		}
	}
	after := connect(t, customer.cfg)
	expect(t, after, `NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM order_intents)
 AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM obligations)
 AND NOT EXISTS(SELECT FROM customer_trades) AND NOT EXISTS(SELECT FROM budget_claims)
 AND NOT EXISTS(SELECT FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT used=0 FROM quote_usage) AND (SELECT used=0 FROM capacity_usage)`)
	restored := connect(t, venueDB.cfg)
	expect(t, restored, `NOT EXISTS(SELECT FROM hedge_reports) AND NOT EXISTS(SELECT FROM venue_fills)
 AND NOT EXISTS(SELECT FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=-0.3 FROM positions) AND (SELECT state='SENDING' FROM venue_orders)
 AND (SELECT held=20.04002 AND spent=0 FROM hedge_holds) AND (SELECT NOT closed FROM hedge_recovery_queue)`)
	got := nextProbe(t, fixtureRecovery(t, postgres.New(restored), r, sim))
	if got.Assessment.Outcome != hedge.Applied || sim.Stats().Writes != 1 {
		t.Fatal(got, sim.Stats())
	}
	expect(t, restored, `(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT held=0 AND spent=20.02 FROM hedge_holds) AND (SELECT net=-0.1 FROM positions)`)
	t.Logf("F09/F10 postmaster=immediate customer_used=0 interrupted_writers=2 original=%s writes=1 held=0 net=-0.1 recovery_us=%d",
		got.ClientID(), time.Since(before).Microseconds())
}

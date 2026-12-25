//go:build integration

package integration

import (
	"context"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// F10: close the actual business connection after journal and position
// writes but before the final receipt. Other sessions and PG stay alive.
func TestHedgeReportDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	d, _ := recoverySchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	sim := hedgeSimulator(t, simvenue.Match)
	e, err := dispatchFixture(d.a, r, sim).Dispatch(ctx, r.Intent)
	requireOK(t, err)
	fills, err := sim.Fills(ctx, e.Order.Key)
	requireOK(t, err)
	report := hedge.Report{Intent: r.Intent, Actor: "receiver", Channel: hedge.Push, Sequence: 1, Reference: "disconnected", Evidence: e, Fills: fills}
	c := connect(t, d.cfg)
	pid, socket := int32(c.PgConn().PID()), c.PgConn().Conn()
	execute(t, d.b, "BEGIN; LOCK TABLE hedge_reports IN SHARE MODE")
	done := make(chan error, 1)
	go func() { _, e := postgres.New(c).RecordHedgeReport(ctx, report); done <- e }()
	for {
		var waiting bool
		requireOK(t, d.b.QueryRow(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))
         AND (SELECT count(DISTINCT relation)=3 FROM pg_locks WHERE pid=$1 AND granted AND mode='RowExclusiveLock'
           AND relation IN ('venue_fills'::regclass,'journals'::regclass,'positions'::regclass))`, pid).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case e := <-done:
			t.Fatalf("receipt ended without barrier: %v", e)
		default:
		}
	}
	disconnected := time.Now()
	requireOK(t, socket.Close())
	execute(t, d.b, "ROLLBACK")
	if err = <-done; err == nil {
		t.Fatal("disconnected writer succeeded")
	}
	execute(t, d.a, "BEGIN; LOCK TABLE hedge_reports IN SHARE MODE; COMMIT")
	expect(t, d.b, `NOT EXISTS(SELECT FROM hedge_reports) AND NOT EXISTS(SELECT FROM venue_fills)
 AND NOT EXISTS(SELECT FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=-0.3 FROM positions) AND (SELECT state='SENDING' FROM venue_orders)
 AND (SELECT held=20.04002 AND spent=0 FROM hedge_holds) AND (SELECT NOT closed FROM hedge_recovery_queue)`)
	fresh := postgres.New(connect(t, d.cfg))
	got := nextProbe(t, fixtureRecovery(t, fresh, r, sim))
	if got.Assessment.Outcome != hedge.Applied || sim.Stats().Writes != 1 {
		t.Fatal(got, sim.Stats())
	}
	reported(t, d.a, report, hedge.Duplicate)
	expect(t, d.b, `(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT net=-0.1 FROM positions) AND (SELECT held=0 AND spent=20.02 FROM hedge_holds)
 AND (SELECT available=79.98 FROM hedge_inventory WHERE asset='USDT')`)
	t.Logf("F10 original=%s db_connection=closed writes=%d checks=%d available=79.98 held=0 net=-0.1 recovery_us=%d",
		got.ClientID(), sim.Stats().Writes, sim.Stats().Lookups, time.Since(disconnected).Microseconds())
}

type timedCommit struct {
	*pgx.Conn
	before, after time.Time
}
type commitBounds struct {
	pgx.Tx
	clock *timedCommit
}

func (c *timedCommit) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	return &commitBounds{Tx: tx, clock: c}, err
}
func (b *commitBounds) Commit(ctx context.Context) error {
	b.clock.before = time.Now()
	err := b.Tx.Commit(ctx)
	b.clock.after = time.Now()
	return err
}

// Set up a separate test inventory and market feed for the signed loopback
// client. The pricing fixture's alpha/demo credentials are never repurposed.
func faultRoute(t *testing.T, d *database, s orders.Scope, configure ...func(*fixtureBridge)) (postgres.HedgeRequest, *cex.Client, *simvenue.Simulator) {
	bridge := new(fixtureBridge)
	srv := httptest.NewUnstartedServer(bridge)
	t.Cleanup(srv.Close)
	rules := startTrial(t, false, simvenue.Match, "desk", 0).r.Rules
	api, err := cex.NewLoopback("http://"+srv.Listener.Addr().String(), "fault", "desk", rules, time.Now)
	requireOK(t, err)
	r := hedgeContract(t, btcRisk, 1)
	r.Intent.Trigger = "fault-16"
	k := api.Key(r.Intent.ClientID())
	cfg := simvenue.Fixture(16)
	cfg.Start = time.Now().UTC().Truncate(time.Millisecond)
	cfg.Venue, cfg.Account = k.Venue, k.Account
	bridge.key = k
	for _, setup := range configure {
		setup(bridge)
	}
	bridge.s, err = simvenue.New(cfg)
	requireOK(t, err)
	srv.Start()
	r = fixtureAccount(t, d, s, k, rules)
	r.Routes[0].FeeBasis = hedge.ReceiptFee
	return r, api, bridge.s
}
func fixtureAccount(t *testing.T, d *database, s orders.Scope, k venue.Key, rules spot.Rules) postgres.HedgeRequest {
	t.Helper()
	ctx := t.Context()
	r := hedgeContract(t, btcRisk, 1)
	r.Intent.Trigger = "fault-16"
	for _, asset := range []string{"BTC", "USDT"} {
		a := postgres.Account{Entity: s.Entity, Key: "test-stock", Category: "VENUE", Owner: k.Venue, Subaccount: k.Account, Currency: asset}
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		q := "10"
		if asset == "USDT" {
			q = "1000000"
		}
		j := postgres.Journal{Entity: s.Entity, Kind: "OPENING", Reference: "loop-" + asset, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
			{Account: "test-stock", Currency: asset, Side: "D", Amount: q}, {Account: "capital", Currency: asset, Side: "C", Amount: q}}}
		apply(ctx, d.a, post(j)).check(t, nil, false)
		now := orderClock(t, d)
		value := postgres.Stock{Entity: s.Entity, Venue: k.Venue, Account: k.Account, LedgerKey: "test-stock", Asset: asset, Available: units(t, q), Observed: now, Expires: now.Add(time.Minute)}
		apply(ctx, d.a, stockChange(value, 0)).check(t, nil, false)
	}
	key := market.Source{Venue: k.Venue, Pair: k.Pair}
	source := feedPolicy()
	source.TTL = time.Minute
	apply(ctx, d.a, configureMarket(key, source, 0)).check(t, nil, false)
	gen, err := postgres.New(d.a).OpenFeed(ctx, key)
	requireOK(t, err)
	publishOrderBook(t, d, key, gen, 1, "69999", [2]string{"70000", "2"})
	r.Routes[0].Venue, r.Routes[0].Account, r.Routes[0].Inventory = k.Venue, k.Account, "test-stock"
	r.Routes[0].Rules, r.Routes[0].Session = rules, gen
	control := s.Controls[k.Pair]
	r.Risk.Config, r.Risk.USDPerBase = control.Config, control.USDPerBase
	r.Risk.Bid, r.Risk.Ask = units(t, "69999"), units(t, "70000")
	return r
}

func TestHedgeCommitToWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	d, _ := orderSchema(t)
	s, _ := configureOrders(t, d)
	r, api, sim := faultRoute(t, d, s)
	control := postgres.New(d.b)
	g := hedge.NewGate(s.Entity, "spot-1", "session-1")
	requireOK(t, g.Sync(ctx, control))
	request := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	quotes := []orders.Quote{orderQuote(t, d, s, request, nil), orderQuote(t, d, s, request, nil)}
	customers := []*pgx.Conn{connect(t, d.cfg), connect(t, d.cfg), connect(t, d.cfg)}
	var first timedCommit
	var ids []string
	for i, id := range []string{"earliest", "merged"} {
		x := orders.Intent{ClientOrderID: id, QuoteID: quotes[i].QuoteID, Quantity: "0.05", SeenPrice: "70070"}
		measured := timedCommit{Conn: d.a}
		var receipt orders.Receipt
		requireOK(t, postgres.New(&measured).WithinFacts(ctx, func(f *postgres.Facts) error {
			_, err := executeOrder(s, x, &receipt)(ctx, f)
			return err
		}))
		ids = append(ids, receipt.FillID)
		if i == 0 {
			first = measured
			// Intentionally discard the first process-local notification.
			time.Sleep(12 * time.Millisecond)
		}
	}
	// Real independent quote transactions compete for the position lock.
	load := make(chan error, len(customers))
	start := make(chan struct{})
	for _, c := range customers {
		go func() {
			<-start
			var err error
			for range 4 {
				err = postgres.New(c).WithinFacts(ctx, func(f *postgres.Facts) error {
					_, e := f.RequestQuote(ctx, s, request)
					return e
				})
				if err != nil {
					break
				}
			}
			load <- err
		}()
	}
	close(start)
	wakes, err := control.DueRisk(ctx, s.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 10)
	if err != nil || len(wakes) != 1 || wakes[0].Key != btcRisk {
		t.Fatal(wakes, err)
	}
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	if plan.Decision.Sendable.String() != "0.1" {
		t.Fatal(plan)
	}
	expect(t, d.a, "(SELECT excess_us=(SELECT min(confirmed_us) FROM risk_events WHERE kind='CLIENT') FROM positions)")
	trace := make(chan time.Time, 2)
	wireCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(w httptrace.WroteRequestInfo) {
		if w.Err == nil {
			trace <- time.Now()
		}
	}})
	send := g.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, r, api).Claim, api, time.Now)
	e, err := send.Dispatch(wireCtx, r.Intent)
	requireOK(t, err)
	var written time.Time
	select {
	case written = <-trace:
	case <-ctx.Done():
		t.Fatal("missing transport trace")
	}
	for range customers {
		requireOK(t, <-load)
	}
	duration := written.Sub(first.before)
	if first.before.IsZero() || written.Before(first.after) || duration > time.Second || len(trace) != 0 || sim.Stats().Writes != 1 ||
		e.Order.Quantity.String() != "0.1" || e.State != venue.Filled {
		t.Fatal(first.before, written, duration, sim.Stats(), e)
	}
	proof, fills, err := rWithClock(r).Recover(ctx, api, e.Order)
	requireOK(t, err)
	reported(t, d.b, hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "recovery", Reference: "wire", Evidence: proof, Fills: fills}, hedge.Applied)
	expect(t, d.a, `(SELECT count(*)=2 FROM customer_trades) AND (SELECT net=0 FROM positions)
 AND (SELECT count(*)=1 FROM venue_fills) AND (SELECT held=0 AND spent=7000 FROM hedge_holds)`)
	t.Logf("F16 original=%s fills=%v quotes=12 writes=1 held=0 net=0 commit_low=%s commit_high=%s wire=%s upper_bound_us=%d",
		e.Order.Key.ClientID, ids, first.before.UTC().Format(time.RFC3339Nano), first.after.UTC().Format(time.RFC3339Nano), written.UTC().Format(time.RFC3339Nano), duration.Microseconds())
}

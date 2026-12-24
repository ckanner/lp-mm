//go:build integration && pgrestart

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const pressureMerge = 200 * time.Millisecond // local fixture only
type pressureRow map[string]any
type pressureRun struct {
	t                       *testing.T
	d                       *database
	ctx                     context.Context
	ctl                     func(string, ...string) error
	origin                  time.Time
	rounds, workers, quotes int
	rand                    *rand.Rand
	s                       orders.Scope
	market                  pressureExchange
	routes                  map[string]pressureRoute
	customers               [3]*pgx.Conn
	pool                    []*pgx.Conn
	observer                *pgx.Conn
	gates                   map[string]*hedge.Gate
	writer                  string
	authority               *boardBench
}

func (p *pressureRun) emit(kind string, r pressureRow) {
	r["kind"] = kind
	raw, err := json.Marshal(r)
	requireOK(p.t, err)
	if len(raw) > 900 {
		p.t.Fatal("oversize pressure row")
	}
	p.t.Logf("P44 %s", raw)
}
func (p *pressureRun) now() int64            { return time.Since(p.origin).Nanoseconds() }
func (p *pressureRun) ns(at time.Time) int64 { return at.Sub(p.origin).Nanoseconds() }
func pressureValue(t *testing.T, key string, fallback, lo, hi int) int {
	raw := os.Getenv("LPMM_PRESSURE_" + key)
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < lo || v > hi {
		t.Fatal("invalid pressure parameter", key)
	}
	return v
}
func (p *pressureRun) observe(phase string) {
	var u syscall.Rusage
	requireOK(p.t, syscall.Getrusage(syscall.RUSAGE_SELF, &u))
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	before := p.now()
	var at time.Time
	var size, oldest int64
	var clients, waiting, queued int
	requireOK(p.t, p.d.b.QueryRow(p.ctx, `SELECT clock_timestamp(),pg_database_size(current_database()),
        (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND backend_type='client backend'),
        (SELECT count(DISTINCT pid) FROM pg_locks WHERE NOT granted),
        (SELECT count(*) FROM hedge_recovery_queue WHERE NOT closed),
        (SELECT coalesce(min(claimed_us),0) FROM hedge_recovery_queue JOIN hedge_dispatches USING(entity_id,order_id) WHERE NOT closed)`).Scan(&at, &size, &clients, &waiting, &queued, &oldest))
	p.emit("sample", pressureRow{"phase": phase, "start_ns": before, "done_ns": p.now(), "pg_utc_ns": at.UnixNano(),
		"cpu_ns": u.Utime.Nano() + u.Stime.Nano(), "heap_bytes": m.HeapAlloc, "pg_bytes": size, "clients": clients, "lock_waiters": waiting, "pending": queued, "oldest_utc_ns": oldest * 1000})
}
func (p *pressureRun) connections() {
	p.observer = connect(p.t, p.d.cfg)
	cfg := p.d.cfg.Copy()
	cfg.Tracer = pressureTracer{}
	for i := range p.customers {
		p.customers[i] = connect(p.t, cfg)
	}
	p.pool = make([]*pgx.Conn, p.workers)
	for i := range p.pool {
		p.pool[i] = connect(p.t, p.d.cfg)
	}
}
func (p *pressureRun) syncGates() {
	p.gates = make(map[string]*hedge.Gate)
	for _, id := range []string{"spot-1", "forced-1"} {
		g := hedge.NewGate(p.s.Entity, id, p.writer)
		requireOK(p.t, g.Sync(p.ctx, postgres.New(p.d.b)))
		p.gates[id] = g
	}
}
func (p *pressureRun) resume(epoch int) {
	start := startExecution()
	start.Expected = int64(2 * epoch)
	start.Writer = fmt.Sprintf("wave-%d", epoch)
	start.ID = "resume-" + start.Writer
	start.Required = []string{"spot-1", "forced-1"}
	_, err := p.changeControl(postgres.New(p.d.b), start)
	requireOK(p.t, err)
	p.writer = start.Writer
	p.syncGates()
}

// TestPressureReplay runs against a disposable fsync-enabled PostgreSQL 19.
// Only this process and the two loopback writers are measured. A local pass
// does not assign capacity, certify a venue, or approve C4 or D3.
func TestPressureReplay(t *testing.T) { runPressure(t, false) }

func TestPressureManagedReplay(t *testing.T) { runPressure(t, true) }

func runPressure(t *testing.T, managed bool) {
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var d *database
	var s orders.Scope
	var policy orders.Policy
	var authority *boardBench
	if managed {
		authority, policy = managedSite(t)
		d, s = authority.database, authority.scope
	} else {
		d, _ = orderSchema(t)
		extendSchema(t, d, "00016_recon")
		extendSchema(t, d, "00017_statements")
		extendSchema(t, d, "00025_fix_execution")
		explainTrades(t, d)
		s, policy = configureOrders(t, d)
	}
	seed := pressureValue(t, "SEED", 44, 1, 2147483647)
	p := &pressureRun{t: t, d: d, ctx: ctx, ctl: ctl, s: s, rand: rand.New(rand.NewPCG(uint64(seed), 44)),
		rounds: pressureValue(t, "ROUNDS", 1, 1, 3), workers: pressureValue(t, "WORKERS", 3, 2, 5), quotes: pressureValue(t, "QUOTES", 5, 1, 20)}
	p.routes = pressureRoutes(t, d, s, policy, &p.market, managed)
	p.authority = authority
	if managed {
		p.approvePressure()
	}
	p.connections()
	db := postgres.New(d.a)
	stop := stopExecution()
	stop.ID = "setup"
	halted, err := p.changeControl(db, stop)
	requireOK(t, err)
	requireOK(t, db.AckHalt(ctx, halted, "spot-1", "session-1"))
	p.origin = time.Now()
	p.emit("run", pressureRow{"origin_utc_ns": p.origin.UnixNano(), "seed": seed, "rounds": p.rounds, "workers": p.workers, "quotes": p.quotes, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.GOMAXPROCS(0), "pg": 190000, "merge_ns": pressureMerge.Nanoseconds()})
	p.observe("before")
	for round := 1; round <= p.rounds; round++ {
		p.resume(2*round - 1)
		for step := 1; step <= 4; step++ {
			sends := p.burst(round, step)
			for _, send := range sends {
				p.observe(send.group)
				p.settle(send, step)
			}
			if step == 2 {
				// Treat a lost control connection as permanent loss of this
				// writer. Verify the external statement before a new epoch.
				p.reconcile(round, true)
				p.resume(2 * round)
				if _, err := sends[0].dispatch.Dispatch(ctx, sends[0].req.Intent); !errors.Is(err, venue.ErrUnavailable) {
					t.Fatal("old writer revived", err)
				}
			}
		}
		p.reconcile(round, false)
	}
	if managed {
		p.proveAuthority()
	}
	p.observe("after")
}

type pressureAnswer struct {
	row     pressureRow
	err     error
	receipt orders.Receipt
	pid     int32
}

func (p *pressureRun) quote(c *pgx.Conn, group, id, pair string) (pressureAnswer, orders.Quote) {
	var q orders.Quote
	begin := p.now()
	err := postgres.New(c).WithinFacts(p.ctx, func(f *postgres.Facts) error {
		var err error
		q, err = f.RequestQuote(p.ctx, p.s, orders.Request{Pair: pair, Side: "BUY"})
		return err
	})
	return pressureAnswer{row: pressureRow{"group": group, "id": id, "pair": pair, "start_ns": begin, "done_ns": p.now(), "quote": q.QuoteID}, err: err}, q
}
func (p *pressureRun) order(c *pgx.Conn, group, id string, x orders.Intent) pressureAnswer {
	measured := timedCommit{Conn: c}
	var receipt orders.Receipt
	var stats pressureQueryStats
	ctx := context.WithValue(p.ctx, pressureQueryKey{}, &stats)
	begin := p.now()
	err := postgres.New(&measured).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, err := executeOrder(p.s, x, &receipt)(ctx, f)
		return err
	})
	row := pressureRow{"group": group, "id": id, "client": x.ClientOrderID, "quote": x.QuoteID, "pair": receipt.Pair,
		"start_ns": begin, "done_ns": p.now(), "fill": receipt.FillID, "amount": receipt.Amount, "qty": receipt.Quantity,
		"price": receipt.Price, "commit_low_ns": p.ns(measured.before), "commit_high_ns": p.ns(measured.after), "filled_utc_ns": receipt.FilledAt.UnixNano()}
	if measured.before.IsZero() {
		row["commit_low_ns"] = 0
	}
	if measured.after.IsZero() {
		row["commit_high_ns"] = 0
	}
	if receipt.FilledAt.IsZero() {
		row["filled_utc_ns"] = 0
	}
	stats.annotate(row)
	return pressureAnswer{row: row, err: err, receipt: receipt, pid: int32(c.PgConn().PID())}
}

type pressureGroup struct {
	step       int
	name, pair string
	requests   [3]orders.Intent
	hints      chan hedge.CommitHint
}

// Normal and forced requests share one burst so their two permits overlap.
// The production gate cancels an individual transport after 500 ms. Waiting
// for a whole wave before starting the other would not exercise a dual stop.
func (p *pressureRun) burst(round, step int) []*pressureSend {
	width := 1
	if step == 4 {
		width = 2
	}
	groups := make([]pressureGroup, width)
	for j := range groups {
		g := &groups[j]
		g.step = step + j
		g.pair = btcRisk.Instrument
		if g.step == 5 {
			g.pair = "ETH/USDT"
		}
		g.name = fmt.Sprintf("r%d-g%d", round, g.step)
		for i := range 2 {
			id := fmt.Sprintf("%s-q%d", g.name, i)
			a, q := p.quote(p.d.a, g.name, id, g.pair)
			requireOK(p.t, a.err)
			a.row["outcome"] = "OK"
			p.emit("quote", a.row)
			g.requests[i] = orders.Intent{ClientOrderID: fmt.Sprintf("%s-c%d", g.name, i), QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
		}
		g.requests[2] = g.requests[0]
	}
	// A receipt wakes the relevant instrument directly. Quote logging,
	// unrelated instruments and delayed duplicates cannot hold that wake.
	start := make(chan struct{})
	results := make(chan pressureAnswer, width*(len(p.pool)*p.quotes+3))
	type release struct {
		index int
		batch hedge.WakeBatch
		at    int64
		err   error
	}
	releases := make(chan release, width)
	var workers, customers sync.WaitGroup
	for j := range groups {
		g := &groups[j]
		g.hints = make(chan hedge.CommitHint, 3)
		workers.Go(func() {
			batch, e := hedge.Coalesce(p.ctx, g.hints, 2, pressureMerge, time.Now)
			releases <- release{j, batch, p.now(), e}
		})
	}
	finish := p.observeCustomers()
	for _, i := range p.rand.Perm(len(p.pool) + 3) {
		if i < 3 {
			customers.Go(func() {
				<-start
				for j := range groups {
					g := &groups[j]
					a := p.order(p.customers[i], g.name, fmt.Sprintf("%s-t%d", g.name, i), g.requests[i])
					if a.err == nil && !a.receipt.Replay && !a.receipt.Mismatch {
						g.hints <- hedge.CommitHint{Key: risk.Key{Entity: p.s.Entity, Instrument: g.pair}, Fill: a.receipt.FillID,
							From: p.origin.Add(time.Duration(a.row["commit_low_ns"].(int64)))}
					}
					results <- a
				}
			})
			continue
		}
		workers.Go(func() {
			<-start
			for n := range p.quotes {
				for j := range groups {
					g := &groups[j]
					result, _ := p.quote(p.pool[i-3], g.name, fmt.Sprintf("%s-w%d-%d", g.name, i-3, n), g.pair)
					results <- result
				}
			}
		})
	}
	workers.Go(func() {
		customers.Wait()
		for j := range groups {
			close(groups[j].hints)
		}
	})
	var stopStarted int64
	defer func() {
		workers.Wait()
		close(results)
		var replies, trades []pressureAnswer
		for a := range results {
			replies = append(replies, a)
			if a.pid != 0 {
				trades = append(trades, a)
			}
		}
		finish(trades)
		for _, a := range replies {
			kind, outcome := "quote", "OK"
			if a.pid != 0 {
				kind = "trade"
				if a.receipt.Replay {
					outcome = "REPLAY"
				}
			}
			if stopStarted != 0 && kind == "quote" && errors.Is(a.err, orders.ErrUnavailable) && a.row["done_ns"].(int64) >= stopStarted {
				outcome = "HALTED_IN_LOAD"
			} else if a.err != nil || a.receipt.Mismatch {
				outcome = "FAILED"
				p.t.Errorf("%s: %v", a.row["id"], a.err)
			}
			a.row["outcome"] = outcome
			p.emit(kind, a.row)
		}
		if len(replies) != cap(results) || len(trades) != width*3 {
			p.t.Error("lost pressure responses")
		}
	}()
	close(start)
	sends := make([]*pressureSend, width)
	for range groups {
		r := <-releases
		requireOK(p.t, r.err)
		g := groups[r.index]
		send := p.prepare(g.name, g.pair, g.step, r.at, r.batch.Count)
		sends[r.index] = send
		send.submit(p)
		if send.qty != "0.1" {
			// Never postpone a still-open fill to manufacture a merged sample.
			// Its actual wire remains visible, but it cannot pass the two-fill
			// assertion of this specific drill.
			p.t.Fatal("merge deadline produced a split hedge", g.name)
		}
	}
	if width == 2 {
		stopStarted = p.halt(round, sends)
	}
	return sends
}
func (p *pressureRun) compareStatements(seq int) recon.Report {
	t, d := p.t, p.d
	ref := fmt.Sprintf("cut-%d", seq)
	c := capture(t, d, recon.Capture{Entity: p.s.Entity, Reference: ref, Actor: "operator", Owner: "finance", Zone: "Asia/Hong_Kong"})
	batch := recon.Batch{Entity: p.s.Entity, Actor: "collector", Owner: "finance", Reference: ref, CutID: c.ID}
	for _, s := range p.market.statements(c) {
		pg := statementPage(c, s, recon.SpotA)
		pg.Sequence, pg.Cursor = int64(seq), ref
		if seq > 1 {
			pg.Previous = fmt.Sprintf("cut-%d", seq-1)
		}
		apply(p.ctx, d.a, statementAdd(pg)).check(t, nil, false)
		batch.Statements = append(batch.Statements, recon.Cursor{Source: pg.Source, Cursor: pg.Cursor})
	}
	report := statementCompare(t, d, batch, nil)
	if len(report.Findings) > 0 {
		t.Fatalf("recon discrepancies %d first=%+v", len(report.Findings), report.Findings[0])
	}
	return report
}

func (p *pressureRun) reconcile(round int, recovery bool) {
	t, d := p.t, p.d
	seq, planned, expectedFills := round*2, round*5, round*6
	if recovery {
		seq--
		planned -= 3
		expectedFills -= 4
	}
	report := p.compareStatements(seq)
	if p.authority != nil {
		p.checkWallet(round, seq)
	}
	var trades, receipts, budgets, hedges, fills, open, unbalanced, net, journals int
	var used, held string
	requireOK(t, d.a.QueryRow(p.ctx, `SELECT (SELECT count(*) FROM customer_trades),(SELECT count(*) FROM order_receipts),
        (SELECT count(*) FROM budget_decisions),(SELECT count(*) FROM venue_orders),(SELECT count(*) FROM venue_fills),
        (SELECT count(*) FROM hedge_recovery_queue WHERE NOT closed),
        (SELECT count(*) FROM (SELECT journal_id,currency FROM entries GROUP BY journal_id,currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0) j),
        (SELECT count(*) FROM positions WHERE net<>0),(SELECT count(*) FROM journals),
        (SELECT trim_scale(sum(used))::text FROM capacity_usage),(SELECT trim_scale(sum(held))::text FROM hedge_holds)`).Scan(
		&trades, &receipts, &budgets, &hedges, &fills, &open, &unbalanced, &net, &journals, &used, &held))
	posts, reads, limited := p.market.stats()
	p.emit("recon", pressureRow{"round": round, "cut": seq, "trades": trades, "receipts": receipts, "budgets": budgets, "hedges": hedges,
		"fills": fills, "open": open, "unbalanced": unbalanced, "nonzero_positions": net, "used": used, "held": held,
		"journals": journals, "checks": len(report.Checks), "findings": len(report.Findings), "posts": posts, "reads": reads, "throttled": limited, "done_ns": p.now()})
	if trades != planned*2 || trades != receipts || receipts != budgets || hedges != planned || fills != expectedFills || posts != hedges ||
		open+unbalanced+net != 0 || held != "0" || len(report.Checks) != 12 || limited != round {
		t.Fatal("pressure reconciliation mismatch")
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM venue_orders WHERE state<>'FILLED' OR in_flight<>0)
        AND NOT EXISTS(SELECT FROM pending_hedges)
        AND NOT EXISTS(SELECT FROM hedge_inventory WHERE refresh_required)`)
	for _, asset := range []string{"BTC", "ETH", "USDT"} {
		var debit, credit string
		requireOK(t, d.b.QueryRow(p.ctx, `SELECT trim_scale(sum(amount) FILTER (WHERE side='D'))::text,
            trim_scale(sum(amount) FILTER (WHERE side='C'))::text FROM entries WHERE currency=$1`, asset).Scan(&debit, &credit))
		p.emit("balance", pressureRow{"round": round, "cut": seq, "asset": asset, "debit": debit, "credit": credit})
		if debit != credit {
			t.Fatal("unbalanced", asset)
		}
	}
}

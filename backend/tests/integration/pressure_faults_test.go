//go:build integration && pgrestart

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type pressureResult struct {
	e   venue.Evidence
	err error
}
type pressureSend struct {
	pressureRoute
	group, node string
	mode        risk.Mode
	dispatch    hedge.Dispatcher
	arrived     <-chan struct{}
	result      chan pressureResult
	order       venue.Order
	hold        bool
	qty         string
	wire        int64
}

func (p *pressureRun) prepare(group, pair string, step int, ready int64, merged int) *pressureSend {
	begin := p.now()
	t, d := p.t, p.d
	db := postgres.New(d.b)
	wakes, err := db.DueRisk(p.ctx, p.s.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 10)
	requireOK(t, err)
	var due time.Time
	for _, w := range wakes {
		if w.Instrument == pair {
			due = w.At
		}
	}
	if due.IsZero() {
		t.Fatal(group, "missing durable wake")
	}
	s := &pressureSend{pressureRoute: p.routes[pair], group: group, node: "spot-1", hold: step >= 4, result: make(chan pressureResult, 1)}
	s.req.Intent.Trigger = group
	id := s.req.Intent.ClientID()
	swept := p.now()
	var plan postgres.HedgeResult
	if step == 1 {
		// Valid route with a minimum notional above this order. The
		// subsequent decision must retain the original customer clock.
		blocked := s.req
		blocked.Routes = append([]hedge.Route(nil), s.req.Routes...)
		blocked.Routes[0].Rules.MinNotional = units(t, "9000")
		start := p.now()
		requireOK(t, apply(p.ctx, d.a, reserveHedge(blocked, &plan)).err)
		if plan.ID != 0 || plan.Reason != "NO_EXECUTABLE_ROUTE" {
			t.Fatal(plan)
		}
		p.emit("attempt", pressureRow{"group": group, "client": id, "start_ns": start, "done_ns": p.now(), "outcome": plan.Reason, "writes": 0})
	}
	reserving := p.now()
	apply(p.ctx, d.a, reserveHedge(s.req, &plan)).check(t, nil, false)
	reserved := p.now()
	// The wake hint can move forward. Only the surviving position's
	// first uncovered fill can start the customer-to-wire clock.
	var earliest, excess int64
	requireOK(t, d.a.QueryRow(p.ctx, `SELECT p.excess_us, min(e.confirmed_us)
        FROM positions p JOIN order_receipts o ON p.entity_id=o.entity_id AND o.pair=p.instrument
        JOIN order_intents i ON i.id=o.intent_id
        JOIN risk_events e ON e.id=o.fill_id AND e.entity_id=o.entity_id
        WHERE i.client_order_id IN ($1,$2) GROUP BY p.excess_us HAVING count(*)=2 OR $3::boolean`,
		group+"-c0", group+"-c1", plan.Decision.Sendable.String() == "0.05").Scan(&excess, &earliest))
	if excess != earliest {
		t.Fatal("exposure start reset", excess, earliest)
	}
	s.mode = plan.Decision.Mode
	if s.mode == risk.Forced {
		s.node = "forced-1"
	}
	s.qty = plan.Decision.Sendable.String()
	quantity := 10
	if s.qty == "0.05" {
		quantity = 5
	}
	if s.qty != pressureCents(quantity) || (step == 5 && s.mode != risk.Forced) || (step != 5 && s.mode != risk.Normal) {
		t.Fatal(group, plan)
	}
	s.arrived = p.market.prepare(pair, id, step, quantity)
	s.dispatch = p.gates[s.node].Bind(db.CheckHedgeWrite, dispatchFixture(d.a, s.req, s.api).Claim, s.api, time.Now)
	p.emit("plan", pressureRow{"group": group, "client": id, "node": s.node, "pair": pair, "mode": s.mode, "qty": plan.Decision.Sendable.String(),
		"ready_ns": ready, "merged": merged, "start_ns": begin, "swept_ns": swept, "reserve_ns": reserving, "reserved_ns": reserved,
		"wake_utc_ns": due.UnixNano(), "excess_utc_ns": excess * 1000, "done_ns": p.now()})
	if step == 2 {
		// Occupy the account's durable send slot. No TCP attempt is
		// allowed before its expiry, including from a different worker.
		var next int64
		requireOK(t, d.a.QueryRow(p.ctx, `UPDATE hedge_send_slots SET next_us=(extract(epoch FROM clock_timestamp())*1000000)::bigint+150000 RETURNING next_us`).Scan(&next))
		posts, _, _ := p.market.stats()
		start := p.now()
		_, err := s.dispatch.Dispatch(p.ctx, s.req.Intent)
		after, _, _ := p.market.stats()
		if !errors.Is(err, venue.ErrUnavailable) || posts != after {
			t.Fatal("quota did not fence write", err)
		}
		p.emit("attempt", pressureRow{"group": group, "client": id, "start_ns": start, "done_ns": p.now(), "outcome": "SUBMIT_LIMIT", "writes": after - posts, "until_utc_ns": next * 1000})
		wait := time.UnixMicro(next).Sub(orderClock(t, d))
		if wait > 0 {
			time.Sleep(wait)
		}
	}
	return s
}
func (s *pressureSend) submit(p *pressureRun) {
	trace := make(chan int64, 3)
	var claiming, claimed, checked, connected, reused atomic.Int64
	d := s.dispatch
	d.Claim = func(ctx context.Context, i hedge.Intent) (hedge.Permit, error) {
		claiming.Store(p.now())
		permit, err := s.dispatch.Claim(ctx, i)
		claimed.Store(p.now())
		return permit, err
	}
	d.Enter = func(ctx context.Context, permit hedge.Permit) (context.Context, func(), error) {
		bounded, release, err := s.dispatch.Enter(ctx, permit)
		checked.Store(p.now())
		return bounded, release, err
	}
	ctx := httptrace.WithClientTrace(p.ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		connected.Store(p.now())
		if info.Reused {
			reused.Store(1)
		}
	}, WroteRequest: func(w httptrace.WroteRequestInfo) {
		if w.Err == nil {
			trace <- p.now()
		}
	}})
	before, _, _ := p.market.stats()
	started := p.now()
	go func() { e, err := d.Dispatch(ctx, s.req.Intent); s.result <- pressureResult{e, err} }()
	select {
	case <-s.arrived:
	case <-time.After(5 * time.Second):
		select {
		case got := <-s.result:
			p.t.Fatal("write did not reach venue", s.group, got.err)
		default:
			p.t.Fatal("venue stalled before observing order")
		}
	}
	var wire int64
	select {
	case wire = <-trace:
	case <-p.ctx.Done():
		p.t.Fatal("missing network timestamp")
	}
	after, _, _ := p.market.stats()
	if after-before != 1 || len(trace) != 0 {
		p.t.Fatal("multiple submits")
	}
	s.wire = wire
	p.emit("wire", pressureRow{"claim_ns": claiming.Load(), "claimed_ns": claimed.Load(), "checked_ns": checked.Load(), "connected_ns": connected.Load(), "reused": reused.Load(), "group": s.group, "client": s.req.Intent.ClientID(), "start_ns": started, "wire_ns": wire, "done_ns": p.now(), "writes": after - before})
	if !s.hold {
		got := <-s.result
		requireOK(p.t, got.err)
		s.order = got.e.Order
	}
}
func (s *pressureSend) read(p *pressureRun) hedge.Report {
	proof, fills, err := rWithClock(s.req).Recover(p.ctx, s.api, s.order)
	requireOK(p.t, err)
	return hedge.Report{Intent: s.req.Intent, Actor: "recovery", Channel: hedge.Query, Reference: "pressure", Evidence: proof, Fills: fills}
}
func (p *pressureRun) settle(s *pressureSend, step int) {
	id := s.req.Intent.ClientID()
	if id != s.order.Key.ClientID {
		p.t.Fatal("lost original client ID")
	}
	start := p.now()
	report := s.read(p)
	if step == 2 {
		p.restart(s, report)
	} else {
		a := reported(p.t, p.d.b, report, hedge.Applied)
		if step == 3 {
			if a.Filled.String() != "0.04" || a.State != venue.Partial {
				p.t.Fatal(a)
			}
			reported(p.t, p.d.b, report, hedge.Duplicate)
			assertPending(p.t, p.d.a, s.req.Intent.Key, "0.06", "0")
			p.emit("attempt", pressureRow{"group": s.group, "client": id, "start_ns": start, "done_ns": p.now(), "outcome": "PARTIAL", "writes": 0, "filled": "0.04", "pending": "0.06"})
			p.market.complete(id)
			report = s.read(p)
			a = reported(p.t, p.d.b, report, hedge.Applied)
		}
		if a.State != venue.Filled {
			p.t.Fatal(a)
		}
	}
	reported(p.t, p.d.b, report, hedge.Duplicate)
	assertPending(p.t, p.d.a, s.req.Intent.Key, "0", "0")
	p.emit("settle", pressureRow{"group": s.group, "client": id, "start_ns": start, "done_ns": p.now(), "state": report.Evidence.State,
		"filled": report.Evidence.Filled.String(), "fills": len(report.Fills), "duplicate": true})
}
func (p *pressureRun) halt(round int, pending []*pressureSend) int64 {
	t, ctx := p.t, p.ctx
	db := postgres.New(p.d.b)
	cmd := stopExecution()
	cmd.ID = fmt.Sprintf("stop-%d", round)
	// Both original writes are in flight. Queue checks of their original
	// intents, never fresh sends. TestHedgeHaltUnderLoad separately covers
	// a forced order waiting at the gate before its first external write.
	// Stop uses a separate control connection and explicit synchronization.
	queue := make(chan *pressureSend, len(pending))
	for _, s := range pending {
		queue <- s
	}
	close(queue)
	queued := p.now()
	before, _, _ := p.market.stats()
	start := p.now()
	stop, err := p.changeControl(db, cmd)
	requireOK(t, err)
	committed := p.now()
	// Require two actual requests to remain in flight through the halt
	// commit. A transport that timed out earlier cannot prove F15.
	stalled := p.market.inFlight()
	if stalled != 2 || len(queue) != 2 {
		t.Fatal("lost in-flight overlap", stalled)
	}
	for _, s := range pending {
		if len(s.result) != 0 {
			t.Fatal("sender completed before halt", s.node)
		}
	}
	ended := make(map[string]int64)
	for _, s := range pending {
		requireOK(t, p.gates[s.node].Sync(ctx, db))
	}
	for s := range queue {
		got := <-s.result
		if !errors.Is(got.err, venue.ErrUnknown) {
			t.Fatal("unacknowledged order was not unknown", got.err)
		}
		s.order = got.e.Order
		requireOK(t, p.gates[s.node].Sync(ctx, db))
		if _, err := s.dispatch.Dispatch(ctx, s.req.Intent); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("stale writer accepted", err)
		}
		ended[s.node] = p.now()
	}
	proof, err := db.ExecutionProgress(ctx, p.s.Entity, cmd.ID)
	requireOK(t, err)
	end := p.now()
	after, _, _ := p.market.stats()
	if before != after || !proof.AllStopped() || proof.Control != stop || len(ended) != 2 {
		t.Fatal("incomplete stop", proof, ended)
	}
	for _, s := range pending {
		var ack int64
		for _, node := range proof.Acks {
			if node.ID == s.node {
				ack = node.At.UnixNano()
			}
		}
		p.emit("attempt", pressureRow{"group": s.group, "client": s.req.Intent.ClientID(), "outcome": "HALTED", "node": s.node,
			"start_ns": start, "done_ns": ended[s.node], "ack_utc_ns": ack, "writes": after - before})
	}
	p.emit("halt", pressureRow{"round": round, "id": cmd.ID, "revision": stop.Revision, "required": proof.Required, "start_ns": start,
		"stalled": stalled, "queued_ns": queued, "committed_ns": committed, "done_ns": end, "accepted_utc_ns": stop.ChangedAt.UnixNano(), "writes": after - before})
	quote, _ := p.quote(p.d.a, pending[0].group, cmd.ID, btcRisk.Instrument)
	if !errors.Is(quote.err, orders.ErrUnavailable) {
		t.Fatal("quote accepted during stop", quote.err)
	}
	quote.row["outcome"] = "HALTED"
	p.emit("quote", quote.row)
	return start
}

func (p *pressureRun) restart(s *pressureSend, report hedge.Report) {
	d, t := p.d, p.t
	ctx, cancel := context.WithTimeout(p.ctx, 15*time.Second)
	defer cancel()
	execute(t, d.b, "BEGIN; LOCK TABLE hedge_reports IN SHARE MODE")
	result := make(chan error, 1)
	pid := int32(d.a.PgConn().PID())
	go func() { _, err := postgres.New(d.a).RecordHedgeReport(ctx, report); result <- err }()
	for {
		var held bool
		requireOK(t, d.b.QueryRow(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))
            AND (SELECT count(DISTINCT relation)=2 FROM pg_locks WHERE pid=$1 AND granted AND mode='RowExclusiveLock'
                AND relation IN ('journals'::regclass,'risk_events'::regclass))`, pid).Scan(&held))
		if held {
			break
		}
		select {
		case err := <-result:
			t.Fatal("report missed interruption", err)
		default:
		}
	}
	// Keep real quote transactions waiting on this uncommitted fill. Their
	// interrupted requests belong in the technical-error denominator too.
	blocked := make(chan pressureAnswer, len(p.pool))
	var ids []int32
	for i, c := range p.pool {
		ids = append(ids, int32(c.PgConn().PID()))
		go func() {
			a, _ := p.quote(c, s.group, fmt.Sprintf("%s-lost-%d", s.group, i), s.req.Intent.Instrument)
			blocked <- a
		}()
	}
	for {
		var waiting int
		requireOK(t, d.b.QueryRow(ctx, `SELECT count(*) FROM unnest($1::int[]) p WHERE cardinality(pg_blocking_pids(p))>0`, ids).Scan(&waiting))
		if waiting == len(ids) {
			break
		}
		select {
		case a := <-blocked:
			t.Fatal("expected blocked quote", a.err)
		default:
		}
	}
	p.observe("blocked-" + s.group)

	begin := p.now()
	requireOK(t, p.ctl("stop", "-m", "immediate"))
	stopped := p.now()
	for _, g := range p.gates {
		if err := g.Sync(ctx, postgres.New(d.b)); err == nil {
			t.Fatal("control survived primary loss")
		}
	}
	if err := <-result; err == nil {
		t.Fatal("report escaped crash")
	}
	for range ids {
		a := <-blocked
		if a.err == nil {
			t.Fatal("quote escaped crash")
		}
		a.row["outcome"] = "PRIMARY_LOST"
		p.emit("quote", a.row)
	}
	requireOK(t, p.ctl("start"))
	d.a, d.b = connect(t, d.cfg), connect(t, d.cfg)
	restored := p.now()
	p.connections()
	p.fence(s)
	id := s.req.Intent.ClientID()
	expect(t, d.a, `(SELECT state='SENDING' AND in_flight=0.1 FROM venue_orders WHERE client_order_id=$1)
        AND (SELECT sum(held)>0 FROM hedge_holds) AND (SELECT count(*)=1 FROM hedge_recovery_queue WHERE NOT closed)
        AND (SELECT sum(net)=-0.1 FROM positions)`, id)
	p.market.mu.Lock()
	p.market.orders[id].throttle = true
	p.market.mu.Unlock()
	posts, _, _ := p.market.stats()
	worker := hedge.Recovery{Store: postgres.New(d.a), Policy: hedge.ProbePolicy{Lease: time.Second, Initial: 1100 * time.Millisecond, Maximum: 2 * time.Second,
		EscalateAfter: time.Minute, EscalateAttempts: 3}, Resolve: func(k venue.Key) (spot.Route, venue.OrderLookup, error) {
		if k != s.order.Key {
			return spot.Route{}, nil, venue.ErrInvalid
		}
		return rWithClock(s.req), s.api, nil
	}}
	first := p.now()
	desk := demoDesk(p.s.Entity)
	desk.Accounts = []hedge.Account{{Venue: s.order.Key.Venue, Name: s.order.Key.Account}}
	failed := nextProbeOf(t, worker, desk)
	if failed.Reason != hedge.Unavailable || failed.ClientID() != id || failed.Next.IsZero() {
		t.Fatal(failed)
	}
	expect(t, d.a, "(SELECT sum(held)>0 FROM hedge_holds) AND (SELECT sum(net)=-0.1 FROM positions)")
	p.observe("limited-" + s.group)
	p.emit("attempt", pressureRow{"group": s.group, "client": id, "start_ns": first, "done_ns": p.now(), "outcome": "QUERY_LIMIT", "writes": 0, "until_utc_ns": failed.Next.UnixNano()})
	got := nextProbeOf(t, worker, desk)
	end := p.now()
	after, _, _ := p.market.stats()
	if got.Assessment.Outcome != hedge.Applied || got.ClientID() != id || got.Started.Before(failed.Next) || after != posts {
		t.Fatal("original lookup failed", got)
	}
	p.emit("restart", pressureRow{"group": s.group, "client": id, "start_ns": begin, "stopped_ns": stopped, "restored_ns": restored, "done_ns": end,
		"waiting": len(ids), "rolled_back": 1, "preserved": "0.1", "retry_utc_ns": got.Started.UnixNano(), "writes": after - posts})
}

// A revoked process may confirm cancellation but cannot regain its old
// writer authority. Query the original ID while both nodes remain halted.
func (p *pressureRun) fence(s *pressureSend) {
	db := postgres.New(p.d.b)
	cmd := stopExecution()
	cmd.ID = "fence-" + s.group
	before, _, _ := p.market.stats()
	start := p.now()
	state, err := p.changeControl(db, cmd)
	requireOK(p.t, err)
	committed := p.now()
	for _, g := range p.gates {
		requireOK(p.t, g.Sync(p.ctx, db))
	}
	proof, err := db.ExecutionProgress(p.ctx, p.s.Entity, cmd.ID)
	requireOK(p.t, err)
	end := p.now()
	after, _, _ := p.market.stats()
	if !proof.AllStopped() || len(proof.Required) != 2 || proof.Control != state || before != after {
		p.t.Fatal("recovery fence not proven")
	}
	r := pressureRow{"id": cmd.ID, "group": s.group, "revision": state.Revision, "required": proof.Required, "start_ns": start,
		"committed_ns": committed, "done_ns": end, "accepted_utc_ns": state.ChangedAt.UnixNano(), "writes": after - before}
	for _, ack := range proof.Acks {
		r[ack.ID+"_utc_ns"] = ack.At.UnixNano()
	}
	p.emit("fence", r)
}

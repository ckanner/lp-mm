//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Hold a written request in the transport. The venue response is lost,
// and even after cancellation its completion must be confirmed separately.
type delayedReply struct {
	sender   venue.Sender
	written  chan<- venue.Order
	canceled chan<- struct{}
	release  <-chan struct{}
}

func (d delayedReply) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	if _, err := d.sender.SendOnce(ctx, o); err != nil {
		return venue.Evidence{}, err
	}
	d.written <- o
	<-ctx.Done()
	close(d.canceled)
	<-d.release
	return venue.Evidence{}, ctx.Err()
}

func TestHedgeHaltUnderLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	d, _ := recoverySchema(t)
	control := postgres.New(connect(t, d.cfg))
	start := startExecution()
	_, err := control.ChangeExecution(ctx, start)
	requireOK(t, err)
	ordinary, forced := hedge.NewGate(start.Entity, "spot-1", start.Writer), hedge.NewGate(start.Entity, "fx-1", start.Writer)
	requireOK(t, ordinary.Sync(ctx, control))
	requireOK(t, forced.Sync(ctx, control))
	stockFixture(t, d, "100")
	eth := risk.Key{Entity: start.Entity, Instrument: "ETH/USDT"}
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	hedgePosition(t, d, eth, 2, "-0.3")
	a, b := hedgeRequest(t, d, btcRisk), hedgeRequest(t, d, eth)
	b.Risk.Config.MaxExcess = time.Microsecond
	b.Risk.At = time.Now().UTC().Truncate(time.Microsecond)
	var pre risk.Decision
	apply(ctx, d.a, riskRun(b.Risk, b.Marks, &pre)).check(t, nil, false)
	var normal, expired postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(a, &normal)).check(t, nil, false)
	apply(ctx, d.b, reserveHedge(b, &expired)).check(t, nil, false)
	if normal.Decision.Mode != risk.Normal || expired.Decision.Mode != risk.Forced {
		t.Fatal(normal, expired)
	}

	sim := hedgeSimulator(t, simvenue.Match)
	written := make(chan venue.Order, 1)
	canceled, drain := make(chan struct{}), make(chan struct{})
	finish := make(chan error, 2)
	out := delayedReply{sender: sim, written: written, canceled: canceled, release: drain}
	send := ordinary.Bind(postgres.New(d.a).CheckHedgeWrite, dispatchFixture(d.a, a, sim).Claim, out, time.Now)
	go func() { _, err := send.Dispatch(ctx, a.Intent); finish <- err }()
	var original venue.Order
	select {
	case original = <-written:
	case err := <-finish:
		t.Fatalf("before slow send: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	queued, release := make(chan struct{}), make(chan struct{})
	check := func(ctx context.Context, c hedge.Control, node string, p hedge.Permit) error {
		err := postgres.New(d.b).CheckHedgeWrite(ctx, c, node, p)
		if p.OrderID != 0 && err == nil {
			close(queued)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return err
	}
	fast := forced.Bind(check, dispatchFixture(d.b, b, sim).Claim, sim, time.Now)
	go func() { _, err := fast.Dispatch(ctx, b.Intent); finish <- err }()
	select {
	case <-queued:
	case err := <-finish:
		t.Fatalf("before forced queue: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	requested := time.Now()
	stop, err := control.ChangeExecution(ctx, stopExecution())
	requireOK(t, err)
	requireOK(t, ordinary.Sync(ctx, control))
	requireOK(t, forced.Sync(ctx, control))
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	partial, err := control.ExecutionProgress(ctx, start.Entity, stop.ID)
	requireOK(t, err)
	if len(partial.Acks) != 1 || partial.Acks[0].ID != "fx-1" {
		t.Fatal(partial)
	}
	close(drain)
	close(release)
	for range 2 {
		if e := <-finish; !errors.Is(e, venue.ErrUnknown) {
			t.Fatal(e)
		}
	}
	requireOK(t, ordinary.Sync(ctx, control))
	elapsed := time.Since(requested)
	ack, err := control.ExecutionProgress(ctx, start.Entity, stop.ID)
	requireOK(t, err)
	if elapsed > time.Second || len(ack.Acks) != 2 || sim.Stats().Sends != 1 {
		t.Fatal(elapsed, ack, sim.Stats())
	}
	for _, a := range ack.Acks {
		if a.At.Before(stop.ChangedAt) || a.At.Sub(stop.ChangedAt) > time.Second {
			t.Fatal(a)
		}
	}
	for _, task := range []struct {
		d hedge.Dispatcher
		i hedge.Intent
	}{{send, a.Intent}, {fast, b.Intent}} {
		if _, err := task.d.Dispatch(ctx, task.i); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
	}
	// Recovery is independent of admission. The unknown forced intent stays held.
	a.Routes[0].Now = time.Now
	e, fills, err := a.Routes[0].Recover(ctx, sim, original)
	requireOK(t, err)
	reported(t, d.a, hedge.Report{Intent: a.Intent, Channel: hedge.Query, Actor: "checker", Reference: "after-stop", Evidence: e, Fills: fills}, hedge.Applied)
	assertPending(t, d.a, btcRisk, "0", "0")
	assertPending(t, d.b, eth, "0.2", "0")
	expect(t, d.b, "(SELECT count(*)=2 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM venue_fills)")
	t.Logf("F15 local requested=%s command=%s nodes=%v elapsed=%s writes=%d during_halt_verified=%s",
		requested.UTC().Format(time.RFC3339Nano), stop.ID, ack.Acks, elapsed, sim.Stats().Writes, original.Key.ClientID)
}

func TestHedgeResumeRejectsOldQueue(t *testing.T) {
	ctx := t.Context()
	d, _ := recoverySchema(t)
	control := postgres.New(d.b)
	first := startExecution()
	first.Required = []string{"spot-1"}
	c, err := control.ChangeExecution(ctx, first)
	requireOK(t, err)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	gate := hedge.NewGate(c.Entity, "spot-1", c.Writer)
	requireOK(t, gate.Sync(ctx, control))
	sim := hedgeSimulator(t, simvenue.Match)
	bind := func(g *hedge.Gate) hedge.Dispatcher {
		return g.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, req, sim).Claim, sim, time.Now)
	}
	stale := bind(gate)
	stop, err := control.ChangeExecution(ctx, stopExecution())
	requireOK(t, err)
	if _, err = stale.Dispatch(ctx, req.Intent); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	requireOK(t, gate.Sync(ctx, control))
	resume := first
	resume.ID, resume.Writer, resume.Expected = "restart", "writer-2", stop.Revision
	_, err = control.ChangeExecution(ctx, resume)
	requireOK(t, err)
	current := hedge.NewGate(c.Entity, "spot-1", resume.Writer)
	requireOK(t, current.Sync(ctx, control))
	requireOK(t, gate.Sync(ctx, control))
	for _, d := range []hedge.Dispatcher{stale, bind(gate), bind(current)} {
		if _, err = d.Dispatch(ctx, req.Intent); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal(err)
		}
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM hedge_dispatches)")
	apply(ctx, d.a, withdrawHedge(req)).check(t, nil, false)
	hedgePosition(t, d, btcRisk, 2, "0.1")
	req.Intent.Trigger = "fresh"
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	e, err := bind(current).Dispatch(ctx, req.Intent)
	if err != nil || e.Order.Quantity.String() != "0.1" || sim.Stats().Writes != 1 {
		t.Fatal(e, err, sim.Stats())
	}
	t.Log("F17 stale sender and pre-resume plan blocked; new writer recomputed 0.1 from latest position")
}

func TestHedgeGateRejectsUnverifiedBalance(t *testing.T) {
	ctx := t.Context()
	d, _ := recoverySchema(t)
	s := postgres.New(d.a)
	c, err := s.ChangeExecution(ctx, startExecution())
	requireOK(t, err)
	stock := stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	p, err := s.AcquireHedge(ctx, r)
	requireOK(t, err)
	requireOK(t, s.CheckHedgeWrite(ctx, c, "spot-1", p))
	reject := func(p hedge.Permit) {
		t.Helper()
		if err := s.CheckHedgeWrite(ctx, c, "spot-1", p); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("stale write escaped", err)
		}
	}
	forged := p
	forged.Order.Quantity = units(t, "0.3")
	reject(forged)
	// Isolate the held-asset overlap flag without changing any other fence.
	execute(t, d.b, "UPDATE hedge_inventory SET refresh_required=true WHERE asset='USDT'")
	reject(p)
	// A new observation clears the flag, but not for the old dispatch cut.
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&stock.Observed))
	stock.Expires = stock.Observed.Add(time.Minute)
	apply(ctx, d.b, stockChange(stock, 1)).check(t, nil, false)
	expect(t, d.a, "(SELECT NOT refresh_required AND revision=2 FROM hedge_inventory WHERE asset='USDT')")
	reject(p)
	assertPending(t, d.b, btcRisk, "0.2", "0")
	expect(t, d.a, "(SELECT held=20.04002 FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_fills)")
}

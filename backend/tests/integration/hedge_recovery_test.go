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
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func fixtureRecovery(t *testing.T, store *postgres.Store, r postgres.HedgeRequest, s *simvenue.Simulator) hedge.Recovery {
	t.Helper()
	return hedge.Recovery{
		Store:  store,
		Policy: hedge.ProbePolicy{Lease: time.Second, Initial: 20 * time.Millisecond, Maximum: 80 * time.Millisecond, EscalateAfter: time.Minute, EscalateAttempts: 2},
		Resolve: func(k venue.Key) (spot.Route, venue.OrderLookup, error) {
			if k.ClientID != r.Intent.ClientID() || k.Account != "demo" || k.Venue != "alpha" || k.Pair != r.Intent.Instrument {
				t.Fatal(k)
			}
			route := r.Routes[0].Route
			route.Now = time.Now
			route.Enabled = false // recovery still works when new submissions are forbidden
			return route, s, nil
		},
	}
}

func nextProbe(t *testing.T, w hedge.Recovery) hedge.ProbeResult {
	t.Helper()
	return nextProbeOf(t, w, demoDesk(btcRisk.Entity))
}

func nextProbeOf(t *testing.T, w hedge.Recovery, desk hedge.Scope) hedge.ProbeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		result, err := w.RunOne(ctx, desk, "recovery-1")
		requireOK(t, err)
		if result.ID != 0 {
			return result
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestHedgeRecoveryAfterKill(t *testing.T) {
	for _, phase := range []string{"pending", "claimed", "sent"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			d, _ := dispatchSchema(t)
			stockFixture(t, d, "100")
			hedgePosition(t, d, btcRisk, 1, "-0.3")
			r := hedgeRequest(t, d, btcRisk)
			cfg := simvenue.Fixture(21)
			cfg.Venue, cfg.Account, cfg.Mode, cfg.EmptyLookups = "alpha", "demo", simvenue.LostReply, 2
			cfg.Start = time.Now().UTC().Truncate(time.Microsecond)
			cfg.Book.Bids = []venue.Level{{Price: units(t, "99.9"), Quantity: units(t, "1")}}
			cfg.Book.Asks = []venue.Level{{Price: units(t, "100.1"), Quantity: units(t, "1")}}
			sim, err := simvenue.New(cfg)
			requireOK(t, err)
			killHedgeProcess(t, d, sim, phase)
			if phase == "sent" {
				sim.Reconnect()
			}
			// Upgrade an existing interrupted order before the new worker starts.
			_, down := extendSchema(t, d, "00015_recovery")
			fresh := postgres.New(connect(t, d.cfg))
			list, err := fresh.UnsentHedges(ctx, demoDesk(btcRisk.Entity), 0, 1)
			requireOK(t, err)
			worker := fixtureRecovery(t, fresh, r, sim)
			if phase == "pending" {
				if len(list) != 1 || list[0].Intent != r.Intent {
					t.Fatal(list)
				}
				tail, err := fresh.UnsentHedges(ctx, demoDesk(btcRisk.Entity), list[0].ID, 1)
				if err != nil || len(tail) > 0 {
					t.Fatal(tail, err)
				}
				apply(ctx, d.a, withdrawHedge(r)).check(t, nil, false)
				assertPending(t, d.a, btcRisk, "0", "0")
				if x, e := worker.RunOne(ctx, demoDesk(btcRisk.Entity), "recovered"); e != nil || x.ID != 0 {
					t.Fatal(x, e)
				}
				expect(t, d.b, "(SELECT held=0 AND spent=0 FROM hedge_holds) AND NOT EXISTS(SELECT FROM hedge_probes)")
				t.Logf("F06 never sent %s, identified then withdrawn", r.Intent.ClientID())
				return
			}
			if len(list) != 0 {
				t.Fatal("ambiguous order classified unsent")
			}
			var last hedge.ProbeResult
			for n := int64(1); n <= 2; n++ {
				last = nextProbe(t, worker)
				if last.Attempt != n || last.Reason != hedge.Empty || last.Assessment.Outcome != hedge.Verify ||
					last.Manual != (n == 2) || last.Next.Sub(last.Started) < time.Duration(n)*worker.Policy.Initial {
					t.Fatal(last)
				}
				assertPending(t, d.b, btcRisk, "0.2", "0")
				expect(t, d.b, "(SELECT held=20.04002 AND spent=0 FROM hedge_holds) AND NOT EXISTS(SELECT FROM venue_fills)")
				t.Logf("attempt=%d original=%s reason=%s manual=%t reserved=20.04002", n, last.ClientID(), last.Reason, last.Manual)
				worker = fixtureRecovery(t, postgres.New(connect(t, d.cfg)), r, sim)
			}
			if phase == "claimed" {
				if sim.Stats().Writes != 0 || sim.Stats().Sends != 0 {
					t.Fatal(sim.Stats())
				}
				expect(t, d.b, "(SELECT manual AND NOT closed FROM hedge_recovery_queue) AND (SELECT count(*)=2 FROM hedge_probe_results)")
				t.Log("F07 ambiguous pre-write crash held and escalated; zero sends on recovery")
				return
			}
			got := nextProbe(t, worker)
			if got.Attempt != 3 || got.Reason != hedge.Received || got.Assessment.State != venue.Filled || got.Manual {
				t.Fatal(got)
			}
			assertPending(t, d.b, btcRisk, "0", "0")
			expect(t, d.b, `(SELECT closed AND NOT manual FROM hedge_recovery_queue)
 AND (SELECT count(*)=3 FROM hedge_probe_results) AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT held=0 AND spent=20.02 FROM hedge_holds) AND (SELECT net=-0.1 FROM positions)`)
			if x, e := worker.RunOne(ctx, demoDesk(btcRisk.Entity), "done"); e != nil || x.ID != 0 {
				t.Fatal(x, e)
			}
			e, fills, err := rWithClock(r).Recover(ctx, sim, got.Order)
			requireOK(t, err)
			manual := hedge.Report{Intent: r.Intent, Channel: hedge.Manual, Actor: "checker", Reference: "proof", Authorized: true,
				ExpectedVersion: last.Assessment.Version, Evidence: e, Fills: fills}
			if _, err = fresh.RecordHedgeReport(ctx, manual); !errors.Is(err, postgres.ErrInvalid) {
				t.Fatal("direct manual proof", err)
			}
			manual.ExpectedVersion = got.Assessment.Version
			verifiedReplay(t, d, manual)
			if sim.Stats().Writes != 1 || sim.Stats().Sends != 1 || sim.Stats().Lookups != 4 {
				t.Fatal(sim.Stats())
			}
			code(t, d.migrate(ctx, down), "LP007")
			t.Logf("F01/F08 %s verified once, writes=1 checks=3 remaining=0 net=-0.1 duration=%s", got.ClientID(), time.Since(got.Dispatched))
		})
	}
}
func rWithClock(r postgres.HedgeRequest) spot.Route {
	a := r.Routes[0].Route
	a.Now = time.Now
	return a
}

func TestHasOpenProbes(t *testing.T) {
	ctx := t.Context()
	d, _ := recoverySchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	writer, observer := postgres.New(d.a), postgres.New(d.b)
	// The observer must work on a read-only connection without taking a lease.
	execute(t, d.b, "SET default_transaction_read_only=on")
	check := func(phase string, want bool) {
		t.Helper()
		for entity, expected := range map[string]bool{r.Intent.Entity: want, "other": false} {
			if open, err := observer.HasOpenProbes(ctx, demoDesk(entity)); err != nil || open != expected {
				t.Fatalf("%s entity=%s open=%v want=%v err=%v", phase, entity, open, expected, err)
			}
		}
	}
	check("reserved", false)
	sim := hedgeSimulator(t, simvenue.Match)
	done, err := dispatchFixture(d.a, r, sim).Dispatch(ctx, r.Intent)
	requireOK(t, err)
	check("dispatched", true)
	for index, phase := range []string{"backoff", "manual", "terminal"} {
		attempt := int64(index + 1)
		execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
		p, err := writer.ClaimProbe(ctx, demoDesk(r.Intent.Entity), "owner", time.Minute)
		requireOK(t, err)
		if p.Attempt != attempt {
			t.Fatal(p)
		}
		check("leased", true)
		o := hedge.Observation{Reason: hedge.Empty, Evidence: venue.Evidence{Order: p.Order}, Delay: time.Minute, Escalated: attempt == 2}
		if attempt == 3 {
			o.Reason, o.Evidence = hedge.Received, done
			o.Fills, err = sim.Fills(ctx, done.Order.Key)
			requireOK(t, err)
		}
		result, err := writer.FinishProbe(ctx, p, o)
		requireOK(t, err)
		if result.Manual != (attempt == 2) {
			t.Fatal(result)
		}
		if other, err := writer.ClaimProbe(ctx, demoDesk(r.Intent.Entity), "other", time.Second); err != nil || other.ID != 0 {
			t.Fatal(other, err)
		}
		check(phase, attempt != 3)
	}
	expect(t, d.b, "(SELECT closed AND NOT manual AND attempt=3 FROM hedge_recovery_queue) AND (SELECT count(*)=3 FROM hedge_probes)")
}

func TestHedgeProbeLeaseAndRollback(t *testing.T) {
	ctx := t.Context()
	d, _ := recoverySchema(t)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	s1, s2 := postgres.New(d.a), postgres.New(d.b)
	sim := hedgeSimulator(t, simvenue.Match)
	done, err := dispatchFixture(d.a, r, sim).Dispatch(ctx, r.Intent)
	requireOK(t, err)
	expect(t, d.b, "(SELECT attempt=0 AND NOT closed FROM hedge_recovery_queue)")
	// Advance only the mutable test wake-up. Actual lease comparisons use PG.
	execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
	lost, err := s1.ClaimProbe(ctx, demoDesk(r.Intent.Entity), "lost", time.Microsecond)
	requireOK(t, err)
	if lost.Attempt != 1 {
		t.Fatal(lost)
	}
	results := make(chan hedge.Probe, 2)
	failed := make(chan error, 2)
	barrier := make(chan struct{})
	for _, s := range []*postgres.Store{s1, s2} {
		go func() {
			<-barrier
			p, e := s.ClaimProbe(ctx, demoDesk(r.Intent.Entity), "reader", 5*time.Second)
			results <- p
			failed <- e
		}()
	}
	close(barrier)
	p, other := <-results, <-results
	requireOK(t, <-failed)
	requireOK(t, <-failed)
	if p.ID == 0 {
		p, other = other, p
	}
	if p.Attempt != 2 || other.ID != 0 || p.Order != lost.Order {
		t.Fatal(p, other)
	}
	fills, err := sim.Fills(ctx, done.Order.Key)
	requireOK(t, err)
	observation := hedge.Observation{Reason: hedge.Received, Delay: time.Second, Evidence: done, Fills: fills}
	stolen := p
	stolen.Worker = "intruder"
	for _, invalid := range []hedge.Probe{lost, stolen} {
		if _, err := s1.FinishProbe(ctx, invalid, observation); !errors.Is(err, postgres.ErrConflict) {
			t.Fatal(err)
		}
		expect(t, d.b, `(SELECT state='SENDING' FROM venue_orders) AND (SELECT NOT closed FROM hedge_recovery_queue)
 AND NOT EXISTS(SELECT FROM hedge_reports) AND NOT EXISTS(SELECT FROM venue_fills)
 AND (SELECT net=-0.3 FROM positions) AND (SELECT held=20.04002 FROM hedge_holds)`)
	}
	got, err := s2.FinishProbe(ctx, p, observation)
	if err != nil || got.Assessment.Outcome != hedge.Applied {
		t.Fatal(got, err)
	}
	if _, err := s1.FinishProbe(ctx, p, observation); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	expect(t, d.b, "(SELECT count(*)=1 FROM hedge_reports) AND (SELECT count(*)=1 FROM hedge_probe_results) AND (SELECT count(*)=1 FROM venue_fills)")
	t.Log("expired and wrong-worker receipts rolled back; two simultaneous claimants produced one owner, one report, one fill")
}

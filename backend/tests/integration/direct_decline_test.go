//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func denialFixture(t *testing.T) (*database, postgres.HedgeRequest, string) {
	t.Helper()
	ctx := t.Context()
	d, _ := recoverySchema(t)
	up, down := extendSchema(t, d, "00020_direct_declines")
	requireOK(t, d.migrate(ctx, down))
	requireOK(t, d.migrate(ctx, up))
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	return d, r, down
}
func assertDecline(t *testing.T, d *database, proof, down string) {
	t.Helper()
	expect(t, d.b, `(SELECT state='REJECTED' AND filled=0 AND in_flight=0 AND external_id IS NULL FROM venue_orders)
     AND (SELECT count(*)=1 AND bool_and(reason='INSUFFICIENT_FUNDS' AND evidence_ref=$1 AND remote_id='' AND channel='DIRECT') FROM hedge_reports)
     AND (SELECT bool_and(held=0 AND spent=0) FROM hedge_holds)
     AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT net=-0.3 FROM positions)
     AND (SELECT closed FROM hedge_recovery_queue)
     AND (SELECT count(*)=1 FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)`, proof)
	code(t, d.migrate(t.Context(), down), "LP007")
}

type declineResponse struct{ e venue.Evidence }

func (s declineResponse) SendOnce(context.Context, venue.Order) (venue.Evidence, error) {
	return s.e, nil
}

func TestDirectDecline(t *testing.T) {
	for _, phase := range []string{"before_recovery", "probe", "reported", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			d, r, down := denialFixture(t)
			store := postgres.New(d.a)
			c, err := store.AcquireHedge(ctx, r)
			requireOK(t, err)
			e := venue.DirectRefusal(c.Order, "INSUFFICIENT_FUNDS", time.Now().UTC().Truncate(time.Microsecond), [32]byte{3})
			if err := store.RecordDecline(ctx, c, e); !errors.Is(err, venue.ErrConflict) {
				t.Fatal("rebuilt permit after process loss", err)
			}
			// Inject the receipt at the synchronous boundary, then independently
			// corrupt one field while holding the real in-memory capability.
			deliver := func(change func(*hedge.Permit), response venue.Evidence) error {
				send := hedge.Dispatcher{Claim: func(context.Context, hedge.Intent) (hedge.Permit, error) { return c, nil },
					Enter:  func(ctx context.Context, _ hedge.Permit) (context.Context, func(), error) { return ctx, func() {}, nil },
					Sender: declineResponse{e}, Now: time.Now,
					Decline: func(ctx context.Context, p hedge.Permit, _ venue.Evidence) error {
						if change != nil {
							change(&p)
						}
						return store.RecordDecline(ctx, p, response)
					}}
				_, err := send.Dispatch(ctx, c.Intent)
				return err
			}
			for _, change := range []func(*hedge.Permit){
				func(p *hedge.Permit) { p.ControlID++ }, func(p *hedge.Permit) { p.RouteRevision++ }, func(p *hedge.Permit) { p.Deadline = p.Deadline.Add(time.Second) },
				func(p *hedge.Permit) { p.Order.Key.Account = "wrong" }, func(p *hedge.Permit) { p.Order.Side = venue.Sell },
				func(p *hedge.Permit) { p.Claimed = p.Claimed.Add(-time.Microsecond) },
			} {
				if err := deliver(change, e); !errors.Is(err, venue.ErrConflict) && !errors.Is(err, postgres.ErrConflict) {
					t.Fatal("mismatched permit", err)
				}
			}
			forged := e
			forged.Refusal = venue.Refusal{}
			if err := deliver(nil, forged); !errors.Is(err, venue.ErrConflict) {
				t.Fatal(err)
			}
			switch phase {
			case "before_recovery":
				requireOK(t, deliver(nil, e))
				if err := deliver(nil, e); !errors.Is(err, postgres.ErrConflict) {
					t.Fatal(err)
				}
				assertDecline(t, d, e.Proof(), down)
				return
			case "probe":
				execute(t, d.a, "UPDATE hedge_recovery_queue SET due_us=1")
				probe, err := store.ClaimProbe(ctx, demoDesk(r.Intent.Entity), "reader", time.Second)
				if err != nil || probe.Attempt != 1 {
					t.Fatal(probe, err)
				}
			case "reported":
				reported(t, d.b, hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "reader", Reference: "empty", Evidence: venue.Evidence{Order: c.Order}}, hedge.Verify)
			case "rollback":
				execute(t, d.b, `CREATE FUNCTION fail_direct() RETURNS trigger LANGUAGE plpgsql AS $$
                BEGIN RAISE EXCEPTION 'decline fault' USING ERRCODE='LP008'; END $$;
                CREATE TRIGGER decline_fault BEFORE INSERT ON hedge_reports FOR EACH ROW EXECUTE FUNCTION fail_direct()`)
			}
			err = deliver(nil, e)
			if phase == "rollback" {
				code(t, err, "LP008")
			} else if !errors.Is(err, postgres.ErrConflict) {
				t.Fatal(err)
			}
			expect(t, d.b, `(SELECT state='SENDING' AND in_flight=0.2 AND external_id IS NULL FROM venue_orders)
             AND (SELECT bool_and(held=original AND spent=0) FROM hedge_holds)
             AND NOT EXISTS(SELECT FROM hedge_reports WHERE channel='DIRECT') AND NOT EXISTS(SELECT FROM venue_fills)
             AND (SELECT NOT closed FROM hedge_recovery_queue)`)
		})
	}
}

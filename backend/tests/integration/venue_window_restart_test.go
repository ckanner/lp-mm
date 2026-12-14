//go:build integration && pgrestart

package integration

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
)

// An unclean primary stop must retain both forms of outstanding risk.
// The restart path does not infer cancellation from elapsed time or absence
// of a submitting process. No transport or automatic resend is involved.
func TestVenueWindowCrash(t *testing.T) {
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	ctx := t.Context()
	d := windowSchema(t)
	primary := postgres.New(d.a)
	a := venueApproval()
	a.UntilUS = 10_000_000
	b := venueApproval()
	b.Egress, b.Batch = "second", "batch-b"
	b.Accounts = []spot.WindowAccount{{Account: "three", Entity: "issuer", UID: 303, Orders: 3, GapUS: 1}}
	requireOK(t, primary.ApproveVenueWindow(ctx, a))
	requireOK(t, primary.ApproveVenueWindow(ctx, b))
	p, q, r := windowScope(a, 0), windowScope(a, 1), windowScope(b, 0)
	windowFinish(t, primary, p, windowClaim(t, primary, p, "NEW", "once", nil), 4000, true, nil)
	ticket := windowClaim(t, primary, r, "NEW", "pending", nil)
	requireOK(t, primary.CheckVenueWindow(ctx, r, ticket))
	requireOK(t, ctl("stop", "-m", "immediate"))
	requireOK(t, ctl("start"))
	reopened := connect(t, d.cfg)
	second := postgres.New(reopened)
	expect(t, reopened, `(SELECT count(*)=2 AND bool_and(raw_left=19 AND weight_left=399 AND observed_us=1000000) FROM venue_windows)
 AND (SELECT live_ticket=0 AND blocked_until_us=5000000 FROM venue_windows WHERE egress='shared')
 AND (SELECT live_ticket=$1 AND blocked_until_us=0 FROM venue_windows WHERE egress='second')
 AND (SELECT count(*)=3 AND sum(orders_total-orders_left)=2 FROM venue_window_accounts)
 AND (SELECT count(*)=2 AND count(DISTINCT ticket)=2 FROM venue_rest_calls)`, ticket)
	windowClaim(t, second, q, "LOOKUP", "", postgres.ErrCapacity)
	windowClaim(t, second, r, "BALANCE", "", postgres.ErrCapacity)
	execute(t, reopened, "UPDATE window_clock SET us=4999999")
	windowClaim(t, second, q, "LOOKUP", "", postgres.ErrCapacity)
	b.Revision++
	b.FromUS, b.UntilUS = b.UntilUS, 10_000_000
	windowWant(t, second.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	execute(t, reopened, "UPDATE window_clock SET us=5000000")
	windowClaim(t, second, p, "NEW", "once", postgres.ErrConflict)
	windowFinish(t, second, p, windowClaim(t, second, p, "LOOKUP", "", nil), 0, true, nil)
	requireOK(t, second.RetireVenueBatch(ctx, r))
	windowWant(t, second.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	expect(t, reopened, `(SELECT live_ticket=$1 AND raw_left=19 AND weight_left=399 FROM venue_windows WHERE egress='second')
 AND (SELECT count(*)=3 AND count(*) FILTER(WHERE kind='NEW')=2 FROM venue_rest_calls)
 AND NOT EXISTS(SELECT FROM capacity_holds) AND NOT EXISTS(SELECT FROM journals)`, ticket)
}

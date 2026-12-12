//go:build integration && connected

package integration

import (
	"io"
	"os"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/hlog"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// Run a second isolated schema so the observer can verify one partial fill
// without disturbing the flat starting book used by the customer journeys.
func TestConnectedInvestigation(t *testing.T) {
	if os.Getenv("DEBUG") != "" || os.Getenv("PWDEBUG") != "" {
		t.Fatal("turn off debug logging for private fixtures")
	}
	b := boardSetup(t)
	d := b.database
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	vault := connectedUsers(t, d, dir)
	// Exercise the full path from a browser trade to a venue fill. The zero
	// short band requires hedging the whole 0.2 BTC exposure.
	b.approval.Sources[0].FeeRate = "0.001"
	requireOK(t, b.importPolicy(t, b.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, key, 1, 2, "99.9", [2]string{"100", "1"})
	hlog.SetOutput(io.Discard)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	trading := connectedStore(t, d)
	connectedSender(t, connectedStore(t, d))
	s := b.scope
	app := postgres.Desk{Trading: trading, Control: connectedStore(t, d), Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			return desk.Inputs{}
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, app)
	opsURL := connectedServer(t, id.Operations, cert, vault, connectedProtected(t, d, b.key), postgres.Desk{})
	connectedJourney(t, dir, platformURL, opsURL, "exposure.spec.ts", "", 1)
	expect(t, d.a, `(SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM order_receipts)
        AND NOT EXISTS(SELECT FROM venue_orders)`)
	req := hedgeContract(t, btcRisk, 1)
	req.Routes[0].Revision = 1
	var plan postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &plan)).check(t, nil, false)
	late := hedgeReport(t, d, req)
	external := externalID(t, d)
	apply(t.Context(), d.a, importExternal(external, "independent", "verified-partial", late)).check(t, nil, false)
	connectedJourney(t, dir, platformURL, opsURL, "review.spec.ts", external, 1)
	reported(t, d.b, late, hedge.Duplicate)
	current := opsGet(t, d, opsAdmin(), ops.Query{Resource: "review", ID: external}, "").(ops.ReviewCase)
	if current.Held != "0.12" || current.Confirmed != "0.08" || len(current.Fills) != 1 || current.Fills[0].Proof != "verified-partial" {
		t.Fatal("late report changed the original fill or residual hold")
	}
	assertPending(t, d.a, btcRisk, "0.12", "0")
	trace := opsGet(t, d, opsAdmin(), ops.Query{Resource: "traces", ID: external}, "").(ops.Trace)
	if trace.Party != "client" || trace.Quantity != "0.2" || trace.Amount != "20.05" || trace.OrderID != "O1" || len(trace.Legs) != 1 || len(trace.Legs[0].External) != 1 {
		t.Fatal("same customer trade did not lead to one external order")
	}
	work := trace.Legs[0].External[0]
	if work.ID != external || work.Held != "0.12" || work.Confirmed != "0.08" || len(work.Fills) != 1 {
		t.Fatal("trace lost the confirmed quantity or the residual hold")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM venue_fills)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')
 AND (SELECT count(*)=1 FROM ops_commands WHERE actor='finance' AND action='EXTERNAL_REVIEW')
 AND NOT EXISTS (SELECT FROM ledger_accounts GROUP BY currency HAVING sum(balance)<>0)`)
}

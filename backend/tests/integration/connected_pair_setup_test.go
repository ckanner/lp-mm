//go:build integration && connected

package integration

import (
	"io"
	"os"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/hlog"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Start with a real but closed EUR switch. Only the trusted importer can
// supply the two policies. Finance cannot edit the switch in this journey.
func TestConnectedPairSetup(t *testing.T) {
	if os.Getenv("DEBUG") != "" || os.Getenv("PWDEBUG") != "" {
		t.Fatal("turn off debug logging for private fixtures")
	}
	d := setupInputs(t, "EUR", true)
	requireOK(t, d.importPolicy(t, d.approval))
	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	operator := setupProfile("finance", d.permissions...)
	vault := connectedUsersWithOperator(t, d.database, dir, &operator)
	trading := connectedStore(t, d.database)
	app := postgres.Desk{Trading: trading, Control: connectedStore(t, d.database), Snapshot: func(entity string) desk.Inputs {
		if entity != "issuer" {
			return desk.Inputs{}
		}
		s := d.scope
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	hlog.SetOutput(io.Discard)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, app)
	opsURL := connectedServer(t, id.Operations, cert, vault, connectedProtected(t, d.database, d.key), postgres.Desk{})
	expect(t, d.b, `NOT EXISTS(SELECT FROM instrument_versions WHERE pair='BTC/EUR')
 AND NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/EUR')
 AND NOT EXISTS(SELECT FROM ops_commands)
 AND NOT EXISTS(SELECT FROM order_quotes)
 AND (SELECT count(*)=1 AND bool_and(currency='EUR' AND revision=1 AND NOT enabled) FROM fiat_versions)`)
	// The positive control quote normally creates a zero position under
	// the portfolio lock. Initialize it before the full monetary digest.
	expect(t, d.b, "NOT EXISTS(SELECT FROM positions WHERE instrument='BTC/USDT')")
	requireOK(t, trading.WithinFacts(t.Context(), func(f *postgres.Facts) error {
		_, err := f.LockPosition(t.Context(), btcRisk)
		return err
	}))
	expect(t, d.b, "EXISTS(SELECT FROM positions WHERE instrument='BTC/USDT' AND revision=0 AND net=0)")
	before := lifecycleMoney(t, d.database)
	connectedJourney(t, dir, platformURL, opsURL, "pairSetup.spec.ts", "", 2)
	if before != lifecycleMoney(t, d.database) {
		t.Fatal("initial configuration, inspection or quote changed balances, exposure or capacity")
	}
	var operationID string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT operation_id FROM ops_commands WHERE actor='finance' AND action='RULE_MANAGE'").Scan(&operationID))
	d.installed(t, "finance", operationID)
	expect(t, d.b, `(SELECT count(*)=1 FROM fiat_versions)
 AND (SELECT count(*)=1 FROM ops_commands)
 AND (SELECT count(*)=2 AND bool_and(imported=(revision=1)) FROM ops_policy_versions)
 AND (SELECT count(*)=1 AND bool_and(receipt#>>'{_ruleHistory,resourceId}'=$1
  AND receipt#>>'{_ruleHistory,selected,value}'='local-set'
  AND receipt#>>'{_ruleHistory,selected,setup,currency}'='EUR'
  AND jsonb_array_length(receipt#>'{_ruleHistory,selected,setup,subjects}')=2) FROM ops_receipts)
 AND (SELECT count(*)=1 AND bool_and(actor='buyer' AND entity_id='issuer' AND institution_id='client'
  AND subject_id='client' AND channel='CUSTOMER' AND pair='BTC/USDT'
  AND snapshot#>>'{Levels,0,Price}'='70070') FROM order_quotes)
 AND NOT EXISTS(SELECT FROM order_intents)
 AND NOT EXISTS(SELECT FROM venue_orders)`, d.resource)
	// A browser error, missing login or fallback price cannot replace a
	// committed refusal. Both distinct requests must be from this customer.
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT a.reference)=2 AND bool_and(a.event='REJECT_NO_QUOTE'
  AND a.actor='buyer' AND a.entity_id='issuer' AND a.institution_id='client'
  AND a.subject_id='client' AND a.channel='CUSTOMER' AND a.auth_revision=1
  AND coalesce((SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED'] FROM access_events e
       WHERE e.request_id=a.reference AND e.entity_id=a.entity_id AND e.principal=a.actor AND e.action='QUOTE'),false))
 FROM trading_audit a WHERE a.event LIKE 'REJECT_%')
 AND (SELECT count(*)=3 AND count(*) FILTER (WHERE outcome='OK')=1
   AND count(*) FILTER (WHERE outcome='REJECTED')=2 FROM access_events
   WHERE principal='buyer' AND action='QUOTE' AND outcome<>'ADMITTED')
 AND (SELECT count(*)=5 AND count(DISTINCT request_id)=5 FROM access_events
  WHERE principal='finance' AND action='OPS_VIEW' AND resource='checkup' AND outcome='OK')`)
	// Check both EUR legs are still fresh at the end, without extending
	// any production deadline or toggling the switch for a positive control.
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(active AND sequence_no>0
  AND captured_us+60000000>extract(epoch FROM clock_timestamp())*1000000)
  FROM market_heads WHERE (venue,pair) IN (($1,'BTC/USDT'),('fx-EUR','EUR/USD')))
 AND (SELECT count(*)=2 AND bool_and(available>0 AND expires_us>extract(epoch FROM clock_timestamp())*1000000)
  FROM hedge_inventory WHERE ledger_key='test-stock' AND venue=$1)`, d.spot.Routes[0].Venue)
}

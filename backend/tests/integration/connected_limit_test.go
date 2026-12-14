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

// S12/X06. Two tabs of one customer hold distinct executable quotes. Each
// fits the 5,000 USD line alone, but the two fills would require 7,007 USD.
// Neither the ceiling nor the clock is changed after the first inquiry.
func TestConnectedCustomerLimit(t *testing.T) {
	d := connectedDatabase(t)
	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	vault := connectedUsers(t, d, dir)
	inputs := connectedInputs(t, d, false)
	apply(t.Context(), d.a, limitsFor("client", 1, credit("5000"))).check(t, nil, false)
	trading, ops := connectedStore(t, d), connectedDirectory(t, d)
	app := postgres.Desk{Trading: trading, Control: connectedStore(t, d), Snapshot: func(entity string) desk.Inputs {
		if entity != "issuer" {
			return desk.Inputs{}
		}
		return inputs
	}}
	connectedSender(t, connectedStore(t, d))
	connectedFeed(t, connectedStore(t, d), inputs)
	hlog.SetOutput(io.Discard)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, app)
	opsURL := connectedServer(t, id.Operations, cert, vault, ops, postgres.Desk{})
	connectedJourney(t, dir, platformURL, opsURL, "limit.spec.ts", "", 1)

	// The refused client reference becomes the second fill, never the first.
	// An explicit replay with the discarded terms must leave both fills intact.
	expect(t, d.b, `(SELECT array_agg(event ORDER BY id) =
    ARRAY['QUOTE','QUOTE','FILLED','REJECT_LIMIT_EXCEEDED','QUOTE','FILLED','REPLAY_MISMATCH']
    AND bool_and(entity_id='issuer' AND institution_id='client' AND subject_id='client' AND actor='buyer' AND channel='CUSTOMER')
    FROM trading_audit)
 AND (SELECT count(*)=1 FROM trading_audit rejected
    JOIN trading_audit replay ON replay.reference=rejected.reference AND replay.event='REPLAY_MISMATCH'
    JOIN order_intents i ON i.client_order_id=rejected.reference
    JOIN order_receipts r ON r.intent_id=i.id
    JOIN trading_audit quoted ON quoted.reference=r.quote_id AND quoted.event='QUOTE'
    JOIN trading_audit filled ON filled.reference='O'||r.trade_id AND filled.event='FILLED'
    WHERE rejected.event='REJECT_LIMIT_EXCEEDED' AND rejected.id<quoted.id AND quoted.id<filled.id AND filled.id<replay.id)
 AND (SELECT array_agg(outcome ORDER BY id)=ARRAY['OK','REJECTED','OK','OK']
      AND count(DISTINCT request_id)=4 FROM access_events
      WHERE site='platform' AND action='TRADE' AND principal='buyer' AND target='client' AND outcome<>'ADMITTED')`)
	expect(t, d.b, `(SELECT count(*)=3 AND bool_and(q.maximum=0.05 AND q.actor='buyer' AND q.institution_id='client')
      AND count(*) FILTER(WHERE u.used=0 AND u.revision=1 AND NOT u.closed AND r.intent_id IS NULL)=1
      AND count(*) FILTER(WHERE u.used=0.05 AND u.revision=2 AND u.closed AND r.intent_id IS NOT NULL)=2
      FROM order_quotes q JOIN quote_usage u USING(quote_id) LEFT JOIN order_receipts r ON r.quote_id=q.quote_id)`)

	// The first contract is closed. Only its original hold was released;
	// both cash amounts still count against the daily trading ceiling.
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT client_order_id)=2 FROM order_intents)
 AND (SELECT count(*)=2 FROM order_receipts)
 AND (SELECT count(*)=2 FROM customer_trades)
 AND (SELECT count(*)=2 FROM budget_claims)
 AND (SELECT count(*)=2 AND bool_and(evidence->>'Mode'='CREDIT' AND evidence->>'Ceiling'='5000'
      AND evidence->>'Used'='0' AND notional=3503.5)
      AND array_agg(evidence->>'Daily' ORDER BY id)=
          ARRAY['0',CASE WHEN min(business_day)=max(business_day) THEN '3503.5' ELSE '0' END]
      FROM budget_decisions)
 AND (SELECT count(*)=2 AND sum(amount)=7007 FROM capacity_holds)
 AND (SELECT used=3503.5 AND ceiling=5000 AND currency='USD' FROM capacity_usage WHERE institution_id='client')
 AND (SELECT sum(consumed)=7007 FROM daily_limits)
 AND (SELECT count(*)=2 AND count(DISTINCT r.quote_id)=2 AND count(DISTINCT s.hold_id)=2
      AND bool_and(i.actor='buyer' AND i.channel='CUSTOMER' AND i.institution_id='client' AND i.subject_id='client'
        AND t.quantity=0.05 AND t.price=70070 AND s.pay_currency='BTC' AND s.payable=0.05
        AND s.receive_currency='USDT' AND s.receivable=3503.5 AND h.currency='USD' AND h.amount=3503.5)
      AND count(*) FILTER(WHERE s.released AND s.revision=2 AND s.received=3503.5 AND s.delivered=0.05 AND rejected.id IS NULL)=1
      AND count(*) FILTER(WHERE NOT s.released AND s.revision=0 AND s.received=0 AND s.delivered=0 AND rejected.id IS NOT NULL)=1
      FROM order_intents i JOIN order_receipts r ON r.intent_id=i.id
      JOIN customer_trades t ON t.id=r.trade_id AND t.client_order_id=i.client_order_id AND t.quote_id=r.quote_id
      JOIN settlement_status s ON s.trade_id=t.id AND s.client_order_id=t.client_order_id
      JOIN capacity_holds h ON h.id=s.hold_id AND h.institution_id=s.institution_id
      LEFT JOIN trading_audit rejected ON rejected.reference=i.client_order_id AND rejected.event='REJECT_LIMIT_EXCEEDED')
 AND (SELECT count(*)=2 AND count(DISTINCT obligation_id)=1 AND bool_and(actor='finance')
      AND count(*) FILTER(WHERE action='RECEIVE' AND effect='HOLD' AND delta=3503.5)=1
      AND count(*) FILTER(WHERE action='DELIVER' AND effect='RELEASE' AND delta=0.05)=1 FROM settlement_actions)
 AND (SELECT count(*)=1 AND bool_and(net=-0.1 AND revision=2) FROM positions)
 AND (SELECT count(*)=2 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)
 AND NOT EXISTS(SELECT FROM venue_orders)`)
}

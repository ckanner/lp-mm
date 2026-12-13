//go:build integration && connected

package integration

import (
	"context"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Wait outside each real transaction. The customer order is committed before
// the internal ladder loads, but Hertz cannot send its receipt until the browser
// has rendered and revisited its new internal quote. No business response is fabricated.
type delayedDealer struct {
	postgres.Desk
	committed, viewed     chan struct{}
	firstOrder, firstView sync.Once
}

func (d *delayedDealer) Run(ctx context.Context, r id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
	if in.Task == desk.LadderView && in.Target == "internal" {
		if err := dealerWait(ctx, d.committed); err != nil {
			return desk.Output{}, err
		}
	}
	out, err := d.Desk.Run(ctx, r, rules, ticket, in)
	if err == nil {
		switch {
		case in.Task == desk.Place && in.Target == "client":
			d.firstOrder.Do(func() { close(d.committed) })
			err = dealerWait(ctx, d.viewed)
		case in.Task == desk.Revisit && in.Target == "internal":
			d.firstView.Do(func() { close(d.viewed) })
		}
	}
	return out, err
}

func dealerWait(ctx context.Context, ready <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ready:
		return nil
	}
}

// W01/W05/W10. Start with no orders in a fresh schema. The other customer
// is a trading principal at the same issuer, not the first firm's reader.
func TestConnectedDealer(t *testing.T) {
	d := connectedDatabase(t)
	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	vault := connectedUsers(t, d, dir, id.Account{ID: "second", Name: "乙方客户"})
	inputs := connectedInputs(t, d, true)
	b := connectedBoard(t, d)
	requireOK(t, b.importPolicy(t, b.approval))
	trading := connectedStore(t, d)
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
	delayed := &delayedDealer{Desk: app, committed: make(chan struct{}), viewed: make(chan struct{})}
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, delayed)
	opsURL := connectedServer(t, id.Operations, cert, vault, connectedProtected(t, d, b.key), postgres.Desk{})
	connectedJourney(t, dir, platformURL, opsURL, "dealer.spec.ts", "", 4)

	// At the first ask of 70,000 the 10 bps customer price is 70,070.
	// The approved manual price is 70,050. Only 0.05 * 70,050 = 3,502.50
	// belongs to the customer, even after the dealer changes to the house.
	expect(t, d.b, `(SELECT count(*)=1 FROM order_intents)
 AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM customer_trades)
 AND (SELECT count(*)=1 FROM obligations)
 AND (SELECT count(*)=1 FROM budget_decisions)
 AND (SELECT count(*)=1 FROM capacity_holds)
 AND (SELECT count(*)=1 AND bool_and(consumed=3502.5) FROM daily_limits)
 AND (SELECT count(*)=1 AND bool_and(net=-0.05 AND revision=1) FROM positions)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)
 AND NOT EXISTS(SELECT FROM venue_orders)
 AND (SELECT count(*)=3 AND bool_and(revision=1) FROM trading_policies)
 AND (SELECT count(*)=3 AND count(*) FILTER (WHERE institution_id='client' AND used=3502.5 AND ceiling=200000)=1
  AND count(*) FILTER (WHERE institution_id='internal' AND used=0 AND ceiling=5000)=1
  AND count(*) FILTER (WHERE institution_id='second' AND used=0 AND ceiling=50000)=1 FROM capacity_usage)
 AND (SELECT count(*)=1 FROM order_intents i
 JOIN order_receipts r ON (r.entity_id,r.institution_id,r.subject_id,r.intent_id)=(i.entity_id,i.institution_id,i.subject_id,i.id)
 JOIN customer_trades t ON (t.entity_id,t.institution_id,t.client_order_id,t.id,t.quote_id)=(i.entity_id,i.institution_id,i.client_order_id,r.trade_id,r.quote_id)
 JOIN order_quotes q ON (q.entity_id,q.institution_id,q.subject_id,q.actor,q.channel,q.auth_revision,q.quote_id)
                       =(i.entity_id,i.institution_id,i.subject_id,i.actor,i.channel,i.auth_revision,r.quote_id)
 JOIN order_quotes parent ON (parent.entity_id,parent.institution_id,parent.subject_id,parent.actor,parent.channel,parent.quote_id)
                            =(q.entity_id,q.institution_id,q.subject_id,q.actor,q.channel,q.parent_id)
 JOIN quote_usage u ON u.quote_id=q.quote_id
 JOIN quote_usage original ON original.quote_id=parent.quote_id
 JOIN obligations o ON (o.entity_id,o.institution_id,o.client_order_id,o.trade_id,o.actor)=(i.entity_id,i.institution_id,i.client_order_id,t.id,i.actor)
 JOIN budget_decisions b ON (b.entity_id,b.institution_id,b.id,b.hold_id)=(o.entity_id,o.institution_id,o.decision_id,o.hold_id)
 JOIN capacity_holds h ON (h.entity_id,h.institution_id,h.id)=(b.entity_id,b.institution_id,b.hold_id)
 WHERE i.entity_id='issuer' AND i.institution_id='client' AND i.subject_id='client' AND i.actor='dealer' AND i.channel='TRADER'
 AND parent.parent_id IS NULL AND parent.snapshot#>>'{Levels,0,Price}'='70070' AND original.used=0
 AND q.snapshot->>'PriorPrice'='70070' AND q.snapshot#>>'{Levels,0,Price}'='70050' AND q.reason='委托优惠'
 AND u.used=0.05 AND u.closed AND t.pair='BTC/USDT' AND t.side='BUY' AND t.quantity=0.05 AND t.price=70050
 AND r.receipt->>'ClientOrderID'=i.client_order_id AND r.receipt->>'OrderID'='O'||t.id AND r.receipt->>'FillID'='F'||r.fill_id
 AND r.receipt->>'QuoteID'=q.quote_id AND r.receipt->>'Price'='70050' AND r.receipt->>'Amount'='3502.5'
 AND o.receive_account='settle' AND o.receive_currency='USDT' AND o.receivable=3502.5
 AND o.pay_account='settle' AND o.pay_currency='BTC' AND o.payable=0.05
 AND b.asset='BTC' AND b.signed_quantity=0.05 AND b.notional=3502.5 AND h.currency='USD' AND h.amount=3502.5)`)
	expect(t, d.b, `(SELECT count(*) FILTER(WHERE institution_id='client' AND asset='BTC' AND net_qty=0.05)=1
  AND count(*) FILTER(WHERE net_qty<>0)=1 FROM budget_heads WHERE entity_id='issuer')
 AND (SELECT count(*)=4
  AND count(*) FILTER(WHERE (e.account_key,e.currency,e.side,e.amount)=('settle','USDT','D',3502.5))=1
  AND count(*) FILTER(WHERE (e.account_key,e.currency,e.side,e.amount)=('desk','USDT','C',3502.5))=1
  AND count(*) FILTER(WHERE (e.account_key,e.currency,e.side,e.amount)=('desk','BTC','D',0.05))=1
  AND count(*) FILTER(WHERE (e.account_key,e.currency,e.side,e.amount)=('settle','BTC','C',0.05))=1
  FROM obligations o JOIN journals j ON (j.entity_id,j.id)=(o.entity_id,o.journal_id)
  JOIN audit_events a ON (a.entity_id,a.journal_id)=(j.entity_id,j.id)
  JOIN entries e ON (e.entity_id,e.journal_id)=(j.entity_id,j.id)
  WHERE o.entity_id='issuer' AND o.institution_id='client' AND j.event_kind='CLIENT_TRADE'
   AND j.reference=o.trade_id::text AND j.purpose='exchange' AND a.actor='dealer')`)
	expect(t, d.b, `(SELECT count(*)=5 AND count(*) FILTER (WHERE parent_id IS NOT NULL)=1 FROM order_quotes)
 AND (SELECT count(*)=1 FROM order_quotes q JOIN quote_usage u ON q.quote_id=u.quote_id
  WHERE q.institution_id='client' AND q.subject_id='client' AND q.actor='buyer' AND q.channel='CUSTOMER'
  AND q.parent_id IS NULL AND q.snapshot#>>'{Levels,0,Price}'='70070' AND u.used=0)
 AND (SELECT count(*)=1 FROM order_quotes WHERE institution_id='internal' AND subject_id='internal'
  AND actor='dealer' AND channel='TRADER' AND snapshot#>>'{Levels,0,Price}'='70035')
 AND (SELECT count(*)=1 FROM order_quotes WHERE institution_id='second' AND subject_id='second'
  AND actor='buyer-second' AND channel='CUSTOMER' AND snapshot#>>'{Levels,0,Price}'='70140')
 AND (SELECT count(*)=2 AND count(*) FILTER (WHERE event='FILLED' AND actor='dealer' AND channel='TRADER')=1
  AND count(*) FILTER (WHERE event='CONFIRMATION' AND actor='buyer' AND channel='CUSTOMER')=1
  AND bool_and(institution_id='client' AND subject_id='client' AND reference=(SELECT 'O'||id FROM customer_trades))
  FROM trading_audit WHERE event IN ('FILLED','CONFIRMATION'))
 AND (SELECT count(*)=2 AND bool_and(a.actor='dealer' AND a.channel='TRADER' AND a.institution_id='client'
    AND a.subject_id='client' AND a.reference=q.parent_id)
    FROM trading_audit a CROSS JOIN order_quotes q WHERE a.event='REJECT_LIMIT_EXCEEDED' AND q.parent_id IS NOT NULL)
 AND (SELECT count(*)=3 AND count(*) FILTER(WHERE actor='buyer' AND institution_id='client')=1
    AND count(*) FILTER(WHERE actor='buyer-second' AND institution_id='second')=2
    AND count(*) FILTER(WHERE actor='buyer-second' AND reference=(SELECT client_order_id FROM order_intents))=1
    AND count(DISTINCT reference)=3
    AND bool_and(channel='CUSTOMER' AND subject_id=institution_id)
    FROM trading_audit WHERE event='REJECT_NOT_FOUND')
 AND EXISTS(SELECT FROM access_events WHERE site='ops' AND entity_id='issuer' AND principal='observer'
  AND action='OPS_VIEW' AND resource='audit-log' AND outcome='OK')`)
}

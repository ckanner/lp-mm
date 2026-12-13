//go:build integration && connected

package integration

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// The first quote admits two concurrent copies of the same browser intent.
// The next one crosses expiry while waiting for the real usage row. The third
// commits but its response cannot reach the tab before a change of identity.
// Every request still uses the production authorization and order transaction.
type customerDesk struct {
	postgres.Desk
	control                      *pgx.Conn
	quotes, orders, replays      atomic.Int32
	peer, committed, other       chan struct{}
	stopped                      <-chan struct{}
	swapped                      sync.Once
	expired, observed, recovered atomic.Bool
	held                         atomic.Pointer[orders.Receipt]
	deniedID, missingID          atomic.Pointer[string]
}

// A failed browser step can leave the very first POST waiting for a
// second intent that will never arrive. Stop the wait when the test ends,
// before Hertz starts draining its listeners. Never simulate a peer.
func (d *customerDesk) wait(ctx context.Context, ready <-chan struct{}) error {
	wait, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	select {
	case <-d.stopped:
		return context.Canceled
	case <-wait.Done():
		return wait.Err()
	case <-ready:
		return nil
	}
}

func (d *customerDesk) expire(ctx context.Context, principal string) error {
	tag, e := d.control.Exec(ctx, `UPDATE access_sessions SET idle_until=1
        WHERE entity_id='issuer' AND site='platform' AND principal=$1 AND idle_until>1`, principal)
	if e == nil && tag.RowsAffected() != 1 {
		return errors.New("expected exactly one current synthetic session")
	}
	return e
}

func (d *customerDesk) Run(ctx context.Context, r id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
	phase := d.quotes.Load()
	run := func() (desk.Output, error) { return d.Desk.Run(ctx, r, rules, ticket, in) }
	switch in.Task {
	case desk.Quote:
		if phase == 2 {
			// The expired order has been rejected and the earlier receipt replayed.
			if _, e := d.control.Exec(ctx, "UPDATE browser_clock SET until_at=NULL"); e != nil {
				return desk.Output{}, e
			}
		}
		out, err := run()
		if err == nil {
			d.quotes.Add(1)
		}
		return out, err
	case desk.Place:
		n := d.orders.Add(1)
		switch {
		case n <= 2:
			if n == 2 {
				close(d.peer)
			}
			if e := d.wait(ctx, d.peer); e != nil {
				return desk.Output{}, e
			}
		case phase == 2 && d.expired.CompareAndSwap(false, true):
			return d.acrossExpiry(ctx, in.Intent.QuoteID, run)
		case phase == 2:
			// A replay must not succeed merely because its own quote is still live.
			var past bool
			e := d.control.QueryRow(ctx, `SELECT EXISTS(SELECT FROM order_quotes q JOIN quote_usage u USING(quote_id)
              WHERE q.quote_id=$1 AND u.closed AND u.used=0.2 AND q.expires_us<=extract(epoch FROM budget_now())*1000000)
              AND EXISTS(SELECT FROM order_quotes q JOIN quote_usage u USING(quote_id)
              WHERE u.used=0 AND q.expires_us=extract(epoch FROM budget_now())*1000000)`, in.Intent.QuoteID).Scan(&past)
			if e != nil || !past {
				return desk.Output{}, errors.New("expiry boundary not observed before replay")
			}
		case in.Target == "second":
			if e := d.expire(ctx, "buyer-second"); e != nil {
				return desk.Output{}, e
			}
		}
		out, err := run()
		if err == nil && out.Receipt.Replay {
			d.replays.Add(1)
		}
		if err == nil && phase == 3 && in.Target == "client" && d.held.CompareAndSwap(nil, &out.Receipt) {
			if err = d.expire(ctx, "buyer"); err != nil {
				return desk.Output{}, err
			}
			close(d.committed)
			err = d.wait(ctx, d.other)
		}
		return out, err
	case desk.Lookup:
		if phase == 3 && in.Target == "client" {
			if e := d.wait(ctx, d.committed); e != nil {
				return desk.Output{}, e
			}
		}
		out, err := run()
		held := d.held.Load()
		if err != nil && held != nil && in.Reference == held.ClientOrderID {
			// Match the two refused reads of this very order to their own
			// audit trail, independent of unrelated page bootstraps.
			switch in.Target {
			case "client":
				d.deniedID.Store(&r.RequestID)
			case "second":
				d.missingID.Store(&r.RequestID)
			}
		}
		if err == nil && in.Target == "client" {
			d.recovered.Store(held != nil && held.ClientOrderID == in.Reference && reflect.DeepEqual(*held, out.Receipt))
		}
		return out, err
	case desk.Pairs:
		out, err := run()
		if err == nil && in.Target == "second" {
			d.swapped.Do(func() { close(d.other) })
		}
		return out, err
	}
	return run()
}

// Only the holder owns control. Observe a real PostgreSQL waiter before setting
// the test clock to the stored microsecond deadline in the releasing commit.
func (d *customerDesk) acrossExpiry(ctx context.Context, key string, run func() (desk.Output, error)) (desk.Output, error) {
	watch, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tx, err := d.control.Begin(watch)
	if err != nil {
		return desk.Output{}, err
	}
	rollback := func() error {
		if e := tx.Rollback(ctx); !errors.Is(e, pgx.ErrTxClosed) {
			return e
		}
		return nil
	}
	var until int64
	err = tx.QueryRow(watch, `SELECT q.expires_us FROM order_quotes q JOIN quote_usage u USING(quote_id)
        WHERE q.quote_id=$1 AND u.used=0 AND q.expires_us>extract(epoch from budget_now())*1000000 FOR UPDATE OF u`, key).Scan(&until)
	if err != nil {
		return desk.Output{}, errors.Join(err, rollback())
	}
	done := make(chan error, 1)
	var result desk.Output
	go func() {
		var e error
		result, e = run()
		done <- e
	}()
	for {
		select {
		case early := <-done:
			return desk.Output{}, errors.Join(errors.New("order bypassed quote lock"), early, rollback())
		default:
		}
		var waiting bool
		err = tx.QueryRow(watch, `SELECT EXISTS(SELECT FROM pg_stat_activity
            WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
		if err != nil || waiting {
			break
		}
	}
	if err == nil {
		_, err = tx.Exec(watch, "UPDATE browser_clock SET until_at=$1", time.UnixMicro(until))
	}
	if err == nil {
		err = tx.Commit(watch)
	}
	if err != nil {
		// Release the usage lock before waiting for the order to finish.
		undo := rollback()
		return desk.Output{}, errors.Join(err, undo, <-done)
	}
	d.observed.Store(true)
	err = <-done
	return result, err
}

// W03/W04/W06/W09. The repeatable ladder is the local B13 assumption.
func TestConnectedCustomer(t *testing.T) {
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
	execute(t, d.a, `CREATE TABLE browser_clock(until_at timestamptz);
 INSERT INTO browser_clock VALUES (NULL);
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS
 $$ SELECT coalesce(until_at,clock_timestamp()) FROM browser_clock $$;`)
	delayed := &customerDesk{Desk: app, control: d.a, stopped: t.Context().Done(),
		peer: make(chan struct{}), committed: make(chan struct{}), other: make(chan struct{})}
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, delayed)
	opsURL := connectedServer(t, id.Operations, cert, vault, connectedProtected(t, d, b.key), postgres.Desk{})
	connectedJourney(t, dir, platformURL, opsURL, "customer.spec.ts", "", 1)

	if !delayed.observed.Load() {
		t.Fatal("quote deadline was not committed after observing a blocked order")
	}
	if !delayed.recovered.Load() {
		t.Fatal("original authorized lookup did not recover the complete committed receipt")
	}
	if delayed.orders.Load() != 10 || delayed.quotes.Load() != 5 || delayed.replays.Load() != 2 {
		t.Fatal("unexpected order, quote or replay count", delayed.orders.Load(), delayed.quotes.Load(), delayed.replays.Load())
	}
	expect(t, d.b, `(SELECT count(*)=4 AND count(DISTINCT client_order_id)=4
    AND bool_and(entity_id='issuer' AND institution_id='client' AND subject_id='client' AND actor='buyer' AND channel='CUSTOMER') FROM order_intents)
 AND (SELECT count(*)=4 FROM order_receipts)
 AND (SELECT count(*)=4 FROM customer_trades)
 AND (SELECT count(*)=4 FROM budget_decisions)
 AND (SELECT count(*)=4 AND sum(amount)=17523.51 FROM capacity_holds)
 AND (SELECT sum(consumed)=17523.51 FROM daily_limits)
 AND (SELECT count(*)=3 AND bool_and(used=CASE WHEN institution_id='client' THEN 17523.51 ELSE 0 END) FROM capacity_usage)
 AND (SELECT count(*)=4 AND sum(receivable)=17523.51 AND sum(payable)=0.25 FROM obligations)
 AND (SELECT count(*)=1 AND bool_and(net=-0.25 AND revision=4) FROM positions)
 AND (SELECT count(*)=4 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)
 AND NOT EXISTS(SELECT FROM venue_orders)`)
	// The second customer was never admitted to the original account.
	// Within their own account the same lookup reached the business read
	// and failed to find a matching order. Keep both audit outcomes.
	denied, missing := delayed.deniedID.Load(), delayed.missingID.Load()
	if denied == nil || missing == nil || *denied == "" || *missing == "" || *denied == *missing {
		t.Fatal("missing distinct cross-customer lookup requests for the original order")
	}
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT request_id)=2
     AND count(*) FILTER(WHERE request_id=$1 AND target='client' AND outcomes=ARRAY['DENIED']::text[])=1
     AND count(*) FILTER(WHERE request_id=$2 AND target='second' AND outcomes=ARRAY['ADMITTED','REJECTED']::text[])=1
     FROM (SELECT request_id,target,array_agg(outcome ORDER BY id) AS outcomes
           FROM access_events WHERE site='platform' AND entity_id='issuer' AND principal='buyer-second' AND action='READ'
           GROUP BY request_id,target HAVING bool_or(outcome IN ('DENIED','REJECTED'))) lookups)`, *denied, *missing)
	// Compare each cumulative tier with its own receipt and hold. The second
	// 70,070 fill is a separate quote whose response was lost at sign-out.
	expect(t, d.b, `(SELECT count(*)=4 AND count(DISTINCT t.id)=4 AND count(DISTINCT h.id)=4
        AND count(*) FILTER(WHERE r.revision=2 AND t.quantity=0.05 AND t.price=70070 AND o.receivable=3503.5)=2
        AND count(*) FILTER(WHERE r.revision=3 AND t.quantity=0.05 AND t.price=70090 AND o.receivable=3504.5)=1
        AND count(*) FILTER(WHERE r.revision=4 AND t.quantity=0.1 AND t.price=70120.02 AND o.receivable=7012.01)=1
      FROM order_intents i JOIN order_receipts r ON (r.entity_id,r.institution_id,r.subject_id,r.intent_id)=(i.entity_id,i.institution_id,i.subject_id,i.id)
      JOIN customer_trades t ON (t.entity_id,t.institution_id,t.client_order_id,t.id,t.quote_id)=(i.entity_id,i.institution_id,i.client_order_id,r.trade_id,r.quote_id)
      JOIN obligations o ON (o.entity_id,o.institution_id,o.client_order_id,o.trade_id,o.actor)=(i.entity_id,i.institution_id,i.client_order_id,t.id,i.actor)
      JOIN capacity_holds h ON (h.entity_id,h.institution_id,h.id)=(o.entity_id,o.institution_id,o.hold_id)
      WHERE r.receipt->>'ClientOrderID'=i.client_order_id AND r.receipt->>'QuoteID'=t.quote_id
        AND r.receipt->>'OrderID'='O'||t.id AND r.receipt->>'FillID'='F'||r.fill_id
        AND (r.receipt->>'Price')::numeric=t.price AND (r.receipt->>'Amount')::numeric=o.receivable
        AND o.payable=t.quantity AND o.pay_currency='BTC' AND o.receive_currency='USDT'
        AND h.currency='USD' AND h.amount=o.receivable)`)
	expect(t, d.b, `(SELECT count(*)=5 AND bool_and(NOT single_use)
  AND count(*) FILTER(WHERE q.institution_id='client' AND u.used=0.2 AND u.revision=4 AND u.closed)=1
  AND count(*) FILTER(WHERE q.institution_id='client' AND u.used=0.05 AND u.revision=2 AND NOT u.closed)=1
  AND count(*) FILTER(WHERE q.institution_id='client' AND u.used=0 AND u.revision=1)=2
  AND count(*) FILTER(WHERE q.institution_id='second' AND u.used=0 AND u.revision=1)=1
  FROM order_quotes q JOIN quote_usage u USING(quote_id))
 AND (SELECT count(*)=4 AND count(DISTINCT reference)=4 AND bool_and(actor='buyer' AND institution_id='client' AND channel='CUSTOMER') FROM trading_audit WHERE event='FILLED')
 AND (SELECT count(*)=3 AND count(DISTINCT reference)=3 AND count(DISTINCT event)=3
   AND bool_and(actor='buyer' AND institution_id='client' AND channel='CUSTOMER')
   FROM trading_audit WHERE event IN ('REJECT_PRICE_CHANGED','REJECT_INSUFFICIENT_REMAINING','REJECT_QUOTE_EXPIRED'))`)
}

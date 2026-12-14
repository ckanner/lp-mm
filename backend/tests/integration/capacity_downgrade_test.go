//go:build integration

package integration

import (
	"reflect"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// S03. The 1:1 anchor isolates the customer budget from venue and FX risk.
// contend confirms that PostgreSQL sees the second transaction blocked by
// the first before allowing either business operation to commit.
func TestCapacityDowngrade(t *testing.T) {
	for _, first := range []string{"order", "rating"} {
		t.Run(first, func(t *testing.T) {
			p := depositPolicy()
			p.Near, p.Absolute = "2400000", "2500000"
			x := capacityFixture(t, p)
			c, v := x.payments.inbound(t, "DEPOSIT", "principal", "500000")
			apply(t.Context(), x.a, paymentTrust(v)).check(t, nil, false)
			j := x.payments.submit(t, x.payments.confirmed(t, c), "").Journal
			if j == nil {
				t.Fatal("missing verified deposit")
			}
			x.principal(t, *j, "4", "2000000", nil)
			rule := x.detail(t, x.rule(t, "RATING").ResourceID)
			if rule.Value != "A" || rule.Detail.Current.Multiplier != "4" {
				t.Fatal("wrong initial rating", rule)
			}
			lower := x.pending(t, reviewedChange(rule, "B"))
			// Match the authenticated buyer and the stableDollar observation
			// used by capacityFixture. Both commands enter at Facts level.
			s := x.scope
			s.Actor, s.Live, s.Controls = consoleClient().Principal, nil, nil
			obs := s.Observations["USDT"]
			obs.Source = "seen-USDT"
			s.Observations["USDT"] = obs
			q := x.quote(t, "1200000", nil)
			small := x.quote(t, "1", nil)
			intent := orders.Intent{ClientOrderID: "s03", QuoteID: q.QuoteID, Quantity: "1200000", SeenPrice: "1"}
			var r orders.Receipt
			buy := executeOrder(s, intent, &r)
			if first == "order" {
				_, waiting := x.contend(t, buy, lower, false)
				waiting.check(t, nil, false)
				if r.ClientOrderID != intent.ClientOrderID || r.QuoteID != q.QuoteID || r.Amount != "1200000" || r.Quantity != "1200000" || r.Price != "1" || r.Replay || r.Mismatch {
					t.Fatal("wrong original fill", r)
				}
				x.refused(t, small, "stale-small", "1", orders.ErrUnavailable)
			} else {
				_, waiting := x.contend(t, lower, buy, false)
				waiting.check(t, orders.ErrUnavailable, false)
				if !reflect.DeepEqual(r, orders.Receipt{}) {
					t.Fatal("declined order returned a receipt", r)
				}
				x.buyer(desk.Input{Task: desk.Lookup, Reference: intent.ClientOrderID}, orders.ErrMissing)
				x.refused(t, q, intent.ClientOrderID, intent.Quantity, orders.ErrUnavailable)
				x.principal(t, *j, "1", "500000", capacity.ErrOver)
				x.quote(t, "500001", orders.ErrLimit)
				// Even an affordable old quote must fail the version check.
				x.refused(t, small, "stale-small", "1", orders.ErrUnavailable)
				// An explicit rejection leaves the original number reusable.
				r = x.place(t, x.quote(t, "500000", nil), intent.ClientOrderID, "500000", nil)
			}
			next := x.detail(t, rule.ResourceID)
			if next.Value != "B" || next.Version == rule.Version || next.Detail.Current.Multiplier != "1" {
				t.Fatal("downgrade missing", next)
			}
			x.quote(t, "1", orders.ErrLimit)
			x.replay(t, r)
			x.due(t, r, "RECEIVABLE")
			status, gap, rating, multiple, ceiling := "GAP", "700000", "A", "4", "2000000"
			if first == "rating" {
				status, gap, rating, multiple, ceiling = "LIMIT", "0", "B", "1", "500000"
			}
			line := opsLine(t, x.database, opsAdmin()).Capacity
			if line.Status != status || line.Gap != gap || line.Available != "0" || line.Used != r.Amount || line.Daily != r.Amount || line.Limit != "500000" ||
				line.Deposit == nil || line.Deposit.Multiple != "1" || line.Deposit.Principal != "500000" {
				t.Fatal("wrong capacity after downgrade", line)
			}
			expect(t, x.b, `(SELECT count(*)=1 AND bool_and(actor='alice' AND channel='CUSTOMER' AND client_order_id='s03') FROM order_intents)
 AND (SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT used=$1::text::numeric AND closed AND revision=2 FROM quote_usage WHERE quote_id=$2)
 AND (SELECT count(*)=1 AND bool_and(amount=$1::text::numeric) FROM capacity_holds)
 AND (SELECT used=$1::text::numeric AND ceiling=500000 FROM capacity_usage)
 AND (SELECT count(*)=1 AND sum(consumed)=$1::text::numeric FROM daily_limits)
 AND (SELECT net_qty=$1::text::numeric FROM budget_heads WHERE asset='USDT')
 AND (SELECT count(*)=1 AND bool_and(notional=$1::text::numeric AND evidence->>'Rating'=$3 AND evidence->>'Multiplier'=$4
 AND evidence->>'Ceiling'=$5 AND evidence->>'Eligible'='500000' AND evidence->>'Used'='0') FROM budget_decisions)
 AND (SELECT count(*)=1 AND bool_and(NOT released AND received=0 AND delivered=0) FROM settlement_status)
 AND NOT EXISTS(SELECT FROM settlement_actions) AND NOT EXISTS(SELECT FROM venue_orders)`, r.Amount, r.QuoteID, rating, multiple, ceiling)
			expect(t, x.b, `(SELECT count(*)=1 AND bool_and(frozen=0 AND paid=0) FROM deposit_lots)
 AND (SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM cash_evidence)
 AND (SELECT balance=500000 FROM ledger_accounts WHERE account_key=$2 AND currency='USD')
 AND (SELECT balance=-500000 FROM ledger_accounts WHERE account_key='margin' AND currency='USD')
 AND (SELECT balance=200000 FROM ledger_accounts WHERE account_key='inventory' AND currency='USDT')
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='CLIENT_TRADE')
 AND (SELECT count(*)=4 AND count(DISTINCT (e.account_key,e.currency))=4
 AND bool_and(e.amount=$1::text::numeric AND (e.account_key,e.currency,e.side) IN
 (('settle','USD','D'),('desk','USD','C'),('settle','USDT','C'),('desk','USDT','D')))
 FROM entries e JOIN obligations o USING (entity_id,journal_id) WHERE o.client_order_id='s03')`, r.Amount, x.payments.bank)
			tb, err := postgres.New(x.b).TrialBalance(t.Context(), "issuer")
			requireOK(t, err)
			if !tb.Balanced {
				t.Fatal("unbalanced after downgrade")
			}
			t.Logf("S03 %s-first pg_blocking_pids confirmed, used=%s limit=%s gap=%s status=%s", first, line.Used, line.Limit, line.Gap, line.Status)
		})
	}
}

//go:build integration

package integration

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// creditOff switches institution credit off in the middle of a trade. Its nil
// value keeps the switch on, so the ordinary lifecycle runs unchanged.
type creditOff struct {
	operator         bool
	d                *database
	order            orders.Receipt
	customer, trader func(desk.Input) (desk.Output, error)
}

// OC16. New credit business stops. Whatever was owed or accepted before is
// still received, delivered, allocated, looked up, canceled and recovered.
func TestLifecycleCreditSwitchedOff(t *testing.T) {
	for name, operator := range map[string]bool{"trader": false, "operator": true} {
		t.Run(name, func(t *testing.T) { lifecycleFundsAndHedge(t, venue.Canceled, &creditOff{operator: operator}) })
	}
}

// facts covers every amount that a refused request could have changed.
func (o *creditOff) facts(t *testing.T) string {
	t.Helper()
	var v string
	requireOK(t, o.d.b.QueryRow(t.Context(), `SELECT jsonb_build_object(
 'capacity',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM capacity_usage x),
 'holds',(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM capacity_holds x),
 'daily',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM daily_limits x),
 'settlement',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM settlement_status x),
 'accounts',(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM ledger_accounts x),
 'journals',(SELECT count(*) FROM journals),'entries',(SELECT count(*) FROM entries),
 'positions',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM positions x),
 'hedges',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM hedge_holds x),
 'external',(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM venue_orders x),
 'quotes',(SELECT count(*) FROM order_quotes),'usage',(SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text) FROM quote_usage x),
 'intents',(SELECT count(*) FROM order_intents),'receipts',(SELECT count(*) FROM order_receipts))::text`).Scan(&v))
	return v
}

func (o *creditOff) begin(t *testing.T, d *database, s *orders.Scope, order orders.Receipt) {
	t.Helper()
	if o == nil {
		return
	}
	buyer := consoleClient()
	buyer.Principal, buyer.Role = "second", id.Customer
	dealer := id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: []id.Account{{ID: "client", Name: "客户"}}, Grants: []string{"RISK_READ"}}
	o.d, o.order, o.customer, o.trader = d, order, lifecycleActor(t, d, s, buyer), lifecycleActor(t, d, s, dealer)

	// Both succeed while credit is on, so the refusals below are the switch.
	ladder, err := o.trader(o.ladder())
	requireOK(t, err)
	quoted, err := o.customer(o.quote())
	requireOK(t, err)
	if len(ladder.Ladder.Buy) == 0 || quoted.Quote.QuoteID == "" {
		t.Fatal("no price while credit is on")
	}
	s.DepositOnly = true
	before := o.facts(t)
	level := quoted.Quote.Levels[0]
	for name, attempt := range map[string]func() (desk.Output, error){
		"order on an earlier quote": func() (desk.Output, error) {
			return o.customer(desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: "after-switch", QuoteID: quoted.Quote.QuoteID, Quantity: level.Quantity, SeenPrice: level.Price}})
		},
		"manual price": func() (desk.Output, error) {
			return o.trader(desk.Input{Task: desk.Override, Manual: orders.Override{QuoteID: quoted.Quote.QuoteID, Quantity: level.Quantity, Price: level.Price, Reason: "requested"}})
		},
	} {
		if _, err := attempt(); !errors.Is(err, orders.ErrLimit) {
			t.Fatal(name, err)
		}
	}
	if o.facts(t) != before {
		t.Fatal("a refused request changed an amount")
	}
	o.refuse(t)
}

func (o *creditOff) quote() desk.Input {
	return desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: o.order.Pair, Side: o.order.Side, Quantity: o.order.Quantity}}
}

func (o *creditOff) ladder() desk.Input {
	return desk.Input{Task: desk.LadderView, Quote: orders.Request{Pair: o.order.Pair, Quantity: o.order.Quantity}}
}

// refuse holds while the customer owes, and just as well once the whole line
// is free again. The original order stays readable in both states.
func (o *creditOff) refuse(t *testing.T) {
	t.Helper()
	if o == nil {
		return
	}
	before := o.facts(t)
	if _, err := o.customer(o.quote()); !errors.Is(err, orders.ErrLimit) {
		t.Fatal("customer quote", err)
	}
	if _, err := o.trader(o.ladder()); !errors.Is(err, orders.ErrLimit) {
		t.Fatal("trader ladder", err)
	}
	found, err := o.customer(desk.Input{Task: desk.Lookup, Reference: o.order.ClientOrderID})
	requireOK(t, err)
	if !reflect.DeepEqual(found.Receipt, o.order) {
		t.Fatal("original order changed")
	}
	if o.facts(t) != before {
		t.Fatal("a refused request changed an amount")
	}
}

// halt runs last. The canceled remainder is planned again and its sender is
// still authorized, so only the stop can explain that nothing is sent.
func (o *creditOff) halt(t *testing.T, run financeConsole, req postgres.HedgeRequest, sim *simvenue.Simulator) {
	t.Helper()
	if o == nil {
		return
	}
	ctx, control := t.Context(), postgres.New(o.d.b)
	gate := hedge.NewGate(btcRisk.Entity, "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, control))
	sender := gate.Bind(control.CheckHedgeWrite, dispatchFixture(o.d.a, req, sim).Claim, sim, time.Now)
	req.Intent.Trigger = "before-halt"
	var plan postgres.HedgeResult
	apply(ctx, o.d.a, reserveHedge(req, &plan)).check(t, nil, false)
	if plan.ID <= 0 || plan.Decision.Sendable.String() != "0.12" {
		t.Fatal("the remainder must be sendable before the halt")
	}
	before, sent := o.facts(t), sim.Stats()
	actor := "dealer"
	if o.operator {
		actor = "finance"
		stop := board.Halt{OperationID: "credit-stop", Reason: "信用关闭后暂停对冲"}
		if receipt := run.write(t, stop).(ops.Receipt); receipt.Status != "APPLIED" || receipt.Audit.Actor != actor || receipt.Audit.Reason != stop.Reason || receipt.Audit.NewValue != "HALTED" {
			t.Fatal("operations halt", receipt.Status)
		}
	} else {
		out, err := o.trader(desk.Input{Task: desk.Halt, Reference: "credit-stop"})
		requireOK(t, err)
		seen, err := o.trader(desk.Input{Task: desk.Inspect, Reference: "credit-stop"})
		requireOK(t, err)
		if c := out.Progress.Control; !c.Halted || c.ID != "credit-stop" || seen.Progress.Revision != c.Revision {
			t.Fatal("trader halt", c)
		}
	}
	expect(t, o.d.b, `(SELECT count(*)=1 AND bool_and(actor=$1 AND revision=2) FROM execution_controls WHERE halted)`, actor)
	// First with the running state it still remembers, then after it noticed.
	for range 2 {
		if _, err := sender.Dispatch(ctx, req.Intent); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("halted, yet sent", err)
		}
		requireOK(t, gate.Sync(ctx, control))
	}
	expect(t, o.d.b, `(SELECT count(*)=1 AND bool_and(node_id='spot-1') FROM execution_acks)`)
	if sim.Stats() != sent {
		t.Fatal("the venue was contacted after the halt")
	}
	if o.facts(t) != before {
		t.Fatal("halting changed an amount")
	}
}

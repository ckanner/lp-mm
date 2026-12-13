//go:build integration

package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
)

// Keep the officer who allocates separate from the cashier who recorded
// proof. Neither has a browser endpoint for clearing a review.
func TestOpsObligationReview(t *testing.T) {
	for _, reason := range []string{"EARLY_DELIVERY", "OVERDUE", "DISPUTED"} {
		t.Run(reason, func(t *testing.T) {
			p, scope, accounts, wallet := lifecycleSetup(t)
			d, ctx := p.database, t.Context()
			customer, cashier := lifecycleBuyer(t, d, scope), paymentConsole(t, p)
			key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
			publishOrderBook(t, d, key, scope.Live[key], 2, "99.9", [2]string{"100", "1"})
			q := customer(desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "0.2"}}).Quote
			order := customer(desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: "review-buy", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: "100.21"}}).Receipt
			if order.Amount != "20.05" || order.Quantity != "0.2" || order.Replay {
				t.Fatal("wrong original trade")
			}
			var dueUS int64
			requireOK(t, d.a.QueryRow(ctx, "SELECT due_us FROM obligations WHERE id=1").Scan(&dueUS))
			dueAt := time.UnixMicro(dueUS).UTC().Format("2006-01-02T15:04:05.000000Z")

			api := newSettlementOperator(t, p, dueAt)
			budget := func(status, used, available string) {
				t.Helper()
				c := cashier.get(t, ops.Query{Resource: "capacity", ID: "client"}).(ops.PartyCapacity)
				if c.Capacity.Status != status || c.Capacity.Used != used || c.Capacity.Available != available {
					t.Fatalf("wrong credit while reconciling %s: %s/%s/%s", reason, c.Capacity.Status, c.Capacity.Used, c.Capacity.Available)
				}
			}

			// Use only genuine synthetic proof, through the movement preview and
			// posting entry points. No allocation itself can issue a payment.
			receiving := func() ops.Journal {
				_, r := lifecycleCash(t, p, cashier, accounts.Unallocated, "")
				return *r.Journal
			}
			delivering := func() ops.Journal {
				_, r := lifecycleCash(t, p, cashier, accounts.Unallocated, wallet)
				return *r.Journal
			}
			first, second := receiving, delivering
			one, two := order.Amount, order.Quantity
			debt := settlement.Key{Entity: "issuer", Institution: "client", ObligationID: 1}
			review := settlement.Review{Command: settlement.Command{Key: debt, Actor: "supervisor", Operation: "settle-reviewed"}, Resolve: true, Authorized: true, Reason: "VERIFIED"}
			initial := api.read(t)
			if initial.State != "RECEIVABLE" || initial.ReviewReason != "" {
				t.Fatal("unexpected initial state")
			}
			var revision int64
			if reason == "EARLY_DELIVERY" {
				first, second = delivering, receiving
				one, two = two, one
			}
			a := first()
			var b ops.Journal
			if reason != "EARLY_DELIVERY" {
				b = second()
			}
			switch reason {
			case "OVERDUE":
				// Set the isolated budget clock to the exact deadline. There
				// must be no need to synthesize an allocation to flag the read.
				_, err := d.a.Exec(ctx, `CREATE TABLE review_clock (at_time timestamptz);
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM review_clock; $$`)
				requireOK(t, err)
				_, err = d.a.Exec(ctx, "INSERT INTO review_clock VALUES($1)", time.UnixMicro(dueUS))
				requireOK(t, err)
			case "DISPUTED":
				open := review
				open.Operation, open.Reason, open.Resolve = "flag-dispute", "DISAGREEMENT", false
				apply(ctx, d.a, reviewDebt(open)).check(t, nil, false)
				revision++
			}
			before := api.read(t)
			if reason != "EARLY_DELIVERY" && (before.State != "REVIEW" || before.ReviewReason != reason) {
				t.Fatal("missing initial freeze")
			}
			firstClaim := opsClaim(before, a, "first", one)
			api.claim(t, firstClaim, before.State, reason)
			revision++
			mid := api.read(t)
			if mid.State != "REVIEW" || mid.ReviewReason != reason || len(mid.Allocations) != 1 || (mid.Incoming.Open == "0") == (mid.Outgoing.Open == "0") {
				t.Fatal("wrong remaining side")
			}
			budget("FROZEN", "20.05", "0")
			review.Expected = revision
			apply(ctx, d.a, reviewDebt(review)).check(t, settlement.ErrInvalid, false)
			repeat := opsClaim(mid, a, "another", one)
			raw, err := json.Marshal(repeat)
			requireOK(t, err)
			denial, _ := api.call(t, "POST", "/ops/v1/allocations", raw, 422)
			var problem ops.Failure
			requireOK(t, json.Unmarshal(denial, &problem))
			if problem.Code != "ALLOCATION_EXCEEDED" {
				t.Fatal(problem.Code)
			}
			if reason == "EARLY_DELIVERY" {
				b = second()
				mid = api.read(t)
			}
			secondClaim := opsClaim(mid, b, "complete", two)
			if reason == "EARLY_DELIVERY" {
				api.checkReviewPermissions(t, p, secondClaim)
			}
			saved := api.claim(t, secondClaim, "REVIEW", reason)
			revision++
			both := api.read(t)
			if both.State != "REVIEW" || both.ReviewReason != reason || both.Incoming.Open != "0" || both.Outgoing.Open != "0" || len(both.Allocations) != 2 {
				t.Fatal("frozen settled balances should still require review")
			}
			budget("FROZEN", "20.05", "0")
			expect(t, d.a, `(SELECT used=20.05 FROM capacity_usage)
 AND (SELECT consumed=20.05 FROM daily_limits)
 AND NOT EXISTS (SELECT FROM settlement_actions WHERE effect<>'HOLD')
 AND (SELECT count(*)=1 FROM cash_evidence WHERE kind='DELIVERY')`)
			apply(ctx, d.a, reviewDebt(review)).check(t, postgres.ErrConflict, false)
			review.Expected, review.Authorized = revision, false
			apply(ctx, d.a, reviewDebt(review)).check(t, postgres.ErrInvalid, false)
			review.Authorized = true
			id, again := d.contend(t, reviewDebt(review), reviewDebt(review), false)
			if again.check(t, nil, true) != id {
				t.Fatal("resolution replay must return the original result")
			}
			if done := api.read(t); done.State != "CLOSED" || done.ReviewReason != "" {
				t.Fatal("review still visible after resolution")
			}
			budget("READY", "0", "200000")
			samePayment(t, saved, api.claim(t, secondClaim, "REVIEW", reason))
			archive, _ := api.call(t, "GET", "/ops/v1/operations/complete", nil, 200)
			var receipt ops.Receipt
			requireOK(t, json.Unmarshal(archive, &receipt))
			samePayment(t, saved, receipt)
			expect(t, d.a, `(SELECT used=0 FROM capacity_usage)
 AND (SELECT consumed=20.05 FROM daily_limits)
 AND (SELECT count(*)=1 FROM settlement_actions WHERE effect='RELEASE')
 AND (SELECT count(*)=1 FROM cash_evidence WHERE kind='DELIVERY')`)
		})
	}
}

type settlementOperator struct {
	*obTLS
	dueAt string
}

func newSettlementOperator(t *testing.T, p *paymentBench, dueAt string) settlementOperator {
	t.Helper()
	officer := consoleAdmin()
	officer.Principal, officer.TradingLead = "officer", false
	officer.Grants = []string{"OPS_CONTEXT", "REGISTRY_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"}
	server := obStart(t, consoleSubject(t, p.database, officer, true), postgres.NewProtected(p.a, p.key), obVectors(t))
	return settlementOperator{server, dueAt}
}

func (api settlementOperator) read(t *testing.T) ops.Obligation {
	t.Helper()
	body, _ := api.call(t, "GET", "/ops/v1/obligations/S-1", nil, 200)
	var o ops.Obligation
	requireOK(t, json.Unmarshal(body, &o))
	if o.ID != "S-1" || o.Party != "client" || o.DueAt != api.dueAt || o.AllocationOnly || o.Reserve != "20.05" {
		t.Fatal("wrong obligation, deadline or scope")
	}
	return o
}

func (api settlementOperator) claim(t *testing.T, c ops.Allocation, before, reason string) ops.Receipt {
	t.Helper()
	payload, err := json.Marshal(c)
	requireOK(t, err)
	body, _ := api.call(t, "POST", "/ops/v1/allocations", payload, 200)
	var o ops.Obligation
	r := ops.Receipt{Current: &o}
	requireOK(t, json.Unmarshal(body, &r))
	if r.Audit == nil || r.Audit.Kind != "SETTLEMENT_ALLOCATE" || r.Audit.Actor != "officer" || r.Audit.OldValue != before || r.Audit.NewValue != "REVIEW" ||
		r.Audit.Version != o.Version || r.OperationID != c.OperationID || o.DueAt != api.dueAt || o.State != "REVIEW" || o.ReviewReason != reason || !o.AllocationOnly ||
		len(o.Sources) != 1 || o.Sources[0].ID != c.Source || len(o.Allocations) != 1 || o.Allocations[0].Amount != c.Amount {
		t.Fatal("incorrect allocation receipt")
	}
	return r
}

// Read access cannot allocate. Neither an operator nor the client command
// can set the review status, the deadline or the approval bit.
func (api settlementOperator) checkReviewPermissions(t *testing.T, p *paymentBench, c ops.Allocation) {
	t.Helper()
	viewer := id.Profile{Organization: "issuer", Principal: "viewer", Role: id.OpsReader,
		Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "SETTLEMENT_READ"}}
	reader := obStart(t, consoleSubject(t, p.database, viewer, true), postgres.NewProtected(p.a, p.key), obVectors(t))
	reader.call(t, "GET", "/ops/v1/obligations/S-1", nil, 200)
	raw, err := json.Marshal(c)
	requireOK(t, err)
	reader.call(t, "POST", "/ops/v1/allocations", raw, 403)
	for _, field := range []string{"reviewReason", "dueAt", "authorized"} {
		var x map[string]any
		requireOK(t, json.Unmarshal(raw, &x))
		x[field] = ""
		if field == "authorized" {
			x[field] = true
		}
		payload, e := json.Marshal(x)
		requireOK(t, e)
		api.call(t, "POST", "/ops/v1/allocations", payload, 400)
	}
}

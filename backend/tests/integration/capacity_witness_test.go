//go:build integration

package integration

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Local B11 samples. Zero markup and a one-to-one accounting bridge make
// customer quantity, invoice USD and the reserved USD directly comparable.
// Other authorized ceilings are deliberately not binding in these tests.
type capacitySite struct {
	*boardBench
	payments *paymentBench
	buyer    func(desk.Input, error) desk.Output
}

func capacityFixture(t *testing.T, policy capacity.Policy) *capacitySite {
	t.Helper()
	b, s, key := stableDollar(t, "USDT")
	ctx, d := t.Context(), b.database
	extendSchema(t, d, "00034_recon_exchange")
	apply(ctx, d.a, limitsFor("", 1, dailyRule("3000000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor(s.Institution, 1, capacity.Direction{Asset: "USDT", Long: "3000000", Short: "3000000", Threshold: "3000000"})).check(t, nil, false)
	apply(ctx, d.a, limitsFor(s.Institution, 1, policy)).check(t, nil, false)
	p := b.storedTradingPolicy(t)
	p.GlobalBPS, p.LongUSD, p.ShortUSD, p.Valuation.From = "0", "3000000", "3000000", "USD"
	p.Routes = []orders.Route{}
	p.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "0"}, {Through: "2", ExtraBPS: "0"}, {Through: "79", ExtraBPS: "0"}, {Through: "100", ExtraBPS: "0"}}
	if policy.Mode == capacity.Credit {
		resource := ops.ResourceID("issuer", "NEAR_LIMIT", "client", "", "")
		b.op.Grants = append(b.op.Grants, resource)
		b.approval.Choices[resource] = []string{"80", "100"}
	} else {
		p.Tiers = []orders.Tier{{Through: "500000", ExtraBPS: "0"}, {Through: "1200000", ExtraBPS: "0"}}
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "margin", Category: "MARGIN", Owner: "client", Subaccount: "DEPOSIT", Currency: "USD"})).check(t, nil, false)
		rating := ops.ResourceID("issuer", "RATING", "client", "", "")
		b.op.Grants = append(b.op.Grants, rating)
		b.approval.Choices[rating] = []string{"A", "B"}
		x := postgres.PolicyChoices{Entity: "issuer", Party: "client", Expected: 2, Actor: "treasury", Proof: "approved-rating", Ratings: map[string]string{"A": "4", "B": "1"}}
		apply(ctx, d.a, approveOptions(x)).check(t, nil, false)
	}
	apply(ctx, d.a, tradingRule(s, key.Pair, p, 1)).check(t, nil, false)
	b.approval.Expected, b.approval.Proof = 1, "approved-b11"
	requireOK(t, b.importPolicy(t, b.approval))
	pay := &paymentBench{registryBench: b.registryBench}
	pay.op.Grants = append(pay.op.Grants, "CASH_READ", "CASH_REGISTER")
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='b' AND currency='USD'").Scan(&pay.bank))
	pay.save(t, registry.DictionaryChange{Edit: regEdit("add-ETHEREUM"), Kind: "CHANNEL", Code: "ETHEREUM", Name: "ETHEREUM", ChannelType: "CHAIN"})
	return &capacitySite{b, pay, depositBuyer(t, d, s)}
}

func (x *capacitySite) quote(t *testing.T, n string, want error) orders.Quote {
	t.Helper()
	req := desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: "USDT/USD", Side: "BUY", Quantity: n}}
	q := x.buyer(req, want).Quote
	if want == nil && (q.QuoteID == "" || q.Pair != req.Quote.Pair || q.Side != "BUY" || !slices.Contains(q.Levels, orders.Level{Quantity: n, Price: "1"})) {
		t.Fatal("incorrect B11 quote", q)
	}
	return q
}

func (x *capacitySite) place(t *testing.T, q orders.Quote, id, n string, want error) orders.Receipt {
	t.Helper()
	if !orderClock(t, x.database).Before(q.ExpiresAt) {
		t.Fatal("stale witness")
	}
	r := x.buyer(desk.Input{Task: desk.Place, Intent: orders.Intent{QuoteID: q.QuoteID, ClientOrderID: id, Quantity: n, SeenPrice: "1"}}, want).Receipt
	if want == nil && (r.OrderID == "" || r.ClientOrderID != id || r.QuoteID != q.QuoteID || r.Price != "1" || r.Quantity != n || r.Amount != n || r.Pair != "USDT/USD" || r.Side != "BUY" || r.Mismatch || r.Replay) {
		t.Fatal("wrong credit receipt", r)
	}
	return r
}
func (x *capacitySite) check(t *testing.T, status, used, limit, available, near, amount string, want error) ops.Capacity {
	t.Helper()
	line := opsLine(t, x.database, opsAdmin())
	c := line.Capacity
	if line.Party != "client" || line.Asset != "USD" || c.Status != status || c.Used != used || c.Limit != limit || c.Available != available || c.Line != near || c.Gap != "0" {
		t.Fatal("unexpected capacity", c)
	}
	var snap postgres.BudgetSnapshot
	ctx := t.Context()
	requireOK(t, postgres.New(x.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		snap, err = f.QuoteBudget(ctx, "issuer", "client", "USDT")
		return err
	}))
	// All fills here are one-to-one customer buys. Releasing one ticket
	// must not zero the other ticket's signed USDT quantity.
	if snap.Limits.Net != used {
		t.Fatalf("unexpected remaining USDT direction: got %s, want %s", snap.Limits.Net, used)
	}
	if s := snap.State; line.Mode != snap.Policy.Mode || s.Used.String() != used || s.Ceiling.String() != limit || s.Available.String() != available || s.Near.String() != near || !errors.Is(s.Claim(units(t, amount)), want) {
		t.Fatal("inconsistent locked budget", s, want)
	}
	expect(t, x.b, "(SELECT used=$1::text::numeric AND ceiling=$2::text::numeric FROM capacity_usage WHERE institution_id='client' AND currency='USD')", used, limit)
	return c
}

// Check the controls on a previously issued, unused quote. A refusal must
// not claim the customer identifier, a quote revision or any financial fact.
func (x *capacitySite) refused(t *testing.T, q orders.Quote, id, n string, want error) {
	t.Helper()
	x.place(t, q, id, n, want)
	expect(t, x.b, `(SELECT used=0 AND revision=1 AND NOT closed FROM quote_usage WHERE quote_id=$1)
 AND NOT EXISTS(SELECT FROM order_intents WHERE client_order_id=$2)
 AND NOT EXISTS(SELECT FROM customer_trades WHERE client_order_id=$2)
 AND NOT EXISTS(SELECT FROM budget_claims WHERE client_order_id=$2)
 AND NOT EXISTS(SELECT FROM obligations WHERE client_order_id=$2)`, q.QuoteID, id)
}

func (x *capacitySite) replay(t *testing.T, r orders.Receipt) {
	t.Helper()
	got := x.buyer(desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: r.ClientOrderID, QuoteID: r.QuoteID, Quantity: r.Quantity, SeenPrice: r.Price}}, nil).Receipt
	if !got.Replay {
		t.Fatal("missing customer replay")
	}
	got.Replay = false
	if !reflect.DeepEqual(got, r) || !reflect.DeepEqual(x.buyer(desk.Input{Task: desk.Lookup, Reference: r.ClientOrderID}, nil).Receipt, r) {
		t.Fatal("customer trade changed")
	}
}

func (x *capacitySite) due(t *testing.T, r orders.Receipt, state string) ops.Obligation {
	t.Helper()
	tr := opsGet(t, x.database, opsAdmin(), ops.Query{Resource: "traces", ID: r.OrderID}, "").(ops.Trace)
	o := opsGet(t, x.database, opsAdmin(), ops.Query{Resource: "obligations", ID: tr.ObligationID}, "").(ops.Obligation)
	if tr.OrderID != r.OrderID || tr.QuoteID != r.QuoteID || tr.Amount != r.Amount || o.ID != tr.ObligationID || o.Party != "client" ||
		o.Incoming.Asset != "USD" || o.Incoming.Requested != r.Amount || o.Outgoing.Asset != "USDT" || o.Outgoing.Requested != r.Quantity || o.Reserve != r.Amount || o.State != state {
		t.Fatal("unexpected credit obligation", tr, o)
	}
	return o
}

func (x *capacitySite) settle(t *testing.T, total, status string, reason error, rows ...orders.Receipt) {
	t.Helper()
	ctx, d, p := t.Context(), x.database, x.payments
	n := len(rows)
	cmd, proof := p.inbound(t, "RECEIPT", "collect", total)
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	receipt := p.submit(t, p.confirmed(t, cmd), "").Journal
	if receipt == nil || receipt.Amount != total || receipt.Asset != "USD" {
		t.Fatal("wrong collection")
	}
	for _, r := range rows {
		o := x.due(t, r, "RECEIVABLE")
		recv := opsClaim(o, *receipt, "receive-"+r.OrderID, r.Amount)
		sameReceipt(t, opsDo(t, d, opsAdmin(), recv, ""), opsDo(t, d, opsAdmin(), recv, ""))
		x.due(t, r, "DELIVERY")
	}
	// Collecting all cash still leaves every delivery open. Posting a
	// delivery is not yet an allocation to either obligation.
	x.check(t, status, total, "100", "0", "80", "1", reason)
	x.quote(t, "1", orders.ErrLimit)
	send := exactPayment(t, p, "a", "USDT", "-"+total)
	x.check(t, status, total, "100", "0", "80", "1", reason)
	expect(t, d.b, `(SELECT count(*)=$1 AND bool_and(NOT released AND received=receivable AND delivered=0) FROM settlement_status)
 AND (SELECT count(*)=$1 AND bool_and(action='RECEIVE' AND effect='HOLD') FROM settlement_actions)`, n)
	for i, r := range rows {
		deliver := opsClaim(x.due(t, r, "DELIVERY"), send, "release-"+r.OrderID, r.Quantity)
		sameReceipt(t, opsDo(t, d, opsAdmin(), deliver, ""), opsDo(t, d, opsAdmin(), deliver, ""))
		x.due(t, r, "CLOSED")
		if i == 0 && n == 2 {
			x.check(t, "READY", "1", "100", "79", "80", "79", nil)
			x.due(t, rows[1], "DELIVERY")
		}
		x.replay(t, r)
	}
	x.check(t, "READY", "0", "100", "80", "80", "79", nil)
	x.quote(t, "79", nil)
	expect(t, d.b, `(SELECT count(*)=$1 AND bool_and(released AND received=receivable AND delivered=payable AND revision=2) FROM settlement_status)
 AND (SELECT count(*)=$1 FROM settlement_actions WHERE effect='RELEASE' AND action='DELIVER')
 AND (SELECT count(*)=2 FROM ops_movements) AND (SELECT count(*)=$1 FROM order_receipts)
 AND (SELECT count(*)=$1 FROM capacity_holds) AND (SELECT count(*)=$1 AND sum(notional)=$2::text::numeric FROM budget_decisions)
 AND (SELECT sum(consumed)=$2::text::numeric FROM daily_limits) AND (SELECT net_qty=0 FROM budget_heads WHERE asset='USDT')
 AND (SELECT balance=$2::text::numeric FROM ledger_accounts WHERE currency='USD' AND account_key=$3)
 AND (SELECT balance=200000-$2::text::numeric FROM ledger_accounts WHERE currency='USDT' AND account_key='inventory')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE category='CLIENT' AND balance<>0)
 AND NOT EXISTS(SELECT FROM venue_orders)`, n, total, p.bank)
	balances, err := postgres.New(d.b).TrialBalance(ctx, "issuer")
	requireOK(t, err)
	if !balances.Balanced {
		t.Fatal("unbalanced ledger")
	}
}

func (x *capacitySite) principal(t *testing.T, j ops.Journal, multiple, limit string, want error) {
	t.Helper()
	c := x.check(t, "READY", "0", limit, limit, "2400000", "1200000", want)
	d := c.Deposit
	actual := strings.Replace(j.ID, "J-CASH-", "J-", 1)
	if c.Daily != "0" || d == nil || d.Count != "1" || d.Principal != "500000" || d.Multiple != multiple || d.Proof != actual ||
		d.Verified == nil || *d.Verified != "500000" || d.Withdrawal == nil || *d.Withdrawal != "0" || d.Offset == nil || *d.Offset != "0" ||
		len(d.Items) != 1 || d.Items[0] != (ops.DepositLot{Journal: actual, Asset: "USD", Amount: "500000", Paid: "0", Frozen: "0"}) {
		t.Fatal("customer principal must be independent of trading capacity", c)
	}
	expect(t, x.b, `(SELECT count(*)=1 AND bool_and(institution_id='client' AND paid=0 AND frozen=0 AND 'J-'||journal_id=$1) FROM deposit_lots)
 AND (SELECT balance=500000 FROM ledger_accounts WHERE currency='USD' AND account_key=$2 AND category='BANK')
 AND (SELECT balance=-500000 FROM ledger_accounts WHERE currency='USD' AND account_key='margin' AND category='MARGIN')
 AND (SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM cash_evidence)
 AND NOT EXISTS(SELECT FROM order_intents) AND NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM customer_trades)
 AND NOT EXISTS(SELECT FROM budget_claims) AND NOT EXISTS(SELECT FROM capacity_holds) AND NOT EXISTS(SELECT FROM daily_limits)
 AND NOT EXISTS(SELECT FROM obligations) AND NOT EXISTS(SELECT FROM settlement_actions)
 AND NOT EXISTS(SELECT FROM risk_events) AND NOT EXISTS(SELECT FROM venue_orders)`, actual, x.payments.bank)
	riskCurrencies(t, x.database, "issuer").check(t, "USD", "0", "500000", "", "", "500000")
}

func TestCapacityWitness(t *testing.T) {
	t.Run("S01", func(t *testing.T) {
		p := credit("100")
		p.Near = "80"
		x := capacityFixture(t, p)
		x.check(t, "READY", "0", "100", "80", "80", "79", nil)
		two := x.quote(t, "2", nil)
		seed := x.place(t, x.quote(t, "79", nil), "seed", "79", nil)
		x.check(t, "READY", "79", "100", "1", "80", "2", capacity.ErrNear)
		x.refused(t, two, "old-two", "2", orders.ErrLimit)
		x.quote(t, "2", orders.ErrLimit)
		old := x.quote(t, "1", nil)
		edge := x.place(t, x.quote(t, "1", nil), "edge", "1", nil)
		x.check(t, "NEAR", "80", "100", "0", "80", "1", capacity.ErrNear)
		x.quote(t, "1", orders.ErrLimit)
		x.refused(t, old, "old-one", "1", orders.ErrLimit)
		x.replay(t, edge)
		expect(t, x.b, `(SELECT count(*)=2 AND bool_and(evidence->>'Mode'='CREDIT' AND evidence->>'Near'='80' AND evidence->>'Ceiling'='100')
 AND count(*) FILTER(WHERE evidence->>'Used'='0' AND notional=79)=1
 AND count(*) FILTER(WHERE evidence->>'Used'='79' AND notional=1)=1 FROM budget_decisions)`)
		x.settle(t, "80", "NEAR", capacity.ErrNear, seed, edge)
	})
	t.Run("S01-hard", func(t *testing.T) {
		// The 100 USD exposure must predate the 80 USD warning line.
		// A customer cannot legitimately get there through the tighter rule.
		x := capacityFixture(t, credit("100"))
		old := x.quote(t, "1", nil)
		full := x.place(t, x.quote(t, "100", nil), "existing-full", "100", nil)
		x.check(t, "LIMIT", "100", "100", "0", "100", "1", capacity.ErrOver)
		x.refused(t, old, "full-plus-one", "1", orders.ErrLimit)
		x.edit(t, "NEAR_LIMIT", "80", true)
		x.check(t, "LIMIT", "100", "100", "0", "80", "1", capacity.ErrOver)
		x.quote(t, "1", orders.ErrLimit)
		x.replay(t, full)
		x.settle(t, "100", "LIMIT", capacity.ErrOver, full)
	})
	t.Run("S02", func(t *testing.T) {
		p := depositPolicy()
		p.Near, p.Absolute = "2400000", "2500000"
		x := capacityFixture(t, p)
		ctx := t.Context()
		// An unverified statement, and a separately verified preview with no
		// booking, are both worth zero for capacity and the ledger.
		empty := func() {
			t.Helper()
			c := x.check(t, "LIMIT", "0", "0", "0", p.Near, "1200000", capacity.ErrOver)
			if c.Deposit == nil || c.Deposit.Count != "0" || c.Deposit.Principal != "0" || c.Deposit.Multiple != "4" {
				t.Fatal("unsupported collateral recognized", c)
			}
			x.quote(t, "1200000", orders.ErrLimit)
			expect(t, x.b, `NOT EXISTS(SELECT FROM deposit_lots) AND NOT EXISTS(SELECT FROM cash_evidence)
 AND NOT EXISTS(SELECT FROM ops_movements) AND NOT EXISTS(SELECT FROM order_quotes)
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE currency='USD' AND category IN ('MARGIN','BANK') AND balance<>0)`)
		}
		c, v := x.payments.inbound(t, "DEPOSIT", "verified-deposit", "500000")
		x.payments.preview(t, c, "NOT_FOUND")
		unverified := receiptProof(t, "not-verified", "USD", "500000")
		unverified.Kind, unverified.Verified, unverified.Account, unverified.Counter = funding.Deposit, false, x.payments.bank, "margin"
		apply(ctx, x.a, registerCash(unverified)).check(t, funding.ErrInvalid, false)
		empty()
		apply(ctx, x.a, paymentTrust(v)).check(t, nil, false)
		confirmed := x.payments.confirmed(t, c)
		empty()
		j := x.payments.submit(t, confirmed, "").Journal
		if j == nil || j.Asset != "USD" || j.Amount != "500000" || j.Debit != x.payments.bank || j.Credit != "margin" || j.Source != c.Legs[0].Proof {
			t.Fatal("wrong verified deposit")
		}
		// The 4x case only asks for an executable quote. No order, reservation
		// or right to withdraw 1.2M can be inferred from that quote.
		q := x.quote(t, "1200000", nil)
		x.principal(t, *j, "4", "2000000", nil)
		x.edit(t, "RATING", "B", true)
		x.quote(t, "1200000", orders.ErrLimit)
		x.refused(t, q, "stale-multiplier", "1200000", orders.ErrUnavailable)
		x.quote(t, "500000", nil)
		x.principal(t, *j, "1", "500000", capacity.ErrOver)

		// Reject an unrated institution at opening and again at admission.
		// The valid customer's 500,000 must not become a fallback policy.
		unrated := clientImport("unrated")
		unrated.Policy = p
		unrated.Policy.Rating = ""
		apply(ctx, x.a, importClient(unrated, nil)).check(t, postgres.ErrInvalid, false)
		apply(ctx, x.a, limitsFor(unrated.Party, 0, capacity.Direction{Asset: "USDT", Long: "3000000", Short: "3000000", Threshold: "3000000"})).check(t, nil, false)
		a := admission(t, unrated.Party, "no-rating", "USDT", "1200000")
		a.Demand.Quantity = units(t, "1200000")
		apply(ctx, x.b, charge(a)).check(t, postgres.ErrCapacity, false)
		expect(t, x.a, `NOT EXISTS(SELECT FROM budget_heads WHERE institution_id='unrated' AND asset='')
 AND NOT EXISTS(SELECT FROM capacity_usage WHERE institution_id='unrated')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE owner_key='unrated')`)
		x.principal(t, *j, "1", "500000", capacity.ErrOver)
	})
}

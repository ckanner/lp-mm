//go:build integration

package integration

import (
	"crypto/rand"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Use the same authenticated platform session for executable prices,
// definitive refusals and original-order lookup after the downgrade.
func depositBuyer(t *testing.T, d *database, s orders.Scope) func(desk.Input, error) desk.Output {
	t.Helper()
	buyer := consoleClient()
	buyer.Role = id.Customer
	user := consoleSubject(t, d, buyer, true)
	ticket := user.login(t)
	trading := postgres.Desk{Trading: postgres.New(d.a), Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			return desk.Inputs{}
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	return func(in desk.Input, want error) desk.Output {
		t.Helper()
		in.Target = buyer.Account
		r := user.request
		r.RequestID = rand.Text()
		out, err := trading.Run(t.Context(), r, user.Rules, ticket, in)
		if !errors.Is(err, want) || want != nil && (out.Receipt.OrderID != "" || out.Quote.QuoteID != "") {
			t.Fatalf("customer task %v returned %v, expected %v", in.Task, err, want)
		}
		return out
	}
}

func TestClientDepositOrder(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { depositOrder(t, "") })
	t.Run("legacy", func(t *testing.T) { depositOrder(t, "held-usdt") })
}

func depositOrder(t *testing.T, historical string) {
	ctx := t.Context()
	d := registrySchema(t)
	extendSchema(t, d, "00029_ops_movements")
	_, down := extendSchema(t, d, "00030_policy_board")
	extendSchema(t, d, "00044_hedge_endings")
	key, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	v := boardDirectory(t, d, key)
	opening := clientImport("client")
	opening.Assets, opening.Policy = []string{"BTC", "USDT"}, depositPolicy()
	opening.Policy.Conversions = map[string]capacity.Discount{"USDT": {Rate: "1", Factor: "0.8"}}
	expect(t, d.b, "NOT EXISTS(SELECT FROM ledger_accounts WHERE owner_key='client')")
	if historical != "" {
		// The legacy USDT key must survive creation of a new BTC bucket.
		// Neither ledger has any opening balance or verified lot.
		apply(ctx, d.a, openAccount(postgres.Account{Entity: opening.Entity, Key: historical, Owner: opening.Party,
			Currency: "USDT", Category: "MARGIN", Subaccount: "DEPOSIT"})).check(t, nil, false)
		opening.Policy.Conversions["BTC"] = capacity.Discount{Rate: "50000", Factor: "0.5"}
	}
	var accounts postgres.ClientAccounts
	apply(ctx, d.a, importClient(opening, &accounts)).check(t, nil, false)
	approved := len(opening.Policy.Conversions)
	expect(t, d.b, `(SELECT count(*)=4+$3::bigint AND bool_and(balance=0 AND registry_active)
 AND count(*) FILTER (WHERE category='MARGIN')=$3
 AND count(*) FILTER (WHERE category='CLIENT' AND subaccount='SETTLEMENT' AND account_key=$1)=2
 AND count(*) FILTER (WHERE category='CLIENT' AND subaccount='UNALLOCATED' AND account_key=$2)=2
 FROM ledger_accounts WHERE entity_id='issuer' AND owner_key='client')
 AND (SELECT used=0 AND ceiling=0 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client')
 AND NOT EXISTS(SELECT FROM deposit_lots) AND NOT EXISTS(SELECT FROM journals)`, accounts.Settlement, accounts.Unallocated, approved)

	scope, _ := configureOrderClient(t, d, accounts.Settlement)
	b := enrollBoardRules(t, v, scope, down)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	rating := ops.ResourceID("issuer", "RATING", "client", "", "")
	b.approval.Choices[rating] = []string{"A", "B"}
	choices := postgres.PolicyChoices{Entity: "issuer", Party: "client", Actor: "treasury", Expected: 1,
		Proof: "deposit-ratings", Ratings: map[string]string{"A": "4", "B": "1"}}
	apply(ctx, d.a, approveOptions(choices)).check(t, nil, false)
	requireOK(t, b.importPolicy(t, b.approval))
	v.save(t, registry.DictionaryChange{Edit: regEdit("add-chain"), Kind: "CHANNEL", Code: "ETHEREUM", Name: "ETHEREUM", ChannelType: "CHAIN"})
	advisor := consoleAdmin()
	advisor.Principal = "lead"
	advisor.Grants = []string{"OPS_CONTEXT", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "CONFIG_READ", "RULE_MANAGE", rating}
	lead := historySession(t, b, advisor)
	v.op.Grants = []string{"REGISTRY_READ", "JOURNAL_READ"}
	p := &paymentBench{registryBench: v}
	run := paymentConsole(t, p)
	// Resolve the real key through the authorized directory, not a guessed
	// alias. The physical entries are independently checked below.
	account := func(asset, balance string) string {
		t.Helper()
		page := run.get(t, ops.Query{Resource: "accounts", Kind: "MARGIN", Currency: asset}).(registry.Page)
		items := page.Items.([]registry.Account)
		if page.Entity != opening.Entity || page.NextCursor != "" || len(items) != 1 {
			t.Fatal("expected one collateral ledger in the authorized directory")
		}
		a := items[0]
		if a.Status != "ACTIVE" || a.Owner != opening.Party || a.Role != "MARGIN" || a.Category != "MARGIN" ||
			a.Subaccount != "DEPOSIT" || a.Currency != asset || a.Balance != balance || a.LedgerKey == "" ||
			a.LedgerKey == accounts.Settlement || a.LedgerKey == accounts.Unallocated || accounts.Settlement == accounts.Unallocated {
			t.Fatal("wrong collateral account, balance or posting key")
		}
		return a.LedgerKey
	}
	margin := account("USDT", "0")
	if historical != "" && (margin != historical || account("BTC", "0") == historical) {
		t.Fatal("legacy and new currency must retain their respective posting keys")
	}
	client := depositBuyer(t, d, scope)
	zone, err := time.LoadLocation("Asia/Hong_Kong")
	requireOK(t, err)
	var order orders.Receipt
	check := func(status, principal, multiple, limit, available, gap string) {
		t.Helper()
		line := run.get(t, ops.Query{Resource: "capacity", ID: "client"}).(ops.PartyCapacity)
		c := line.Capacity
		when, err := time.Parse(time.RFC3339Nano, line.AsOf)
		requireOK(t, err)
		used, daily := "0", "0"
		if order.OrderID != "" {
			used = "3503.5"
			if order.FilledAt.In(zone).Format(time.DateOnly) == when.In(zone).Format(time.DateOnly) {
				daily = used
			}
		}
		if line.Party != "client" || line.Mode != capacity.Deposit || line.Asset != "USD" || c.Status != status ||
			c.Used != used || c.Daily != daily || c.Limit != limit || c.Available != available || c.Gap != gap ||
			c.Deposit == nil || c.Deposit.Principal != principal || c.Deposit.Verified == nil || *c.Deposit.Verified != principal ||
			c.Deposit.Multiple != multiple || c.Deposit.Withdrawal == nil || *c.Deposit.Withdrawal != "0" || c.Deposit.Offset == nil || *c.Deposit.Offset != "0" {
			t.Fatalf("expected %s deposit line, got status %s, used %s, daily %s, available %s, gap %s", status, c.Status, c.Used, c.Daily, c.Available, c.Gap)
		}
		expect(t, d.b, `(SELECT used=$1::text::numeric AND ceiling=$2::text::numeric
 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client' AND currency='USD')`, used, limit)
	}
	quote := desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.05"}}
	check("LIMIT", "0", "4", "0", "0", "0")
	client(quote, orders.ErrLimit)

	// Only the independent importer supplies the counter account. A proof
	// or a preview is not yet a deposit or an authorized settlement offset.
	leg := mv.Leg{LegID: "in", Proof: "deposit-proof", ExternalID: "alpha-demo", ExternalVersion: "1", Channel: "ETHEREUM",
		Network: "ETHEREUM", Currency: "USDT", Amount: "2500", Source: "client-deposit", Reference: strings.Repeat("a", 64)}
	requireOK(t, d.a.QueryRow(ctx, `SELECT account_key FROM registry_bindings
 WHERE entity_id='issuer' AND external_id=$1 AND currency=$2`, leg.ExternalID, leg.Currency).Scan(&leg.LedgerKey))
	cash := mv.Command{OperationID: "register-deposit", Kind: "DEPOSIT", Party: "client", Reason: "verified deposit", Legs: []mv.Leg{leg}}
	proof := mv.Verification{Entity: "issuer", Party: cash.Party, Kind: cash.Kind, Verifier: "auditor",
		Legs: []mv.Evidence{{Leg: leg, Counter: margin, OccurredAt: p.paymentAt(t)}}}
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	preview := run.write(t, cash).(mv.Preview)
	want := []bk.Entry{
		{LedgerKey: leg.LedgerKey, Category: "VENUE", Currency: "USDT", Side: "D", Amount: "2500"},
		{LedgerKey: margin, Category: "MARGIN", Currency: "USDT", Side: "C", Amount: "-2500"},
	}
	if !preview.CanSubmit || preview.Snapshot == "" || preview.NetBefore != "" || preview.NetAfter != "" ||
		len(preview.Warnings) != 0 || !slices.Equal(preview.Entries, want) || account("USDT", "0") != margin {
		t.Fatal("expected a verified deposit preview with no settlement offset")
	}
	check("LIMIT", "0", "4", "0", "0", "0")
	expect(t, d.b, "NOT EXISTS(SELECT FROM cash_evidence) AND NOT EXISTS(SELECT FROM deposit_lots) AND NOT EXISTS(SELECT FROM ops_movements)")
	cash.Snapshot = preview.Snapshot
	posted := run.write(t, cash).(ops.Receipt)
	j := posted.Journal
	if posted.Status != "APPLIED" || j == nil || j.OperationID != cash.OperationID || j.Amount != "2500" || j.Asset != "USDT" || j.Credit != margin ||
		j.Debit != leg.LedgerKey || j.Source != leg.Proof || j.Actor != "finance" || posted.Current.(mv.Current).JournalID != j.ID ||
		account("USDT", "-2500") != margin {
		t.Fatal("deposit did not post to the opened collateral account")
	}
	check("READY", "2000", "4", "8000", "8000", "0")
	riskCurrencies(t, d, "issuer").check(t, "USDT", "200000", "", "202500", "", "2500")
	q := client(quote, nil).Quote
	buy := desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: "prepaid-buy", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}}
	order = client(buy, nil).Receipt
	if order.OrderID == "" || order.QuoteID != q.QuoteID || order.ClientOrderID != buy.Intent.ClientOrderID || order.Side != "BUY" ||
		order.Price != "70070" || order.Quantity != "0.05" || order.Amount != "3503.5" || order.Replay || order.Mismatch {
		t.Fatal("expected the original 0.05 BTC purchase")
	}
	check("READY", "2000", "4", "8000", "4496.5", "0")
	tr := run.get(t, ops.Query{Resource: "traces", ID: order.OrderID}).(ops.Trace)
	o := run.get(t, ops.Query{Resource: "obligations", ID: tr.ObligationID}).(ops.Obligation)
	if tr.Party != cash.Party || o.Party != cash.Party || o.State != "RECEIVABLE" || o.Incoming.Open != order.Amount ||
		o.Outgoing.Open != order.Quantity || len(o.Allocations) != 0 || len(o.Sources) != 1 || o.Sources[0].Journal != j.ID || o.Sources[0].Maximum != "0" {
		t.Fatal("collateral was applied or offered for settlement without authorization")
	}
	obCashDenied(t, run, opsClaim(o, *j, "use-deposit", "1"), "FORBIDDEN")
	second := client(quote, nil).Quote
	detail := ops.Request{Query: ops.Query{Resource: "rules", ID: rating}}
	rules := lead(detail, "").(board.Page).Items.([]board.Rule)
	if len(rules) != 1 || !rules[0].Editable || rules[0].Value != "A" || rules[0].Detail == nil || rules[0].Detail.Current.Multiplier != "4" {
		t.Fatal("missing approved rating selection")
	}
	downgrade := ops.Request{Command: reviewedChange(rules[0], "B")}
	changed := lead(downgrade, "").(ops.Receipt)
	if changed.Audit == nil || changed.Audit.OldValue != "A" || changed.Audit.NewValue != "B" || changed.Audit.Actor != advisor.Principal {
		t.Fatal("missing rated change by the authorized lead")
	}
	check("GAP", "2000", "1", "2000", "0", "1503.5")
	if second.QuoteID == "" || second.QuoteID == q.QuoteID || !orderClock(t, d).Before(second.ExpiresAt) {
		t.Fatal("need an independent still-live pre-downgrade quote")
	}
	next := buy
	next.Intent.ClientOrderID, next.Intent.QuoteID = "prepaid-next", second.QuoteID
	client(next, orders.ErrUnavailable) // the old board revision cannot place a new order
	client(quote, orders.ErrLimit)      // the current revision has no capacity

	// Retry after the change. An old success must neither restore the
	// original multiple nor claim a second deposit, trade or daily amount.
	var reopened postgres.ClientAccounts
	apply(ctx, d.b, importClient(opening, &reopened)).check(t, nil, true)
	if reopened.Settlement != accounts.Settlement || reopened.Unallocated != accounts.Unallocated {
		t.Fatal("opening retry changed the original client ledger keys")
	}
	samePayment(t, posted, run.write(t, cash).(ops.Receipt))
	samePayment(t, posted, run.get(t, ops.Query{Resource: "operations", ID: cash.OperationID}).(ops.Receipt))
	samePayment(t, changed, lead(downgrade, "").(ops.Receipt))
	replay := client(buy, nil).Receipt
	if !replay.Replay || replay.Mismatch {
		t.Fatal("expected an exact replay even with insufficient capacity")
	}
	replay.Replay = false
	if !reflect.DeepEqual(replay, order) || !reflect.DeepEqual(client(desk.Input{Task: desk.Lookup, Reference: order.ClientOrderID}, nil).Receipt, order) {
		t.Fatal("customer receipt changed after the downgrade")
	}
	current := lead(detail, "").(board.Page).Items.([]board.Rule)
	if len(current) != 1 || current[0].Value != "B" || current[0].Detail == nil || current[0].Detail.Current.Multiplier != "1" ||
		current[0].Version != changed.Audit.Version {
		t.Fatal("replay changed the approved downgrade")
	}
	check("GAP", "2000", "1", "2000", "0", "1503.5")
	riskCurrencies(t, d, "issuer").check(t, "USDT", "203503.5", "", "202500", "", "2500")
	if account("USDT", "-2500") != margin || historical != "" && account("BTC", "0") == margin {
		t.Fatal("replay changed collateral")
	}
	expect(t, d.b, "(SELECT count(*)=$1 FROM ledger_accounts WHERE owner_key='client' AND category='MARGIN')", approved)
	depositBooks(t, d, accounts, *j, proof.Legs[0].At(), order, tr.ObligationID)
	depositOffset(t, b, *j, accounts, o.ID)
	if account("USDT", "-2000") != margin || !reflect.DeepEqual(client(desk.Input{Task: desk.Lookup, Reference: order.ClientOrderID}, nil).Receipt, order) {
		t.Fatal("offset changed the opened account or original customer trade")
	}
	client(quote, orders.ErrLimit)
}

func depositOffset(t *testing.T, b *boardBench, j ops.Journal, accounts postgres.ClientAccounts, obligation string) {
	t.Helper()
	d := b.database
	// An independent operator can apply collateral to a verified obligation.
	// Neither the original cashier nor the rating approver has this grant.
	operator := consoleAdmin()
	operator.Principal, operator.TradingLead = "allocator", false
	operator.Grants = []string{"OPS_CONTEXT", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE", "DEPOSIT_ALLOCATE", "CASH_READ"}
	run := historySession(t, b, operator)
	read := func() ops.Obligation {
		return run(ops.Request{Query: ops.Query{Resource: "obligations", ID: obligation}}, "").(ops.Obligation)
	}
	before := read()
	if len(before.Sources) != 1 || before.Sources[0].Purpose != "DEPOSIT" || before.Sources[0].Journal != j.ID || before.Sources[0].Maximum != "2500" {
		t.Fatal("expected the full original lot under the new authority")
	}
	claim := opsClaim(before, j, "offset-deposit", "500")
	command := ops.Request{Command: claim}
	posted := run(command, "").(ops.Receipt)
	a := posted.Audit
	if posted.Status != "APPLIED" || posted.OperationID != claim.OperationID || a == nil || a.Actor != operator.Principal ||
		a.Kind != "SETTLEMENT_ALLOCATE" || a.ResourceID != obligation || a.OldValue != "RECEIVABLE" || a.NewValue != "PARTIAL" || a.Currency != "USDT" {
		t.Fatal("wrong deposit allocation audit")
	}
	samePayment(t, posted, run(command, "").(ops.Receipt))
	samePayment(t, posted, run(ops.Request{Query: ops.Query{Resource: "operations", ID: claim.OperationID}}, "").(ops.Receipt))
	changed := claim
	changed.Amount = "501"
	run(ops.Request{Command: changed}, "OPERATION_MISMATCH")
	changed.OperationID = "offset-stale"
	run(ops.Request{Command: changed}, "VERSION_CONFLICT")

	// The stored receipt and a fresh read must identify both journals.
	current, after := posted.Current.(ops.Obligation), read()
	if !current.AllocationOnly || after.AllocationOnly || after.Version == before.Version || after.CashVersion == before.CashVersion ||
		after.PolicyVersion != before.PolicyVersion || a.Version != after.Version || after.UsageID != before.UsageID ||
		current.Version != after.Version || current.CashVersion != after.CashVersion || current.Incoming != after.Incoming || current.Outgoing != after.Outgoing ||
		len(after.Allocations) != 1 || !slices.Equal(current.Allocations, after.Allocations) || len(after.Sources) != 1 || !slices.Equal(current.Sources, after.Sources) ||
		after.State != "PARTIAL" || after.Incoming.Open != "3003.5" || after.Incoming.Settled != claim.Amount || after.Outgoing.Open != "0.05" {
		t.Fatal("wrong settlement state after replay")
	}
	src, assigned := after.Sources[0], after.Allocations[0]
	if src.ID != j.Source || src.Journal != j.ID || src.Account != j.Debit || src.Purpose != "DEPOSIT" || src.Remaining != "2000" || src.Maximum != "2000" ||
		assigned.OperationID != claim.OperationID || assigned.Source != j.Source || assigned.Amount != claim.Amount {
		t.Fatal("wrong source or residual after replay")
	}
	line := run(ops.Request{Query: ops.Query{Resource: "capacity", ID: "client"}}, "").(ops.PartyCapacity)
	c := line.Capacity
	lot := c.Deposit
	if line.PolicyVersion != after.PolicyVersion || line.CashVersion != after.CashVersion || c.Status != "GAP" || c.Used != "3503.5" ||
		c.Limit != "1600" || c.Available != "0" || c.Gap != "1903.5" || lot == nil || lot.Multiple != "1" ||
		lot.Principal != "1600" || lot.Verified == nil || *lot.Verified != "2000" || lot.Offset == nil || *lot.Offset != "400" || lot.Withdrawal == nil || *lot.Withdrawal != "0" || lot.Count != "1" ||
		len(lot.Items) != 1 || lot.Items[0] != (ops.DepositLot{Journal: strings.Replace(j.ID, "J-CASH-", "J-", 1), Asset: "USDT", Amount: "2500", Paid: "500", Frozen: "0"}) {
		t.Fatal("wrong original lot, eligible collateral or exposure after replay")
	}
	// The single offset reclassifies an existing liability. It cannot
	// create another deposit, release the hold or change the BTC position.
	expect(t, d.b, `(SELECT count(*)=1 FROM settlement_actions a
 JOIN cash_evidence e ON (e.entity_id,e.id)=(a.entity_id,a.evidence_id)
 JOIN deposit_lots l ON (l.entity_id,l.journal_id)=(e.entity_id,e.journal_id)
 JOIN journals j ON (j.entity_id,j.id)=(a.entity_id,a.journal_id)
 JOIN entries dr ON dr.entity_id=j.entity_id AND dr.journal_id=j.id AND dr.side='D'
 JOIN entries cr ON cr.entity_id=j.entity_id AND cr.journal_id=j.id AND cr.side='C'
 WHERE a.entity_id='issuer' AND a.institution_id='client' AND a.actor='allocator' AND 'S-'||a.obligation_id=$1
 AND 'J-CASH-'||e.journal_id=$2 AND e.kind='DEPOSIT' AND e.amount=2500 AND l.paid=500 AND l.frozen=0
 AND a.action='RECEIVE' AND a.delta=500 AND a.effect='HOLD' AND NOT a.released
 AND 'J-'||j.id=$3 AND j.event_kind='ALLOCATION' AND j.line_count=2
 AND dr.currency='USDT' AND dr.amount=500 AND dr.account_key=$4
 AND cr.currency='USDT' AND cr.amount=500 AND cr.account_key=$5)
 AND (SELECT used=3503.5 AND ceiling=1600 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client')
 AND (SELECT balance=3003.5 FROM ledger_accounts WHERE account_key=$5 AND currency='USDT')
 AND (SELECT count(*)=2 AND bool_and(balance=0) FROM ledger_accounts WHERE account_key=$6)
 AND (SELECT count(*)=1 AND min(consumed)=3503.5 FROM daily_limits)
 AND (SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM cash_evidence)
 AND (SELECT count(*)=1 FROM settlement_actions) AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=6 FROM journals) AND (SELECT count(*)=14 FROM entries)
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)`,
		obligation, j.ID, assigned.Journal, j.Credit, accounts.Settlement, accounts.Unallocated)
	riskCurrencies(t, d, "issuer").check(t, "USDT", "203503.5", "", "202500", "", "2000")
	position, err := postgres.New(d.b).RebuildRisk(t.Context(), btcRisk)
	requireOK(t, err)
	if !position.Matches || position.Rebuilt.Revision != 1 || position.Rebuilt.Net.String() != "-0.05" {
		t.Fatal("deposit offset changed the original position")
	}
}

func depositBooks(t *testing.T, d *database, accounts postgres.ClientAccounts, journal ops.Journal, observed time.Time, order orders.Receipt, obligation string) {
	t.Helper()
	// Physical collateral stays in USDT. The USD discount and the approved
	// multiple belong only to the capacity calculation.
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_movements m
 JOIN cash_evidence c USING(entity_id,journal_id)
 JOIN deposit_lots l USING(entity_id,institution_id,journal_id)
 JOIN entries cr USING(entity_id,journal_id,line_no)
 JOIN entries dr ON dr.entity_id=m.entity_id AND dr.journal_id=m.journal_id AND dr.side='D'
 JOIN journals j ON j.entity_id=m.entity_id AND j.id=m.journal_id
 WHERE m.entity_id='issuer' AND m.party='client' AND m.operation_id=$1 AND m.kind='DEPOSIT'
 AND 'J-CASH-'||j.id=$2 AND j.event_kind='DEPOSIT' AND j.purpose='verified' AND j.line_count=2
 AND c.institution_id='client' AND c.kind='DEPOSIT' AND c.currency='USDT' AND c.amount=2500 AND c.observed_us=$5
 AND c.account_key=$3 AND c.counter_key=$4 AND cr.side='C' AND l.paid=0 AND l.frozen=0
 AND dr.currency='USDT' AND dr.amount=2500 AND dr.account_key=$3
 AND cr.currency='USDT' AND cr.amount=2500 AND cr.account_key=$4)
 AND (SELECT balance=202500 FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$3 AND currency='USDT')
 AND (SELECT balance=-2500 AND registry_active FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$4 AND currency='USDT')`,
		journal.OperationID, journal.ID, journal.Debit, journal.Credit, observed.UnixMicro())
	// A live daily counter may roll over. The original business day's
	// charge and the admission decision must survive the policy change.
	expect(t, d.b, `(SELECT count(*)=1 FROM order_receipts r
 JOIN customer_trades t ON (t.entity_id,t.id)=(r.entity_id,r.trade_id)
 JOIN obligations o ON (o.entity_id,o.trade_id)=(r.entity_id,r.trade_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN daily_limits dl ON (dl.entity_id,dl.business_day)=(b.entity_id,b.business_day)
 WHERE r.entity_id='issuer' AND r.institution_id='client' AND t.client_order_id=$1 AND 'O'||t.id=$2
 AND 'S-'||o.id=$3 AND o.receivable=3503.5 AND o.receive_currency='USDT' AND o.receive_account=$4
 AND o.payable=0.05 AND o.pay_currency='BTC' AND o.pay_account=$4
 AND b.business_day=(b.valued_at AT TIME ZONE 'Asia/Hong_Kong')::date AND dl.consumed=3503.5
 AND b.notional=3503.5 AND b.evidence->>'Mode'='DEPOSIT' AND b.evidence->>'Rating'='A'
 AND b.evidence->>'Multiplier'='4' AND b.evidence->>'Eligible'='2000' AND b.evidence->>'Ceiling'='8000')
 AND (SELECT balance=3503.5 FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$4 AND currency='USDT')
 AND (SELECT balance=-0.05 FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$4 AND currency='BTC')
 AND (SELECT count(*)=2 AND bool_and(balance=0) FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$5)`,
		order.ClientOrderID, order.OrderID, obligation, accounts.Settlement, accounts.Unallocated)
	expect(t, d.b, `(SELECT count(*)=1 FROM registry_events WHERE action='OPEN_CLIENT' AND resource_id='client')
 AND (SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM cash_evidence)
 AND (SELECT count(*)=1 FROM deposit_lots) AND (SELECT count(*)=1 FROM budget_decisions)
 AND (SELECT count(*)=1 FROM daily_limits) AND (SELECT count(*)=1 FROM order_intents)
 AND (SELECT count(*)=1 FROM order_receipts) AND (SELECT count(*)=1 FROM obligations)
 AND NOT EXISTS(SELECT FROM settlement_actions) AND (SELECT count(*)=5 FROM journals)
 AND (SELECT count(*)=12 FROM entries) AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)`)
}

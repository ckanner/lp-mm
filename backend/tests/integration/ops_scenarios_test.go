//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	policy "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// OB01/OB08. A successful preview cannot reserve the number, create a
// receipt, or post to an account. Confirmation uses the same intent.
func TestOpsAcceptanceMovementPreview(t *testing.T) {
	d := payments(t)
	c, proof := d.inbound(t, "RECEIPT", "ob-preview", "8")
	apply(t.Context(), d.a, paymentTrust(proof)).check(t, nil, false)
	user := consoleSubject(t, d.database, id.Profile{
		Organization: "issuer", Principal: "cashier", Role: id.Operator,
		Accounts: []id.Account{{ID: "client", Name: "customer"}},
		Grants:   []string{"OPS_CONTEXT", "CASH_READ", "CASH_REGISTER", "REGISTRY_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"},
	}, true)
	client := obStart(t, user, postgres.NewProtected(d.a, d.key), obVectors(t))
	lookup := "/ops/v1/operations/" + c.OperationID
	// An authorized POST does update session activity and the rate limit.
	// Its proof, posting, operation and receipt must still be untouched.
	pending := func() {
		t.Helper()
		expect(t, d.b, `(SELECT count(*)=1 FROM ops_pending_payments)
          AND NOT EXISTS (SELECT FROM journals) AND NOT EXISTS (SELECT FROM ops_movements)
          AND NOT EXISTS (SELECT FROM ops_movement_legs)
          AND NOT EXISTS (SELECT FROM ops_commands WHERE operation_id=$1)
          AND NOT EXISTS (SELECT FROM ops_receipts WHERE receipt->>'operationId'=$1)`, c.OperationID)
	}
	pending()
	body, err := json.Marshal(c)
	requireOK(t, err)
	raw, _ := client.call(t, "POST", "/ops/v1/movements/preview", body, 200)
	var preview mv.Preview
	requireOK(t, json.Unmarshal(raw, &preview))
	if !preview.CanSubmit || preview.OperationID != c.OperationID || preview.Snapshot == "" || len(preview.Entries) != 2 {
		t.Fatal("missing registration preview")
	}
	var fields map[string]json.RawMessage
	requireOK(t, json.Unmarshal(raw, &fields))
	for _, name := range []string{"receipt", "status", "revision", "audit", "current", "journal"} {
		if _, present := fields[name]; present {
			t.Fatal("preview included a receipt field", name)
		}
	}
	client.call(t, "GET", lookup, nil, 404)
	pending()
	c.Snapshot = preview.Snapshot
	body, err = json.Marshal(c)
	requireOK(t, err)
	post, _ := client.call(t, "POST", "/ops/v1/movements", body, 200)
	get, _ := client.call(t, "GET", lookup, nil, 200)
	var original string
	for _, data := range [][]byte{post, get} {
		var result struct {
			OperationID, Status string
			Current             mv.Current
		}
		requireOK(t, json.Unmarshal(data, &result))
		if result.OperationID != c.OperationID || result.Status != "APPLIED" || result.Current.Status != "POSTED" ||
			result.Current.JournalID == "" || original != "" && original != result.Current.JournalID {
			t.Fatal("registration receipt missing or different")
		}
		original = result.Current.JournalID
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_movements WHERE operation_id=$1) AND (SELECT count(*)=1 FROM journals)`, c.OperationID)
}

// OB02. The approved bilateral release and the proposed single-receipt
// release are measured independently. A local fixture cannot choose B4.
func TestOpsAcceptanceTwoSides(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	scope, policy := configureOrders(t, d)
	source := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, source, scope.Live[source], 2, "69990", [2]string{"70000", "1"})
	policy.Tiers = []orders.Tier{{Through: "1", ExtraBPS: "0"}}
	apply(t.Context(), d.a, tradingRule(scope, source.Pair, policy, 1)).check(t, nil, false)
	q := orderQuote(t, d, scope, orders.Request{Pair: source.Pair, Side: "BUY"}, nil)
	buy := orders.Intent{ClientOrderID: "ob02-buy", QuoteID: q.QuoteID, Quantity: "1", SeenPrice: "70070"}
	apply(t.Context(), d.a, executeOrder(scope, buy, &orders.Receipt{})).check(t, nil, false)
	opsCashAccounts(t, d)
	query := bk.BalanceQuery{Tab: "settlement", Party: "client"}
	verify := func(net, open, shadow string) {
		t.Helper()
		p := bookBalances(t, d, s, query, "")
		if len(p.Items) != 2 || p.Items[0].Currency != "BTC" || p.Items[1].Currency != "USDT" || p.Items[0].Amount != "-1" ||
			*p.Items[0].OpenOut != "1" || p.Items[1].Amount != net || *p.Items[1].OpenIn != open || *p.Items[1].Used != "70070" ||
			opsLine(t, d, s).Capacity.Used != "70070" || shadow != "" && (p.Items[1].ShadowRelease == nil || *p.Items[1].ShadowRelease != shadow) {
			t.Fatal("OB02 net, open legs, reserve or shadow diverged", p.Items)
		}
	}
	verify("70070", "70070", "")
	for _, row := range [][5]string{{"first", "30000", "40070", "70070", "30000"}, {"second", "40070", "0", "40070", "70070"}} {
		j := opsRegister(t, d, s, opsVerified(row[0], "USDT", row[1], "RECEIPT"))
		verify(row[2], row[3], "")
		allocation := opsClaim(opsDue(t, d, s), j, row[0]+"-allocation", row[1])
		sameReceipt(t, opsDo(t, d, s, allocation, ""), opsDo(t, d, s, allocation, ""))
		verify(row[2], row[2], row[4])
	}
	j := opsRegister(t, d, s, opsVerified("delivery", "BTC", "1", "DELIVERY"))
	opsDo(t, d, s, opsClaim(opsDue(t, d, s), j, "close-ob02", "1"), "")
	if len(bookBalances(t, d, s, query, "").Items) != 0 || opsLine(t, d, s).Capacity.Used != "0" || opsLine(t, d, s).Capacity.Daily != "70070" {
		t.Fatal("OB02 did not close exactly once or erased daily turnover")
	}
	t.Log("OB02 LOCAL_ONLY ordered=1x70070 receipts=30000+40070 bilateral=70070,70070,0 shadow=30000,70070 daily=70070 B4=UNSIGNED")
}

// OB06. Test both canonical journal keys and a forged cash alias. This is
// a command-level attempt with cash-reversal grants, not a UI button check.
func TestOpsAcceptanceNoTradeReversals(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	extendSchema(t, d, "00011_identity")
	reconcileFixture(t, d)
	list := bookList(t, d, s, bk.JournalQuery{ReferenceType: "HEDGE", Reference: "H-1"}, "")
	if len(list.Items) != 2 || list.Items[0].Kind != "VENUE_FILL" || list.Items[1].Kind != "CLIENT_TRADE" {
		t.Fatal("missing linked orders")
	}
	before := obSnapshot(t, d)
	for _, j := range list.Items {
		if j.Reversible || j.BlockedReason == "" {
			t.Fatal(j.Kind)
		}
		for _, ref := range []string{j.ID, strings.Replace(j.ID, "J-", "J-CASH-", 1)} {
			c := ops.Reversal{OperationID: "reverse-" + ref, JournalID: ref, ExpectedVersion: "1", Reason: "reviewed", Proof: "correction"}
			want := "NOT_FOUND"
			if ref == j.ID {
				want = "INVALID_CONFIG"
			}
			opsDo(t, d, s, c, want)
			if obSnapshot(t, d) != before {
				t.Fatal("trade reversal changed a fact", ref)
			}
		}
	}
}

// OB09. The check fixture models incomplete migrated data. The separate
// test below exercises the authoritative policy view as well.
func TestOpsAcceptanceThreeChecks(t *testing.T) {
	d := checkBench(t)
	q := ops.Query{Resource: "checkup"}
	before, e := d.inspect(t, q)
	requireOK(t, e)
	execute(t, d.b, `UPDATE ops_check_settings SET revision='2',payload=jsonb_set(payload#-'{limits,0,longLimit}','{routes,0,available}','false')
 WHERE entity_id='issuer';
 INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,actor,definition)
 SELECT entity_id,institution_id,subject_id,pair,2,actor,definition-'GlobalBPS'-'PairBPS'-'CustomerBPS' FROM trading_policies`)
	broken, e := d.inspect(t, q)
	requireOK(t, e)
	var red []string
	for _, issue := range broken.Items {
		if issue.Severity == "RED" {
			if issue.Section == "" || issue.ID == "" || issue.Revision != broken.Revision {
				t.Fatal("missing diagnostic reference")
			}
			red = append(red, issue.Code)
		}
	}
	slices.Sort(red)
	if !before.Complete || broken.Red != 3 || broken.Complete || strings.Join(red, ",") != "MISSING_SPREAD,NO_ROUTE,POSITION_LIMIT" {
		t.Fatal("wrong diagnostic set", red)
	}
	execute(t, d.b, `UPDATE ops_check_settings SET revision='3',payload=jsonb_set(jsonb_set(payload,'{limits,0,longLimit}','"2"'),'{routes,0,available}','true')
 WHERE entity_id='issuer';
 INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,actor,definition)
 SELECT entity_id,institution_id,subject_id,pair,3,actor,definition FROM trading_policies WHERE revision=1`)
	repaired, e := d.inspect(t, q)
	requireOK(t, e)
	if !repaired.Complete || repaired.Red != 0 || repaired.Revision == broken.Revision || repaired.Revision == before.Revision {
		t.Fatal("diagnostics did not follow source revision")
	}
}

// OB09, OB12. The writer receives two separately approved candidate
// limits. The smaller one is still incompatible with the current band.
func TestOpsAcceptanceBoardRecheck(t *testing.T) {
	d := boardSetup(t)
	key := ops.ResourceID("issuer", "LONG_CAP", "", "", btcRisk.Instrument)
	d.op.Grants = append(d.op.Grants, key)
	d.approval.Choices[key] = []string{"2", "0.05"}
	requireOK(t, d.importPolicy(t, d.approval))
	q := ops.Query{Resource: "checkup"}
	d.edit(t, "LONG_BAND", "0.1", true)
	old := d.rule(t, "LONG_CAP")
	before := obSnapshot(t, d.database)
	d.edit(t, "LONG_CAP", "0.05", false)
	fresh := d.rule(t, "LONG_CAP")
	if fresh.Value != old.Value || fresh.Version != old.Version || before != obSnapshot(t, d.database) {
		t.Fatal("invalid cap persisted")
	}
	d.edit(t, "SOURCE_ENABLED", "false", true)
	fire, e := d.inspect(t, q)
	requireOK(t, e)
	if len(fire.Items) == 0 || fire.Red != 1 || fire.Items[0].Code != "NO_ROUTE" || fire.Items[0].Section == "" {
		t.Fatal("missing route outage", fire.Items)
	}
	d.edit(t, "SOURCE_ENABLED", "true", true)
	clear, e := d.inspect(t, q)
	requireOK(t, e)
	if !clear.Complete || clear.Red != 0 || clear.SettingsRevision == fire.SettingsRevision {
		t.Fatal("stale policy", clear)
	}
}

// OB10. Corrected source evidence explains one observed venue variance.
// The first observation, variance and financial journals are immutable.
func TestOpsAcceptanceVenueCorrection(t *testing.T) {
	d, _ := boardSchema(t)
	s := boardOperator()
	x := reconcileFixture(t, d)
	ctx := t.Context()
	seal := func() string {
		var digest string
		requireOK(t, d.b.QueryRow(ctx, `SELECT encode(sha256(convert_to(string_agg(v,'|' ORDER BY v),'UTF8')),'hex') FROM (
     SELECT 'account'||to_jsonb(a)::text AS v FROM ledger_accounts a UNION ALL SELECT 'journal'||to_jsonb(j)::text FROM journals j
     UNION ALL SELECT 'entry'||to_jsonb(e)::text FROM entries e UNION ALL SELECT 'order'||to_jsonb(o)::text FROM venue_orders o) t`).Scan(&digest))
		return digest
	}
	first := seal()
	x.Reference = "ob10"
	if x.Sheets[0].Rows[11].Value != "2.08" {
		t.Fatal("unexpected venue stock fixture")
	}
	x.Sheets[0].Rows[11].Value = "2.09"
	r := compare(t, d, x, nil)
	p := boardGet(t, d, s, r, "")
	row, ok := p.Issue("D-" + strconv.FormatInt(r.ID, 10) + "-1")
	if !ok || row.Severity != board.Red || row.Venue != "alpha" || row.Account != "demo" || row.Asset != "BTC" || row.Difference == nil || *row.Difference != "0.01" || p.Checks[2].Unexplained != "1" || p.Checks[8].Missing != "1" {
		t.Fatal("missing stock variance", row, p.Checks[2], p.Checks[8])
	}
	if row.Reference == "" || row.Field == "" {
		t.Fatal("missing source lookup")
	}
	correction := board.Correction{Entity: s.Entity, Verifier: "reviewer", Proof: "independent-statement", Batch: p.Batch, FindingID: row.ID, ExpectedVersion: row.Version,
		Venue: row.Venue, Account: row.Account, Asset: row.Asset, Reference: row.Reference, Field: row.Field, Observed: row.Observed, Corrected: row.Expected}
	v := board.Verification{OperationID: "confirmed", Proof: correction.Proof, Batch: p.Batch, FindingID: row.ID, ExpectedVersion: row.Version, Reason: "corrected statement"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, correction)
	}).check(t, nil, false)
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	current := boardGet(t, d, s, r, "")
	if _, eligible := current.Issue(row.ID); eligible {
		t.Fatal("verified variance remained eligible for another verification")
	}
	idx := slices.IndexFunc(current.Items, func(l board.Line) bool { return l.ID == row.ID })
	if idx < 0 {
		t.Fatal("historical variance missing")
	}
	checked := current.Items[idx]
	if checked.Severity != board.Red || checked.Verification == nil || checked.Verification.Proof != v.Proof || checked.Observed != "2.09" ||
		checked.Difference == nil || *checked.Difference != "0.01" || current.Checks[2].Unexplained != "0" || current.Checks[2].Differences != "1" ||
		current.Checks[8].Missing != "1" || seal() != first {
		t.Fatal("correction altered stock, ledger or history", checked)
	}
	t.Run("MissingDataYellow", func(t *testing.T) {
		missing := x
		missing.Reference = "ob10-missing"
		missing.Sheets[0].Rows = slices.Delete(missing.Sheets[0].Rows, 11, 12)
		result := compare(t, d, missing, nil)
		page := boardGet(t, d, s, result, "")
		found := 0
		for _, line := range page.Items {
			if line.Venue == "alpha" && line.Account == "demo" && line.Asset == "BTC" && line.Reason == "MISSING_EXTERNAL" {
				found++
				if line.State != board.Unknown || line.Severity != board.Yellow || line.Difference != nil || line.Verification != nil || line.Observed != "" {
					t.Fatal("missing source was treated as a monetary difference")
				}
			}
		}
		if found != 1 || page.Checks[2].Missing != "1" || page.Checks[2].Unexplained != "0" || seal() != first {
			t.Fatal("absent venue row lost or counted as an unexplained variance", found, page.Checks[2])
		}
	})
}

// OB08. An operator with all reporting grants but incomplete scope must
// not obtain a firm-wide statement, even when the filter names one asset.
func TestOpsAcceptancePartialFinance(t *testing.T) {
	d, _, _, _ := bookSchema(t)
	extendSchema(t, d, "00011_identity")
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("5000"))).check(t, nil, false)
	opsCashAccounts(t, d)
	query := ops.Query{Resource: "balances", Tab: "balances", Currency: "BTC", Limit: 1}
	page := financeLogin(t, d, id.Operator).get(t, query).(bk.BalancePage)
	export := ops.BalanceExport{OperationID: "scoped-export", Tab: query.Tab, Currency: query.Currency, Snapshot: page.Snapshot}
	for _, scope := range []string{"OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"} {
		p := consoleAdmin()
		p.Principal = "partial-" + scope
		p.Grants = append(slices.DeleteFunc(p.Grants, func(g string) bool { return g == scope }), "OPS_CONTEXT", "BALANCE_READ", "BALANCE_EXPORT", "JOURNAL_READ", "LEDGER_cash")
		operator := consoleSubject(t, d, p, true)
		ticket := operator.login(t)
		for _, req := range []ops.Request{{Query: query}, {Query: ops.Query{Resource: "journals"}}, {Query: ops.Query{Resource: "recon-board", ID: "B-1"}}, {Command: export}} {
			r := operator.request
			r.RequestID = rand.Text()
			v, e := postgres.New(d.b).RunOperations(t.Context(), r, operator.Rules, ticket, req)
			if v != nil {
				t.Fatal("partial finance result")
			}
			opsWant(t, e, "FORBIDDEN")
		}
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM ops_book_exports)
    AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM ops_receipts)`)
}

// OB11. The platform trader can stop sending. Neither that session nor a
// non-lead operator may resume, even after the verifier sealed valid facts.
func obTraderStopOnly(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	store := postgres.NewProtected(d.a, d.key)
	actor := consoleSubject(t, d.database, id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader,
		Accounts: []id.Account{{ID: "client", Name: "客户"}}, Grants: []string{"RISK_READ"}}, true)
	ticket := actor.login(t)
	staff := func(name string, lead bool) financeConsole {
		p := consoleAdmin()
		p.Principal, p.TradingLead = name, lead
		for _, g := range d.op.Grants {
			if !slices.Contains(p.Grants, g) {
				p.Grants = append(p.Grants, g)
			}
		}
		user := consoleSubject(t, d.database, p, true)
		grant := user.login(t)
		return func(req ops.Request) (any, error) {
			r := user.request
			r.RequestID = rand.Text()
			return store.RunOperations(t.Context(), r, user.Rules, grant, req)
		}
	}
	operator, lead := staff("ops-agent", false), staff("ops-lead", true)
	platform := postgres.Desk{Trading: store, Control: postgres.New(d.b)}
	halt := desk.Input{Task: desk.Halt, Reference: "ob11-stop"}
	req := actor.request
	req.RequestID = rand.Text()
	out, e := platform.Run(t.Context(), req, actor.Rules, ticket, halt)
	requireOK(t, e)
	stopped := out.Progress.Control
	if !stopped.Halted || stopped.ID != halt.Reference || stopped.Revision != 2 {
		t.Fatal("trader halt not applied")
	}
	requireOK(t, store.AckHalt(t.Context(), stopped, "spot-1", "session-1"))
	resume := policy.Resume{OperationID: "ob11-start", ExpectedVersion: "2", Proof: "ob11-checked", Reason: "已独立复核停发期间的持仓和回报"}
	requireOK(t, d.importResume(t, d.resumeProof(t, resume.Proof)))
	req.RequestID = rand.Text()
	if result, e := store.RunOperations(t.Context(), req, actor.Rules, ticket, ops.Request{Command: resume}); e == nil || result != nil {
		t.Fatal("platform trader could resume sending")
	}
	operator.reject(t, resume)
	expect(t, d.a, `(SELECT count(*)=1 FROM execution_controls WHERE command_id=$1 AND actor='dealer' AND halted AND reason='TRADER_STOP')
 AND NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$2)
 AND NOT EXISTS(SELECT FROM execution_controls WHERE revision>2)`, halt.Reference, resume.OperationID)
	receipt := lead.write(t, resume).(ops.Receipt)
	if receipt.Audit == nil || receipt.Audit.Actor != "ops-lead" || receipt.Audit.Reason != resume.Reason || receipt.Audit.NewValue != "RUNNING" || receipt.Audit.Version != "3" {
		t.Fatal("authorized resume lost actor, reason or result")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM execution_controls WHERE revision=3 AND NOT halted AND actor='ops-lead')
 AND (SELECT count(*)=1 FROM ops_receipts WHERE receipt->>'operationId'=$1 AND receipt#>>'{audit,reason}'=$2)`, resume.OperationID, resume.Reason)
}

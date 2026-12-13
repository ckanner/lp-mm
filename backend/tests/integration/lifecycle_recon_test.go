//go:build integration

package integration

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Declaration days belong to the local business zone. A slow run can span
// midnight. The absence of a bank still requires explicit signed evidence.
func lifecycleScope(t *testing.T, d *database, zone *time.Location) {
	t.Helper()
	today := orderClock(t, d).In(zone)
	for i, proof := range []string{"life-banks", "life-next"} {
		x := board.SignedScope{Entity: "issuer", Verifier: "control", Proof: proof, Zone: zone.String(), Day: today.AddDate(0, 0, i).Format(time.DateOnly), NoBanks: true}
		apply(t.Context(), d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.TrustReconScope(ctx, x)
		}).check(t, nil, false)
	}
}

type lifecycleCut struct {
	recon.Cut
	digest string
}

// Cut.Snapshot describes MVCC visibility. Bind the actual material, too.
func lifecycleDigest(t *testing.T, d *database, c recon.Cut) string {
	t.Helper()
	var stamp string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT encode(sha256(convert_to(to_jsonb(r)::text,'UTF8')),'hex')
 FROM recon_cuts r WHERE r.entity_id=$1 AND r.id=$2 AND r.snapshot=$3`, c.Entity, c.ID, c.Snapshot).Scan(&stamp))
	return stamp
}

// The venue completes the remaining 0.12 BTC only after both customer
// allocations. A terminal summary alone must not free or spend that reserve.
func lifecycleComplete(t *testing.T, d *database, req postgres.HedgeRequest, sim *simvenue.Simulator, prior hedge.Report, held func()) hedge.Report {
	t.Helper()
	ctx, key := t.Context(), prior.Evidence.Order.Key
	requireOK(t, sim.Complete(key))
	status, err := sim.Lookup(ctx, key)
	requireOK(t, err)
	if status.State != venue.Filled || status.Filled.String() != "0.2" || status.OrderID != prior.Evidence.OrderID {
		t.Fatal("venue did not finish the original order")
	}
	summary := hedge.Report{Intent: prior.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "status-only", Evidence: status}
	if a := reported(t, d.a, summary, hedge.Verify); a.Terminal != venue.Filled || a.Reason != "MISSING_DETAILS" {
		t.Fatal("incomplete terminal report lost its outstanding detail")
	}
	held()
	lifecycleProbe(t, d, key.ClientID, true)

	final := prior
	final.Reference = "lookup-final"
	final.Evidence, final.Fills, err = rWithClock(req).Recover(ctx, sim, prior.Evidence.Order)
	requireOK(t, err)
	if final.Evidence != status || len(final.Fills) != 2 || lifecycleFee(t, final.Fills[0]) != prior.Fills[0] {
		t.Fatal("original fill was changed during recovery")
	}
	tail := &final.Fills[1]
	if tail.TradeID == prior.Fills[0].TradeID || !tail.At.After(prior.Fills[0].At) || tail.Quantity.String() != "0.12" ||
		tail.Price.String() != "100" || tail.Fee.Sign() != 0 || tail.FeeAsset != "USDT" {
		t.Fatal("unexpected second match on the original order")
	}
	// The simulator accounts for principal. The two independent commission
	// notices are 8 * 0.001 and 12 * 0.001 USDT respectively.
	final.Fills[0], tail.Fee = prior.Fills[0], units(t, "0.012")
	if a := reported(t, d.b, final, hedge.Applied); len(a.Fresh) != 1 || a.Fresh[0] != *tail {
		t.Fatal("recovery did not apply exactly the new match")
	}
	reported(t, d.a, final, hedge.Duplicate)
	lifecycleProbe(t, d, key.ClientID, false)
	assertPending(t, d.b, btcRisk, "0", "0")
	wallet, err := sim.Balances(ctx)
	requireOK(t, err)
	if len(wallet) != 2 || wallet[0].Asset != "BTC" || wallet[0].Available.String() != "2.2" || wallet[0].Frozen.Sign() != 0 ||
		wallet[1].Asset != "USDT" || wallet[1].Available.String() != "199980" || wallet[1].Frozen.Sign() != 0 {
		t.Fatal("venue principal did not settle the second match")
	}
	// The customer deposit cannot increase spendable hedge inventory
	// without a new independent inventory observation.
	lifecycleStock(t, d, "2", "199979.98")
	req.Intent.Trigger = "after-fill"
	var next postgres.HedgeResult
	requireOK(t, apply(ctx, d.b, reserveHedge(req, &next)).err)
	if next.ID != 0 || next.Decision.Sendable.Sign() != 0 || next.Reason != "FLAT" ||
		sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 4, FillQueries: 2}) {
		t.Fatal("late completion allowed more hedging", next.Reason, sim.Stats())
	}
	rebuilt, err := postgres.New(d.b).RebuildRisk(ctx, btcRisk)
	requireOK(t, err)
	if !rebuilt.Matches || rebuilt.Rebuilt.Revision != 3 || rebuilt.Rebuilt.Net.Sign() != 0 {
		t.Fatal("the original customer execution and two matches must net to zero")
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM hedge_plans) AND (SELECT state='FILLED' AND filled=0.2 AND in_flight=0 FROM venue_orders)
 AND (SELECT held=0 AND spent=20.02 FROM hedge_holds)
 AND (SELECT count(*)=2 AND sum(fee)=0.02 FROM hedge_fill_costs)
 AND (SELECT balance=0.02 FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')
 AND (SELECT count(*)=10 FROM journals) AND (SELECT count(*)=30 FROM entries)
 AND (SELECT count(*)=4 AND bool_and(balance=0) FROM ledger_accounts WHERE category='CLIENT')
 AND (SELECT count(*)=1 AND bool_and(consumed=20.05) FROM daily_limits)`)
	return final
}

// No ledger balance or saved cut metric is used to produce the statement.
func lifecycleSheet(cut recon.Cut, report hedge.Report, btc, usdt, frozen string) recon.Sheet {
	e := report.Evidence
	k := e.Order.Key
	s := sheet(cut, k.Venue, k.Account, "spot-"+strconv.FormatInt(cut.ID, 10),
		datum("ORDER", k.Pair, k.ClientID, "STATE", string(e.State)), datum("ORDER", k.Pair, k.ClientID, "SIDE", "BUY"),
		datum("ORDER", k.Pair, k.ClientID, "QUANTITY", "0.2"), datum("ORDER", k.Pair, k.ClientID, "FILLED", e.Filled.String()),
		datum("ORDER", k.Pair, k.ClientID, "REMOTE_ID", e.OrderID))
	for _, f := range report.Fills {
		s.Rows = append(s.Rows, datum("FILL", k.Pair, f.TradeID, "ORDER_ID", k.ClientID),
			datum("FILL", k.Pair, f.TradeID, "QUANTITY", f.Quantity.String()), datum("FILL", k.Pair, f.TradeID, "PRICE", f.Price.String()),
			datum("FILL", k.Pair, f.TradeID, "FEE", f.Fee.String()), datum("FILL", k.Pair, f.TradeID, "FEE_ASSET", f.FeeAsset),
			datum("FILL", k.Pair, f.TradeID, "EXECUTED_US", strconv.FormatInt(f.At.UnixMicro(), 10)))
	}
	for _, b := range [][3]string{{"BTC", btc, "0"}, {"ETH", "2", "0"}, {"USDT", usdt, frozen}} {
		s.Rows = append(s.Rows, datum("BALANCE", b[0], b[0], "AVAILABLE", b[1]), datum("BALANCE", b[0], b[0], "FROZEN", b[2]))
	}
	return s
}

func lifecycleReconcile(t *testing.T, d *database, run financeConsole, order orders.Receipt, closed ops.Obligation, cuts []lifecycleCut, partial, final hedge.Report) {
	t.Helper()
	if len(cuts) != 4 {
		t.Fatal("missing checkpoints")
	}
	before, collected, delivered, filled := cuts[0].Cut, cuts[1].Cut, cuts[2].Cut, cuts[3].Cut
	if before.LastAllocation != 0 || collected.LastAllocation <= 0 || delivered.LastAllocation <= collected.LastAllocation ||
		filled.LastAllocation != delivered.LastAllocation {
		t.Fatal("receipt, delivery or hedge changed the wrong allocation boundary")
	}
	if before.LastFill <= 0 || before.LastEvent <= 0 || before.LastFill != collected.LastFill || before.LastEvent != collected.LastEvent ||
		delivered.LastFill != before.LastFill || delivered.LastEvent != before.LastEvent ||
		filled.LastFill <= delivered.LastFill || filled.LastEvent <= delivered.LastEvent {
		t.Fatal("only the late match should advance venue and market-risk boundaries")
	}
	if at := final.Fills[1].At; !at.After(delivered.At) || at.After(filled.At) {
		t.Fatal("second execution must fall between delivery and final cut")
	}
	var hold, day string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT 'B'||b.id||'/H'||b.hold_id||'/S'||o.id,b.business_day::text
 FROM obligations o JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 WHERE 'S-'||o.id=$1 AND 'U-'||b.hold_id=$2 AND 'O'||o.trade_id=$3 AND b.entity_id='issuer'`, closed.ID, closed.UsageID, order.OrderID).Scan(&hold, &day))
	external := strings.Replace(externalID(t, d), "H-", "H", 1)
	money := lifecycleMoney(t, d)
	var issue board.Page
	var original recon.Request
	var disputed recon.Report
	// Compare only after the second match: joining a live balance, a live
	// allocation or the latest order at any earlier cut must be observable.
	for i, x := range []struct {
		report                                                     hedge.Report
		btc, usdt, frozen, unpaid, undelivered, used, net, trading string
	}{
		{partial, "2.08", "199979.98", "12.012", "20.05", "0.2", "20.05", "-0.12", "0.12"},
		{partial, "2.08", "200000.03", "12.012", "0", "0.2", "20.05", "-0.12", "0.12"},
		// The third sheet omits the 0.012 USDT remaining fee reserve
		// from frozen funds. Its available amount is still correct.
		{partial, "1.88", "200000.03", "12", "0", "0", "0", "-0.12", "0.12"},
		{final, "2", "200000.03", "0", "0", "0", "0", "0", "0"},
	} {
		c := cuts[i].Cut
		if "O"+strconv.FormatInt(c.LastTrade, 10) != order.OrderID || i > 0 && (!c.At.After(cuts[i-1].At) || c.LastJournal <= cuts[i-1].LastJournal) {
			t.Fatalf("wrong customer, timestamp or journal boundary at cut %d", i)
		}
		r := recon.Request{Entity: c.Entity, Reference: "run-" + strconv.FormatInt(c.ID, 10), Actor: "collector", Owner: "finance", CutID: c.ID,
			Sheets: []recon.Sheet{lifecycleSheet(c, x.report, x.btc, x.usdt, x.frozen)}}
		if c == delivered {
			r.Sheets[0].CutUS++
			compare(t, d, r, recon.ErrCut)
			r.Sheets[0].CutUS--
		}
		got := compare(t, d, r, nil)
		batch := "B-" + strconv.FormatInt(got.ID, 10)
		p := run.get(t, ops.Query{Resource: "recon-board", ID: batch, Limit: 100}).(board.Page)
		if got.Cut != c || p.Batch != batch || p.Owner != "finance" || p.AsOf != c.At.Format(board.UTC) ||
			p.NextCursor != "" || p.BankScope != "NO_ENABLED_BANKS" || len(p.Checks) != 13 || len(p.Layers) != 5 {
			t.Fatalf("incomplete or mismatched batch for cut %d", i)
		}
		// Each allocation adds its evidence to the remaining-amount check.
		receipts, deliveries := "1", "1"
		if x.unpaid == "0" {
			receipts = "2"
		}
		if x.undelivered == "0" {
			deliveries = "2"
		}
		if p.Checks[1].Count != strconv.Itoa(6+6*len(x.report.Fills)) || p.Checks[2].Count != "6" ||
			p.Checks[9].Count != receipts || p.Checks[10].Count != deliveries {
			t.Fatalf("missing order, fill, balance or allocation evidence at cut %d", i)
		}
		obligation := strings.Replace(closed.ID, "S-", "S", 1)
		pair := "BTC/USDT"
		versions := 1 + len(x.report.Fills)
		if p.Checks[4].Count != "1" || p.Checks[5].Count != strconv.Itoa(2+versions) || p.Checks[6].Count != "2" || p.Checks[12].Count != "3" {
			t.Fatalf("missing trading, rolling, price or capacity evidence at cut %d", i)
		}
		for _, want := range []struct{ code, field, asset, ref, value string }{
			{recon.Receive, "UNPAID", "USDT", obligation, x.unpaid},
			{recon.Deliver, "UNDELIVERED", "BTC", obligation, x.undelivered},
			{recon.Capacity, "USED", "USD", "client", x.used},
			{recon.Capacity, "HOLD", "USD", hold, "20.05"},
			{recon.Capacity, "DAILY", "USD", day, "20.05"},
			{recon.Movement, "NET", pair, pair, x.net},
			{recon.Trading, "TRADING", pair, pair, x.trading},
			{recon.Trial, "ENTRIES", "BTC", "desk", x.trading},
			{recon.Rolling, "POSITION", pair, pair, x.net},
			{recon.Rolling, "REVISION", pair, pair, strconv.Itoa(versions)},
			{recon.Price, "LEG", pair, order.OrderID, "EXACT"},
			{recon.Price, "PRICE", pair, order.OrderID, "EXACT"},
			{recon.Order, "STATE", pair, external, string(x.report.Evidence.State)},
		} {
			n := 0
			for _, l := range p.Items {
				if l.Code == want.code && l.Field == want.field && l.Asset == want.asset && l.Reference == want.ref {
					n++
					if l.Expected != want.value || l.Observed != want.value {
						t.Fatalf("wrong %s %s at cut %d: want %s, got %s/%s", want.code, want.field, i, want.value, l.Expected, l.Observed)
					}
				}
			}
			if n != 1 {
				t.Fatalf("cut %d contains %d rows for %s %s %s %s", i, n, want.code, want.field, want.asset, want.ref)
			}
		}
		expect(t, d.b, `(SELECT m->>'clientRisk'='-0.2' AND m->>'otherPrincipal'='0.2'
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') m
 WHERE c.entity_id='issuer' AND c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset'='BTC/USDT')`, c.ID)
		if c == delivered {
			if len(got.Findings) != 1 || p.State != board.Difference || p.Checks[2].Code != recon.Stock || p.Checks[2].Unexplained != "1" ||
				p.Layers[2].Layer != board.External || p.Layers[2].Unexplained != "1" {
				t.Fatal("missing or unexpected discrepancy", got.Findings)
			}
			issue, original, disputed = p, r, got
		} else if len(got.Findings) != 0 || p.State != board.Match {
			t.Fatal("expected statement to match", i, got.Findings)
		}
	}
	lifecycleExplain(t, d, run, issue)
	for _, cut := range cuts {
		if cut.digest != lifecycleDigest(t, d, cut.Cut) {
			t.Fatal("verified batch changed historical cut", cut.ID)
		}
	}
	// The latest batch matches. Explicit navigation to the older batch
	// must still resolve the same trade and retain the original difference.
	trace := run.get(t, ops.Query{Resource: "traces", ID: issue.Batch}).(ops.Trace)
	if trace.OrderID != order.OrderID || trace.QuoteID != order.QuoteID || trace.ObligationID != closed.ID ||
		trace.Batch == nil || trace.Batch.ID != issue.Batch || len(trace.Batch.Findings) != 1 ||
		trace.Batch.Findings[0].Difference == nil || *trace.Batch.Findings[0].Difference != "-0.012" {
		t.Fatal("historical reconciliation no longer resolves to the original customer order")
	}
	if !reflect.DeepEqual(compare(t, d, original, nil), disputed) || money != lifecycleMoney(t, d) {
		t.Fatal("reconciliation changed the original comparison or booked funds")
	}
	expect(t, d.b, `(SELECT count(*)=4 FROM recon_cuts) AND (SELECT count(*)=4 FROM recon_runs)
 AND (SELECT count(*)=1 FROM ops_recon_explanations) AND (SELECT count(*)=1 FROM ops_commands WHERE action='RECON_VERIFY')`)
}

func lifecycleExplain(t *testing.T, d *database, run financeConsole, p board.Page) {
	t.Helper()
	read := func() board.Page {
		return run.get(t, ops.Query{Resource: "recon-board", ID: p.Batch, Limit: 100}).(board.Page)
	}
	i := slices.IndexFunc(p.Items, func(l board.Line) bool { return l.Severity == board.Red })
	if i < 0 {
		t.Fatal("unexplained frozen balance missing")
	}
	l := p.Items[i]
	if l.Code != recon.Stock || l.Asset != "USDT" || !l.IsFrozenBalance() || l.Expected != "12.012" ||
		l.Observed != "12" || l.Difference == nil || *l.Difference != "-0.012" || l.Verification != nil {
		t.Fatal("wrong historical reserve discrepancy", l)
	}
	proof := board.Correction{Entity: "issuer", Verifier: "independent", Proof: "frozen-fee-correction", Batch: p.Batch,
		FindingID: l.ID, ExpectedVersion: l.Version, Venue: "alpha", Account: "demo", Asset: "USDT", Reference: "inventory",
		Field: "FROZEN", Observed: "12", Corrected: "0"}
	v := board.Verification{OperationID: "explain-reserve", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Proof: proof.Proof, Reason: "fee reserve omitted"}
	obCashDenied(t, run, v, "EVIDENCE_MISMATCH")
	trust := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, proof)
	}
	// Zero is correct at the latest cut but cannot explain this earlier one.
	apply(t.Context(), d.b, trust).check(t, postgres.ErrInvalid, false)
	proof.Corrected = "12.012"
	apply(t.Context(), d.b, trust).check(t, nil, false)
	if !reflect.DeepEqual(read(), p) {
		t.Fatal("correction approved its own explanation")
	}
	receipt := run.write(t, v).(ops.Receipt)
	if receipt.Audit == nil || receipt.Audit.Kind != board.Verify || receipt.Audit.ResourceID != l.ID || receipt.Audit.NewValue != "VERIFIED" {
		t.Fatal("explanation missing audit of the original finding")
	}
	samePayment(t, receipt, run.write(t, v).(ops.Receipt))
	samePayment(t, receipt, run.get(t, ops.Query{Resource: "operations", ID: v.OperationID}).(ops.Receipt))
	after := read()
	if len(after.Items) != len(p.Items) || after.Items[i].Verification == nil {
		t.Fatal("missing historical explanation")
	}
	resolved := after.Items[i].Verification
	if resolved.Actor != "finance" || resolved.Proof != proof.Proof || resolved.Reason != v.Reason || resolved.JournalID != "" || resolved.At == "" {
		t.Fatal("wrong explanation identity or journal")
	}
	// The amount, severity, scope, original count and every other row stay intact.
	p.Items[i].Verification = resolved
	p.Checks[2].Unexplained, p.Layers[2].Unexplained = "0", "0"
	if !reflect.DeepEqual(after, p) {
		t.Fatal("explanation changed the sealed batch")
	}
}

// Compare booked funds and risk facts independently of the console.
// Reconciliation batches, explanatory evidence and audit are separate.
func lifecycleMoney(t *testing.T, d *database) string {
	t.Helper()
	var fields []string
	for _, name := range []string{"ledger_accounts", "journals", "entries", "capacity_usage", "capacity_holds", "daily_limits", "budget_heads",
		"customer_trades", "order_receipts", "budget_decisions", "settlement_status", "settlement_actions", "cash_evidence", "ops_movements",
		"venue_orders", "venue_fills", "hedge_fill_costs", "hedge_plans", "hedge_holds", "hedge_inventory", "hedge_recovery_queue",
		"positions", "position_events", "risk_events", "risk_legs"} {
		fields = append(fields, "(SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)) FROM "+name+" r)")
	}
	var stamp string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT encode(sha256(convert_to(jsonb_build_array("+strings.Join(fields, ",")+")::text,'UTF8')),'hex')").Scan(&stamp))
	return stamp
}

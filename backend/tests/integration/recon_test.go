//go:build integration

package integration

import (
	"context"
	"errors"
	"strconv"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"

	"testing"
)

func reconSchema(t *testing.T) (*database, string) {
	t.Helper()
	d, _ := orderSchema(t)
	up, down := extendSchema(t, d, "00016_recon")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	// CaptureRecon projects both spot and FIX confirmations in one statement.
	extendSchema(t, d, "00025_fix_execution")
	return d, down
}
func TestReconSchema(t *testing.T) {
	d, _ := reconSchema(t)
	expect(t, d.a, `recon_material('issuer','[]')->'Metrics'='[]'::jsonb`)
}

func TestReconAcknowledgedBeforeFill(t *testing.T) {
	for _, remote := range []string{"remote-8", "UNKNOWN"} {
		t.Run(remote, func(t *testing.T) { reconSpotAcknowledged(t, remote) })
	}
}

func reconSpotAcknowledged(t *testing.T, remote string) {
	d, _ := reconSchema(t)
	s, _ := configureOrders(t, d)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	hedgeBook(t, d, btcRisk, s.Live[key], 2, "100.1")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeContract(t, btcRisk, s.Live[key])
	apply(t.Context(), d.a, reserveHedge(req, &postgres.HedgeResult{})).check(t, nil, false)
	fill := hedgeReport(t, d, req)
	fill.Evidence.OrderID, fill.Fills[0].OrderID = remote, remote
	ack := fill
	ack.Evidence.State, ack.Evidence.Filled, ack.Fills = venue.Accepted, riskUnits(t, "0"), nil
	first := capture(t, d, reconCapture("sent"))
	reported(t, d.b, ack, hedge.Acknowledged)
	second := capture(t, d, reconCapture("accepted"))
	reported(t, d.b, ack, hedge.Duplicate)
	third := capture(t, d, reconCapture("duplicate"))
	assertPending(t, d.a, btcRisk, "0.2", "0")
	fill.Sequence = 2
	reported(t, d.b, fill, hedge.Applied)

	// Compare old cuts after the fill. A received order has an identity but
	// no trade, whereas a dispatch without confirmation remains unknown.
	id := ack.Evidence.Order.Key.ClientID
	for _, c := range []recon.Cut{first, second, third} {
		ext := sheet(c, "alpha", "demo", "order-page",
			datum("ORDER", key.Pair, id, "STATE", "ACCEPTED"), datum("ORDER", key.Pair, id, "REMOTE_ID", remote),
			datum("ORDER", key.Pair, id, "SIDE", "BUY"), datum("ORDER", key.Pair, id, "QUANTITY", "0.2"),
			datum("ORDER", key.Pair, id, "FILLED", "0"))
		r := compare(t, d, recon.Request{Entity: c.Entity, Reference: "ack-" + strconv.FormatInt(c.ID, 10), Actor: "operator", Owner: "finance", CutID: c.ID, Sheets: []recon.Sheet{ext}}, nil)
		var differences []recon.Finding
		for _, f := range r.Findings {
			if f.Check == recon.Order {
				differences = append(differences, f)
			}
		}
		if (c.ID == first.ID && len(differences) != 2) || (c.ID != first.ID && len(differences) != 0) {
			t.Fatalf("cut %d: %+v", c.ID, differences)
		}
	}
}

func reconCapture(ref string) recon.Capture {
	return recon.Capture{Entity: "issuer", Reference: ref, Actor: "operator", Owner: "finance", Zone: "Asia/Hong_Kong", Brokers: []recon.Mapping{
		{Ledger: "broker-pos", Venue: "fx", Account: "desk", Field: "POSITION", Revision: 1}, {Ledger: "broker-margin", Venue: "fx", Account: "desk", Field: "MARGIN", Revision: 1}}}
}
func capture(t *testing.T, d *database, x recon.Capture) recon.Cut {
	t.Helper()
	var c recon.Cut
	e := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { var err error; c, err = f.CaptureRecon(t.Context(), x); return err })
	requireOK(t, e)
	if c.ID <= 0 || c.Snapshot == "" || c.At.IsZero() {
		t.Fatal(c)
	}
	return c
}
func compare(t *testing.T, d *database, x recon.Request, want error) recon.Report {
	t.Helper()
	var r recon.Report
	e := postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error { var err error; r, err = f.RunRecon(t.Context(), x); return err })
	if !errors.Is(e, want) || (r.ID > 0) != (want == nil) {
		t.Fatal(e, want, r)
	}
	return r
}
func note(x recon.Note) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.NoteRecon(ctx, x) }
}
func datum(kind, asset, ref, field, value string) recon.Datum {
	return recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: ref, Field: field}, Value: value}
}
func sheet(c recon.Cut, venue, account, cursor string, rows ...recon.Datum) recon.Sheet {
	return recon.Sheet{Source: recon.Source{Venue: venue, Account: account}, Entity: c.Entity, CutUS: c.At.UnixMicro(), Cursor: cursor, Rows: rows}
}
func reconcileFixture(t *testing.T, d *database) recon.Request {
	t.Helper()
	return reconcileRemoteFixture(t, d, "remote-8")
}
func reconcileRemoteFixture(t *testing.T, d *database, remote string) recon.Request {
	t.Helper()
	ctx := t.Context()
	s, p := configureOrders(t, d)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, key, s.Live[key], 2, "99.9", [2]string{"100", "1"})
	p.Tiers = []orders.Tier{{Through: "0.3", ExtraBPS: "0"}}
	p.GlobalBPS = "0"
	apply(ctx, d.a, tradingRule(s, key.Pair, p, 1)).check(t, nil, false)
	q := orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: "BUY"}, nil)
	x := orders.Intent{ClientOrderID: "client-order", QuoteID: q.QuoteID, Quantity: "0.3", SeenPrice: "100"}
	apply(ctx, d.a, executeOrder(s, x, &orders.Receipt{})).check(t, nil, false)
	req := hedgeContract(t, btcRisk, s.Live[key])
	var reserved postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &reserved)).check(t, nil, false)
	proof := hedgeReport(t, d, req)
	proof.Evidence.OrderID, proof.Fills[0].OrderID = remote, remote
	reported(t, d.a, proof, hedge.Applied)
	for _, spec := range [][4]string{{"cash", "BANK", "bank", "main"}, {"deposit", "MARGIN", "client", "deposit"}, {"broker-pos", "BROKER", "fx", "position"}, {"broker-margin", "BROKER", "fx", "margin"}, {"capital", "EQUITY", "issuer", "main"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: spec[0], Category: spec[1], Owner: spec[2], Subaccount: spec[3], Currency: "USD"})).check(t, nil, false)
	}
	proofDeposit := receiptProof(t, "verified", "USD", "50")
	proofDeposit.Kind, proofDeposit.Counter = funding.Deposit, "deposit"
	apply(ctx, d.a, registerCash(proofDeposit)).check(t, nil, false)
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "broker-books", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "broker-pos", Currency: "USD", Side: "D", Amount: "12"}, {Account: "broker-margin", Currency: "USD", Side: "D", Amount: "7"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "19"}}})).check(t, nil, false)
	cut := capture(t, d, reconCapture("hour-1"))
	if cut.LastTrade != 1 || cut.LastFill != 1 || cut.LastEvent != 2 {
		t.Fatal(cut)
	}
	outer, inner := proof.Evidence.Order.Key.ClientID, proof.Fills[0].TradeID
	cex := sheet(cut, "alpha", "demo", "spot-1",
		datum("ORDER", key.Pair, outer, "STATE", "PARTIAL"), datum("ORDER", key.Pair, outer, "SIDE", "BUY"),
		datum("ORDER", key.Pair, outer, "QUANTITY", proof.Evidence.Order.Quantity.String()), datum("ORDER", key.Pair, outer, "FILLED", "0.08"),
		datum("ORDER", key.Pair, outer, "REMOTE_ID", remote), datum("FILL", key.Pair, inner, "ORDER_ID", outer),
		datum("FILL", key.Pair, inner, "QUANTITY", "0.08"), datum("FILL", key.Pair, inner, "PRICE", "100"),
		datum("FILL", key.Pair, inner, "FEE", "0.008"), datum("FILL", key.Pair, inner, "FEE_ASSET", "USDT"),
		datum("FILL", key.Pair, inner, "EXECUTED_US", strconv.FormatInt(proof.Fills[0].At.UnixMicro(), 10)))
	for _, r := range [][3]string{{"BTC", "2.08", "0"}, {"ETH", "2", "0"}, {"USDT", "199969.97", "22.022"}} {
		cex.Rows = append(cex.Rows, datum("BALANCE", r[0], r[0], "AVAILABLE", r[1]), datum("BALANCE", r[0], r[0], "FROZEN", r[2]))
	}
	fx := sheet(cut, "fx", "desk", "fx-1", datum("BROKER", "USD", "USD", "POSITION", "12"), datum("BROKER", "USD", "USD", "MARGIN", "7"))
	return recon.Request{Entity: "issuer", Reference: "batch-1", Actor: "operator", Owner: "finance", CutID: cut.ID, Sheets: []recon.Sheet{cex, fx}}
}
func TestReconMatchingAndNotes(t *testing.T) {
	d, down := reconSchema(t)
	explainTrades(t, d)
	x := reconcileFixture(t, d)
	good := compare(t, d, x, nil)
	if len(good.Checks) != 12 || len(good.Findings) != 0 {
		t.Fatal(good.Checks, good.Findings)
	}
	for _, check := range good.Checks {
		if check.State != "MATCH" || check.Count < 1 {
			t.Fatal(check)
		}
	}
	if again := compare(t, d, x, nil); again.ID != good.ID {
		t.Fatal("duplicate run")
	}
	x.Sheets[0].Rows[8].Value = "0.018"
	compare(t, d, x, postgres.ErrConflict)
	x.Reference = "batch-2"
	x.Sheets[1].Rows[0].Value = "11"
	bad := compare(t, d, x, nil)
	if len(bad.Findings) != 2 || bad.Findings[0].Difference != "0.01" || bad.Findings[1].Difference != "-1" {
		t.Fatal(bad.Findings)
	}
	n := recon.Note{Entity: "issuer", OperationID: "verify", Actor: "finance", Proof: "source-1", Reason: "recheck after provider restatement", ReportID: bad.ID, FindingID: 1, Expected: 1}
	id, other := d.contend(t, note(n), note(n), false)
	if other.check(t, nil, true) != id {
		t.Fatal(other)
	}
	n.OperationID = "conflict"
	apply(t.Context(), d.a, note(n)).check(t, postgres.ErrConflict, false)
	n.Expected = 2
	n2 := n
	n2.OperationID = "other"
	_, other = d.contend(t, note(n), note(n2), false)
	other.check(t, postgres.ErrConflict, false)
	ctx := t.Context()
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		r, e := f.ReadRecon(ctx, x.Entity, bad.ID)
		if e != nil || r.Findings[0].Version != 3 || len(r.Findings[0].Notes) != 2 || r.Findings[0].Notes[1].Proof != "source-1" || r.Findings[0].Difference != "0.01" {
			t.Fatal(e, r)
		}
		return nil
	}))
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error { _, e := f.ReadRecon(ctx, "other", bad.ID); return e })
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	expect(t, d.a, `(SELECT count(*) FROM recon_runs)=2 AND (SELECT count(*) FROM recon_notes)=2 AND (SELECT count(*) FROM customer_trades)=1 AND (SELECT used FROM capacity_usage)=30`)
	code(t, d.migrate(ctx, down), "LP007")
}

// Shadow source relations on the collector's private connection. No system
// record is changed and no integrity trigger is disabled. A second connection
// continues to see the real source set and the previous immutable cut.
func TestReconAllDiscrepancies(t *testing.T) {
	d, _ := reconSchema(t)
	explainTrades(t, d)
	x := reconcileFixture(t, d)
	ctx := t.Context()
	base := capture(t, d, reconCapture("hour-1"))
	expect(t, d.a, "(SELECT count(*) FROM recon_cuts)=1")
	execute(t, d.a, `
        CREATE TEMP TABLE positions AS TABLE positions;
        CREATE TEMP TABLE ledger_accounts AS TABLE ledger_accounts;
        CREATE TEMP TABLE risk_events AS TABLE risk_events;
        CREATE TEMP TABLE settlement_status AS TABLE settlement_status;
        CREATE TEMP TABLE deposit_lots AS TABLE deposit_lots;
        CREATE TEMP TABLE capacity_usage AS TABLE capacity_usage;
        SELECT set_config('search_path','pg_temp,'||current_setting('search_path'),false);
        UPDATE positions SET net=net+0.01;
        UPDATE ledger_accounts SET balance=balance+0.01 WHERE account_key='cash';
        UPDATE risk_events SET payload=jsonb_set(payload,'{CashRounding}','"1"') WHERE kind='CLIENT';
        UPDATE settlement_status SET received=received+0.01,delivered=delivered+0.01;
        UPDATE deposit_lots SET frozen=0.01;
        UPDATE capacity_usage SET used=used+0.01;`)
	drift := capture(t, d, reconCapture("hour-2"))
	if drift.ID == base.ID || !drift.At.After(base.At) {
		t.Fatal(base, drift)
	}
	if r := compare(t, d, x, nil); len(r.Findings) > 0 {
		t.Fatal("original cutoff overwritten", r)
	}
	x.Reference = "second"
	x.CutID = drift.ID
	compare(t, d, x, recon.ErrCut)
	x.Sheets[0].CutUS = drift.At.UnixMicro()
	x.Sheets[1].CutUS = drift.At.UnixMicro()
	x.Sheets[0].Rows[8].Value = "0.009"
	x.Sheets[0].Rows[11].Value = "2.07"
	x.Sheets[1].Rows[1].Value = "8"
	r := compare(t, d, x, nil)
	for _, c := range r.Checks {
		if c.State != "ALERT" {
			t.Fatalf("missed %s: %+v", c.Code, r)
		}
	}
	for _, f := range r.Findings {
		if f.Trace == "" || r.Owner != "finance" || f.Expected == f.Observed || f.Reason == "" || f.ID <= 0 {
			t.Fatal(f)
		}
	}
	expect(t, d.b, `(SELECT net FROM positions)=-0.22 AND (SELECT count(*) FROM journals)=$1 AND
        (SELECT used FROM capacity_usage)=30 AND (SELECT sum(received+delivered) FROM settlement_status)=0 AND
        (SELECT frozen FROM deposit_lots)=0 AND (SELECT sum(balance) FROM ledger_accounts)=0`, base.LastJournal)
	for _, table := range []string{"recon_runs", "recon_cuts"} {
		_, e := d.b.Exec(ctx, "DELETE FROM "+table)
		code(t, e, "LP003")
	}
}

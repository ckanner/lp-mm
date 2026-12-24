//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/jackc/pgx/v5"
)

// The two books use the same internal Hn/Fm syntax. Only the original
// dispatch proves which detail handler owns the order.
func TestReconBoardOrderOrigin(t *testing.T) {
	t.Run("numeric-identifiers", checkReconNumericIDs)
	t.Run("spot", func(t *testing.T) {
		d, _ := boardSchema(t)
		x := reconcileFixture(t, d)
		id := externalID(t, d)
		x.Sheets[0].Rows[8].Value = "0.018"
		checkReconOrigin(t, d, x, id, "SPOT")
	})
	t.Run("fx", func(t *testing.T) {
		fixture := newFXTrace(t, "fx")
		b := fixture.brokers[0]
		trade := fixture.place("customer-a", "0.02", "1000")
		b.submit()
		at := brokerNow()
		b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", at, false))
		id := externalID(t, b.d)
		c := reconCapture("broker-cut")
		c.Brokers[0].Account, c.Brokers[0].Ledger = b.a.Alias, b.a.Position
		c.Brokers[1].Account, c.Brokers[1].Ledger = b.a.Alias, b.a.Collateral
		cut := capture(t, b.d, c)
		// An incomplete sheet intentionally leaves the other fields unknown.
		stmt := sheet(cut, b.a.Venue, b.a.Alias, "fee-change",
			datum("FILL", b.a.Pair, at.Format("20060102")+"-E1", "FEE", "0.11"))
		checkReconOrigin(t, b.d, recon.Request{Entity: c.Entity, Reference: "fx-fee", Actor: "operator", Owner: "finance", CutID: cut.ID, Sheets: []recon.Sheet{stmt}}, id, "FX")
		tr := fixture.trace(id)
		if tr.OrderID != trade.OrderID || len(tr.Legs) != 3 || len(tr.Legs[1].External) != 1 || tr.Legs[1].External[0].ID != id {
			t.Fatal("FX reference did not resolve to the exact customer leg")
		}
	})
}

func checkReconNumericIDs(t *testing.T) {
	d, _ := boardSchema(t)
	explainTrades(t, d)
	s := boardOperator()
	const expected = "0.000000000000000001"
	observed := strings.Repeat("9", 38)
	stored := observed[:37] + "8." + strings.Repeat("9", 18)
	x := reconcileRemoteFixture(t, d, expected)
	x.Sheets[0].Rows[4].Value = observed
	x.Sheets[0].Rows[8].Value = "0.018"
	r := compare(t, d, x, nil)
	idx := slices.IndexFunc(r.Findings, func(f recon.Finding) bool { return f.Field == "REMOTE_ID" })
	if len(r.Findings) != 2 || idx < 0 || r.Findings[idx].Difference != stored || r.Findings[1-idx].Difference != "0.01" {
		t.Fatal("fixture must retain the legacy 56-digit result beside a real fee difference")
	}
	p := boardGet(t, d, s, r, "")
	id := fmt.Sprintf("D-%d-%d", r.ID, r.Findings[idx].ID)
	line, ok := p.Issue(id)
	if !ok || line.State != board.Difference || line.OrderKind != "SPOT" || line.Difference != nil ||
		line.Field != "REMOTE_ID" || line.Expected != expected || line.Observed != observed {
		t.Fatal("opaque ID must still be a red finding with both originals", line)
	}
	raw := line
	raw.OrderKind, raw.Difference = "", &stored
	data, err := json.Marshal(raw)
	requireOK(t, err)
	sum := sha256.Sum256(data)
	if line.Binding() != hex.EncodeToString(sum[:]) {
		t.Fatal("old correction binding changed")
	}
	check := func(b *ops.Batch) {
		t.Helper()
		if b == nil || b.ID != p.Batch || len(b.Findings) != 2 || b.Findings[idx].ID != id ||
			b.Findings[idx].Expected != expected || b.Findings[idx].Observed != observed || b.Findings[idx].Difference != nil ||
			b.Findings[1-idx].Difference == nil || *b.Findings[1-idx].Difference != "0.01" {
			t.Fatal("batch lost its identifier or changed the monetary delta", b)
		}
	}
	batch := opsGet(t, d, s, ops.Query{Resource: "reconciliations", ID: p.Batch}, "").(ops.Batch)
	check(&batch)
	check(opsGet(t, d, s, ops.Query{Resource: "traces", ID: "O1"}, "").(ops.Trace).Batch)
	issues := opsGet(t, d, s, ops.Query{Resource: "risk"}, "").(ops.Risk).Differences
	if len(issues) != 2 || issues[idx].Difference != nil || issues[1-idx].Difference == nil || *issues[1-idx].Difference != "0.01" {
		t.Fatal("risk view confused an ID and a fee", issues)
	}
	checkOriginalIDReceipt(t, d, s, batch.Findings[idx], stored)
	if again := compare(t, d, x, nil); again.ID != r.ID || again.Findings[idx].Difference != stored {
		t.Fatal("archived comparison no longer replays")
	}
}

func checkOriginalIDReceipt(t *testing.T, d *database, s ops.Operator, item ops.Finding, stored string) {
	t.Helper()
	// Simulate the pre-upgrade writer on the first INSERT only. The real
	// command, fingerprint, note, audit and immutable receipt stay together.
	execute(t, d.a, `CREATE FUNCTION legacy_numeric_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 DECLARE delta jsonb;
 BEGIN
  SELECT r.result->'Findings'->((n.finding_id-1)::integer)->'Difference' INTO STRICT delta
  FROM recon_notes n JOIN recon_runs r ON (r.entity_id,r.id)=(n.entity_id,n.run_id)
  WHERE n.entity_id=NEW.entity_id AND n.revision=2
    AND concat('D-',n.run_id,'-',n.finding_id)=NEW.receipt->'finding'->>'id';
  NEW.receipt:=jsonb_set(NEW.receipt,'{finding,difference}',delta);
  RETURN NEW;
 END; $$;
 CREATE TRIGGER legacy_numeric BEFORE INSERT ON ops_receipts FOR EACH ROW
 WHEN (NEW.receipt->>'operationId'='first-numeric') EXECUTE FUNCTION legacy_numeric_receipt()`)
	cmd := ops.Followup{OperationID: "first-numeric", Batch: item.Batch, FindingID: item.ID, ExpectedVersion: item.Version, Proof: "original", Reason: "check original identifier"}
	first := opsDo(t, d, s, cmd, "")
	execute(t, d.a, `DROP TRIGGER legacy_numeric ON ops_receipts; DROP FUNCTION legacy_numeric_receipt()`)
	if first.Finding == nil || first.Finding.Difference != nil || first.Finding.Version != "2" || len(first.Finding.Notes) != 1 {
		t.Fatal("wrong first followup", first)
	}
	next := cmd
	next.OperationID, next.ExpectedVersion, next.Proof = "later-numeric", "2", "later"
	last := opsDo(t, d, s, next, "")
	if last.Finding == nil || last.Finding.Difference != nil || last.Finding.Version != "3" || len(last.Finding.Notes) != 2 {
		t.Fatal("wrong latest followup", last)
	}
	q := ops.Query{Resource: "reconciliations", ID: item.Batch, FindingID: item.ID, Limit: 1}
	for _, name := range []string{next.OperationID, cmd.OperationID} {
		page := opsGet(t, d, s, q, "").(ops.Batch)
		if len(page.Findings) != 1 || page.Findings[0].Difference != nil || page.Findings[0].Version != "3" ||
			len(page.Findings[0].Notes) != 1 || page.Findings[0].Notes[0].OperationID != name ||
			(page.NextCursor == "") != (name == cmd.OperationID) {
			t.Fatal("wrong pending page", page)
		}
		q.Cursor = page.NextCursor
	}
	q = ops.Query{Resource: "operations", ID: cmd.OperationID}
	sameReceipt(t, first, opsGet(t, d, s, q, "").(ops.Receipt))
	sameReceipt(t, first, opsDo(t, d, s, cmd, ""))
	sameReceipt(t, last, opsDo(t, d, s, next, ""))
	other := s
	other.Actor = "second"
	opsGet(t, d, other, q, "NOT_FOUND")
	other = s
	other.Entity = "another"
	opsGet(t, d, other, q, "NOT_FOUND")
	other = s
	other.AllAccounts = false
	opsGet(t, d, other, q, "FORBIDDEN")
	expect(t, d.a, `(SELECT count(*) FROM recon_notes)=2 AND
 (SELECT receipt->'finding'->>'difference' FROM ops_receipts WHERE receipt->>'operationId'='first-numeric')=$1 AND
 (SELECT receipt->'finding'->'difference' FROM ops_receipts WHERE receipt->>'operationId'='later-numeric')='null'::jsonb`, stored)
}

func checkReconOrigin(t *testing.T, d *database, req recon.Request, orderID, kind string) {
	t.Helper()
	ctx := t.Context()
	h := strings.Replace(orderID, "H-", "H", 1)
	var fill, pair string
	requireOK(t, d.a.QueryRow(ctx, `SELECT 'H'||order_id||'/F'||id,pair FROM venue_fills WHERE entity_id=$1 AND 'H-'||order_id=$2`, req.Entity, orderID).Scan(&fill, &pair))
	// These valid external aliases happen to look exactly like a local order
	// and a fill. Neither is evidence of a local dispatch.
	req.Sheets[0].Rows = append(req.Sheets[0].Rows,
		datum("ORDER", pair, h, "QUANTITY", "1"), datum("FILL", pair, fill, "FEE", "0.25"))
	report := compare(t, d, req, nil)
	s := boardOperator()
	p := boardGet(t, d, s, report, "")
	var fee board.Line
	local, unknown := 0, 0
	for _, l := range p.Items {
		if l.Code != recon.Order || l.Reason == "MISSING_INTERNAL" {
			if l.OrderKind != "" {
				t.Fatal("untrusted order reference was made actionable")
			}
			if l.Code == recon.Order && (l.Reference == h || l.Reference == fill) {
				unknown++
			}
			continue
		}
		if l.OrderKind != kind || l.Asset != pair || l.Reference != h && l.Reference != fill {
			t.Fatal("wrong order projection", l)
		}
		local++
		if l.Field == "FEE" {
			fee = l
		}
	}
	if local != 12 || unknown != 2 || fee.Reference != fill || fee.Difference == nil || *fee.Difference != "0.01" || fee.Severity != board.Red {
		t.Fatal(local, unknown, fee)
	}
	// The old T41 route is meaningful for SPOT only. No fallback lookup by
	// a similarly named third-party fill is acceptable for a FIX order.
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, e := f.ExternalReview(ctx, req.Entity, orderID)
		return e
	})
	if kind == "FX" && !errors.Is(err, pgx.ErrNoRows) || kind == "SPOT" && err != nil {
		t.Fatal(kind, err)
	}

	limited := s
	limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == "EXTERNAL_READ" })
	hidden := boardGet(t, d, limited, report, "")
	if len(hidden.Items) != len(p.Items) {
		t.Fatal("lost findings without a routing grant")
	}
	for i, line := range hidden.Items {
		if line.OrderKind != "" || line.Binding() != p.Items[i].Binding() {
			t.Fatal("display permission affected a sealed finding")
		}
	}

	x := board.Correction{Entity: p.Entity, Verifier: "independent", Proof: "fee-correction", Batch: p.Batch, FindingID: fee.ID, ExpectedVersion: fee.Version,
		Venue: fee.Venue, Account: fee.Account, Asset: fee.Asset, Reference: fee.Reference, Field: fee.Field, Observed: fee.Observed, Corrected: fee.Expected}
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, x)
	}).check(t, nil, false)
	cmd := board.Verification{OperationID: "verify-fee", Batch: x.Batch, FindingID: x.FindingID, ExpectedVersion: x.ExpectedVersion, Proof: x.Proof, Reason: "confirmed corrected fee"}
	apply(ctx, d.a, boardWrite(t, limited, cmd)).check(t, nil, false)
	after := boardGet(t, d, s, report, "")
	i := slices.IndexFunc(after.Items, func(l board.Line) bool { return l.ID == fee.ID })
	if i < 0 {
		t.Fatal("original finding disappeared")
	}
	again := after.Items[i]
	if again.OrderKind != kind || again.Verification == nil || again.Verification.Proof != x.Proof || again.Observed != fee.Observed {
		t.Fatal("missing original difference or explanation", again)
	}
}

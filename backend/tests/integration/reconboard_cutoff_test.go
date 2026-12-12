//go:build integration

package integration

import (
	"testing"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
)

func TestReconBoardMovementCutoff(t *testing.T) {
	for _, kind := range []string{"CAPITAL_IN", "RECEIPT"} {
		t.Run(kind, func(t *testing.T) {
			d := payments(t)
			run := paymentConsole(t, d)
			s := boardOperator()
			ctx := t.Context()
			r := boardCapture(t, d.database, "before")
			p := boardGet(t, d.database, s, r, "")
			l, ok := p.Bank(d.bank, "USD")
			if !ok || l.Expected != "0" {
				t.Fatal(l)
			}
			apply(ctx, d.a, boardWrite(t, s, boardEntry(p, l, "bank-observation", "9"))).check(t, nil, false)
			c, v := d.inbound(t, kind, "later", "9")
			apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
			preview := run.write(t, c).(mv.Preview)
			c.Snapshot = preview.Snapshot
			receipt := run.write(t, c).(ops.Receipt)
			j := receipt.Current.(mv.Current).JournalID
			var late int64
			requireOK(t, d.a.QueryRow(ctx, "SELECT p.occurred_us - c.captured_us FROM ops_movement_proofs p CROSS JOIN recon_cuts c WHERE p.proof=$1", c.Legs[0].Proof).Scan(&late))
			if late <= 0 {
				t.Fatalf("test clock skew %d", late)
			}
			verify := board.Verification{OperationID: "verify-link", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: "1", Proof: c.Legs[0].Proof, JournalID: j, Reason: "verified payment"}
			got := apply(ctx, d.a, boardWrite(t, s, verify))
			if got.err == nil {
				updated := boardGet(t, d.database, s, r, "")
				t.Fatalf("payment %s occurred %d us after cut, unexplained=%s", j, late, updated.Checks[8].Unexplained)
			}
			opsWant(t, got.err, "EVIDENCE_MISMATCH")
		})
	}
}

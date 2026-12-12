//go:build integration

package integration

import (
	"strconv"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
)

// The multi-leg API returns current.journalId, and only the independent
// posting leg carries the proof. Here the receiving bank also paid a fee.
func TestReconBoardMovementEvidence(t *testing.T) {
	d, _ := boardSchema(t)
	ctx := t.Context()
	s := boardOperator()
	extendSchema(t, d, "00028_recipients")
	extendSchema(t, d, "00029_ops_movements")
	up, down := extendSchema(t, d, "00033_ops_payments")
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.a, "NOT EXISTS(SELECT FROM ops_recon_movement_proofs)")
	requireOK(t, d.migrate(ctx, up))
	boardBind(t, d)
	for _, spec := range [][3]string{{"vault", "VENUE", "spot"}, {"expense", "FEE", "issuer"}} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: spec[0], Category: spec[1], Owner: spec[2], Subaccount: "main", Currency: "USD"})).check(t, nil, false)
	}
	execute(t, d.a, `INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
 bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
 VALUES ('issuer','spot-a','CEX','spot','main','A','','','','','','','');
 INSERT INTO registry_bindings VALUES ('issuer','spot-a','vault','USD','VENUE');
 INSERT INTO registry_recipients(entity_id,id,owner_kind,party,currency,channel,network,address,tag,bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number,target_ref)
 VALUES ('issuer','self','OWN','','USD','test','test','synthetic','','','','','','','','',repeat('a',64))`)
	r := boardCapture(t, d, "before")
	page := boardGet(t, d, s, r, "")
	row, _ := page.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(page, row, "gross", "2"))).check(t, nil, false)
	command := func(op, action string, id int64) error {
		_, e := d.a.Exec(ctx, `WITH req AS (
     INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
     VALUES ('issuer','operator',$1,1,$2,repeat('a',64)) RETURNING id)
    INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt)
      SELECT id,'issuer','','','cash',true,jsonb_build_object('operationId',$1::text,'audit','{}'::jsonb,
       'current',jsonb_build_object('journalId','J-CASH-'||$3::bigint)) FROM req`, op, action, id)
		return e
	}
	var id int64
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		posted, e := f.Post(ctx, postgres.Journal{Entity: s.Entity, Actor: "operator", Kind: "TRANSFER", Reference: "fund", Purpose: "verified",
			Lines: []postgres.Entry{{Account: "vault", Currency: "USD", Side: "C", Amount: "2"}, {Account: "cash", Currency: "USD", Side: "D", Amount: "2"},
				{Account: "cash", Currency: "USD", Side: "C", Amount: "0.5"}, {Account: "expense", Currency: "USD", Side: "D", Amount: "0.5"}}})
		if e != nil {
			return e
		}
		id = posted.ID
		if e = command("transfer", "CASH_REGISTER", id); e != nil {
			return e
		}
		_, e = d.a.Exec(ctx, `WITH lines AS (
      SELECT 'out' AS leg,'vault' AS account,'spot-a' AS ext,'-2' AS amount,repeat('a',64) AS target,repeat('e',64) AS hash
      UNION ALL SELECT 'in','cash','ext-bank','2','',repeat('f',64)
    ), body AS (
      SELECT jsonb_build_object('Entity','issuer','Verifier','control','Party','','Kind','TRANSFER','Expense','expense',
       'Fee',jsonb_build_object('ledgerKey','cash','externalId','ext-bank','currency','USD','amount','0.5'),
       'Legs',jsonb_agg(jsonb_build_object('TargetRef',target,'Leg',jsonb_build_object(
         'proof',leg,'reference',hash,'legId',leg,'ledgerKey',account,'externalId',ext,'externalVersion','1',
         'channel',CASE WHEN leg='out' THEN 'test' ELSE 'bank' END,
         'network',CASE WHEN leg='out' THEN 'test' ELSE '' END,
         'recipientId',CASE WHEN leg='out' THEN 'self' ELSE '' END,
         'recipientVersion',CASE WHEN leg='out' THEN '1' ELSE '' END,
         'currency','USD','amount',amount)))) AS payload FROM lines
    )
    INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body,source_hash,original_key)
      SELECT 'issuer',leg,'control',hash,1704067200000000,payload,hash,hash FROM lines CROSS JOIN body;
    INSERT INTO registry_movements(entity_id,operation_id,leg_id,actor,direction,owner_kind,party,channel,network,ledger_key,currency,
      amount_text,external_id,external_revision,recipient_id,recipient_revision,target_ref,occurred_at)
    VALUES ('issuer','transfer','out','operator','OUTBOUND','OWN','','test','test','vault','USD','2','spot-a',1,'self',1,repeat('a',64),'2024-01-01T00:00:00Z'),
           ('issuer','transfer','in','operator','INBOUND','OWN','','bank','','cash','USD','2','ext-bank',1,NULL,0,'','2024-01-01T00:00:00Z');
    INSERT INTO ops_movement_legs VALUES ('issuer','transfer','out','out'),('issuer','transfer','in','in')`)
		if e != nil {
			return e
		}
		_, e = d.a.Exec(ctx, `INSERT INTO ops_movements(entity_id,operation_id,kind,party,journal_id,memo) VALUES('issuer','transfer','TRANSFER','',$1,'')`, id)
		return e
	}))
	v := board.Verification{OperationID: "gross-proof", Batch: page.Batch, FindingID: row.ID, ExpectedVersion: "1", Proof: "in", JournalID: "J-CASH-" + strconv.FormatInt(id, 10), Reason: "verified net"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	page = boardGet(t, d, s, r, "")
	row, _ = page.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(page, row, "net", "1.5"))).check(t, nil, false)
	v.OperationID, v.ExpectedVersion, v.Proof = "wrong-leg", "2", "out"
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	v.OperationID, v.Proof = "right-leg", "in"
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	later := boardCapture(t, d, "after")
	page = boardGet(t, d, s, later, "")
	row, _ = page.Bank("cash", "USD")
	apply(ctx, d.a, boardWrite(t, s, boardEntry(page, row, "return", "0"))).check(t, nil, false)
	var undo int64
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		result, e := reverse("issuer", "undo", id)(ctx, f)
		if e != nil {
			return e
		}
		undo = result.ID
		if e = command("undo", "CASH_REVERSE", undo); e != nil {
			return e
		}
		if _, e = d.a.Exec(ctx, "INSERT INTO ops_movement_correction_proofs(entity_id,original_id,proof,verifier) VALUES('issuer',$1,'undo-proof','control')", id); e != nil {
			return e
		}
		_, e = d.a.Exec(ctx, "INSERT INTO ops_movement_reversals VALUES('issuer',$1,'undo',$2)", id, undo)
		return e
	}))
	v.Batch, v.FindingID, v.ExpectedVersion, v.JournalID = page.Batch, row.ID, "1", "J-CASH-"+strconv.FormatInt(undo, 10)
	v.OperationID = "wrong-reversal"
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, v)).err, "EVIDENCE_MISMATCH")
	v.OperationID, v.Proof = "reversal", "undo-proof"
	apply(ctx, d.a, boardWrite(t, s, v)).check(t, nil, false)
	if boardGet(t, d, s, r, "").Checks[8].Unexplained != "1" || boardGet(t, d, s, later, "").Checks[8].Unexplained != "0" {
		t.Fatal("wrong correction scope")
	}
	code(t, d.migrate(ctx, down), "LP007")
}

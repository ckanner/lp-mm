"""Exercise budget and immutable reporting defenses by changing migration copies in a temporary schema harness."""
from pathlib import Path
import shutil
import subprocess
import tempfile

BACKEND = Path(__file__).resolve().parents[1] / "backend"

CASES = (
    ("00036_position_lots", "SELECT replay_position_lots();", "SELECT true;",
     "TestPositionLotsRefuseDrift", "want LP005, got <nil>"),
    ("00036_position_lots", "h.lots::text IS DISTINCT FROM", "false AND h.lots::text IS DISTINCT FROM",
     "TestPositionLotsRefuseDrift", "want LP005, got <nil>"),
    ("00036_position_lots", "ORDER BY opened_us,revision ROWS", "ORDER BY opened_us,revision DESC ROWS",
     "TestPositionLotsMigration", "incomplete position prefix"),
    ("00036_position_lots", "IF n<>0 OR total<>0 THEN", "n:=0;total:=0;IF false THEN",
     "TestPositionLotsAtomicWrites", "fault acknowledged as a fill"),
    ("00036_position_lots", "IF written IS DISTINCT FROM lot THEN\n            RAISE EXCEPTION 'incorrect position close'",
     "IF false THEN\n            RAISE EXCEPTION 'incorrect position close'",
     "TestPositionLotsAtomicWrites", "fault acknowledged as a fill"),
    ("00035_venue_windows", "venue_rest_calls(venue,uid,reference)", "venue_rest_calls(venue,uid,revision,reference)",
     "TestVenueWindowRenewal", "want 23505, got <nil>"),
    ("00035_venue_windows", "CREATE UNIQUE INDEX venue_active_batch", "CREATE INDEX venue_active_batch",
     "TestVenueWindowRenewal", "window error=<nil>, want conflicting fact or reversal"),
    ("00035_venue_windows", "IF EXISTS(SELECT FROM venue_egresses) OR EXISTS(SELECT FROM venue_uids)", "IF false",
     "TestVenueWindowMigration", "want LP007, got <nil>"),
    ("00014_settlement", "SET net_qty=trim_scale(net_qty+direction*original.signed_quantity)", "SET net_qty=0",
     "TestCapacityWitness", "unexpected remaining USDT direction: got 0, want 1"),
    ("00014_settlement", "SET used=trim_scale(used+direction*original.notional)", "SET used=0",
     "TestTradeUsesConfiguredPrecision", "other tickets changed: used=0 BTC=0.00000008 daily=2100.63"),
    ("00034_recon_exchange", "END ORDER BY n,ordinal)", "END ORDER BY n,ordinal) FILTER (WHERE item->>'Check'<>'RECON-05')",
     "TestLifecycleLateFillAndRecon", "missing trading, rolling, price or capacity evidence"),
    ("00032_ops_ledger", "CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END AS amount", "e.amount AS amount", "TestPaymentBankToVenueWithFeeAsset", "reversed BTC fee must net to zero"),
    ("00034_recon_exchange", "split_part(coalesce(a.pair,f.pair),'/',2)", "h.asset", "TestReconExchangeLegacy", "unknown legacy desk was inferred from ledger balances"),
    ("00034_recon_exchange", "sum(l.quantity) FILTER (WHERE b.id IS NOT NULL)", "0::numeric", "TestReconExchangeFX", "split-before-open USD/JPY trading mismatch"),
    ("00034_recon_exchange", "THEN b.payable ELSE -b.receivable", "THEN b.payable ELSE b.receivable", "TestReconExchangeFX", "stable-before-BUY USD/JPY trading mismatch"),
    ("00034_recon_exchange", "THEN b.payable ELSE -b.receivable", "THEN -b.payable ELSE -b.receivable", "TestReconExchangeFX", "stable-before-SELL USD/JPY trading mismatch"),
    ("00034_recon_exchange", "THEN f.quantity*f.price ELSE", "THEN -f.quantity*f.price ELSE", "TestReconExchangeCommission", "quote-principal USDT/USD trading mismatch"),
    ("00034_recon_exchange", "FROM targets t JOIN venue_fills f ON f.entity_id=org", "FROM targets t JOIN venue_fills f ON false", "TestReconExchangeCommission", "quote-principal USDT/USD trading mismatch"),
    ("00034_recon_exchange", "'clientRisk',trim_scale(x.client_risk)::text", "'clientRisk','0'", "TestReconExchangeFX", "m->>'clientRisk'"),
    ("00034_recon_exchange", "'otherPrincipal',trim_scale(x.principal)::text", "'otherPrincipal','0'", "TestReconExchangeCommission", "m->>'otherPrincipal'"),
    ("00034_recon_exchange", "m.entity_id=org", "true", "TestReconExchangeTrading", "other EUR/USD conversion component"),
    ("00034_recon_exchange", "m.kind='EXCHANGE'", "true", "TestReconExchangeUpgrade", "aggregate USD/JPY conversion component"),
    ("00034_recon_exchange", "x.original_id=m.journal_id", "false", "TestReconExchangeUpgrade", "reversed EUR/USD conversion component"),
    ("00034_recon_exchange", "ops_movement_reversals", "ops_movement_correction_proofs", "TestReconExchangeUpgrade", "authorized EUR/USD conversion component"),
    ("00034_recon_exchange", "THEN -r.amount_text::numeric", "THEN r.amount_text::numeric", "TestReconExchangeTrading", "after EUR/USD conversion component"),
    ("00034_recon_exchange", "sum(CASE", "max(CASE", "TestReconExchangeUpgrade", "aggregate EUR/USD conversion component"),
    ("00034_recon_exchange", "split_part(item->>'asset','/',1)", "split_part(item->>'asset','/',2)", "TestReconExchangeTrading", "after EUR/USD conversion component"),
    ("00034_recon_exchange", "ON x.instrument=item->>'asset'", "ON (x.instrument=item->>'asset' OR item->>'compare'='UNMAPPED')", "TestReconExchangeTrading", "m->>'compare'='UNMAPPED'"),
    ("00034_recon_exchange", "AND p.leg->'Leg'->>'proof'=l.proof AND p.leg->'Leg'->>'currency'=r.currency", "", "TestReconExchangeTrading", "after EUR/USD conversion component"),
    ("00034_recon_exchange", "x.actual<>x.wanted", "false", "TestReconExchangeSubaccounts", "unproven-total EUR/USD trading mismatch"),
    ("00034_recon_exchange", "r.currency,p.leg->>'Counter' AS account_key", "r.currency,'exchange'::text AS account_key", "TestReconExchangeSubaccounts", "two-desks EUR/USD trading mismatch"),
    ("00034_recon_exchange", "jsonb_array_elements(x.mismatches)", "jsonb_array_elements(jsonb_path_query_array(x.mismatches,'$[0]'))", "TestReconExchangeSubaccounts", "one-shift wrong account comparison"),
    ("00034_recon_exchange", "ORDER BY account_key COLLATE \"C\"", "ORDER BY account_key COLLATE \"C\" DESC", "TestReconExchangeSubaccounts", "one-shift wrong account comparison"),
    ("00034_recon_exchange", "'tradingExpected',trim_scale(x.wanted)::text,'tradingObserved',item->>'compare')", "'tradingExpected',trim_scale(x.wanted)::text,'tradingObserved','0')", "TestReconExchangeSubaccounts", "tradingExpected"),
    ("00034_recon_exchange", "WHEN NOT x.mapped THEN", "WHEN false THEN", "TestReconExchangeSubaccounts", "m->>'compare'='UNMAPPED'"),
    ("00034_recon_exchange", "q.policy_revision", "(SELECT max(newer.revision) FROM trading_policies newer WHERE newer.entity_id=q.entity_id AND newer.institution_id=q.institution_id AND newer.subject_id=q.subject_id AND newer.pair=q.pair)", "TestReconExchangeCommission", "hedged BTC/USDT trading mismatch"),
    ("00034_recon_exchange", "WHEN o.side='BUY' THEN -f.quantity", "WHEN o.side='BUY' THEN -l.quantity", "TestReconExchangeCommission", "hedged BTC/USDT trading mismatch"),
    ("00034_recon_exchange", "h.customer_trade_id IS NOT NULL", "false", "TestReconExchangeLegacy", "unknown legacy desk was inferred from ledger balances"),
    ("00015_recovery", "NEW.state IN ('FILLED','REJECTED','CANCELED')", "NEW.state IN ('FILLED','REJECTED')",
     "TestLifecycleFundsAndHedge", "wrong persisted recovery state: open=true"),
    ("00006_capacity", "PERFORM lock_collateral(NEW.entity_id,owner_id,TG_WHEN='AFTER');", "NULL;",
     "TestBudgetReversalAndAdmission", "waiter finished before lock check"),
    ("00006_capacity", "IF NOT EXISTS (SELECT FROM budget_currencies", "IF false AND NOT EXISTS (SELECT FROM budget_currencies",
     "TestBudgetDenomination", "expected error=conflicting fact or reversal"),
    ("00032_ops_ledger", "item.amount=e.amount", "item.amount<>e.amount", "TestBooksTransferFeeVenue", "sum(amount)=1 FROM ops_book_fees WHERE venue='beta'"),
    ("00032_ops_ledger", "m.operation_id IS NULL OR EXISTS (", "true OR EXISTS (", "TestBooksTransferFeeEvidence", "fee evidence"),
    ("00032_ops_ledger", "count(DISTINCT item.account_key)=1", "count(DISTINCT item.account_key)>=1", "TestBooksTransferFeeEvidence", "ambiguous payer"),
    ("00032_ops_ledger", "(item.side=e.side)=(j.reverses_journal_id IS NOT NULL)", "item.side<>e.side", "TestBooksTransferFeeVenue", "sum(amount)=0 FROM ops_book_fees WHERE venue='alpha'"),
    ("00033_ops_payments", "IF EXISTS(SELECT FROM ops_movement_proofs p\n   WHERE p.entity_id=NEW.entity_id AND p.physical_key", "IF false AND EXISTS(SELECT FROM ops_movement_proofs p\n   WHERE p.entity_id=NEW.entity_id AND p.physical_key", "TestPaymentStorageGuards", "expected error=conflicting fact or reversal"),
    ("00033_ops_payments", "IF EXISTS(SELECT FROM ops_movements m\n   WHERE m.entity_id=NEW.entity_id AND m.journal_id=NEW.reverses_journal_id", "IF false AND EXISTS(SELECT FROM ops_movements m\n   WHERE m.entity_id=NEW.entity_id AND m.journal_id=NEW.reverses_journal_id", "TestPaymentStorageGuards", "expected error=conflicting fact or reversal"),
    ("00033_ops_payments", "(TABLE expected EXCEPT ALL TABLE actual) UNION ALL (TABLE actual EXCEPT ALL TABLE expected)", "SELECT FROM actual WHERE false", "TestPaymentStorageGuards", "want LP005, got <nil>"),
    ("00033_ops_payments", "AND x.source_kind=family", "", "TestPaymentProofRaceAndRollback", "expected error=conflicting fact or reversal"),
    ("00033_ops_payments", "AFTER INSERT ON ops_movement_correction_proofs", "AFTER UPDATE ON ops_movement_correction_proofs", "TestPaymentProofRoleExclusive", "waiter finished before lock check"),
    ("00033_ops_payments", "IF EXISTS(SELECT FROM ops_movement_proofs) THEN\n  RAISE EXCEPTION 'payment evidence in use'", "IF false THEN\n  RAISE EXCEPTION 'payment evidence in use'", "TestPaymentCashAndCorrection", "want LP007, got <nil>"),
    ("00032_ops_ledger", "IF EXISTS (SELECT FROM ops_book_exports)", "IF false", "TestFinanceConsoleExport", "want LP007, got <nil>"),
)


def main():
    with tempfile.TemporaryDirectory() as folder:
        root = Path(folder) / "backend"
        # Keep the Go-to-browser comparison within the disposable checkout.
        sample = Path("web/test/fixtures/exchange-desks.json")
        (root.parent / sample.parent).mkdir(parents=True)
        shutil.copyfile(BACKEND.parent / sample, root.parent / sample)
        test_dir = root / "tests/integration"
        test_dir.mkdir(parents=True)
        exe = root / "budget.test"
        shutil.copytree(BACKEND / "db/migrations", root / "db/migrations")
        subprocess.run(["go", "test", "-c", "-tags=integration", "-o", str(exe), "./tests/integration"],
                       cwd=BACKEND, check=True, timeout=120)
        completed = []
        for migration, old, new, test, symptom in CASES:
            target = root / "db/migrations" / (migration + ".sql")
            source = (BACKEND / "db/migrations" / target.name).read_text()
            if source.count(old) != 1:
                raise ValueError("outdated mutation: " + old)
            target.write_text(source.replace(old, new))
            proc = subprocess.run([str(exe), "-test.run", "^" + test + "$", "-test.timeout=25s"],
                                  cwd=test_dir, capture_output=True, text=True, timeout=40)
            target.write_text(source)
            output = proc.stdout + proc.stderr
            if proc.returncode != 1 or "--- FAIL: " + test not in output or symptom not in output:
                raise ValueError(f"expected {test} to detect {old!r}, got {output[-500:]}")
            print("detected " + test + ": " + old)
            completed.append((migration, old, new, test, symptom))
        return tuple(completed)


if __name__ == "__main__":
    main()

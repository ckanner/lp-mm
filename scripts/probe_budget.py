"""Exercise budget and immutable reporting defenses by changing migration copies in a temporary schema harness."""
from pathlib import Path
import shutil
import subprocess
import tempfile

BACKEND = Path(__file__).resolve().parents[1] / "backend"


def main():
    with tempfile.TemporaryDirectory() as folder:
        root = Path(folder)
        test_dir = root / "tests/integration"
        test_dir.mkdir(parents=True)
        exe = root / "budget.test"
        shutil.copytree(BACKEND / "db/migrations", root / "db/migrations")
        subprocess.run(["go", "test", "-c", "-tags=integration", "-o", str(exe), "./tests/integration"],
                       cwd=BACKEND, check=True, timeout=120)
        for migration, old, new, test, symptom in [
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
        ]:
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


if __name__ == "__main__":
    main()

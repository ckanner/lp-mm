"""Exercise budget defenses by changing migration copies in a temporary schema harness."""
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
        target = root / "db/migrations/00006_capacity.sql"
        source = target.read_text()
        subprocess.run(["go", "test", "-c", "-tags=integration", "-o", str(exe), "./tests/integration"],
                       cwd=BACKEND, check=True, timeout=120)
        for old, new, test, symptom in [
            ("PERFORM lock_collateral(NEW.entity_id,owner_id,TG_WHEN='AFTER');", "NULL;",
             "TestBudgetReversalAndAdmission", "waiter finished before lock check"),
            ("IF NOT EXISTS (SELECT FROM budget_currencies", "IF false AND NOT EXISTS (SELECT FROM budget_currencies",
             "TestBudgetDenomination", "expected error=conflicting fact or reversal"),
        ]:
            if source.count(old) != 1:
                raise ValueError("outdated mutation: " + old)
            target.write_text(source.replace(old, new))
            proc = subprocess.run([str(exe), "-test.run", "^" + test + "$", "-test.timeout=25s"],
                                  cwd=test_dir, capture_output=True, text=True, timeout=40)
            output = proc.stdout + proc.stderr
            if proc.returncode != 1 or "--- FAIL: " + test not in output or symptom not in output:
                raise ValueError(f"expected {test} to detect {old!r}, got {output[-500:]}")
            print("detected " + test + ": " + old)


if __name__ == "__main__":
    main()

"""Run OB08 negative controls via overlays against an isolated test PG19."""
import json
import os
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1] / "backend"
TEST = "tests/integration/ops_acceptance_test.go"
PERMISSION = "internal/adapters/postgres/permission.go"
CONTROLS = (
    ("missing-vector", TEST, "items := obVectors(t)", 'items := obVectors(t);delete(items,"submitAllocation")',
     "OB08 inventory mismatch"),
    ("missing-session-proof", TEST, 'req.Header.Set("X-CSRF-Token", s.csrf)',
     'req.Header.Set("X-CSRF-Token", s.csrf+"x")', "status 403, want 200"),
    ("wrong-audit-resource", PERMISSION, 'ev.Outcome = "DENIED"',
     'ev.Outcome = "DENIED";ev.Resource = "WRONG"', "no rows in result set"),
    ("out-of-window-audit", TEST, "if !start.After(previousEnd) || !start.Before(end) || at.Before(start) || at.After(end) {",
     'at = end.Add(time.Microsecond);if !start.After(previousEnd) || !start.Before(end) || at.Before(start) || at.After(end) {', "audit outside database request window"),
    ("unexpected-committed-change", TEST, "after := obSnapshot(t, d.database)",
     'execute(t,d.b,"CREATE TABLE ob_unexpected AS SELECT 1 AS changed");after := obSnapshot(t, d.database)',
     "business data changed after a denied write"),
)


def main():
    if not os.environ.get("LPMM_TEST_DSN"):
        raise SystemExit("use an isolated disposable PostgreSQL test cluster")
    with tempfile.TemporaryDirectory() as tmp:
        folder = Path(tmp)
        for key, name, old, new, expected in CONTROLS:
            source = ROOT / name
            raw = source.read_text()
            if raw.count(old) != 1:
                raise ValueError("update negative control "+key)
            changed = folder / source.name
            changed.write_text(raw.replace(old,new))
            overlay = folder / "overlay.json"
            overlay.write_text(json.dumps({"Replace":{str(source):str(changed)}}))
            result = subprocess.run(["go","test","-race","-tags=integration","-count=1","-overlay="+str(overlay),
                                     "-run=^TestOpsReadOnlyWrites$/^submitAllocation$","./tests/integration"],
                                    cwd=ROOT,capture_output=True,text=True,timeout=100)
            if result.returncode != 1 or "--- FAIL: TestOpsReadOnlyWrites" not in result.stdout or expected not in result.stdout:
                raise ValueError("missing expected test failure for "+key)
            print("detected",key)


if __name__ == "__main__":
    main()

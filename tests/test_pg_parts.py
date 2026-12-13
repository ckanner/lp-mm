from contextlib import redirect_stdout
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts import pg_parts as pg


ROOT = Path(__file__).resolve().parents[1]
REVISION = "a" * 40


class TestPostgresParts(unittest.TestCase):
    def test_full_plan_splits_once_in_the_original_order(self):
        all_cases, migrations = pg.plan("all")
        first, changes = pg.plan("odd")
        second, no_changes = pg.plan("even")
        self.assertEqual((first, second), (all_cases[::2], all_cases[1::2]))
        self.assertEqual((changes, no_changes), (migrations, ()))
        self.assertTrue(set(first).isdisjoint(second))
        for packet, file, before, after, target in all_cases:
            source = (ROOT / "backend" / packet / file).read_text()
            self.assertEqual(source.count(before), 1, (file, target, before))
            self.assertNotEqual(before, after)
        for name, before, after, target, _ in migrations:
            source = (ROOT / "backend/db/migrations" / (name + ".sql")).read_text()
            self.assertEqual(source.count(before), 1, (name, target))
            self.assertNotEqual(before, after)

    def test_only_a_complete_run_can_emit_receipts(self):
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()):
            out = Path(directory) / "outputs"
            seen = []
            plan, migrations = pg.plan("all")
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(pg.mutate_postgres, "probe", lambda *args: seen.append(args)), \
                    patch.object(pg.probe_budget, "main", return_value=migrations) as budget:
                pg.run("all")
                self.assertFalse(out.exists())
                self.assertEqual(tuple(seen), plan)
                self.assertEqual(budget.call_count, 1)
                seen.clear()
                pg.run("even")
                pg.run("odd")
                self.assertEqual(budget.call_count, 2)
                self.assertEqual(tuple(seen), plan[1::2] + plan[::2])
                receipts = dict(line.split("=") for line in out.read_text().splitlines())
                self.assertEqual(set(receipts), {"odd", "even"})
                with patch.dict(os.environ, ODD=receipts["odd"], EVEN=receipts["even"]):
                    pg.main(["verify"])
            self.assertNotIn("Test", out.read_text())
            for wrong in ({"odd": receipts["odd"]}, {"even": receipts["even"]},
                          {**receipts, "odd": receipts["even"]}, {**receipts, "even": ""},
                          {**receipts, "odd": pg.digest(REVISION, "odd", plan[2::2], migrations)},
                          {**receipts, "odd": pg.digest(REVISION, "odd", plan[::2], migrations[:-1])},
                          {**receipts, "even": pg.digest(REVISION, "even", plan[1::2][::-1], ())}):
                with self.assertRaises(ValueError):
                    pg.check(REVISION, wrong)
            for sha in ("b" * 40, "", "a" * 39):
                with self.assertRaises(ValueError):
                    pg.check(sha, receipts)

    def test_incomplete_or_failed_part_has_no_receipt(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "outputs"
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(pg.mutate_postgres, "probe", side_effect=ValueError) as exercise, \
                    patch.object(pg.probe_budget, "main", return_value=()) as budget:
                for part in ("odd", "even", "all"):
                    with self.assertRaises(ValueError):
                        pg.run(part)
                budget.assert_not_called()
                exercise.side_effect = None
                with self.assertRaises(ValueError):
                    pg.run("odd")
                budget.side_effect = RuntimeError
                with self.assertRaises(RuntimeError):
                    pg.run("odd")
                self.assertFalse(out.exists())

    def test_invalid_commands_and_empty_or_duplicate_inventories_fail(self):
        for args in ([], ["odd", "even"], [""], ["missing"]):
            with self.assertRaises(ValueError):
                pg.main(args)
        case = pg.plan("all")[0][0]
        for invalid in ((), (case,), (case, case)):
            with patch.object(pg.mutate_postgres, "register", lambda emit: [emit(*row) for row in invalid]):
                with self.assertRaises(ValueError):
                    pg.plan("odd")
        with patch.object(pg.mutate_postgres, "pair_and_expiry", lambda emit: None):
            with self.assertRaisesRegex(ValueError, "inventory changed"):
                pg.plan("all")
        with patch.object(pg, "EXPECTED", (len(pg.plan("all")[0]) - 1, len(pg.probe_budget.CASES))):
            with self.assertRaisesRegex(ValueError, "inventory changed"):
                pg.plan("odd")
        with patch.object(pg.probe_budget, "CASES", ()):
            with self.assertRaises(ValueError):
                pg.plan("even")

    def test_workflow_requires_both_parts_and_local_default_runs_everything(self):
        workflow = (ROOT / ".github/workflows/quality.yml").read_text()
        block = workflow.split("\n  pg-tests:\n", 1)[1].split("\n  web:\n", 1)[0]
        for line in (
            "fail-fast: false", "part: [odd, even]", 'run: sh scripts/check_postgres.sh "$PART"',
            "name: postgres-${{ matrix.part }}-${{ github.sha }}-${{ github.run_attempt }}",
            "  postgres:\n    needs: pg-tests", 'if: ${{ always() }}', 'run: test "$RESULT" = success',
            "run: python3 -B scripts/pg_parts.py verify",
        ):
            self.assertIn(line, block)
        for part in pg.PARTS:
            self.assertIn(part + ": ${{ steps.verify.outputs." + part + " }}", block)
            self.assertIn(part.upper() + ": ${{ needs.pg-tests.outputs." + part + " }}", block)
        self.assertNotIn("continue-on-error", block)
        script = ROOT / "scripts/check_postgres.sh"
        self.assertIn('set -- all', script.read_text())
        for args in (["verify"], ["odd", "even"], ["unknown"]):
            result = subprocess.run(["sh", str(script), *args], capture_output=True, text=True, check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("expected no arguments", result.stderr)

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
        self.assertEqual(pg.PARTS, ("first", "second", "third"))
        lanes = [pg.plan(part) for part in pg.PARTS]
        self.assertEqual([x[0] for x in lanes], [all_cases[i::3] for i in range(3)])
        self.assertEqual([x[1] for x in lanes], [migrations, (), ()])
        covered = [case for cases, _ in lanes for case in cases]
        self.assertEqual(len(set(covered)), len(covered))
        self.assertCountEqual(covered, all_cases)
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
                pg.run("third")
                pg.run("first")
                pg.run("second")
                self.assertEqual(budget.call_count, 2)
                self.assertEqual(tuple(seen), plan[2::3] + plan[::3] + plan[1::3])
                receipts = dict(line.split("=") for line in out.read_text().splitlines())
                self.assertEqual(set(receipts), {"first", "second", "third"})
                with patch.dict(os.environ, FIRST=receipts["first"], SECOND=receipts["second"], THIRD=receipts["third"]):
                    pg.main(["verify"])
            self.assertNotIn("Test", out.read_text())
            for i, part in enumerate(pg.PARTS):
                subset, changes = plan[i::3], migrations if i == 0 else ()
                for wrong in ({k: v for k, v in receipts.items() if k != part},
                              {**receipts, part: ""},
                              {**receipts, part: receipts[pg.PARTS[(i+1) % 3]]},
                              {**receipts, part: pg.digest(REVISION, part, subset[1:], changes)},
                              {**receipts, part: pg.digest(REVISION, part, subset[::-1], changes)}):
                    with self.subTest(part=part), self.assertRaises(ValueError):
                        pg.check(REVISION, wrong)
            for wrong in ({**receipts, "odd": receipts["first"]},
                          {**receipts, "first": pg.digest(REVISION, "first", plan[::3], migrations[:-1])},
                          {**receipts, "second": pg.digest(REVISION, "second", plan[1::3], migrations)}):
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
                for part in (*pg.PARTS, "all"):
                    with self.assertRaises(ValueError):
                        pg.run(part)
                budget.assert_not_called()
                exercise.side_effect = None
                with self.assertRaises(ValueError):
                    pg.run("first")
                budget.side_effect = RuntimeError
                with self.assertRaises(RuntimeError):
                    pg.run("first")
                self.assertFalse(out.exists())

    def test_invalid_commands_and_empty_or_duplicate_inventories_fail(self):
        for args in ([], ["odd", "even"], [""], ["missing"]):
            with self.assertRaises(ValueError):
                pg.main(args)
        case = pg.plan("all")[0][0]
        for invalid in ((), (case,), (case, case)):
            with patch.object(pg.mutate_postgres, "register", lambda emit: [emit(*row) for row in invalid]):
                with self.assertRaises(ValueError):
                    pg.plan("first")
        with patch.object(pg.mutate_postgres, "pair_and_expiry", lambda emit: None):
            with self.assertRaisesRegex(ValueError, "inventory changed"):
                pg.plan("all")
        with patch.object(pg, "EXPECTED", (len(pg.plan("all")[0]) - 1, len(pg.probe_budget.CASES))):
            with self.assertRaisesRegex(ValueError, "inventory changed"):
                pg.plan("first")
        with patch.object(pg.probe_budget, "CASES", ()):
            with self.assertRaises(ValueError):
                pg.plan("second")

    def test_workflow_requires_all_parts_and_local_default_runs_everything(self):
        workflow = (ROOT / ".github/workflows/quality.yml").read_text()
        block = workflow.split("\n  pg-tests:\n", 1)[1].split("\n  web:\n", 1)[0]
        for line in (
            "fail-fast: false", "timeout-minutes: 50", "part: [first, second, third]", 'run: sh scripts/check_postgres.sh "$PART"',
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
        for args in (["verify"], ["odd"], ["even"], ["first", "third"], ["unknown"]):
            result = subprocess.run(["sh", str(script), *args], capture_output=True, text=True, check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("expected no arguments", result.stderr)

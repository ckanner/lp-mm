from contextlib import redirect_stdout
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts import parts, pg_parts as pg


ROOT = Path(__file__).resolve().parents[1]
REVISION = "a" * 40


class TestPostgresParts(unittest.TestCase):
    def setUp(self):
        patcher = patch.object(pg.mutate_go, "baseline")
        self.baseline = patcher.start()
        self.addCleanup(patcher.stop)

    def test_no_fault_is_tried_before_its_tests_pass_without_one(self):
        overlays, migrations = pg.plan("second")
        with patch.object(pg.mutate_postgres, "probe") as probe, patch.object(pg.probe_budget, "main") as budget:
            self.baseline.side_effect = ValueError("without a fault")
            with self.assertRaisesRegex(ValueError, "without a fault"):
                pg.run("second")
            probe.assert_not_called()
            budget.assert_not_called()
        self.baseline.assert_called_once_with([(*case, "tests/integration") for case in overlays])
        # The migrations have a program of their own, and the same rule.
        names = sorted({case[3] for case in migrations})
        done = [f"    --- PASS: {name} (0.00s)" for name in names]
        for lines, code, missing in ((done[1:], 0, names[0]), (done, 1, ""), ([line.replace("PASS", "FAIL") for line in done], 1, names[-1])):
            answers = [subprocess.CompletedProcess([], 0), subprocess.CompletedProcess([], code, "\n".join(lines), "")]
            with self.subTest(code=code, missing=missing), patch.object(pg.probe_budget.subprocess, "run", side_effect=answers) as run, \
                    self.assertRaisesRegex(ValueError, "do not pass without a fault: .*" + missing):
                pg.probe_budget.main(migrations)
            self.assertEqual(run.call_count, 2)
            self.assertIn("-test.v", run.call_args.args[0])

    def test_full_plan_splits_once_in_the_original_order(self):
        all_cases, migrations = pg.plan("all")
        self.assertEqual(pg.PARTS, ("first", "second", "third", "fourth", "fifth", "sixth",
                                    "seventh", "eighth", "ninth", "tenth", "eleventh", "twelfth",
                                    "thirteenth", "fourteenth", "fifteenth", "sixteenth"))
        lanes = [pg.plan(part) for part in pg.PARTS]
        for kind, whole in enumerate((all_cases, migrations)):
            self.assertEqual([x[kind] for x in lanes], [whole[i::16] for i in range(16)])
            covered = [case for lane in lanes for case in lane[kind]]
            self.assertEqual(len(set(covered)), len(covered))
            self.assertCountEqual(covered, whole)
            sizes = [len(lane[kind]) for lane in lanes]
            self.assertLessEqual(max(sizes) - min(sizes), 1)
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
            seen, applied = [], []
            plan, migrations = pg.plan("all")
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(pg.mutate_postgres, "probe", lambda *args: seen.append(args)), \
                    patch.object(pg.probe_budget, "main", lambda cases: applied.extend(cases) or cases):
                pg.run("all")
                self.assertFalse(out.exists())
                self.assertEqual((tuple(seen), tuple(applied)), (plan, migrations))
                seen.clear()
                applied.clear()
                for part in reversed(pg.PARTS):
                    pg.run(part)
                self.assertCountEqual(seen, plan)
                self.assertCountEqual(applied, migrations)
                for name in pg.SUITES:
                    parts.emit(name, pg.suite({"integration"}))
                receipts = dict(line.split("=") for line in out.read_text().splitlines())
                self.assertEqual(set(receipts), {*pg.SUITES, *pg.PARTS})
                with patch.dict(os.environ, {part.upper(): value for part, value in receipts.items()}):
                    pg.main(["verify"])
                    with patch.dict(os.environ, FOURTH=""), self.assertRaisesRegex(ValueError, "fourth"):
                        pg.main(["verify"])
                    with patch.object(pg, "EXPECTED", (len(plan) + 1, len(migrations))), \
                            self.assertRaisesRegex(ValueError, "inventory changed"):
                        pg.main(["verify"])
            self.assertNotIn("Test", out.read_text())
            work = pg.expected()
            parts.check(REVISION, receipts, work)
            for i, part in enumerate(pg.PARTS):
                subset, changes = plan[i::16], migrations[i::16]
                for wrong in ({k: v for k, v in receipts.items() if k != part},
                              {**receipts, part: ""},
                              {**receipts, part: receipts[pg.PARTS[(i + 1) % 16]]},
                              {**receipts, part: parts.digest("b" * 40, part, subset, changes)},
                              {**receipts, part: parts.digest(REVISION, part, subset[1:], changes)},
                              {**receipts, part: parts.digest(REVISION, part, subset[::-1], changes)},
                              {**receipts, part: parts.digest(REVISION, part, subset, changes[:-1])},
                              {**receipts, part: parts.digest(REVISION, part, subset, migrations)}):
                    with self.subTest(part=part), self.assertRaises(ValueError):
                        parts.check(REVISION, wrong, work)
            names = pg.suite({"integration"})
            with self.assertRaises(ValueError):
                parts.check(REVISION, {**receipts, "odd": receipts["first"]}, work)
            self.assertEqual(pg.SUITES, ("suite", "repeat", "again"))
            for i, name in enumerate(pg.SUITES):
                # One run may not sign for another one either.
                for wrong in ({k: v for k, v in receipts.items() if k != name},
                              {**receipts, name: ""},
                              {**receipts, name: receipts[pg.SUITES[(i + 1) % 3]]},
                              {**receipts, name: parts.digest(REVISION, name, names[1:])}):
                    with self.subTest(suite=name), self.assertRaises(ValueError):
                        parts.check(REVISION, wrong, work)
            for sha in ("b" * 40, "", "a" * 39):
                with self.assertRaises(ValueError):
                    parts.check(sha, receipts, work)

    def test_the_suite_must_have_run_every_test_of_this_checkout(self):
        names = pg.suite({"integration"})
        self.assertIn("TestLastCapacityUnderContention", names)
        restarts = set(pg.suite({"integration", "pgrestart"})) - set(names)
        self.assertIn("TestPostgresCrashAndReplay", restarts)
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()):
            root = Path(directory)
            for folder in ("backend/artifacts/integration", "backend/tests/integration"):
                (root / folder).mkdir(parents=True)
            source = "//go:build integration\n\npackage integration\n\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n"
            test, log = root / "backend/tests/integration/a_test.go", root / "backend/artifacts/integration/replay.log"
            test.write_text(source)
            out = root / "outputs"
            env = {"GITHUB_OUTPUT": str(out), "GITHUB_SHA": REVISION, "LPMM_TEST_PG_BIN": ""}
            with patch.object(pg, "ROOT", root), patch.dict(os.environ, env):
                for text in ("", "--- PASS: TestOne (0.1s)\n", "--- PASS: TestOne (0.1s)\n    --- PASS: TestTwo (0.1s)\n",
                             "--- PASS: TestOne (0.1s)\n--- FAIL: TestTwo (0.1s)\n",
                             "--- PASS: TestOne (0.1s)\n--- PASS: TestTwo (0.1s)\n--- PASS: TestTwo (0.1s)\n",
                             "--- PASS: TestOne (0.1s)\n--- PASS: TestTwo (0.1s)\n--- PASS: TestOld (0.1s)\n"):
                    log.write_text(text)
                    with self.subTest(log=text), self.assertRaisesRegex(ValueError, "incomplete suite"):
                        pg.main(["repeat"])
                self.assertFalse(out.exists())
                log.write_text("--- PASS: TestTwo (0.1s)\n    --- PASS: TestTwo/a (0.1s)\n--- PASS: TestOne (0.1s)\n")
                for name in pg.SUITES:
                    out.unlink(missing_ok=True)
                    pg.main([name])
                    self.assertEqual(out.read_text(), name + "=" + parts.digest(REVISION, name, ("TestOne", "TestTwo")) + "\n")
                for text in (source.replace("integration\n", "integration || other\n", 1), source.split("\n", 1)[1],
                             source.replace("TestTwo", "TestOne"), source.replace("TestOne", "One").replace("TestTwo", "Two")):
                    test.write_text(text)
                    with self.subTest(source=text), self.assertRaises(ValueError):
                        pg.suite({"integration"})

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
        self.assertEqual(pg.probe_budget.main(()), ())

    def test_workflow_requires_all_parts_and_local_default_runs_everything(self):
        workflow = (ROOT / ".github/workflows/quality.yml").read_text()
        block = workflow.split("\n  pg-tests:\n", 1)[1].split("\n  web:\n", 1)[0]
        for line in (
            "fail-fast: false", "timeout-minutes: 40", "part: [" + ", ".join((*pg.SUITES, *pg.PARTS)) + "]",
            'run: sh scripts/check_postgres.sh "$PART"',
            "name: postgres-${{ matrix.part }}-${{ github.sha }}-${{ github.run_attempt }}",
            "  postgres:\n    needs: pg-tests", 'if: ${{ always() }}', "RESULT: ${{ needs.pg-tests.result }}",
            "run: python3 -B scripts/pg_parts.py verify",
        ):
            self.assertIn(line, block)
        for part in (*pg.SUITES, *pg.PARTS):
            self.assertIn(part + ": ${{ steps.verify.outputs." + part + " }}", block)
            self.assertIn(part.upper() + ": ${{ needs.pg-tests.outputs." + part + " }}", block)
        self.assertNotIn("continue-on-error", block)
        # No step of the gate may be switched off. Only the archive has a condition.
        checks, gate = block.split("\n  postgres:\n", 1)
        self.assertEqual((checks.count("if: "), checks.count("if: always()")), (1, 1))
        self.assertEqual((gate.count("if: "), gate.count("if: ${{ always() }}")), (1, 1))
        gate = block.split("Require all database jobs to pass", 1)[1].split("run: ", 1)[1].splitlines()[0]
        for result in ("success", "failure", "skipped", "cancelled", ""):
            done = subprocess.run(["sh", "-c", gate], env={"RESULT": result}, check=False)
            self.assertEqual(done.returncode == 0, result == "success", result)
        script = ROOT / "scripts/check_postgres.sh"
        text = script.read_text()
        self.assertIn('set -- all', text)
        # The suite signs only after its last check, and only the full local
        # run continues with the mutations.
        end = "sh scripts/check_ops.sh\n# Last, so that a receipt stands for everything above.\n" \
              "python3 -B scripts/pg_parts.py \"$suite\"\nif [ \"$1\" = all ]; then\n  mutate all\nfi\n"
        self.assertTrue(text.endswith(end))
        self.assertIn("  all) suite=suite ;;\n  suite|repeat|again) suite=$1 ;;\n", text)
        # Nothing else would notice if one of these steps disappeared.
        for step in (
            "go test -count=1 -race -tags=integration -run '^TestSignalStorage$' -v ./internal/bootstrap",
            "grep -q '^--- PASS: TestSignalStorage '",
            # Its two go test commands are fixed in test_pg_suite.py.
            'if ! python3 -B scripts/pg_suite.py "$tags"; then\n  cat "$out/replay.log" >&2\n  exit 1\nfi\n',
            "if grep -q -- '--- SKIP:' \"$out/replay.log\"; then",
            "for test in TestLastCapacityUnderContention ",
            '  grep "PASS: $test " "$out/replay.log"\ndone\n',
            "if grep -q 'LOCAL_MONITOR ' \"$out/replay.log\"; then",
            'python3 -B scripts/monitor_drill.py >"$out/monitor.json"',
            'grep -F "PASS: TestSpotContract/$source/$test " "$out/replay.log"',
            'grep -F "PASS: Test${venue}Contract/$test " "$out/replay.log"',
            'if [ "$tags" = integration,pgrestart ]; then',
        ):
            self.assertEqual(text.count(step), 1, step)
        self.assertIn("\nset -eu\n", text)
        # Each part of the workflow is a word that the script takes.
        self.assertIn("  1:" + "|1:".join((*pg.SUITES, *pg.PARTS)) + ") ;;\n", text)
        for args in (["verify"], ["odd"], ["all"], [""], ["first", "third"], ["seventeenth"]):
            result = subprocess.run(["sh", str(script), *args], capture_output=True, text=True, check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("expected no arguments", result.stderr)

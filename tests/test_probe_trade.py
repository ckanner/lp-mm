"""Probe scheduling checks use disposable local trees, no package install or Vitest required."""
import io
import json
import os
import subprocess
import tempfile
import unittest
from collections import Counter
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from threading import Barrier
from unittest.mock import patch

from scripts import probe_trade as probes


A = ("price.ts", "one", "changed1", "a.test.ts", "首档")
B = ("price.ts", "two", "changed2", "b.test.ts", "次档")
C = ("price.ts", "three", "changed3", "b.test.ts", "尾档")
CASES = [A, B, A, C]  # Same source, repeated full case, interleaved test files.
SOURCE = "one two three"
MODULE = "packages/trading/src/price.ts"


REVISION = "a" * 40
KNOWN = [
    ('Dealer.tsx', 'trade.clear();', 2),
    ('packages/operations/src/queries.ts', 'if (request.signal.aborted) return;', 2),
    ('apps/ops/src/live/transactions.ts', 'access.profile.role === "operator"', 2),
    ('apps/platform/src/live/DealerHost.tsx', 'if (signal.aborted) return;', 2),
    ('apps/ops/src/live/BankResult.tsx', 'remaining > 0', 2),
    ('apps/ops/src/live/reconChecks.ts', '!row.observed', 4),
    ('apps/ops/src/live/reconChecks.ts', 'row.difference !== null,', 2),
    ('apps/ops/src/live/MovementsPanel.tsx', 'reads.push(page.asOf);', 2),
    ('apps/ops/src/live/transactions.ts', 'audit.resourceId === row.id', 2),
    ('packages/operations/src/Trace.tsx', 'setByOrder(false);', 2),
    ('packages/wallet/src/session.ts', 'peers?.postMessage("changed");', 3),
]


class TestWebParts(unittest.TestCase):
    def test_all_parts_cover_the_list_once_and_keep_test_files_whole(self):
        lanes = [probes.plan(part) for part in probes.PARTS]
        self.assertEqual(probes.PARTS, ("first", "second", "third", "fourth"))
        self.assertEqual(Counter(case for lane in lanes for case in lane), Counter(probes.CASES))
        self.assertEqual(sum(map(len, lanes)), probes.EXPECTED)
        files = [file for lane in lanes for file in {case[3] for case in lane}]
        self.assertEqual(len(files), len(set(files)))
        self.assertLess(max(map(len, lanes)) - min(map(len, lanes)), 60)

    def test_changed_inventory_or_broken_partition_is_refused(self):
        for cases in (probes.CASES[1:], [*probes.CASES, probes.CASES[0]], []):
            with patch.object(probes, "CASES", cases), self.assertRaisesRegex(ValueError, "inventory changed"):
                probes.plan("first")
        with patch.object(probes, "partition", return_value=[[0], [1]]), self.assertRaisesRegex(ValueError, "incomplete"):
            probes.plan("first")

    def test_new_code_cannot_move_a_mutation_to_another_place(self):
        # Only the first match is changed. A second one, added earlier in the
        # file, would silently test something else. These were reviewed.
        web, several = Path(__file__).resolve().parents[1] / "web", Counter()
        for module, old, *_ in probes.CASES:
            path = web / module if "/" in module else web / "packages/trading/src" / module
            count = path.read_text(encoding="utf-8").count(old)
            self.assertGreater(count, 0, (module, old))
            if count > 1:
                several[module, old, count] += 1
        self.assertEqual(several, Counter(KNOWN), "复核反例位置，尽量改成唯一")

    def test_only_complete_parts_satisfy_the_gate(self):
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()):
            base = Path(directory)
            (base / "node_modules/.bin").mkdir(parents=True)
            (base / "node_modules/.bin/vitest").touch()
            out, seen = base / "outputs", []

            def execute(_base, _vitest, cases, _jobs):
                seen.extend(cases)
                return [{"rejected": True}]

            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(Path, "cwd", return_value=base), patch.object(probes, "execute", execute):
                probes.main([])
                self.assertFalse(out.exists())
                self.assertEqual(seen, list(probes.CASES))
                seen.clear()
                for part in reversed(probes.PARTS):
                    probes.main(["--jobs", "2", part])
                self.assertEqual(Counter(seen), Counter(probes.CASES))
                receipts = dict(line.split("=") for line in out.read_text().splitlines())
                self.assertEqual(set(receipts), set(probes.PARTS))
                with patch.dict(os.environ, {part.upper(): value for part, value in receipts.items()}):
                    probes.main(["verify"])
                    for change in ({"SECOND": ""}, {"SECOND": receipts["first"]}, {"GITHUB_SHA": "b" * 40}):
                        with self.subTest(change=change), patch.dict(os.environ, change), self.assertRaises(ValueError):
                            probes.main(["verify"])
                    with patch.object(probes, "CASES", probes.CASES[::-1]), self.assertRaises(ValueError):
                        probes.main(["verify"])
                out.unlink()
                with patch.object(probes, "execute", return_value=[{"rejected": False}]), self.assertRaises(SystemExit):
                    probes.main(["first"])
                self.assertFalse(out.exists())

    def test_workflow_requires_all_parts(self):
        workflow = (Path(__file__).resolve().parents[1] / ".github/workflows/quality.yml").read_text()
        block = workflow.split("\n  web-probes:\n", 1)[1].split("\n  web-engines:\n", 1)[0]
        gate, jobs = block.split("\n  web-mutations:\n", 1)
        for line in ("    needs: web-mutations\n    if: ${{ always() }}", "RESULT: ${{ needs.web-mutations.result }}",
                     "run: python3 -B scripts/probe_trade.py verify"):
            self.assertIn(line, gate)
        for line in ("name: web-probes-${{ matrix.part }}\n", "timeout-minutes: 40", "fail-fast: false",
                     "part: [" + ", ".join(probes.PARTS) + "]", "PART: ${{ matrix.part }}",
                     'run: python3 -B ../scripts/probe_trade.py --jobs 2 "$PART"'):
            self.assertIn(line, jobs)
        for part in probes.PARTS:
            self.assertIn(part.upper() + ": ${{ needs.web-mutations.outputs." + part + " }}", gate)
            self.assertIn(part + ": ${{ steps.verify.outputs." + part + " }}", jobs)
        self.assertNotIn("continue-on-error", block)
        self.assertEqual((gate.count("if: "), jobs.count("if: "), jobs.count("if: always()")), (1, 1, 1))
        command = gate.split("Require all mutation jobs to pass", 1)[1].split("run: ", 1)[1].splitlines()[0]
        for result in ("success", "failure", "skipped", "cancelled", ""):
            done = subprocess.run(["sh", "-c", command], env={"RESULT": result}, check=False)
            self.assertEqual(done.returncode == 0, result == "success", result)


class TestTradeProbes(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.web = self.root / "web"
        for name in ("test", "apps/ops/node_modules/@lpmm", "packages/trading/src",
                     "node_modules/.bin", "node_modules/.vite", "artifacts/unit", "scripts"):
            (self.web / name).mkdir(parents=True)
        for name in ("package.json", "vitest.unit.config.ts", "vitest.site.config.mjs", "tsconfig.json",
                     "node_modules/.bin/vitest"):
            (self.web / name).touch()
        (self.web / MODULE).write_text(SOURCE)
        (self.web / "apps/ops/node_modules/@lpmm/trading").symlink_to(self.web / "packages/trading")
        self.report = self.web / "artifacts/unit/trade-probes.json"
        self.report.write_text("stale")
        self.enterContext(patch.object(probes, "CASES", CASES))
        self.cwd = self.enterContext(patch.object(Path, "cwd", return_value=self.root))
        self.enterContext(redirect_stdout(io.StringIO()))

    def tearDown(self):
        self.assertFalse(list(self.root.glob("mutation-*")))
        self.assertEqual((self.web / MODULE).read_text(), SOURCE)

    def test_same_original_order_two_isolated_writers_and_global_baseline_barrier(self):
        for jobs in (1, 2):
            events = []
            gate = Barrier(jobs, timeout=5)
            # Exercise a symlinked checkout on Linux as well as macOS /var.
            alias = self.root / f"alias-{jobs}"
            alias.symlink_to(self.web if jobs == 2 else self.root, target_is_directory=True)
            self.cwd.return_value = alias

            def run(_, root, test):
                linked = root / "apps/ops/node_modules/@lpmm/trading/src/price.ts"
                self.assertEqual(linked.resolve(), root / MODULE)
                self.assertFalse((root / "node_modules/.vite").is_symlink())
                content = linked.read_text()
                events.append((root, test, content))
                gate.wait()
                self.assertEqual(linked.read_text(), content)
                if content == SOURCE:
                    return 0, []
                titles = {SOURCE.replace(old, new): expected for _, old, new, file, expected in CASES if file == test}
                return 1, [titles[content]]

            with patch.object(probes, "run", run):
                probes.main([] if jobs == 1 else ["--jobs", "2"])
            self.assertEqual(len({root for root, _, _ in events}), jobs)
            self.assertEqual(len({(root, test) for root, test, _ in events}), 2)
            self.assertCountEqual([(test, text) for _, test, text in events[:2]],
                                  [(A[3], SOURCE), (B[3], SOURCE)])
            self.assertCountEqual([(test, text) for _, test, text in events[2:]],
                                  [(test, SOURCE.replace(old, new)) for _, old, new, test, _ in CASES])
            expected = [dict(module=module, mutation=old, failed=[title], rejected=True)
                        for module, old, _, _, title in CASES]
            self.assertEqual(self.report.read_text(), json.dumps(expected, ensure_ascii=False, indent=2) + "\n")
            self.assertEqual(list(self.web.glob("artifacts/unit/*")), [self.report])

    def test_malformed_schedule_is_rejected_before_workers_start(self):
        for plan in ([], [[0, 2], [1]], [[0, 2], [1, 1]], [[0, 2], [1, 4]], [[0, 1], [2, 3]],
                     [[False, 2], [1, 3]], [[0, 1, 2, 3]]):
            with self.subTest(plan=plan), patch.object(probes, "partition", return_value=plan), \
                    patch.object(probes, "run") as run, self.assertRaises(RuntimeError):
                probes.main(["--jobs", "2"])
            run.assert_not_called()
            self.assertFalse(self.report.exists())

    def test_failed_second_submission_cancels_queued_work_and_clears_stale_report(self):
        with patch.object(probes, "ThreadPoolExecutor") as pool, patch.object(probes, "run") as run:
            submit = pool.return_value.__enter__.return_value.submit
            submit.side_effect = [object(), RuntimeError("schedule failed")]
            with self.assertRaisesRegex(RuntimeError, "schedule failed"):
                probes.main(["--jobs", "2"])
            worker, root, queue = submit.call_args_list[0].args
            self.assertEqual(worker(root, queue), [])
            run.assert_not_called()
            self.assertFalse(self.report.exists())

    def test_baseline_failure_or_missing_confirmation_stops_both_lanes(self):
        for response in ((1, []), (0, ["failed"]), RuntimeError("missing tests.json")):
            gate = Barrier(2, timeout=5)

            def run(_, root, test):
                self.assertEqual((root / MODULE).read_text(), SOURCE)
                gate.wait()
                if test == A[3]:
                    return 0, []
                if isinstance(response, Exception):
                    raise response
                return response

            with patch.object(probes, "run", run), self.assertRaises(RuntimeError) as error:
                probes.main(["--jobs", "2"])
            if not isinstance(response, Exception):
                code, failed = response
                self.assertEqual(str(error.exception),
                                 f"原始测试失败 {B[3]} exit={code} failed={json.dumps(failed)}")
            self.assertFalse(self.report.exists())
        for rows in ([A[3]], [A[3], A[3]]):
            with patch.object(probes, "phase", return_value=rows) as phase, self.assertRaises(RuntimeError):
                probes.main(["--jobs", "2"])
            self.assertEqual(phase.call_count, 1)

    def test_missing_duplicate_relabelled_or_malformed_results_cannot_publish(self):
        valid = [(i, case, 1, [case[-1]]) for i, case in enumerate(CASES)]
        for bad in (valid[:-1], valid + valid[:1], [valid[2]], [(4, A, 1, ["首档"])],
                    [(-1, A, 1, ["首档"])], [(False, A, 1, ["首档"])],
                    [(0, (*A[:2], "other", *A[3:]), 1, ["首档"])],
                    [(0, A, True, ["首档"])], [(0, A, 1, "首档")], [(0, A, 1, [1])]):
            rows = bad if len(bad) > 1 else bad + valid[1:]
            with self.subTest(rows=rows), patch.object(probes, "phase", side_effect=[[A[3], B[3]], rows]), \
                    self.assertRaises(RuntimeError):
                probes.main(["--jobs", "2"])
            self.assertFalse(self.report.exists())

    def test_worker_exception_restores_source_and_does_not_publish(self):
        def fail(*_):
            raise subprocess.TimeoutExpired("vitest", 90)

        with patch.object(probes, "run", fail), self.assertRaises(subprocess.TimeoutExpired):
            probes.mutate(None, self.web, 0, A)
        self.assertEqual((self.web / MODULE).read_text(), SOURCE)
        with patch.object(probes, "run", return_value=(0, [])), \
                patch.object(probes, "mutate", side_effect=fail), self.assertRaises(subprocess.TimeoutExpired):
            probes.main(["--jobs", "2"])
        self.assertFalse(self.report.exists())

    def test_survivor_or_infrastructure_exit_with_failed_title_keeps_full_report_but_fails(self):
        responses = [(0, []), (0, []), (0, []), (2, [B[-1]]), (1, [A[-1]]), (1, ["其他"])]
        with patch.object(probes, "run", side_effect=responses), self.assertRaises(SystemExit) as err:
            probes.main([])
        self.assertTrue(err.exception.code)
        self.assertEqual([item["rejected"] for item in json.loads(self.report.read_text())],
                         [False, False, True, False])

    def test_no_empty_run_invalid_job_count_or_moved_marker(self):
        for args in (["--jobs", "0"], ["--jobs", "3"], ["fifth"], ["first", "second"]):
            with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as err:
                probes.main(args)
            self.assertEqual(err.exception.code, 2)
        for cases in ([], [("price.ts", "missing", *A[2:])], [("price.ts", "one", "one", *A[3:])], [(*A[:4], "")]):
            with patch.object(probes, "CASES", cases), patch.object(probes, "run", return_value=(0, [])), \
                    self.assertRaises(RuntimeError):
                probes.main(["--jobs", "2"])
            self.assertFalse(self.report.exists())

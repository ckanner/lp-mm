from contextlib import redirect_stdout
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from scripts import go_parts as go, parts


ROOT = Path(__file__).resolve().parents[1]
REVISION = "a" * 40


class TestGoParts(unittest.TestCase):
    def setUp(self):
        self.plan = go.plan("all")
        patcher = patch.object(go.mutate_go, "baseline")
        self.baseline = patcher.start()
        self.addCleanup(patcher.stop)

    def test_parts_cover_both_scripts_once(self):
        self.assertEqual(go.PARTS, ("first", "second", "third", "fourth", "fifth", "sixth", "seventh", "eighth"))
        self.assertEqual(len(self.plan), sum(go.EXPECTED))
        self.assertEqual(self.plan[go.EXPECTED[0]][1], "routing.go")
        lanes = [go.plan(part) for part in go.PARTS]
        self.assertEqual(lanes, [self.plan[i::8] for i in range(8)])
        covered = [case for lane in lanes for case in lane]
        self.assertEqual(len(set(covered)), len(covered))
        self.assertCountEqual(covered, self.plan)

    def test_registration_records_exactly_what_the_scripts_run(self):
        # The recorder must not stay behind, and no argument may be dropped.
        for module, size in ((go.mutate_go, go.EXPECTED[0]), (go.mutate_routing, go.EXPECTED[1])):
            with patch.object(module, "detect") as detect:
                self.assertEqual(len(go.registered(module)), size)
                detect.assert_not_called()
                self.assertIs(module.detect, detect)
                module.main()
                self.assertEqual([(*call.args, call.kwargs.get("suite")) for call in detect.call_args_list],
                                 go.registered(module))
        self.assertTrue(any(case[-1] for case in self.plan))

    def test_only_complete_parts_satisfy_the_gate(self):
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()):
            out, seen = Path(directory) / "outputs", []
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(go.mutate_go, "detect", lambda *args, suite: seen.append((*args, suite))):
                go.main(["all"])
                self.assertFalse(out.exists())
                self.assertEqual(tuple(seen), self.plan)
                seen.clear()
                for part in reversed(go.PARTS):
                    go.main([part])
                self.assertCountEqual(seen, self.plan)
                receipts = dict(line.split("=") for line in out.read_text().splitlines())
                with patch.dict(os.environ, {part.upper(): value for part, value in receipts.items()}):
                    go.main(["verify"])
                    for change in ({"THIRD": ""}, {"THIRD": receipts["first"]}, {"GITHUB_SHA": "b" * 40}):
                        with self.subTest(change=change), patch.dict(os.environ, change), self.assertRaises(ValueError):
                            go.main(["verify"])
                    # A different list with the same size still fails.
                    with patch.object(go.mutate_go, "AMOUNT", go.mutate_go.AMOUNT[::-1]), self.assertRaises(ValueError):
                        go.main(["verify"])
            work = {part: (go.plan(part),) for part in go.PARTS}
            parts.check(REVISION, receipts, work)
            # Rerunning one failed job adds the same receipt to the retained ones.
            out.unlink()
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION), \
                    patch.object(go.mutate_go, "detect"):
                go.main(["third"])
            again = dict(line.split("=") for line in out.read_text().splitlines())
            parts.check(REVISION, {**{k: v for k, v in receipts.items() if k != "third"}, **again}, work)
            for i, part in enumerate(go.PARTS):
                subset = self.plan[i::8]
                for wrong in ({k: v for k, v in receipts.items() if k != part}, {**receipts, "odd": receipts[part]},
                              {**receipts, part: receipts[go.PARTS[(i + 1) % 8]]},
                              {**receipts, part: parts.digest(REVISION, part, subset[1:])},
                              {**receipts, part: parts.digest(REVISION, part, (*subset, subset[0]))},
                              {**receipts, part: parts.digest("b" * 40, part, subset)}):
                    with self.subTest(part=part), self.assertRaises(ValueError):
                        parts.check(REVISION, wrong, work)

    def test_no_fault_is_tried_before_its_tests_pass_without_one(self):
        with patch.object(go.mutate_go, "detect") as detect:
            self.baseline.side_effect = ValueError("without a fault")
            with self.assertRaisesRegex(ValueError, "without a fault"):
                go.run("third")
            detect.assert_not_called()
            self.baseline.assert_called_once_with(go.plan("third"))

    def test_failure_or_changed_inventory_has_no_receipt(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "outputs"
            with patch.dict(os.environ, GITHUB_OUTPUT=str(out), GITHUB_SHA=REVISION):
                with patch.object(go.mutate_go, "detect", side_effect=ValueError):
                    for part in (*go.PARTS, "all"):
                        with self.assertRaises(ValueError):
                            go.run(part)
                for change in (patch.object(go.mutate_go, "SURFACES", go.mutate_go.SURFACES[1:]),
                               patch.object(go.mutate_go, "SURFACES", (*go.mutate_go.SURFACES, go.mutate_go.SURFACES[0])),
                               patch.object(go.mutate_routing, "main", lambda: None),
                               patch.object(go, "EXPECTED", (go.EXPECTED[0] + 1, go.EXPECTED[1]))):
                    with change, self.assertRaisesRegex(ValueError, "inventory changed"):
                        go.run("second")
                with patch.object(go.mutate_go, "SURFACES", (*go.mutate_go.SURFACES[1:], go.mutate_go.SURFACES[1])), \
                        self.assertRaisesRegex(ValueError, "duplicate"):
                    go.run("second")
                self.assertFalse(out.exists())
        for args in ([], ["first", "second"], [""], ["checks"]):
            with self.assertRaises(ValueError):
                go.main(args)

    def test_workflow_gate_and_local_default(self):
        workflow = (ROOT / ".github/workflows/quality.yml").read_text()
        block = workflow.split("\n  go-checks:\n", 1)[1].split("\n  pg-tests:\n", 1)[0]
        for line in ("run: sh scripts/check_go.sh checks\n", "fail-fast: false", "timeout-minutes: 30",
                     "name: go-checks-${{ github.sha }}-${{ github.run_attempt }}",
                     "part: [" + ", ".join(go.PARTS) + "]", 'run: sh scripts/check_go.sh "$PART"',
                     "  go:\n    needs: [go-checks, go-mutations]\n    if: ${{ always() }}",
                     "CHECKS: ${{ needs.go-checks.result }}", "MUTATIONS: ${{ needs.go-mutations.result }}",
                     "run: python3 -B scripts/go_parts.py verify"):
            self.assertIn(line, block)
        for part in go.PARTS:
            self.assertIn(part + ": ${{ steps.verify.outputs." + part + " }}", block)
            self.assertIn(part.upper() + ": ${{ needs.go-mutations.outputs." + part + " }}", block)
        self.assertNotIn("continue-on-error", block)
        # No step of the gate may be switched off. Only the archive has a condition.
        checks, gate = block.split("\n  go:\n", 1)
        self.assertEqual((checks.count("if: "), checks.count("if: always()")), (1, 1))
        self.assertEqual((gate.count("if: "), gate.count("if: ${{ always() }}")), (1, 1))
        gate = block.split("Require the checks and all mutation jobs to pass", 1)[1].split("run: ", 1)[1].splitlines()[0]
        for checks in ("success", "failure", "skipped", "cancelled", ""):
            for mutations in ("success", "failure", "skipped", "cancelled", ""):
                done = subprocess.run(["sh", "-c", gate], env={"CHECKS": checks, "MUTATIONS": mutations}, check=False)
                self.assertEqual(done.returncode == 0, checks == mutations == "success", (checks, mutations))
        script = ROOT / "scripts/check_go.sh"
        text = script.read_text()
        self.assertIn("set -- all", text)
        self.assertIn('if [ "$1" = all ]; then\n  python3 -B scripts/go_parts.py all\nfi\n', text)
        # Every other gate runs in both the full run and the checks job.
        common = text.split("  exec python3 -B scripts/go_parts.py", 1)[1]
        for gate in ("golangci-lint run", "sqlc_check.py", "go vet", "probe_go.py", "go_quality.py", "go mod tidy -diff",
                     "test_go_targets.py", "-race -shuffle=on ./...", "TestProcess", "TestPreflightLoopback", "govulncheck ./...",
                     "go mod verify", "go build -mod=readonly -buildvcs=false -trimpath -o bin/lpmm ./cmd/lpmm\npython3 -B ../deploy/release.py program bin/lpmm\n",
                     "probe_release.py", "go vet ./...", "for tags in integration,pgrestart,connected simulation,integration,pgrestart,connected; do",
                     'test -n "$simulated"\ngo test -tags=simulation -count=1 -race -shuffle=on $simulated\n',
                     'if test -n "$unformatted"; then\n    printf \'gofmt required:\\n%s\\n\' "$unformatted" >&2\n    exit 1\n  fi'):
            self.assertIn(gate, common)
        self.assertEqual(common.count("\nif [ "), 1)
        self.assertIn("go test -count=1 -run '^$' ./... && go test -tags=simulation -count=1 -run '^$' ./...", text.split(common)[0])
        # The page program is built without C by its own tests, and gets no other time for it.
        self.assertIn("CGO_ENABLED=0 go test -count=1 -trimpath -run '^$' ./internal/adapters/pageimage/render && CGO_ENABLED=0 go build", text.split(common)[0])
        # Each part of the workflow is a word that the script takes.
        self.assertIn("  1:" + "|1:".join(("checks", *go.PARTS)) + ") ;;\n", text)
        for args in (["all"], ["verify"], [""], ["ninth"], ["first", "second"]):
            result = subprocess.run(["sh", str(script), *args], capture_output=True, text=True, check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("expected no arguments", result.stderr)


class TestBaseline(unittest.TestCase):
    """The real tool on a module of its own, whose tests pass, fail, are missing or are skipped."""

    def run_on(self, *tests, suite=None):
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()) as out:
            root = Path(directory).resolve() / "backend"
            for place, tag in (("internal/a", ""), ("internal/b", ""), ("tests/integration", "//go:build integration\n\n")):
                (root / place).mkdir(parents=True)
                (root / place / "a.go").write_text("package a\n")
                (root / place / "a_test.go").write_text(tag + """package a

import "testing"

func TestGood(t *testing.T) { t.Run("part", func(t *testing.T) {}) }
func TestMixed(t *testing.T) {
	t.Run("good", func(t *testing.T) {})
	t.Run("bad", func(t *testing.T) { t.Error("broken before") })
}
func TestSkipped(t *testing.T) { t.Skip() }
""")
            (root / "internal/b/a_test.go").write_text('package a\n\nimport "testing"\n\nfunc TestGood(t *testing.T) { t.Error("broken before") }\n')
            (root / "go.mod").write_text("module example.test/backend\n\ngo 1.27\n")
            with patch.object(go.mutate_go, "BASE", root):
                go.mutate_go.baseline([(place, "a.go", "old", "new", test, suite) for place, test in tests])
            return out.getvalue()

    def test_what_passes_without_a_fault(self):
        good = (("internal/a", "TestGood"), ("internal/a", "TestGood/part"), ("internal/a", "TestMixed/good"))
        self.assertIn("3 tests pass", self.run_on(*good, good[0]))
        self.assertIn("1 tests pass", self.run_on(("internal/a", "TestGood"), suite="tests/integration"))
        for place, test in (("internal/a", "TestMixed/bad"), ("internal/a", "TestMixed"), ("internal/b", "TestGood"),
                            ("internal/a", "TestGood/gone"), ("internal/a", "TestSkipped")):
            with self.subTest(place=place, test=test), self.assertRaisesRegex(ValueError, f"without a fault: {place} {test}\n"):
                self.run_on(*good, (place, test))
        with self.assertRaisesRegex(ValueError, "broken before"):
            self.run_on(("internal/b", "TestGood"))


if __name__ == "__main__":
    unittest.main()

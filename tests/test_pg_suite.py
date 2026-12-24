from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import unittest
from unittest.mock import patch

from scripts import pg_parts as pg, pg_suite as suite


ROOT = Path(__file__).resolve().parents[1]
NAMES = ("TestA", "TestAB", "TestB", "TestC", "TestD")
SEED = "0123456789abcdef"
LISTING = {"list": "go test -list failed", "fuzz": "not a plain.*FuzzA",
           "example": "not a plain.*ExampleA", "benchmark": "not a plain.*BenchmarkA",
           "special": "not a plain", "unicode": "not a plain", "output": "not a plain",
           "unknown": "TestNew", "again": "TestA", "unlisted": "TestC"}
RUNNING = {"exit1": "^group 1: go test exited with 1$", "exit2": "^group 2: go test exited with 1$",
           "crash1": "^group 1: go test exited with 2$", "crash2": "^group 2: go test exited with 2$",
           "drop1": "^group 1: not passed exactly once", "drop2": "^group 2: not passed exactly once",
           "twice1": "^group 1: not passed exactly once", "twice2": "^group 2: not passed exactly once",
           "both": "^group 1: go test exited with 1; group 2: go test exited with 1$",
           "foreign": "^group 2: not passed exactly once", "skip": "not passed exactly once: .'TestC'"}
# Stands in for go. It selects tests with the -run pattern it was given, as go
# does, and records each call. FAULT names the defect to show.
GO = r'''
import json, os, re, sys
names, fault, args = NAMES, os.environ["FAULT"], sys.argv[1:]
with open(os.environ["CALLS"], "a") as calls:
    print(json.dumps([os.getcwd(), args]), file=calls)
if "-list=." in args:
    if fault == "list":
        print("TestA")
        sys.exit(1)
    print("go: note on stderr", file=sys.stderr)
    extra = {"fuzz": ["FuzzA"], "example": ["ExampleA"], "benchmark": ["BenchmarkA"], "special": ["Test.*"],
             "unicode": ["Test单"], "unknown": ["TestNew"], "again": ["TestA"], "output": ["PASS"]}.get(fault, [])
    listed = [n for n in names if fault != "unlisted" or n != "TestC"]
    print("\n".join([*listed, *extra, "ok  \tlp/tests/integration\t0.5s"]))
    sys.exit(0)
pattern = [a[5:] for a in args if a.startswith("-run=")][0]
mine = [n for n in names if re.search(pattern, n)]
count = sum("-list=." not in line for line in open(os.environ["CALLS"]))
print("-test.shuffle", count)
if fault == f"crash{count}":
    print("panic: test timed out after 16m0s")
    sys.exit(2)
for n in mine:
    if fault == f"drop{count}" and n == mine[0]:
        continue
    print("=== RUN   " + n)
    print(f"    --- PASS: {n}/sub (0.00s)")
    word = "SKIP" if fault == "skip" and n == "TestC" else "PASS"
    print(f"--- {word}: {n} (0.01s)")
    if fault == f"twice{count}" and n == mine[0]:
        print(f"--- PASS: {n} (0.01s)")
if fault == "foreign" and count == 2:
    print(f"--- PASS: {[n for n in names if n not in mine][0]} (0.01s)")
print("PASS")
sys.exit(fault in (f"exit{count}", "both"))
'''


class TestPostgresSuite(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        for folder in ("bin", "backend/artifacts/integration", "backend/tests/integration"):
            (self.root / folder).mkdir(parents=True)
        body = "".join(f"func {name}(t *testing.T) {{}}\n" for name in NAMES)
        (self.root / "backend/tests/integration/a_test.go").write_text("//go:build integration\n\npackage integration\n\n" + body)
        go = self.root / "bin/go"
        go.write_text(f"#!{sys.executable} -B" + GO.replace("NAMES", repr(NAMES), 1), encoding="utf-8")
        go.chmod(0o755)
        self.calls = self.root / "calls"
        self.log = self.root / "backend/artifacts/integration/replay.log"

    def run_suite(self, fault="", seed=SEED, args=("integration",)):
        self.calls.unlink(missing_ok=True)
        env = {"PATH": f"{self.root / 'bin'}{os.pathsep}{os.environ['PATH']}", "CALLS": str(self.calls), "FAULT": fault,
               "LPMM_SUITE_SEED": seed, "PYTHONIOENCODING": "utf-8"}
        with patch.object(pg, "ROOT", self.root), patch.dict(os.environ, env), redirect_stdout(io.StringIO()) as out:
            suite.main(list(args))
        return out.getvalue()

    def commands(self):
        return [json.loads(line) for line in self.calls.read_text().splitlines()]

    def test_two_processes_run_every_test_once(self):
        self.log.write_text("--- PASS: TestStale (0.1s)\n")
        self.assertIn(f"seed {SEED} | 3 + 2 tests", self.run_suite())
        first, second = suite.split(NAMES, SEED)
        flags, backend = ["test", "-race", "-count=1", "-tags=integration"], str(self.root / "backend")
        # The deadline, the race detector and the random order stay per process.
        self.assertEqual(self.commands(), [[backend, [*flags, "-list=.", "./tests/integration/..."]]] + [
            [backend, [*flags, "-v", "-shuffle=on", "-timeout=16m", "-run=^(" + "|".join(group) + ")$", "./tests/integration/..."]]
            for group in (first, second)])
        log = self.log.read_text()
        self.assertNotIn("TestStale", log)
        self.assertEqual(re.findall(r"^SUITE seed=(\w+) group=(\d)/2 tests=(\d+) run=(.+)$", log, re.M),
                         [(SEED, "1", "3", "^(" + "|".join(first) + ")$"), (SEED, "2", "2", "^(" + "|".join(second) + ")$")])
        # Both logs are kept in order, each after the line naming its group.
        self.assertEqual(re.findall(r"^(SUITE|-test\.shuffle \d|PASS$)", log, re.M),
                         ["SUITE", "-test.shuffle 1", "PASS", "SUITE", "-test.shuffle 2", "PASS"])
        self.assertCountEqual(re.findall(r"^--- PASS: (\S+)", log, re.M), NAMES)

    def test_a_bad_list_starts_no_test(self):
        for fault, message in LISTING.items():
            with self.subTest(fault=fault):
                with self.assertRaisesRegex(ValueError, message):
                    self.run_suite(fault)
                self.assertEqual(len(self.commands()), 1)

    def test_one_bad_group_fails_the_run_and_keeps_the_other_evidence(self):
        for fault, message in RUNNING.items():
            with self.subTest(fault=fault):
                with self.assertRaisesRegex(ValueError, message):
                    self.run_suite(fault)
                self.assertEqual(len(self.commands()), 3)

    def test_the_seed_alone_decides_the_groups(self):
        names = tuple(f"Test{i}" for i in range(101))
        first, second = suite.split(names, SEED)
        self.assertEqual((len(first), len(second)), (51, 50))
        suite.covered(names, (first, second))
        self.assertEqual(suite.split(names[::-1], SEED), (first, second))
        # Pinned, so that an old log can still be repeated with later versions.
        self.assertEqual(suite.split(NAMES, SEED), PINNED)
        # Two tests share a process in about half of the runs.
        groups = [set(suite.split(names, f"{i:016x}")[0]) for i in range(400)]
        for a, b in (("Test0", "Test1"), ("Test7", "Test90")):
            self.assertTrue(140 < sum((a in one) == (b in one) for one in groups) < 260, (a, b))

    def test_every_run_draws_its_own_seed(self):
        seeds = {re.search(r"seed (\w+)", self.run_suite(seed=""))[1] for _ in range(3)}
        self.assertEqual(len(seeds), 3)
        for seed in ("1", SEED.upper(), SEED + "0", SEED + "\n", "../" + SEED[3:]):
            with self.subTest(seed=seed), self.assertRaisesRegex(ValueError, "LPMM_SUITE_SEED"):
                self.run_suite(seed=seed)
        for args in ((), ("integration", "x")):
            with self.assertRaisesRegex(ValueError, "build tags"):
                self.run_suite(args=args)
        # CI must not fix the seed of any of its three runs.
        for file in (*(ROOT / ".github/workflows").glob("*.yml"), ROOT / "scripts/check_postgres.sh"):
            self.assertNotIn("LPMM_SUITE_SEED", file.read_text(), file.name)

    def test_groups_must_cover_the_list(self):
        for groups in ((), (NAMES,), (NAMES, ()), ((), NAMES), (NAMES[:2], NAMES[3:]), (NAMES[:3], NAMES[2:]),
                       (NAMES[:2], (*NAMES[2:], "TestNew")), (NAMES[:2], NAMES[2:4], NAMES[4:])):
            with self.subTest(groups=groups), self.assertRaisesRegex(ValueError, "cover every test"):
                suite.covered(NAMES, groups)
        with self.assertRaisesRegex(ValueError, "cover every test"):
            suite.covered(("TestA",), suite.split(("TestA",), SEED))
        with patch.object(suite, "split", lambda names, seed: (names[:2], names[3:])), \
                self.assertRaisesRegex(ValueError, "cover every test"):
            self.run_suite()
        self.assertEqual(len(self.commands()), 1)

    def test_the_merged_log_is_checked_again(self):
        with patch.object(suite, "covered"), patch.object(suite, "split", lambda names, seed: (names[:3], names[2:])), \
                self.assertRaisesRegex(ValueError, "^not passed exactly once: .'TestB'.$"):
            self.run_suite()


PINNED = (("TestAB", "TestC", "TestD"), ("TestA", "TestB"))


if __name__ == "__main__":
    unittest.main()

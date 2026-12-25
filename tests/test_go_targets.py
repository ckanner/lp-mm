"""Catch missing/ambiguous Go mutation anchors before the long overlay suite."""
from functools import cache
from pathlib import Path
import re
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import mutate_go  # noqa: E402
import mutate_routing  # noqa: E402


class MutationTargets(unittest.TestCase):
    def test_distinct_locations(self):
        @cache
        def source(path):
            return path.read_text()

        for module in (mutate_go, mutate_routing):
            found = []

            def check(package, file, old, new, test, *, suite=None):
                found.append((package, file, test))
                with self.subTest(file=file, test=test, old=old):
                    self.assertNotEqual(old, new)
                    self.assertEqual(source(mutate_go.BASE / package / file).count(old), 1)

            # Inspect the real registrations. Never use this pass to replace
            # the independent failing-test witness in mutate_go.detect.
            with patch.object(module, "detect", check):
                module.main()
            self.assertTrue(found, module.__name__)

    def test_each_fault_runs_in_the_right_program(self):
        """A release is the default. The test program only where nothing else has the code or the test."""
        package = "internal/bootstrap"
        for file, test, suite, expected in (
            ("release.go", "TestReleaseRefusesSimulation", None, ""), ("runtime.go", "TestReleaseRefusesSimulation", None, ""),
            ("venue_account.go", "TestVenueLedgerMatch", None, ""), ("runtime.go", "TestSyntheticBook", None, "simulation"),
            ("local_wheel.go", "TestVenueLedgerMatch", None, "simulation"), ("local_wheel.go", "TestAny", "./tests/integration", "integration"),
        ):
            with self.subTest(file=file, test=test):
                self.assertEqual(mutate_go.tags(package, file, test, suite), expected)
        with self.assertRaisesRegex(ValueError, "no such test"):
            mutate_go.tags(package, "release.go", "TestReleaseRefuses")
        # Every seam of a release has faults of its own, and none of them needs the tag.
        cases = []
        with patch.object(mutate_go, "detect", lambda *case, suite=None: cases.append(case)):
            mutate_go.main()
        release = {(directory, file): mutate_go.tags(directory, file, test) for directory, file, _, _, test in cases if "release" in file}
        only = {(path.parent.relative_to(mutate_go.BASE).as_posix(), path.name) for path in (mutate_go.BASE / "internal").rglob("*.go")
                if path.read_text().startswith("//go:build !simulation") and not path.name.endswith("_test.go")}
        self.assertEqual(release, dict.fromkeys(only, ""))
        self.assertEqual(len(only), 2)
        seams = [name for line in (mutate_go.BASE / package / "release.go").read_text().splitlines()
                 for name in re.findall(r"^(?:func (?:\([^)]*\) )?|type )(\w+)", line)]
        faults = [old for _, file, old, _, _ in cases if file == "release.go"]
        # Some faults quote the end of a line, so compare lines and not names.
        text = (mutate_go.BASE / package / "release.go").read_text()
        hit = {text.count("\n", 0, text.index(old)) for old in faults}
        self.assertEqual((len(seams), len(faults), len(hit)), (10, 10, 10))


if __name__ == "__main__":
    unittest.main()

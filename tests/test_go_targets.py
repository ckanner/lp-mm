"""Catch missing/ambiguous Go mutation anchors before the long overlay suite."""
from functools import cache
from pathlib import Path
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


if __name__ == "__main__":
    unittest.main()

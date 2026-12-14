"""Synthetic parser checks. Execution evidence comes from the PG19 runs."""
from contextlib import redirect_stdout
from io import StringIO
import json
from pathlib import Path
import re
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import ops_scenarios as suite
del sys.path[0]
if __package__:
    from .test_ops_acceptance import audit, lines, synthetic
else:
    from test_ops_acceptance import audit, lines, synthetic


def feed(revision):
    def event(action, **fields):
        return dict(Action=action, Time="2026-10-01T00:00:00Z", Package=audit.PACKAGE, **fields)

    yield event("start")
    for name in sorted(suite.EXPECTED):
        yield event("run", Test=name)
        if name == suite.REVISION:
            output = "    ops_funds_acceptance_test.go:25: BG15_SCENARIOS " + revision + "\n"
            yield event("output", Test=name, Output=output)
        for child in suite.CHILDREN.get(name, ()):
            yield event("run", Test=name + "/" + child)
            yield event("pass", Test=name + "/" + child)
        yield event("pass", Test=name)
    yield event("pass")


class OpsScenarios(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.vectors, _ = audit.inventory(audit.ROOT)
        cls.revision = suite.scenario_hash(audit.ROOT, next(iter(cls.vectors.values()))["source"])
        cls.events = list(feed(cls.revision))
        cls.marker = next(i for i, event in enumerate(cls.events) if event["Action"] == "output")

    def test_pattern(self):
        out = StringIO()
        with redirect_stdout(out):
            self.assertEqual(suite.main(["--pattern"]), 0)
        pattern = re.compile(out.getvalue().strip())
        for name in suite.EXPECTED:
            self.assertRegex(name, pattern)
            self.assertNotRegex(name + "Unrelated", pattern)
        self.assertNotRegex(audit.TEST, pattern)
        self.assertEqual(set(suite.CASES), {"OB%02d" % i for i in range(1, 14)})
        for number, name in [(1,"CapitalOutReplay"), (3,"MissingPayee"), (4,"ChainHash"), (5,"TransferReversal")]:
            self.assertIn("TestOpsAcceptance" + name, suite.CASES["OB%02d" % number])

    def test_required_operations_cases(self):
        for case, required in {
            "OB02": {"TestOpsAcceptanceTwoSides", "TestPaymentBothSidesRequired",
                     "TestClientOpeningTradeAndAllocation", "TestMovementConsoleUpgrade"},
            "OB03": {"TestRegistryPayments", "TestRegistryRejectLatePayments", "TestRegistryOwnTransfer"},
            "OB04": {"TestOpsAcceptanceConcurrentChainImport", "TestCashIdentityAndCorrections"},
            "OB05": {"TestOpsAcceptanceConcurrentTransferReversal", "TestBooksFeeCorrection",
                     "TestPaymentBankToVenueWithFeeAsset"},
            "OB08": {"TestOpsReadOnlyWrites", "TestFinanceConsoleExport"},
            "OB10": {"TestStatementSnapshotCut", "TestStatementJointBoard"},
            "OB12": {"TestOpsAcceptanceConcurrentConfig"},
        }.items():
            with self.subTest(case=case):
                self.assertTrue(required.issubset(suite.CASES[case]))

    def test_pattern_requires_exact_case_map(self):
        # The filter and the final report both read the same delivery map.
        # A repeated test within a row must not mask a missing test elsewhere.
        with tempfile.TemporaryDirectory() as path:
            root = Path(path)
            for name in (audit.PRD, "docs/MASTER.md", audit.DOC):
                out = root / name
                out.parent.mkdir(parents=True, exist_ok=True)
                out.write_text((audit.ROOT / name).read_text())
            doc = root / audit.DOC
            source = doc.read_text()
            with redirect_stdout(StringIO()):
                self.assertEqual(suite.main(["--pattern"], root), 0)
            key = "TestOpsAcceptanceCapitalOutReplay"
            row = next(line for line in source.splitlines() if line.startswith("| OB01 |"))
            self.assertIn(key, row)
            for change in ("", key + "、" + key, key + "、TestExtra", "TestOpsAcceptanceChainHash",
                           "Wrong" + key, key + "/Unsupported"):
                with self.subTest(change=change):
                    doc.write_text(source.replace(row, row.replace(key, change)))
                    out = StringIO()
                    with redirect_stdout(out):
                        self.assertEqual(suite.main(["--pattern"], root), 1)
                    self.assertEqual(json.loads(out.getvalue())["reason"], "SCENARIO_MAP")
                    with self.assertRaisesRegex(audit.Blocked, "^SCENARIO_MAP$"):
                        suite.review(root, root / "unused-write-log", root / "unused-scenario-log")

    def test_missing_or_mixed_evidence(self):
        check = lambda records: suite.scenarios(lines(records), self.revision)
        self.assertRegex(check(self.events), r"^[a-f0-9]{64}$")
        for name in suite.REQUIRED:
            subset = [e for e in self.events if e.get("Test") != name]
            with self.subTest(omitted=name), self.assertRaises(audit.Blocked):
                check(subset)
        for change in [dict(Action="skip"), dict(Action="fail"), dict(Package="another"),
                       dict(Test="TestUnknown"), dict(Time="2026-09-01T00:00:00Z")]:
            with self.subTest(change=change), self.assertRaises(audit.Blocked):
                check([self.events[0], self.events[1] | change] + self.events[2:])
        for name in suite.SUBTESTS:
            records = [e for e in self.events if e.get("Test") == name]
            rest = [e for e in self.events if e.get("Test") != name]
            with self.subTest(orphan=name), self.assertRaises(audit.Blocked):
                check(rest[:1] + records + rest[1:])
        m = self.marker
        for changed in [self.events[:-1], self.events * 2, self.events[:2] + self.events[1:],
                        self.events[:m] + self.events[m+1:], self.events[:m+1] + self.events[m:],
                        list(feed("0" * 64)), self.events[:m-1] + [self.events[m]] + self.events[m-1:]]:
            with self.assertRaises(audit.Blocked):
                check(changed)

    def test_local_results_only(self):
        def invoke(code, *flags):
            output = StringIO()
            with redirect_stdout(output):
                self.assertEqual(suite.main(list(flags)), code)
            result = json.loads(output.getvalue())
            for action in audit.NEVER:
                self.assertIs(result[action], False)
            self.assertEqual(result["status"], "BLOCKED" if code else "LOCAL_ONLY")
            return result

        invoke(1)
        invoke(1, "--pattern", "--require-signoff")
        with tempfile.TemporaryDirectory() as path:
            log, writes = Path(path) / "scenarios", Path(path) / "writes"
            flags = ["--log", str(log), "--writes", str(writes)]
            log.write_bytes(b"".join(lines(self.events)))
            valid = lines(synthetic(self.vectors))
            writes.write_bytes(b"".join(valid))
            result = invoke(0, *flags)
            self.assertEqual(result["checkedScenarios"], 13)
            self.assertEqual(set(result["localChecks"]), set(suite.CASES))
            self.assertEqual(result["checkedWrites"], len(self.vectors))
            self.assertEqual(result["localChecks"]["OB01"]["subtests"],
                             ["TestOpsAcceptanceCapitalOutReplay/ConcurrentSameID"])
            self.assertIn("B4", result["pending"])
            self.assertIn("T45", result["pending"])
            invoke(3, *flags, "--require-signoff")
            writes.write_bytes(b"".join(valid[:2] + valid[5:]))
            invoke(1, *flags)
            writes.write_bytes(b"".join(valid))
            log.write_bytes(b'{"secret":"PRIVATE","Action":"run","Action":"pass"}\n')
            self.assertNotIn("PRIVATE", str(invoke(1, *flags)))


if __name__ == "__main__":
    unittest.main()

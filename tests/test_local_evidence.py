"""The local T42 index maps to source. Running these checks never attests a release."""
from pathlib import Path
import re
import unittest

if __package__:
    from . import test_release_gate as witness
else:
    import test_release_gate as witness


ROOT = Path(__file__).resolve().parents[1]
INDEX = ROOT / "docs/delivery/T42-local.md"
CASE = re.compile(r"^\| ((?:[A-Z]+\.)?[A-Z]+[0-9]+) \| ")
LINK = re.compile(r"\[([^]]+)\]\(([^)]+)\)")


class LocalIndex(unittest.TestCase):
    def check_index(self, text):
        cases = {}
        for line in text.splitlines():
            match = CASE.match(line)
            if not match:
                continue
            name = match[1]
            self.assertNotIn(name, cases, "duplicate case")
            fields = line.strip("|").split(" | ")
            self.assertEqual(len(fields), 4, name)
            self.assertTrue(all(field.strip() for field in fields), name)
            refs = []
            for part in fields[1].split("、"):
                link = LINK.fullmatch(part)
                self.assertIsNotNone(link, name)
                label, target = link.groups()
                path = (INDEX.parent / target).resolve()
                self.assertTrue(ROOT in path.parents and path.is_file(), (name, target))
                if label.startswith("Test"):
                    self.assertTrue(path.name.endswith("_test.go"), name)
                    function = label.split("/")[0]
                    self.assertRegex(path.read_text(), rf"(?m)^func {re.escape(function)}\(", (name, label))
                else:
                    self.assertEqual(path.name, label, name)
                refs.append(label)
            crash_at = {"F06": "pending", "F07": "claimed", "F08": "sent"}.get(name)
            if crash_at:
                boundaries = ("TestHedgeProcessBoundaries", "TestHedgeRecoveryAfterKill")
                self.assertCountEqual(
                    [ref for ref in refs if ref.split("/")[0] in boundaries],
                    [f"{fn}/{crash_at}" for fn in boundaries], f"crash mapping {name}")
            if name.startswith("LOCAL."):
                number = name.split(".")[1]
                self.assertCountEqual(
                    [ref for ref in refs if ref.startswith("TestSpotContract")],
                    [f"TestSpotContract/{kind}/{number}" for kind in ("simulator", "loopback")],
                    f"venue mapping {name}")
            cases[name] = refs

        sizes = {"P": 10, "L": 8, "W": 10, "F": 17, "S": 12, "X": 11}
        isolated = {f"{k}{i:02}" for k, end in sizes.items() for i in range(1, end + 1)} | {"S14"}
        simulated = {f"LOCAL.V{i:02}" for i in range(1, 13)}
        external = {"S15"} | {f"BINANCE.V{i:02}" for i in range(1, 13)}
        self.assertSetEqual(set(cases), isolated | simulated, "local case set")
        expected = {**dict.fromkeys(isolated, "ISOLATED_TEST"),
                    **dict.fromkeys(simulated, "LOCAL_SIM"),
                    **dict.fromkeys(external, "BINANCE_TESTNET")}
        self.assertEqual(len(expected), 94)
        for batch in ("SAME", "SPLIT"):
            self.assertDictEqual(witness.gate.cases("T42", batch, {}), expected, batch)

    def test_index_covers_only_local_cases(self):
        self.check_index(INDEX.read_text())

    def test_missing_duplicate_or_misdirected_reference_fails(self):
        text = INDEX.read_text()
        row = next(line for line in text.splitlines() if line.startswith("| LOCAL.V03 | "))
        for replacement, error in (("", "local case set"), (row + "\n" + row, "duplicate case"),
                                   (row.replace("loopback/V03", "loopback/V02"), "venue mapping"),
                                   (row.replace("simulator/V03", "loopback/V03"), "venue mapping")):
            with self.subTest(error=error), self.assertRaisesRegex(AssertionError, error):
                self.check_index(text.replace(row, replacement))

    def test_ops_handoff_covers_every_pending_item_once(self):
        document = (INDEX.parent / "BG15-T45.md").read_text()
        self.check_ops(document)
        with self.assertRaisesRegex(AssertionError, "duplicate ops ID"):
            self.check_ops(document.replace("| JRN-02 | BG08 |", "| JRN-01 | BG08 |"))

    def test_crash_after_dispatch_cannot_replace_recovery_before_dispatch(self):
        text = INDEX.read_text()
        for stage, wrong in (("pending", "claimed"), ("claimed", "sent"), ("sent", "pending")):
            for fn in ("TestHedgeRecoveryAfterKill", "TestHedgeProcessBoundaries"):
                with self.subTest(stage=stage, fn=fn), self.assertRaisesRegex(AssertionError, "crash mapping"):
                    self.check_index(text.replace(f"{fn}/{stage}", f"{fn}/{wrong}"))

    def check_ops(self, document):
        statuses = re.findall(r"^\| ([A-Z]{3,4}-[0-9]{2}) \| BG\d\d \| ([^|]+?) \|", document, re.M)
        self.assertEqual(len(statuses), 107)
        self.assertEqual(len({key for key, _ in statuses}), 107, "duplicate ops ID")
        self.assertEqual(sum(status == "现有" for _, status in statuses), 95)
        missing = [key for key, status in statuses if status == "待定"]
        self.assertEqual(len(missing), 12)
        section = document.split("### 12 项待定怎样核实\n")[1].split("\n### ", 1)[0]
        assigned = []
        for line in section.splitlines():
            if line.startswith("| ") and not line.startswith("| 对接人 "):
                row = line.strip("|").split(" | ")
                self.assertEqual(len(row), 4)
                self.assertTrue(all(field.strip() for field in row))
                assigned.extend(row[1].split("、"))
        self.assertCountEqual(assigned, missing)

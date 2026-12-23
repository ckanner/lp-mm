"""The sync tool is exercised on temporary copies; the committed workbook is never written."""
import contextlib
import io
import re
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile

import check_tracker as tracker

sys.path.insert(0, str(tracker.ROOT.parent / "scripts"))
import octoport_sheet as tool  # noqa: E402

PART = "xl/worksheets/sheet8.xml"


def parts(path):
    with ZipFile(path) as archive:
        return {name: archive.read(name) for name in archive.namelist()}


class OctoportSheetTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        original, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        self.path = Path(folder.name) / "copy.xlsx"
        shutil.copy(original, self.path)
        live = tracker.octoport_progress()
        self.blank = {key: dict(row, 实施状态="待实施", 实施人="—", 证据索引="—") for key, row in live.items()}
        # Live signatures and conclusions must not leak into the probes, and a real
        # signature would stop the reset below. Clear them on the copy first.
        rows = {value: ref[1:] for ref, value in tracker.read_book(self.path)[tool.SHEET].items()
                if ref.startswith("B")}
        tool.write_changes(self.path, [
            (column + row, "", "待验收" if key.startswith("OW") and column == "I" else "")
            for key, row in rows.items() if re.match(r"O[CW]\d", key)
            for column in ("IJLM" if key.startswith("OW") else "LM")])
        code, text = self.run_tool(self.blank, "--update")
        self.assertEqual(code, 0, text)

    def run_tool(self, progress, *options):
        output = io.StringIO()
        with patch.object(tracker, "octoport_progress", return_value=progress), \
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            code = tool.main([str(self.path), *options])
        return code, output.getvalue()

    def cell(self, column, key):
        sheet = tracker.read_book(self.path)[tool.SHEET]
        row, = [ref[1:] for ref, value in sheet.items() if ref.startswith("B") and value == key]
        return sheet[column + row]

    def advanced(self, **values):
        return {**self.blank, "OC02.1": dict(self.blank["OC02.1"], **values)}

    def test_a_repeated_cell_reference_fails_the_reader(self):
        with ZipFile(self.path) as archive:
            items = [(info, archive.read(info.filename)) for info in archive.infolist()]
        with ZipFile(self.path, "w") as archive:
            for info, data in items:
                if info.filename == PART:
                    text, count = re.subn(r'(<(?:\w+:)?c r="B7"[^>]*?(?<!/)>.*?</(?:\w+:)?c>)', r"\1\1",
                                          data.decode(), flags=re.DOTALL)
                    self.assertEqual(count, 1)
                    data = text.encode()
                archive.writestr(info, data)
        with self.assertRaisesRegex(ValueError, "B7 单元格引用重复"):
            tracker.read_book(self.path)
        self.assertEqual(self.run_tool(self.blank)[0], 2)

    def test_reset_survives_a_signed_live_workbook(self):
        # Later the committed workbook will hold real signatures. The probes must still start blank.
        signed = self.advanced(实施状态="已验收", 实施人="甲", 证据索引="PR")
        self.assertEqual(self.run_tool(signed, "--update")[0], 0)
        tool.write_changes(self.path, [("L7", "", "乙"), ("M7", "", "46380")])
        original = self.path.with_name("signed.xlsx")
        shutil.copy(self.path, original)
        with patch.object(type(tracker.ROOT), "glob", return_value=iter([original])):
            self.setUp()
        self.assertEqual(self.run_tool(self.blank)[0], 0)
        self.assertEqual([self.cell(c, "OC02.1") for c in "LM"], ["", ""])

    def test_blank_cells_dropped_on_save_are_read_and_rebuilt_in_order(self):
        with ZipFile(self.path) as archive:
            items = [(info, archive.read(info.filename)) for info in archive.infolist()]
        with ZipFile(self.path, "w") as archive:
            for info, data in items:
                if info.filename == PART:
                    text = data.decode()
                    for ref in ("J7", "K7", "L7", "M7"):
                        text, count = re.subn(rf'<(\w+:)?c r="{ref}"[^>]*?(?:/>|>.*?</(\w+:)?c>)', "", text, flags=re.DOTALL)
                        self.assertEqual(count, 1, ref)
                    data = text.encode()
                archive.writestr(info, data)
        self.assertEqual(self.run_tool(self.blank), (0, "执行表与 MASTER §7.1 一致。\n"))
        progress = self.advanced(实施状态="开发中", 实施人="甲 & 乙", 证据索引="PR")
        self.assertEqual(self.run_tool(progress, "--update")[0], 0)
        self.assertEqual([self.cell(c, "OC02.1") for c in "IJK"], ["开发中", "甲 & 乙", "PR"])
        order = re.findall(r'<(?:\w+:)?c r="([A-Z]+)7"', parts(self.path)[PART].decode())
        self.assertEqual(order, sorted(order))
        self.assertEqual(self.run_tool(progress)[0], 0)

    def test_check_reports_drift_without_writing(self):
        before = self.path.read_bytes()
        self.assertEqual(self.run_tool(self.blank)[0], 0)
        code, text = self.run_tool(self.advanced(实施状态="开发中", 实施人="甲", 证据索引="PR"))
        self.assertEqual(code, 1)
        self.assertIn("甲", text)
        self.assertEqual(self.path.read_bytes(), before)

    def test_update_changes_only_the_three_cells_and_keeps_other_parts(self):
        before, book = parts(self.path), tracker.read_book(self.path)
        progress = self.advanced(实施状态="开发中", 实施人="A & <B>", 证据索引="docs/x.md \\1")
        self.assertEqual(self.run_tool(progress, "--update")[0], 0)
        after, updated = parts(self.path), tracker.read_book(self.path)
        self.assertEqual(list(after), list(before))
        self.assertEqual([name for name in before if before[name] != after[name]], [PART])
        changed = {ref for ref, value in updated[tool.SHEET].items() if book[tool.SHEET].get(ref) != value}
        self.assertEqual(changed, {"I7", "J7", "K7"})
        self.assertEqual([self.cell(c, "OC02.1") for c in "IJK"], ["开发中", "A & <B>", "docs/x.md \\1"])
        self.assertEqual(self.run_tool(progress)[0], 0)
        self.assertEqual(self.run_tool(self.blank, "--update")[0], 0)
        self.assertEqual(parts(self.path), before)
        self.assertEqual(list(self.path.parent.iterdir()), [self.path])

    def test_signoff_cells_are_never_written(self):
        # Sign an accepted slice and a conclusion by hand, then let the tool sync everything else.
        accepted = self.advanced(实施状态="已验收", 实施人="甲", 证据索引="PR")
        self.assertEqual(self.run_tool(accepted, "--update")[0], 0)
        tool.write_changes(self.path, [("L7", "", "人工"), ("I37", "", "通过"), ("L37", "", "人工")])
        later = self.advanced(实施状态="已验收", 实施人="甲", 证据索引="PR-2")
        self.assertEqual(self.run_tool(later, "--update")[0], 0)
        sheet = tracker.read_book(self.path)[tool.SHEET]
        self.assertEqual([sheet[ref] for ref in ("K7", "L7", "I37", "L37", "M7")], ["PR-2", "人工", "通过", "人工", ""])

    def test_stale_signature_stops_the_tool_until_cleared_by_hand(self):
        alice = self.advanced(实施状态="已验收", 实施人="Alice", 证据索引="PR")
        self.assertEqual(self.run_tool(alice, "--update")[0], 0)
        tool.write_changes(self.path, [("L7", "", "Bob"), ("M7", "", "2026-12-20")])
        self.assertEqual(self.run_tool(alice)[0], 0)
        signed = self.path.read_bytes()
        # Rework under Dave, then 已验收 again, and a silent change of implementer: all refused.
        for progress in (self.advanced(实施状态="开发中", 实施人="Dave", 证据索引="PR"),
                         self.advanced(实施状态="已验收", 实施人="Dave", 证据索引="PR")):
            for options in ((), ("--update",)):
                with self.subTest(progress=progress["OC02.1"]["实施状态"], options=options):
                    code, text = self.run_tool(progress, *options)
                    self.assertEqual(code, 2)
                    self.assertIn("OC02.1", text)
                    self.assertIn("人工清除", text)
                    self.assertEqual(self.path.read_bytes(), signed)
        # A hand edited state does not make the old signature current either.
        tool.write_changes(self.path, [("I7", "", "开发中")])
        self.assertEqual(self.run_tool(alice, "--update")[0], 2)
        tool.write_changes(self.path, [("L7", "", ""), ("M7", "", "")])
        self.assertEqual(self.run_tool(self.advanced(实施状态="开发中", 实施人="Dave", 证据索引="PR"), "--update")[0], 0)

    def test_every_failure_exits_2_and_never_1(self):
        missing = self.path.with_name("missing.xlsx")
        broken = self.path.with_name("broken.xlsx")
        broken.write_bytes(b"not a zip")
        partless, unreadable = self.path.with_name("partless.xlsx"), self.path.with_name("unreadable.xlsx")
        with ZipFile(partless, "w") as archive:
            archive.writestr("x.txt", "x")
        with ZipFile(unreadable, "w") as archive:
            archive.writestr("xl/_rels/workbook.xml.rels", "<broken")
        for path, name in ((missing, "FileNotFoundError"), (broken, "BadZipFile"),
                           (partless, "KeyError"), (unreadable, "ParseError")):
            self.path = path
            with self.subTest(name=name):
                code, text = self.run_tool(self.blank)
                self.assertEqual(code, 2)
                self.assertIn(name, text)

    def test_symlink_stays_a_link_and_its_target_is_updated(self):
        target, link = self.path, self.path.with_name("link.xlsx")
        link.symlink_to(target.name)
        progress = self.advanced(实施状态="开发中", 实施人="甲", 证据索引="PR")
        self.path = link
        self.assertEqual(self.run_tool(progress, "--update")[0], 0)
        self.assertTrue(link.is_symlink())
        self.path = target
        self.assertEqual(self.cell("J", "OC02.1"), "甲")

    def test_formula_or_mismatched_rows_are_not_accepted_silently(self):
        progress = dict(self.blank)
        del progress["OC24"]
        code, text = self.run_tool(progress, "--update")
        self.assertEqual(code, 2)
        self.assertIn("编号不一致", text)
        with ZipFile(self.path) as archive:
            xml = archive.read(PART).decode("utf-8")
        with patch.object(tracker, "read_book", return_value={}), self.assertRaisesRegex(ValueError, "缺少 Octoport融合"):
            tool.drift(self.path, self.blank)
        with self.assertRaisesRegex(ValueError, "唯一的单元格"):
            tool.replace_cell(xml, "Z99", "x")
        stored = tracker.read_book(self.path)
        stored[tool.SHEET]["J7"] = tracker.Formula("")
        with patch.object(tracker, "read_book", return_value=stored):
            self.assertEqual([ref for ref, _, _ in tool.drift(self.path, self.blank)], ["J7"])


if __name__ == "__main__":
    unittest.main()

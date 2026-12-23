"""Regression probes for conditions that a substring comparison cannot verify."""
import re
import unittest
from unittest.mock import patch

import check_tracker as tracker


class TrackerTest(unittest.TestCase):
    def test_operation_child_checks_cannot_be_skipped(self):
        path, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        sheets = tracker.read_book(path)
        for tab, cell, original, wrong in (
            ("研发任务", "N45", "后台验收!Q11", "后台验收!Q10"),
            ("后台验收", "Q22", "Q45=", "Q46="),
            ("后台验收", "Q27", "Q48=", "Q47="),
            ("后台验收", "Q17", "Q16=", "Q15="),
            ("后台验收", "Q33", "TRIM(O33)", "TRIM(N33)"),
            ("项目总览", "K42", "后台验收!H5", "后台验收!G5"),
        ):
            values = sheets[tab]
            self.assertIn(original, values[cell])
            with self.subTest(tab=tab, cell=cell), patch.object(tracker, "read_book", return_value=sheets), \
                    patch.dict(values, {cell: values[cell].replace(original, wrong)}), self.assertRaises(ValueError):
                tracker.verify(path)
        with patch.object(tracker, "read_book", return_value=sheets), \
                patch.dict(sheets["后台验收"], {"E33": "通过", "M33": "Alice", "N33": "ref",
                                              "O33": " alice ", "P33": 46350.0}), \
                self.assertRaisesRegex(ValueError, "OB01 缺独立验收"):
            tracker.verify(path)

    def octoport(self):
        path, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        book = tracker.read_book(path)
        keys = {book["研发任务"][f"B{i}"]: str(i) for i in range(8, 75)}
        source = (tracker.ROOT / "MASTER.md").read_text(encoding="utf-8")
        return book, keys, source

    def reject_octoport(self, book, keys, source, reason, cells=None):
        with patch.dict(book["Octoport融合"], cells or {}), \
                patch.object(tracker.Path, "read_text", return_value=source), \
                self.assertRaisesRegex(ValueError, reason):
            tracker.verify_octoport(book, keys)

    @staticmethod
    def record(source, key, **changes):
        """Rewrite one OC progress row, proving that the row really changed."""
        names = ["编号", "里程碑", "本地开发", "独立评审", "合并", "首尔部署", "实施状态", "实施人", "证据索引", "说明"]
        line, = [line for line in source.splitlines() if line.startswith(f"| {key} |")]
        fields = [cell.strip() for cell in line.split("|")[1:-1]]
        for name, value in changes.items():
            fields[names.index(name)] = value
        changed = "| " + " | ".join(fields) + " |"
        assert changed != line
        return source.replace(line, changed)

    def test_octoport_sheet_follows_the_plan_and_progress(self):
        book, keys, source = self.octoport()
        tracker.verify_octoport(book, keys)
        for cells, reason in (
            ({"B7": "OC02.9"}, "OC 编号"), ({"B7": "OC01"}, "OC 编号"), ({"B38": "OW01"}, "OW 编号"),
            ({"B38": ""}, "OW 编号"), ({"F5": "人日上限"}, "OC 工作表列错位"), ({"J36": "日期"}, "OW 工作表列错位"),
            ({"C7": "M1"}, "OC02.1 里程碑"), ({"D7": "其他"}, "OC02.1 里程碑、名称"), ({"E7": "B"}, "主责"),
            ({"F7": 3.0}, "OC02.1 人日"), ({"G7": 6.5}, "OC02.1 人日"), ({"H7": "—"}, "OC02.1 前置"),
            ({"I7": "开发中"}, "OC02.1 状态"), ({"J7": "Alice"}, "OC02.1 状态"), ({"K6": "PR"}, "OC01 状态"),
            ({"C37": "OC04"}, "OW01 归属任务"), ({"D37": "其他"}, "OW01 归属任务"), ({"I37": "完成"}, "OW01 结论"),
        ):
            with self.subTest(cells=cells):
                self.reject_octoport(book, keys, source, reason, cells)
        for text, reason in (
            (self.record(source, "OC02.1", 里程碑="M1"), "MASTER 里程碑"),
            (self.record(source, "OC02.1", 合并="完成"), "合并取值无效"),
            (self.record(source, "OC02.1", 本地开发="开发中"), "仍记待实施"),
            (self.record(source, "OC01", 证据索引="PR"), "OC01 状态"),
            (source.replace("\n| OC24 |", "\n| OC25 |"), "编号缺失或多余"),
            (source.replace("\n| OC24 |", "\n| OC01 |"), "不完整或重复"),
            (source.replace("### 7.1 Octoport", "### 7.2 Octoport"), "唯一的 OC 进度表"),
        ):
            with self.subTest(reason=reason):
                self.assertNotEqual(text, source)
                self.reject_octoport(book, keys, text, reason)
        with patch.dict(book, clear=False):
            del book["Octoport融合"]
            with self.assertRaisesRegex(ValueError, "缺少 Octoport融合"):
                tracker.verify_octoport(book, keys)

    def test_octoport_acceptance_needs_independent_signoff_and_prerequisites(self):
        book, keys, source = self.octoport()
        done = {"本地开发": "已完成", "独立评审": "已通过", "实施状态": "已验收", "实施人": "Alice Wong", "证据索引": "PR"}
        sheet = book["Octoport融合"]

        def accept(text, *ids):
            cells = {}
            for key in ids:
                row, = [ref[1:] for ref, value in sheet.items() if ref.startswith("B") and value == key]
                text = self.record(text, key, **done)
                cells.update({"I" + row: "已验收", "J" + row: "Alice Wong", "K" + row: "PR",
                              "L" + row: "Bob", "M" + row: 46380.0})
            return text, cells

        text, cells = accept(source, "OC01")
        with patch.dict(sheet, cells), patch.object(tracker.Path, "read_text", return_value=text):
            tracker.verify_octoport(book, keys)
        for wrong in ({"L6": ""}, {"L6": " ALICE   wong "}, {"M6": ""}, {"M6": "2026-12-23"}):
            with self.subTest(wrong=wrong):
                self.reject_octoport(book, keys, text, "OC01 缺独立验收人", {**cells, **wrong})
        self.reject_octoport(book, keys, self.record(text, "OC01", 独立评审="评审中"), "尚未通过独立评审", cells)
        self.reject_octoport(book, keys, self.record(text, "OC01", 本地开发="开发中"), "本地开发未完成", cells)
        child, signed = accept(source, "OC02.1")
        self.reject_octoport(book, keys, child, "OC02.1 的前置 OC01 未验收", signed)

        ids = [value for ref, value in sorted(sheet.items()) if ref.startswith("B") and re.match(r"OC\d", str(value))]
        local = [key for key in ids if not key.startswith(("OC23", "OC24"))]
        text, cells = accept(source, *local, "OC23.1")
        self.reject_octoport(book, keys, text, "OC23.1 的外部条件 P1", cells)

    def test_octoport_case_pass_needs_evidence_and_independent_reviewer(self):
        book, keys, source = self.octoport()
        for key in ("OC04", "OC17"):
            source = self.record(source, key, 本地开发="开发中", 实施状态="开发中", 实施人="Alice", 证据索引="PR")
        rows = {value: ref[1:] for ref, value in book["Octoport融合"].items() if ref.startswith("B")}
        cells = {"I37": "通过", "J37": "report", "L37": "Bob", "M37": 46380.0}
        for key in ("OC04", "OC17"):
            cells.update({"I" + rows[key]: "开发中", "J" + rows[key]: "Alice", "K" + rows[key]: "PR"})
        with patch.dict(book["Octoport融合"], cells), patch.object(tracker.Path, "read_text", return_value=source):
            tracker.verify_octoport(book, keys)
        for wrong in ({"J37": ""}, {"L37": ""}, {"L37": " alice "}, {"M37": ""}):
            with self.subTest(wrong=wrong):
                self.reject_octoport(book, keys, source, "OW01 缺凭据", {**cells, **wrong})
        untouched = {"I37": "通过", "J37": "report", "L37": "Bob", "M37": 46380.0}
        self.reject_octoport(book, keys, self.octoport()[2], "OW01 缺凭据", untouched)

    def test_no_acceptance_queue_with_unsigned_inputs(self):
        header = "## 7. 当前执行记录\n| T58 | 已复核 | 待验收 | Alice | PR | 界面 |\n"
        keys = {"T01": "8", "T58": "65"}
        rows = {"I8": "待实施", "I65": "待验收", "J65": "Alice", "K65": "PR"}
        tasks = [{"id": "T58", "scenarios": [{"needs": ["T01"]}] * 2}]
        for batch in ("分批", "同批"):
            with patch.object(tracker.Path, "read_text", return_value=header), self.assertRaisesRegex(ValueError, "前置 T01"):
                tracker.verify_progress(rows, keys, tasks, batch)
            with patch.object(tracker.Path, "read_text", return_value=header.replace("已复核", "待复核")), self.assertRaisesRegex(ValueError, "尚未通过本地复核"):
                tracker.verify_progress(rows, keys, tasks, batch)

    def test_incomplete_signoff(self):
        source = "## 7. 当前执行记录\n| T02 | 已复核 | 已验收 | Alice Wong | PR | 测试 |\n"
        rows = {"I8": "待实施", "I9": "已验收", "J9": "Alice Wong", "K9": "PR",
                "L9": " ALICE   wong ", "M9": 46350.0}
        keys = {"T01": "8", "T02": "9"}
        tasks = [{"id": "T02", "scenarios": [{"needs": []}, {"needs": ["T01"]}]}]
        with patch.object(tracker.Path, "read_text", return_value=source):
            with self.assertRaisesRegex(ValueError, "独立验收人"):
                tracker.verify_progress(rows, keys, tasks, "分批")
            rows["L9"] = "Bob"
            with self.assertRaisesRegex(ValueError, "前置 T01"):
                tracker.verify_progress(rows, keys, tasks, "同批")
            tracker.verify_progress(rows, keys, tasks, "分批")
            with self.assertRaisesRegex(ValueError, "有效批次"):
                tracker.verify_progress(rows, keys, tasks, "")

    def test_reject_changed_proof_gates(self):
        path, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        sheets = tracker.read_book(path)
        for cell, original, wrong in (
            ("N49", "I22=12", "I22=120"),
            ("N55", "I31=10", "I31=100"),
            ("N10", "INDEX(N8:N74", "INDEX(I8:I74"),
            ("N55", "N8:N74,MATCH(项目总览", "I8:I74,MATCH(项目总览"),
        ):
            values = sheets["研发任务"]
            self.assertIn(original, values[cell])
            with self.subTest(cell=cell, wrong=wrong), patch.object(tracker, "read_book", return_value=sheets), \
                    patch.dict(values, {cell: values[cell].replace(original, wrong)}), self.assertRaises(ValueError):
                tracker.verify(path)

"""Regression probes for conditions that a substring comparison cannot verify."""
import unittest
from unittest.mock import patch

import check_tracker as tracker


class TrackerTest(unittest.TestCase):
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

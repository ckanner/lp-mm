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
        for wrong in ({"O33": "Bob、Alice"}, {"O33": "待定"}, {"N33": "—"}, {"O33": tracker.Formula("Bob")}):
            cells = {"E33": "通过", "M33": "Alice", "N33": "ref", "O33": "Bob", "P33": 46350.0, **wrong}
            with self.subTest(wrong=wrong), patch.object(tracker, "read_book", return_value=sheets), \
                    patch.dict(sheets["后台验收"], cells), self.assertRaisesRegex(ValueError, "OB01 缺独立验收"):
                tracker.verify(path)

    def live(self):
        path, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        book = tracker.read_book(path)
        keys = {book["研发任务"][f"B{i}"]: str(i) for i in range(8, 75)}
        source = (tracker.ROOT / "MASTER.md").read_text(encoding="utf-8")
        return book, keys, source

    @staticmethod
    def rows(book):
        """Sheet row of every OC and OW key."""
        return {value: ref[1:] for ref, value in book["Octoport融合"].items()
                if ref.startswith("B") and re.match(r"O[CW]\d", str(value))}

    def octoport(self):
        """The live plan with every progress row and conclusion reset to the same starting state."""
        book, keys, source = self.live()
        sheet = dict(book["Octoport融合"])
        for key, row in self.rows(book).items():
            if key.startswith("OC"):
                source = self.record(source, key, 本地开发="未开始", 独立评审="未开始", 合并="未合并",
                                     首尔部署="未部署", 实施状态="待实施", 实施人="—", 证据索引="—")
                sheet.update({"I" + row: "待实施", **{c + row: "" for c in "JKLM"}})
            else:
                sheet.update({"I" + row: "待验收", **{c + row: "" for c in "JKLM"}})
        return {**book, "Octoport融合": sheet}, keys, source

    def verify_state(self, book, keys, source):
        with patch.object(tracker.Path, "read_text", return_value=source):
            tracker.verify_octoport(book, keys)

    def reject_octoport(self, book, keys, source, reason, cells=None):
        sheet = {**book["Octoport融合"], **(cells or {})}
        with self.assertRaisesRegex(ValueError, reason):
            self.verify_state({**book, "Octoport融合": sheet}, keys, source)

    @staticmethod
    def record(source, key, **changes):
        """Rewrite one OC progress row."""
        names = ["编号", "里程碑", "本地开发", "独立评审", "合并", "首尔部署", "实施状态", "实施人", "证据索引", "说明"]
        line, = [line for line in source.splitlines() if line.startswith(f"| {key} |")]
        fields = [cell.strip() for cell in line.split("|")[1:-1]]
        for name, value in changes.items():
            fields[names.index(name)] = value
        return source.replace(line, "| " + " | ".join(fields) + " |")

    def advance(self, book, source, key, state="开发中", local="开发中", review="未开始", merged="未合并",
                owner="Alice Wong", signer="", signed_on="", deployed="未部署"):
        """Move one slice consistently in both MASTER and the in-memory sheet."""
        source = self.record(source, key, 本地开发=local, 独立评审=review, 合并=merged, 首尔部署=deployed,
                             实施状态=state, 实施人=owner, 证据索引="PR")
        row = self.rows(book)[key]
        book["Octoport融合"].update({"I" + row: state, "J" + row: "" if owner == "—" else owner, "K" + row: "PR",
                                   "L" + row: signer, "M" + row: signed_on})
        return source

    def accept(self, book, source, *keys):
        for key in keys:
            source = self.advance(book, source, key, "已验收", "已完成", "已通过", "已合并",
                                  signer="Bob", signed_on=float(tracker.today_serial()))
        return source

    def conclude(self, book, *keys, result="通过"):
        for key in keys:
            row = self.rows(book)[key]
            book["Octoport融合"].update({"I" + row: result, "J" + row: "report", "L" + row: "Carol",
                                       "M" + row: float(tracker.today_serial())})

    def ready(self, book, source, *keys):
        """Developed and reviewed, not yet accepted."""
        for key in keys:
            source = self.advance(book, source, key, "待评审", "已完成", "已通过")
        return source

    def test_octoport_live_files_pass(self):
        book, keys, source = self.live()
        self.verify_state(book, keys, source)

    def test_octoport_legitimate_progress_keeps_checks_and_probes_green(self):
        book, keys, source = self.octoport()
        source = self.accept(book, source, "OC01")
        for key in ("OC02.1", "OC04", "OC17"):
            source = self.advance(book, source, key)
        self.verify_state(book, keys, source)
        # The probes reset whatever progress they find, so they must survive this state too.
        with patch.object(TrackerTest, "live", return_value=(book, keys, source)):
            for name in ("sheet_follows_the_plan_and_progress", "progress_columns_cannot_contradict",
                         "acceptance_needs_independent_signoff_and_prerequisites",
                         "case_conclusions_bind_slices", "release_order_has_no_deadlock",
                         "rework_cannot_reuse_an_old_signature", "pending_case_keeps_no_signature"):
                getattr(self, "test_octoport_" + name)()

    def test_octoport_sheet_follows_the_plan_and_progress(self):
        book, keys, source = self.octoport()
        self.verify_state(book, keys, source)
        rows, sheet = self.rows(book), book["Octoport融合"]
        a, b, w, v = rows["OC02.1"], rows["OC01"], rows["OW01"], rows["OW02"]
        for cells, reason in (
            ({"B" + a: "OC02.9"}, "OC 编号"), ({"B" + a: "OC01"}, "OC 编号"), ({"B" + v: "OW01"}, "OW 编号"),
            ({"B" + v: ""}, "OW 编号"), ({"B99": "OC01"}, "OC 编号"), ({"B99": "  OC25"}, "OC 编号"),
            ({"B99": " OW23 "}, "OW 编号"), ({"F5": "人日上限"}, "OC 工作表列错位"), ({"J36": "日期"}, "OW 工作表列错位"),
            ({"C" + a: "M9"}, "OC02.1 里程碑"), ({"D" + a: "其他"}, "OC02.1 里程碑、名称"), ({"E" + a: "Z"}, "主责"),
            ({"F" + a: sheet["F" + a] + 0.5}, "OC02.1 人日"), ({"G" + a: sheet["G" + a] + 0.5}, "OC02.1 人日"),
            ({"H" + a: "X"}, "OC02.1 前置"), ({"I" + a: "开发中"}, "OC02.1 状态"), ({"J" + a: "Alice"}, "OC02.1 状态"),
            ({"K" + b: "PR"}, "OC01 状态"), ({"C" + w: "OC99"}, "OW01 归属任务"), ({"D" + w: "其他"}, "OW01 归属任务"),
            ({"I" + w: "完成"}, "OW01 结论"), ({"L" + a: "Bob"}, "OC02.1 未验收状态不得保留"),
            ({"M" + a: 46380.0}, "OC02.1 未验收状态不得保留"), ({"N99": tracker.Formula("A1")}, "公式单元格"),
        ):
            with self.subTest(cells=cells):
                self.reject_octoport(book, keys, source, reason, cells)
        row, = [line for line in source.splitlines() if line.startswith("| OC24 |")]
        for text, reason in (
            (self.record(source, "OC02.1", 里程碑="M9"), "MASTER 里程碑"),
            (self.record(source, "OC02.1", 合并="完成"), "合并取值无效"),
            (self.record(source, "OC02.1", 说明=""), "不完整或重复"),
            (source.replace("| 编号 | 里程碑 | 本地开发 |", "| 编号 | 阶段 | 本地开发 |"), "表头不一致"),
            (source.replace("\n| OC24 |", "\n| OC25 |"), "编号缺失或多余"),
            (source.replace("\n| OC24 |", "\n| OC01 |"), "不完整或重复"),
            (source.replace("### 7.1 Octoport", "### 7.2 Octoport"), "唯一的 OC 进度表"),
            (source + "\n  " + row + "\n", "格式异常的 OC 行"),
            (source + "\n  | **OC25** | M5 |\n", "格式异常的 OC 行"),
            (source + "\nOC25 | M5 | 开发中 |\n", "格式异常的 OC 行"),
            (source + "\n  **`OC24`** | M5 |\n", "格式异常的 OC 行"),
            (source + "\n[OC25](x.md) | M5 |\n", "格式异常的 OC 行"),
            (source + "\n> OC25 | M5 |\n", "格式异常的 OC 行"),
            (source + "\n#### 补充\n\n" + row.replace("OC24", "OC25") + "\n", "编号缺失或多余"),
            ("| OC01 | 游离行 |\n" + source, "格式异常的 OC 行"),
        ):
            with self.subTest(reason=reason):
                self.assertNotEqual(text, source)
                self.reject_octoport(book, keys, text, reason)
        with self.assertRaisesRegex(ValueError, "缺少 Octoport融合"):
            tracker.verify_octoport({k: v for k, v in book.items() if k != "Octoport融合"}, keys)
        with patch.object(tracker.subprocess, "run") as run, self.assertRaisesRegex(ValueError, "拆解校验失败"):
            run.return_value.returncode, run.return_value.stderr = 1, "Cycle"
            tracker.verify_octoport(book, keys)

    def test_octoport_progress_columns_cannot_contradict(self):
        for changes, reason in (
            ({"本地开发": "开发中"}, "仍记待实施"), ({"独立评审": "评审中"}, "仍记待实施"),
            ({"合并": "已合并"}, "仍记待实施"), ({"首尔部署": "已部署"}, "仍记待实施"),
        ):
            book, keys, source = self.octoport()
            with self.subTest(changes=changes):
                self.reject_octoport(book, keys, self.record(source, "OC02.1", **changes), reason)
        for options, reason in (
            ({"review": "已通过"}, "评审通过但本地开发未完成"),
            ({"local": "已完成", "merged": "已合并"}, "未通过评审不得记已合并"),
            ({"local": "已完成", "review": "已通过", "deployed": "已部署"}, "未合并不得记已部署"),
            ({"owner": "待定"}, "缺实施人或证据索引"), ({"owner": "—"}, "缺实施人或证据索引"),
            ({"state": "待评审"}, "本地开发未完成"),
            ({"state": "待验收", "local": "已完成", "review": "评审中"}, "尚未通过独立评审"),
        ):
            book, keys, source = self.octoport()
            with self.subTest(options=options):
                self.reject_octoport(book, keys, self.advance(book, source, "OC01", **options), reason)

    def test_octoport_acceptance_needs_independent_signoff_and_prerequisites(self):
        book, keys, source = self.octoport()
        text = self.accept(book, source, "OC01")
        self.verify_state(book, keys, text)
        row, today = self.rows(book)["OC01"], float(tracker.today_serial())
        for signed_on in (46357.0, today + 0.99):
            book["Octoport融合"]["M" + row] = signed_on
            self.verify_state(book, keys, text)
        for signer in ("", " ALICE   wong ", "Bob、Alice Wong", "Bob、ａｌｉｃｅ　ｗｏｎｇ", "—", "-", "待定", "待复核人", "同上",
                       "TBD", "无", "N/A", "Bob、待定", "Bob、同上", "Bob、", tracker.Formula("Bob")):
            with self.subTest(signer=signer):
                reason = "公式单元格" if isinstance(signer, tracker.Formula) else "OC01 缺独立验收人"
                self.reject_octoport(book, keys, text, reason, {"L" + row: signer, "M" + row: today})
        for signer in ("Bob，Carol", "Bob, Carol", "Bob+Carol", "Bob＋Carol", "Bob/Carol", "Bob&Carol", "Bob;Carol",
                       "Bob；Carol", "Bob·Carol", "Bob•Carol", "Bob|Carol", "Bob（代）", "Bob(代)", "Bob\nCarol",
                       "Bob\tCarol", "n / a", "Bob and Carol", "Bob 和 Carol", "Bob 与 Carol", "Bob和Carol",
                       "王五与Carol", "张伟和李娜"):
            with self.subTest(signer=signer):
                self.reject_octoport(book, keys, text, "姓名格式错误", {"L" + row: signer, "M" + row: today})
        # Full names are compared, never their space separated parts.
        for signer in ("Bob Wong", "Alice", "王和平", "欧阳和平", "李与", "Bob、Carol"):
            book["Octoport融合"].update({"L" + row: signer, "M" + row: today})
            with self.subTest(signer=signer):
                self.verify_state(book, keys, text)
        for signed_on in ("", "2026-12-23", 46356.0, 46356.99, today + 1, 0.0):
            with self.subTest(signed_on=signed_on):
                self.reject_octoport(book, keys, text, "OC01 缺独立验收人", {"M" + row: signed_on})
        self.reject_octoport(book, keys, self.record(text, "OC01", 合并="未合并"), "尚未合并不得验收")
        self.reject_octoport(book, keys, self.record(text, "OC01", 本地开发="开发中", 独立评审="评审中", 合并="未合并"),
                             "本地开发未完成")
        book, keys, source = self.octoport()
        self.reject_octoport(book, keys, self.accept(book, source, "OC02.1"), "OC02.1 的前置 OC01 未验收")

        book, keys, source = self.octoport()
        ids = [key for key in self.rows(book) if key.startswith("OC")]
        source = self.accept(book, source, *(key for key in ids if not key.startswith(("OC23", "OC24"))))
        self.conclude(book, *(key for key in self.rows(book) if key.startswith("OW")))
        self.verify_state(book, keys, source)
        self.reject_octoport(book, keys, self.accept(book, source, "OC23.1"), "OC23.1 的外部条件 P1")

        # Real P conditions come first in OC24, so the T branch needs a plan with only that condition.
        book, keys, source = self.octoport()
        plan = tracker.octoport_plan()
        next(task for task in plan["tasks"] if task["id"] == "OC01")["external"] = ["T42"]
        source = self.accept(book, source, "OC01")
        main = dict(book["研发任务"])
        main["I" + keys["T42"]] = "待实施"
        with patch.object(tracker, "octoport_plan", return_value=plan):
            self.reject_octoport({**book, "研发任务": main}, keys, source, "OC01 的前置 T42 未验收")
            main["I" + keys["T42"]] = "已验收"
            self.verify_state({**book, "研发任务": main}, keys, source)

    def test_octoport_case_conclusions_bind_slices(self):
        book, keys, source = self.octoport()
        self.conclude(book, "OW01")
        self.reject_octoport(book, keys, source, "OW01 通过前 OC04")
        source = self.advance(book, source, "OC04", "开发中", "已完成", "评审中")
        source = self.ready(book, source, "OC17")
        self.reject_octoport(book, keys, source, "OW01 通过前 OC04")
        source = self.ready(book, source, "OC04")
        self.verify_state(book, keys, source)
        row = self.rows(book)["OW01"]
        for cells in ({"J" + row: ""}, {"J" + row: "待定"}, {"J" + row: tracker.Formula("report")},
                      {"L" + row: ""}, {"L" + row: " alice  wong "}, {"L" + row: "Carol、Alice Wong"}, {"L" + row: "N/A"},
                      {"M" + row: ""}, {"M" + row: 46356.0}, {"M" + row: float(tracker.today_serial() + 1)}):
            with self.subTest(cells=cells):
                reason = "公式单元格" if any(isinstance(v, tracker.Formula) for v in cells.values()) else "OW01 缺凭据"
                self.reject_octoport(book, keys, source, reason, cells)

        book, keys, source = self.octoport()
        source = self.accept(book, source, "OC01", "OC02.1", "OC03", "OC04")
        self.verify_state(book, keys, source)
        for result in ("失败", "受阻"):
            self.conclude(book, "OW01", result=result)
            with self.subTest(result=result):
                self.reject_octoport(book, keys, source, "OC04 归属的 OW01 失败或受阻")

    def test_octoport_rework_cannot_reuse_an_old_signature(self):
        book, keys, source = self.octoport()
        row, today = self.rows(book)["OC01"], float(tracker.today_serial())
        sheet = book["Octoport融合"]
        source = self.accept(book, source, "OC01")  # implemented by Alice Wong, signed by Bob
        self.verify_state(book, keys, source)
        # Back to development under Dave while Bob's signature stays in place.
        for state in ("开发中", "待评审", "待验收"):
            local, review = ("开发中", "未开始") if state == "开发中" else ("已完成", "已通过")
            reworked = self.advance(book, source, "OC01", state, local, review, owner="Dave",
                                    signer="Bob", signed_on=today)
            with self.subTest(state=state):
                self.reject_octoport(book, keys, reworked, "OC01 未验收状态不得保留")
        for cells in ({"M" + row: ""}, {"L" + row: ""}):
            with self.subTest(cells=cells):
                self.reject_octoport(book, keys, reworked, "OC01 未验收状态不得保留", cells)
        # Clearing by hand is what lets the rework, and later a fresh signature, pass.
        sheet.update({"L" + row: "", "M" + row: ""})
        self.verify_state(book, keys, reworked)
        again = self.advance(book, reworked, "OC01", "已验收", "已完成", "已通过", "已合并", owner="Dave")
        self.reject_octoport(book, keys, again, "OC01 缺独立验收人")
        sheet.update({"L" + row: "Bob", "M" + row: today})
        self.verify_state(book, keys, again)

    def test_octoport_pending_case_keeps_no_signature(self):
        book, keys, source = self.octoport()
        row = self.rows(book)["OW01"]
        for cells in ({"L" + row: "Bob"}, {"M" + row: float(tracker.today_serial())}):
            with self.subTest(cells=cells):
                self.reject_octoport(book, keys, source, "OW01 结论待验收时不得保留", cells)

    def test_octoport_blank_cells_omitted_on_save_count_as_empty(self):
        book, keys, source = self.octoport()
        sheet, rows = book["Octoport融合"], self.rows(book)
        for ref in [c + rows["OC02.1"] for c in "JKLM"] + [c + rows["OW01"] for c in "LM"]:
            self.assertEqual(sheet.pop(ref), "", ref)
        self.verify_state(book, keys, source)
        started = source.replace("| OC02.1 | M0 | 未开始 |", "| OC02.1 | M0 | 开发中 |")
        self.assertNotEqual(started, source)
        self.reject_octoport(book, keys, started, "OC02.1 已有进度却仍记待实施")

    def test_octoport_release_order_has_no_deadlock(self):
        """Develop and review everything, conclude OW, then accept up to OC22 while OC24 stays untouched."""
        book, keys, source = self.octoport()
        rows = self.rows(book)
        slices = [key for key in rows if key.startswith("OC") and not key.startswith(("OC23", "OC24"))]
        cases = [key for key in rows if key.startswith("OW")]
        source = self.ready(book, source, *slices)
        self.conclude(book, *cases)
        self.verify_state(book, keys, source)
        source = self.accept(book, source, *slices)
        self.verify_state(book, keys, source)
        for key in ("OC21", "OC22"):
            for missing in ("OW01", "OW22"):
                with self.subTest(key=key, missing=missing):
                    pending = {"I" + rows[missing]: "待验收"}
                    partial = source
                    cells = dict(pending)
                    if key == "OC21":
                        partial = self.record(source, "OC22", 实施状态="待评审")
                        cells.update({"I" + rows["OC22"]: "待评审", "L" + rows["OC22"]: "", "M" + rows["OC22"]: ""})
                    reason = f"{key} 验收前 22 组" if key == "OC21" else "验收前 22 组"
                    self.reject_octoport(book, keys, partial, reason, cells)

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
            for signer in ("Bob、Alice Wong", "待定", "待签", "同上", "—", "N/A", tracker.Formula("Bob")):
                rows["L9"] = signer
                with self.subTest(signer=signer), self.assertRaisesRegex(ValueError, "独立验收人"):
                    tracker.verify_progress(rows, keys, tasks, "分批")
            rows["L9"] = "Bob, Carol"
            with self.assertRaisesRegex(ValueError, "姓名格式错误"):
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

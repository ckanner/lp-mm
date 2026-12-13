from itertools import permutations
import json
from pathlib import Path
import re
import unittest

from scripts.ci_connected_summary import EXPECTED, summary


def sample(order):
    rows = ["-test.shuffle 123", "private marker"]
    for test in order:
        rows.append(f"=== RUN   {test}")
        source = {
            "TestConnectedDesk": "connected_test.go",
            "TestConnectedInvestigation": "connected_review_test.go",
            "TestConnectedFXRecon": "connected_fx_recon_test.go",
        }[test]
        for role in sorted(EXPECTED[test], key=lambda role: role == "外单核查"):
            rows.append(f"    {source}:42: passed · {role} · 注销、清理与跨站检查 · 25 ms ")
        rows.append(f"--- PASS: {test} (1.23s)")
    rows += ["PASS", "ok  \tgithub.com/ckanner/lp-mm/backend/tests/integration\t4.000s"]
    return "\n".join(rows) + "\n"


class TestConnectedSummary(unittest.TestCase):
    def test_only_fixed_counts_for_every_test_order(self):
        for order in permutations(EXPECTED):
            report = summary(sample(order))
            self.assertEqual(report, {"scope": "SYNTHETIC_CONNECTED", "deskRoles": 5, "hedgeTrigger": 1,
                                      "investigation": 1, "fxReconciliation": 1, "releaseApproved": False})
            self.assertNotIn("private", json.dumps(report))

    def test_reject_partial_duplicate_skipped_or_failed(self):
        valid = sample(list(EXPECTED))
        for damaged in (
            "", sample(["TestConnectedDesk"]),
            sample(["TestConnectedDesk", "TestConnectedDesk", "TestConnectedInvestigation"]),
            valid.replace("客户交易", "客户只读"), valid.replace("外单核查", "运营操作"),
            re.sub(r".*触发对冲.*\n", "", valid),
            valid.replace("触发对冲", "交换").replace("外单核查", "触发对冲").replace("交换", "外单核查"),
            valid.replace("客户交易", "额外角色"), valid.replace("--- PASS:", "--- SKIP:"),
            valid.replace("--- PASS:", "--- FAIL:"), valid.replace("\nPASS\n", "\n"),
            valid + "FAIL\n", valid.replace("private marker", "passed · 客户交易 · "),
        ):
            with self.assertRaises(ValueError):
                summary(damaged)

    def test_must_prove_one_distinct_fx_journey(self):
        valid = sample(list(EXPECTED))
        self.assertEqual(valid.count("passed · "), 8)
        self.assertEqual(valid.count("passed · 外汇对账 · "), 1)
        for damaged in (
            sample(["TestConnectedDesk", "TestConnectedInvestigation"]),
            sample([*EXPECTED, "TestConnectedFXRecon"]),
            re.sub(r".*外汇对账.*\n", "", valid),
            valid.replace("外汇对账", "外单核查"),
            valid.replace("connected_fx_recon_test.go", "connected_test.go"),
            valid.replace("connected_review_test.go", "connected_fx_recon_test.go"),
            valid.replace("外汇对账 · 注销、清理与跨站检查", "外汇对账 · 尚未退出"),
            valid.replace("passed · 外汇对账", "failed · 外汇对账"),
            valid.replace("passed · 外汇对账", "skipped · 外汇对账"),
        ):
            with self.assertRaises(ValueError):
                summary(damaged)

    def test_archive_one_file_only_after_success(self):
        workflow = Path(__file__).resolve().parents[1] / ".github/workflows/quality.yml"
        job = workflow.read_text().split("\n  connected:\n", 1)[1].split("\n  contracts:\n", 1)[0]
        self.assertLess(job.index("sh scripts/check_connected.sh"), job.index("sh scripts/ci_materials.sh"))
        self.assertLess(job.index("sh scripts/ci_materials.sh"), job.index("ci_connected_summary.py"))
        isolated = job.split("run: sh scripts/check_connected.sh")[1].split("run: sh scripts/ci_materials.sh")[0]
        self.assertIn("PLAYWRIGHT_BROWSERS_PATH", isolated)
        self.assertNotIn("LPMM_TEST_DSN", isolated)
        self.assertNotIn("continue-on-error", job)
        command = (workflow.parents[2] / "scripts/ci_materials.sh").read_text()
        self.assertLess(command.index("sha256sum --check"), command.index("tar -xjf"))
        self.assertRegex(command, r" [0-9a-f]{64} ")
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_local[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_policy[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_venue[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_recon[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_reversal[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/rehearse_hedge[.]py$')
        self.assertRegex(command, r'(?m)^LPMM_TEST_PG_BIN="[^"]+" python3 -B scripts/local_demo[.]py --browser --smoke --observe-cycle$')
        self.assertNotIn("--api-only", command)
        self.assertEqual(re.findall(r"^ +path: (.+)$", job, re.M),
                         ["${{ runner.temp }}/connected-public.json"])
        self.assertNotIn("always()", job)

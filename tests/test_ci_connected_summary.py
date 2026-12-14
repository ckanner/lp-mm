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
            "TestConnectedPairSetup": "connected_pair_setup_test.go",
            "TestConnectedCustomerLimit": "connected_limit_test.go",
            "TestConnectedCustomer": "connected_customer_test.go",
            "TestConnectedDealer": "connected_dealer_test.go",
            "TestConnectedDesk": "connected_test.go",
            "TestConnectedInvestigation": "connected_review_test.go",
            "TestConnectedFXRecon": "connected_fx_recon_test.go",
        }[test]
        roles = {
            "TestConnectedPairSetup": ["首配复核", "法币禁报"],
            "TestConnectedCustomerLimit": ["客户限额拒绝与原号重试"],
            "TestConnectedCustomer": ["客户连续成交与会话恢复"],
            "TestConnectedDealer": ["代客改价", "客户回看", "改价审计", "客户隔离"],
            "TestConnectedDesk": ["客户交易", "客户只读", "运营操作", "内部只读", "交易员"],
            "TestConnectedInvestigation": ["触发对冲", "外单核查"],
            "TestConnectedFXRecon": ["外汇对账"],
        }[test]
        for role in roles:
            rows.append(f"    {source}:42: passed · {role} · 注销、清理与跨站检查 · 25 ms ")
        rows.append(f"--- PASS: {test} (1.23s)")
    rows += ["PASS", "ok  \tgithub.com/ckanner/lp-mm/backend/tests/integration\t4.000s"]
    return "\n".join(rows) + "\n"


class TestConnectedSummary(unittest.TestCase):
    def test_only_fixed_counts_for_every_test_order(self):
        for order in permutations(EXPECTED):
            report = summary(sample(order))
            self.assertEqual(report, {"scope": "SYNTHETIC_CONNECTED", "deskRoles": 5, "hedgeTrigger": 1,
                                      "investigation": 1, "fxReconciliation": 1, "dealerOrder": 1,
                                      "customerReview": 1, "priceAudit": 1, "partyIsolation": 1, "customerRecovery": 1,
                                      "customerLimit": 1, "pairSetup": 1, "fiatClosed": 1, "releaseApproved": False})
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

    def test_extras_cannot_be_hidden_behind_sixteen_successes(self):
        valid = sample(list(EXPECTED))
        marker = "=== RUN   TestConnectedDealer\n"
        for state in ("skipped", "failed", "interrupted", "timedOut", "passed"):
            row = f"    connected_dealer_test.go:84: {state} · 代客改价 · 初始化 · 0 ms\n"
            for damaged in (row + valid, valid.replace(marker, marker + row),
                            valid.replace("\nPASS\n", f"\n{row}PASS\n")):
                self.assertEqual(damaged.count("注销、清理与跨站检查"), 16)
                with self.assertRaises(ValueError):
                    summary(damaged)
        swapped = valid.replace("运营操作", "占位").replace("内部只读", "运营操作").replace("占位", "内部只读")
        with self.assertRaises(ValueError):
            summary(swapped)

    def test_dealer_chain_owns_all_four_steps_in_order(self):
        valid = sample(list(EXPECTED))
        with self.assertRaises(ValueError):
            summary(sample([test for test in EXPECTED if test != "TestConnectedDealer"]))
        with self.assertRaises(ValueError):
            summary(valid.replace("connected_dealer_test.go", "connected_test.go"))
        sequence = ["代客改价", "客户回看", "改价审计", "客户隔离"]
        for i, role in enumerate(sequence):
            for damaged in (re.sub(r".*" + role + r".*\n", "", valid),
                            valid.replace(role, sequence[(i + 1) % len(sequence)]),
                            valid.replace("passed · " + role, "skipped · " + role)):
                with self.assertRaises(ValueError):
                    summary(damaged)
        for order in permutations(sequence):
            if list(order) == sequence:
                continue
            changed = re.sub("|".join(sequence), lambda m: order[sequence.index(m[0])], valid)
            with self.assertRaises(ValueError):
                summary(changed)

    def test_must_prove_one_distinct_fx_journey(self):
        valid = sample(list(EXPECTED))
        self.assertEqual(valid.count("passed · "), 16)
        self.assertEqual(valid.count("passed · 外汇对账 · "), 1)
        for damaged in (
            sample([test for test in EXPECTED if test != "TestConnectedFXRecon"]),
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

    def test_setup_and_customer_must_run_in_order_on_their_own_database(self):
        valid = sample(list(EXPECTED))
        pair = "TestConnectedPairSetup"
        for damaged in (
            sample([name for name in EXPECTED if name != pair]), sample([*EXPECTED, pair]),
            valid.replace("connected_pair_setup_test.go", "connected_test.go"),
            valid.replace("首配复核", "占位").replace("法币禁报", "首配复核").replace("占位", "法币禁报"),
            valid.replace("首配复核", "运营操作"), valid.replace("法币禁报", "客户交易"),
            re.sub(r".*首配复核.*\n", "", valid), re.sub(r".*法币禁报.*\n", "", valid),
            valid.replace("passed · 法币禁报", "skipped · 法币禁报"),
        ):
            with self.assertRaises(ValueError):
                summary(damaged)

    def test_customer_recovery_must_pass_once_in_its_own_journey(self):
        valid = sample(list(EXPECTED))
        role = "客户连续成交与会话恢复"
        self.assertEqual(valid.count(f"passed · {role} · "), 1)
        for damaged in (
            sample([test for test in EXPECTED if test != "TestConnectedCustomer"]),
            sample([*EXPECTED, "TestConnectedCustomer"]),
            valid.replace("connected_customer_test.go", "connected_dealer_test.go"),
            re.sub(rf".*{role}.*\n", "", valid),
            valid.replace(role, "客户交易"),
            valid.replace(f"{role} · 注销、清理与跨站检查", f"{role} · 初始化"),
            valid.replace(f"passed · {role}", f"skipped · {role}"),
            valid.replace(f"passed · {role}", f"failed · {role}"),
        ):
            with self.assertRaises(ValueError):
                summary(damaged)

    def test_limit_path_cannot_be_substituted_by_customer_recovery(self):
        valid = sample(list(EXPECTED))
        test = "TestConnectedCustomerLimit"
        role = "客户限额拒绝与原号重试"
        self.assertEqual(valid.count(f"passed · {role} · "), 1)
        for damaged in (
            sample([name for name in EXPECTED if name != test]), sample([*EXPECTED, test]),
            valid.replace("connected_limit_test.go", "connected_customer_test.go"),
            valid.replace("connected_customer_test.go", "connected_limit_test.go"),
            re.sub(rf".*{role}.*\n", "", valid), valid.replace(role, "客户连续成交与会话恢复"),
            valid.replace(f"{role} · 注销、清理与跨站检查", f"{role} · 初始化"),
            valid.replace(f"passed · {role}", f"skipped · {role}"),
            valid.replace(f"passed · {role}", f"failed · {role}"),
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

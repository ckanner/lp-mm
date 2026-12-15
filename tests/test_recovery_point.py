from pathlib import Path
import sys
import tomllib
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import check_recovery_point as pitr  # noqa: E402


class TestRecoveryPoint(unittest.TestCase):
    def test_task_and_ci_run_real_archive(self):
        job = "python3 -B scripts/check_recovery_point.py"
        tasks = tomllib.loads((ROOT / "mise.toml").read_text())["tasks"]
        self.assertEqual(tasks["dev:recovery-check"]["run"], job)
        self.assertIn('LPMM_TEST_PG_BIN="$work/postgres/bin" ' + job,
                      (ROOT / "scripts/ci_materials.sh").read_text().splitlines())

    def test_require_all_evidence(self):
        cut = pitr.Point("posting", "1/FF", {"receipts": "original"}, {"inventory": 1})
        state = "t|paused|1/FF|on|off|t"
        with patch.object(pitr, "sql", return_value=state) as identity, \
                patch.object(pitr, "tables", return_value=cut.tables) as data, \
                patch.object(pitr, "balances", return_value=cut.ledger) as ledger:
            pitr.verify(None, cut)
            for index, wrong in enumerate(["f", "pause requested", "1/FE", "off", "on", "f"]):
                fields = state.split("|")
                fields[index] = wrong
                identity.return_value = "|".join(fields)
                with self.subTest(index=index), self.assertRaisesRegex(pitr.LocalError, "位置或只读"):
                    pitr.verify(None, cut)
            identity.return_value = state
            ledger.return_value = {"inventory": 2}
            with self.assertRaisesRegex(pitr.LocalError, "余额"):
                pitr.verify(None, cut)
            ledger.return_value = cut.ledger
            for wrong in ({}, {"receipts": "later"}, {**cut.tables, "extra": "unexpected"}):
                data.return_value = wrong
                with self.subTest(tables=wrong), self.assertRaisesRegex(pitr.LocalError, "逐表"):
                    pitr.verify(None, cut)

    def test_empty_catalogue_is_not_evidence(self):
        with patch.object(pitr, "sql", return_value=""):
            with self.assertRaisesRegex(pitr.LocalError, "清单不完整"):
                pitr.tables(None)

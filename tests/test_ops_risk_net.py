"""Operations risk snapshots carry a required, nullable, signed posted amount."""
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class RiskNetWire(unittest.TestCase):
    def test_currency_net_is_exact_even_if_the_desk_has_no_position(self):
        models = json.loads(ops.TARGET.read_text())["components"]["schemas"]
        risk = json.loads(ops.FIXTURES.read_text())["risk"]
        risk["positions"] = []
        row = risk["balances"][0]
        row.update(bank=None, venue=None, broker=None, margin=None)
        for value in (None, "0", "-1", "-0.000000000000000001", "9" * 38, "-" + "9" * 20 + "." + "1" * 18):
            with self.subTest(valid=value):
                row["net"] = value
                ops.validate(models, risk, ops.ref("Risk"), "risk")
        for value in (0, 1.5, "-0", "-0.000", "+1", "01", "1e-2", "9" * 39, "9" * 21 + "." + "1" * 18, "0." + "1" * 19):
            with self.subTest(invalid=value), self.assertRaises(ValueError):
                row["net"] = value
                ops.validate(models, risk, ops.ref("Risk"), "risk")
        del row["net"]
        with self.assertRaises(ValueError):
            ops.validate(models, risk, ops.ref("Risk"), "risk")

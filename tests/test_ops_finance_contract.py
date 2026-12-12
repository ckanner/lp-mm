"""Check finance-specific read constraints directly against the exported contract."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class FinanceWire(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.models = json.loads(ops.TARGET.read_text())["components"]["schemas"]

    def check(self, item, model="ReconLine"):
        ops.validate(self.models, item, ops.ref(model), model)

    def test_orphan_hold_is_never_a_general_reference(self):
        sample = json.loads(ops.FIXTURES.with_name("missing-obligation.json").read_text())
        self.check(sample)
        for change in [
            {"reference":"B7/H10/S1"}, {"reference":"B0/H1/S?"}, {"reference":"B1/H1/S??"},
            {"reference":"B1/H0/S?"}, {"reference":"B1/H1/S?account"}, {"observed":"0"},
            {"code":"SETTLE-03"}, {"layer":"EXTERNAL"}, {"field":"USED"}, {"severity":"YELLOW"},
            {"state":"UNKNOWN"}, {"difference":"0"}, {"reason":"MISSING_EXTERNAL"},
        ]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.check(dict(sample, **change))

    def test_link_groups_are_bounded_and_distinct(self):
        samples = json.loads(ops.FIXTURES.with_name("journal-links.json").read_text())
        first = samples["first"]
        self.check(first, "BookJournal")
        for field, new_value in [
            ("links", first["links"]+[samples["last"]["links"][0]]),
            ("links", first["links"][:-1]+first["links"][:1]),
            ("linkCount", None), ("linkCount", 50),
            ("nextLinkCursor",""), ("nextLinkCursor",first["nextLinkCursor"]+"?"),
        ]:
            item=deepcopy(first)
            if new_value is None:
                del item[field]
            else:
                item[field]=new_value
            with self.subTest(field=field, value=str(new_value)[:64]), self.assertRaises(ValueError):
                self.check(item, "BookJournal")

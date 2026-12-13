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

    def test_venue_identifiers_are_text_even_when_named_like_local_markers(self):
        sample = json.loads(ops.FIXTURES.with_name("recon-literal.json").read_text())
        for row in sample.values():
            self.check(row)
            self.check(dict(row, expected="NO_OBLIGATION", observed="NO_OBLIGATION",
                            id="M-1-1", state="MATCH", severity="NONE", reason=""))
            legacy = dict(row)
            del legacy["orderKind"]
            self.check(legacy)
            for patch in [
                {"code": "SETTLE-04"}, {"layer": "SETTLEMENT"},
                {"expected": "B1/H1/S?"}, {"observed": "?"}, {"reference": "B1/H1/S?"},
                {"expected": "[UNCONFIRMED]", "field": "ORDER_ID"}, {"observed": "[UNCONFIRMED]"},
                {"expected": "123", "observed": "123.0", "difference": "0"},
                {"expected": "123", "observed": "124", "difference": "1"},
                {"field": "PRICE", "expected": "NO_OBLIGATION"},
                {"field": "STATE", "observed": "NO_OBLIGATION"},
            ]:
                with self.subTest(field=row["field"], change=patch), self.assertRaises(ValueError):
                    self.check(dict(legacy, **patch))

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

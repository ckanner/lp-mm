"""Historical rules bind the applied snapshot and never offer current alternatives."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class RuleHistoryContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = json.loads(ops.TARGET.read_text())
        cls.route = spec["paths"]["/ops/v1/rule-history"]
        cls.schemas = spec["components"]["schemas"]
        cls.items = json.loads(ops.FIXTURES.with_name("rule-history.json").read_text())

    def check(self, value):
        ops.validate(self.schemas, value, ops.ref("RuleHistory"), "RuleHistory")

    def test_precise_query_and_reader_scope(self):
        self.assertEqual(set(self.route), {"get"})
        api = self.route["get"]
        params = {x["name"]: x for x in api["parameters"]}
        self.assertEqual(set(params), {"operationId", "actor", "resourceId"})
        self.assertTrue(all(p["required"] and p["in"] == "query" for p in params.values()))
        self.assertEqual(params["resourceId"]["schema"]["pattern"], ops.PROFILE_KEY)
        for key in ("CONFIG_READ", "AUDIT_READ", "OPS_CONTEXT"):
            self.assertIn(key, json.dumps(api))

    def test_history_status_and_evidence_have_one_shape(self):
        self.assertEqual(set(self.items), {"RATING", "SCHEDULE", "QUOTE_TEMPLATE", "LEGACY_UNAVAILABLE"})
        for kind, item in self.items.items():
            self.check(item)
            if kind == "LEGACY_UNAVAILABLE":
                self.assertNotIn("detail", item)
                invalid = dict(item, detail=self.items["RATING"]["detail"])
            else:
                self.assertEqual(item["detail"]["kind"], kind)
                invalid = dict(item)
                del invalid["detail"]
            for malformed in [invalid, dict(item, detail=None), dict(item, status="ASSUMED"),
                              dict(item, status="RECORDED" if kind == "LEGACY_UNAVAILABLE" else "LEGACY_UNAVAILABLE"),
                              dict(item, current={})]:
                with self.subTest(kind=kind), self.assertRaises(ValueError):
                    self.check(malformed)

    def test_independent_approval_revisions_and_exact_context(self):
        for kind, item in self.items.items():
            if kind == "LEGACY_UNAVAILABLE":
                continue
            other = self.items["SCHEDULE" if kind != "SCHEDULE" else "RATING"]["detail"]
            invalid = [
                {"kind": other["kind"]}, {"resourceId": other["resourceId"]},
                {"current": other["current"]}, {"selected": other["selected"]},
                {"detailFingerprint": "f"*63}, {"detailFingerprint": "F"*64},
                {"boardBefore": "0"}, {"boardAfter": 2}, {"options": []},
                {"sourceBefore": "1" if kind == "SCHEDULE" else ""},
                {"sourceAfter": "2" if kind == "SCHEDULE" else "0"},
            ]
            invalid.extend({
                "QUOTE_TEMPLATE": [{"pair": "BTC"}, {"subject": ""}, {"venue": "alpha"}],
                "SCHEDULE": [{"account": ""}, {"venue": ""}, {"party": "client"}],
                "RATING": [{"party": ""}, {"instrument": "BTC/USDT"}],
            }[kind])
            for patch in invalid:
                record = deepcopy(item)
                record["detail"].update(patch)
                with self.subTest(kind=kind, patch=patch), self.assertRaises(ValueError):
                    self.check(record)

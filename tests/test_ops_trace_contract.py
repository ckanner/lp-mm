"""Check paged trace responses against the checked-in OpenAPI projection."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class TraceContract(unittest.TestCase):
    def setUp(self):
        self.spec = json.loads(ops.TARGET.read_text())
        self.models = self.spec["components"]["schemas"]
        data = json.loads(ops.FIXTURES.with_name("reconciliation-pages.json").read_text())
        self.sample, self.detail = data["summary"], data["first"]
        self.sample["page"] = dict(snapshot="a"*64, offset=0, take=3, total=3,
                                   orderCount=1, fillCount=1, entryCount=1, evidenceCount=1, nextCursor="")

    def validate(self, value):
        ops.validate(self.models, value, ops.ref("Trace"), "response")

    def test_party_pattern_matches_trade_audit_only(self):
        def params(endpoint):
            route = self.spec["paths"]["/ops/v1/" + endpoint]["get"]
            return {p["name"]: p["schema"] for p in route["parameters"]}

        audit = params("audit-log")
        trade = self.models["TradeAudit"]["properties"]["party"]
        cash = params("cash-events")["party"]
        for key in ("actor", "party"):
            self.assertEqual(audit[key]["pattern"], trade["pattern"])
            for historical in ("client.1:HK", "A" + ":" * 63):
                ops.validate(self.models, historical, audit[key], key)
                with self.assertRaises(ValueError):
                    ops.validate(self.models, historical, cash, "party")
            for bad in (".client", "a|b", "A" + ":" * 64):
                with self.assertRaises(ValueError):
                    ops.validate(self.models, bad, audit[key], key)
        ops.validate(self.models, "client_1-HK", cash, "party")

    def test_null_or_summary(self):
        self.validate(self.sample)
        self.validate(dict(self.sample, batch=None))
        for key in ("cursors", "findings"):
            bad = deepcopy(self.sample)
            self.assertTrue(self.detail[key])
            bad["batch"][key] = self.detail[key]
            with self.subTest(detail=key), self.assertRaises(ValueError):
                self.validate(bad)
        for key in ("summaryOnly", "entity", "checks", "findings", "cursors"):
            bad = deepcopy(self.sample)
            del bad["batch"][key]
            with self.subTest(missing=key), self.assertRaises(ValueError):
                self.validate(bad)
        with self.assertRaises(ValueError):
            self.validate(dict(self.sample, batch=dict(self.sample["batch"], summaryOnly=False)))

    def test_window_shape(self):
        page = self.sample["page"]
        params = self.spec["paths"]["/ops/v1/traces/{id}"]["get"]["parameters"]
        cursor = next(item["schema"] for item in params if item["name"] == "cursor")
        token = "T.F1.3."+"a"*64
        ops.validate(self.models, token, cursor, "cursor")
        self.validate(dict(self.sample, page=dict(page, total=6, evidenceCount=4, nextCursor=token)))
        for wrong in ("", "L"+token[1:], "R"+token[1:], "T.F1.03."+"b"*64, token[:-1], token+"x"):
            with self.subTest(token=wrong), self.assertRaises(ValueError):
                ops.validate(self.models, wrong, cursor, "cursor")
        for changes in (dict(offset=-1), dict(take=0), dict(take=401), dict(total=2**31), dict(total=0),
                        dict(nextCursor="R"+token[1:]), dict(snapshot="A"*64), dict(orderCount=True),
                        dict(entryCount=-1), dict(fillCount="1"), dict(evidenceCount=None)):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                self.validate(dict(self.sample, page=dict(page, **changes)))
        for key in page:
            with self.subTest(missing=key), self.assertRaises(ValueError):
                self.validate(dict(self.sample, page={k: v for k, v in page.items() if k != key}))

    def test_trade_reference_is_one_required_parameter(self):
        paths = self.spec["paths"]
        old, new = (paths["/ops/v1/traces" + suffix]["get"] for suffix in ("/{id}", ""))
        self.assertEqual(old["operationId"], "readTrace")
        self.assertEqual(new["operationId"], "readTraceByReference")
        self.assertEqual(new["x-required-grant"], "RISK_READ")
        self.assertEqual(new["responses"], old["responses"])
        self.assertEqual(new["description"], old["description"])
        for grant in ("RISK_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS",
                      "EXTERNAL_READ", "CASH_READ", "RECON_READ"):
            self.assertIn(grant, new["description"])
        self.assertEqual([p["name"] for p in old["parameters"]], ["id", "cursor"])
        ref, cursor = new["parameters"]
        self.assertEqual((ref["name"], ref["in"], ref["required"]), ("reference", "query", True))
        self.assertEqual(cursor, old["parameters"][-1])
        limit = "A." + "q"*122 + "/b:9"
        self.assertEqual(len(limit), 128)
        for good in ["Q1", "A.b:1/2", "a_--.", limit]:
            ops.validate(self.models, good, ref["schema"], "reference")
        for bad in ["", ":a", "a#b", "a?b", "a%2Fb", "a&ref=b", "A\n", "原单", limit+"0"]:
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                ops.validate(self.models, bad, ref["schema"], "reference")
        with self.assertRaises(ValueError):
            ops.validate(self.models, limit, old["parameters"][0]["schema"], "id")

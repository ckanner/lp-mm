"""Pin the operator's selection to a closed, typed schedule, rating or quote curve."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class ApprovedValues(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schemas = json.loads(ops.TARGET.read_text())["components"]["schemas"]
        cls.pages = json.loads(ops.FIXTURES.with_name("rule-details.json").read_text())
        cls.base = json.loads(ops.FIXTURES.with_name("board-commands.json").read_text())["ruleChange"]

    def check(self, value, model="Rule"):
        ops.validate(self.schemas, value, ops.ref(model), model)

    def row(self, kind):
        return deepcopy(self.pages[kind]["items"][0])

    def test_invalid_book_only_marks_blocked_legs_and_pairs(self):
        pair = json.loads(ops.FIXTURES.with_name("policyboard.json").read_text())["active-pairs"]["items"][0]
        for model, example in (("ActivePair", pair), ("BoardLeg", pair["legs"][0])):
            self.check(example, model)
            self.check(dict(example, blocked=True, bookInvalid=True), model)
            for blocked, marker in ((False, True), (True, False), (True, None), (True, "true"), (True, 1)):
                with self.subTest(model=model, blocked=blocked, marker=marker), self.assertRaises(ValueError):
                    self.check(dict(example, blocked=blocked, bookInvalid=marker), model)

    def test_selection_is_bound_only_on_writes_to_named_rules(self):
        self.check(self.base, "RuleChange")
        with self.assertRaises(ValueError):
            self.check(dict(self.base, detailFingerprint="a"*64), "RuleChange")
        for kind in self.pages:
            row = self.row(kind)
            raw = dict(self.base, resourceId=row["resourceId"], oldValue=row["value"], value=row["options"][0])
            with self.subTest(kind=kind):
                with self.assertRaises(ValueError):
                    self.check(raw, "RuleChange")
                for proof in ["", "0"*63, "F"*64, "0"*65, "z"*64, None]:
                    with self.assertRaises(ValueError):
                        self.check(dict(raw, detailFingerprint=proof), "RuleChange")
                self.check(dict(raw, detailFingerprint=row["detail"]["fingerprint"]), "RuleChange")

    def test_setup_requires_an_approved_alias_and_a_recorded_snapshot(self):
        example = json.loads(ops.FIXTURES.with_name("pair-setup.json").read_text())
        cmd = example["change"]
        row = example["page"]["items"][0]
        record = example["history"]
        for model, item in (("RuleChange", cmd), ("Rule", row), ("RuleHistory", record)):
            self.check(item, model)
        for model, item, patches in [
            ("RuleChange", cmd, [{"oldValue": "0"}, {"value": "bad.id"}, {"value": "UNCONFIGURED"},
                                  {"detailFingerprint": ""}, {"detailFingerprint": "z" * 64}]),
            ("Rule", row, [{"options": []}, {"options": row["options"] * 2}, {"options": ["bad.id"]},
                           {"value": "0"}, {"kind": "PAIR_ENABLED"}, {"section": "venues"}]),
            ("RuleHistory", record, [
                {"audit": dict(record["audit"], **patch)} for patch in (
                    {"oldValue": "0"}, {"newValue": "bad.id"}, {"kind": "RATING"},
                    {"resourceId": "RATING-" + "1" * 24}, {"section": "parties"},
                )
            ]),
        ]:
            for patch in patches:
                with self.subTest(model=model, patch=patch), self.assertRaises(ValueError):
                    self.check(dict(item, **patch), model)
        no_proof = dict(cmd)
        del no_proof["detailFingerprint"]
        with self.assertRaises(ValueError):
            self.check(no_proof, "RuleChange")
        for status in ("LEGACY_UNAVAILABLE", "RECORDED"):
            with self.subTest(status=status), self.assertRaises(ValueError):
                self.check(dict(audit=record["audit"], status=status), "RuleHistory")
        routes = json.loads(ops.TARGET.read_text())["paths"]
        for route in ("/ops/v1/rules", "/ops/v1/rule-history"):
            self.assertIn("REGISTRY_READ", routes[route]["get"]["x-required-grant"])

    def test_detail_is_strict_and_optional_for_lists(self):
        for kind, page in self.pages.items():
            self.check(page, "RulePage")
            row = self.row(kind)
            detail = row.pop("detail")
            self.check(row)
            for foreign in [self.row(k)["detail"] for k in self.pages if k != kind] + [
                None, dict(detail, options=[detail["options"][0]]*129),
                dict(detail, fingerprint="x"*64), dict(detail, extra=True),
                dict(detail, current=dict(detail["current"], unknown="hidden"))
            ]:
                with self.subTest(kind=kind), self.assertRaises(ValueError):
                    self.check(dict(row, detail=foreign))
            with self.assertRaises(ValueError):
                self.check(dict(row, kind="SHORT_BAND", detail=detail))

    def test_grandfathered_five_tiers_are_not_a_new_selection(self):
        row = self.row("QUOTE_TEMPLATE")
        tiers = row["detail"]["current"]["tiers"]
        self.assertEqual(len(tiers), 5)
        for invalid in [[], tiers, [dict(tiers[0], through="0")],
                        [dict(tiers[0], through="9"*39)], [dict(tiers[0], extraBps="10000")]]:
            row["detail"]["options"][0]["tiers"] = invalid
            with self.subTest(tiers=invalid), self.assertRaises(ValueError):
                self.check(row)
        row["detail"]["options"][0]["tiers"] = tiers[:4]
        self.check(row)

    def test_schedule_precision_and_rating_multiplier(self):
        for change in [{"zone": "Asia/Shanghai"}, {"maxLevels": 0}, {"always": 1},
                       {"pauses": None}, {"sessions": []}, {"always": True}, {"sessions": [{"start": "2026-01-01T00:00:00.123Z",
                                                        "end": "2026-01-01T00:00:00.123456Z"}]}]:
            row = self.row("SCHEDULE")
            row["detail"]["options"][0].update(change)
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.check(row)
        for multiplier in ["0", "-1", 1, "1."+"0"*19, "9"*39, "0.00"]:
            row = self.row("RATING")
            row["detail"]["current"]["multiplier"] = multiplier
            with self.subTest(multiplier=multiplier), self.assertRaises(ValueError):
                self.check(row)

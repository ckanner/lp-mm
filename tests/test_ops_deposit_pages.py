"""Verified settlement purpose and a bounded, unambiguous collateral report."""
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class DepositWire(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.models = json.loads(ops.TARGET.read_text())["components"]["schemas"]
        fixtures = json.loads(ops.FIXTURES.read_text())
        cls.deposit = fixtures["capacity"]["capacity"]["deposit"]
        cls.live = fixtures["obligation"]
        cls.current = cls.models["Receipt"]["properties"]["current"]

    def test_legacy_sources_are_read_only(self):
        source = self.live["sources"][0]
        for drop in (["purpose"], ["account"], ["account", "purpose"]):
            old = {k: v for k, v in source.items() if k not in drop}
            historical = {**self.live, "sources": [old]}
            ops.validate(self.models, historical, self.current, "receipt")
            with self.assertRaises(ValueError):
                ops.validate(self.models, historical, ops.ref("Obligation"), "live")

    def test_review_projection_and_legacy_receipts(self):
        terms = ops.ref("Obligation")
        review = {**self.live, "state": "REVIEW", "reviewReason": "OVERDUE"}
        prior = {k: v for k, v in review.items() if k not in ("dueAt", "reviewReason")}
        ops.validate(self.models, prior, self.current, "legacy")
        for spec in (terms, self.current):
            for code in ("OVERDUE", "EARLY_DELIVERY", "DISPUTED", "REVERSED"):
                ops.validate(self.models, {**review, "reviewReason": code}, spec, "review")
            for bad in ({**prior, "dueAt": self.live["dueAt"]},
                        {**prior, "reviewReason": "DISPUTED"},
                        {**review, "reviewReason": "UNKNOWN"}, {**review, "state": "CLOSED"},
                        {**review, "dueAt": self.live["asOf"]}, {**review, "asOf": self.live["dueAt"]}):
                with self.assertRaises(ValueError):
                    ops.validate(self.models, bad, spec, "inconsistent")
        for bad in (prior, {**self.live, "allocationOnly": True}):
            with self.assertRaises(ValueError):
                ops.validate(self.models, bad, terms, "incomplete")
        ops.validate(self.models, {**review, "allocationOnly": True}, self.current, "receipt")

    def test_non_interchangeable_source_purposes(self):
        source = self.live["sources"][0]
        for purpose, direction in (("RECEIPT", "IN"), ("DEPOSIT", "IN"), ("DELIVERY", "OUT")):
            current = {**source, "purpose": purpose, "direction": direction}
            for target in (self.current, ops.ref("Obligation")):
                ops.validate(self.models, {**self.live, "sources": [current]}, target, "valid")
                for bad in ({"direction": "IN" if direction == "OUT" else "OUT"}, {"purpose": "OTHER"}):
                    with self.assertRaises(ValueError):
                        ops.validate(self.models, {**self.live, "sources": [{**current, **bad}]}, target, "bad")

    def test_nullable_breakdown_is_atomic(self):
        target = ops.ref("Deposit")
        fields = ("verified", "withdrawal", "offset")
        missing = {**self.deposit, **dict.fromkeys(fields)}
        ops.validate(self.models, missing, target, "unavailable")
        for key in fields:
            for bad in ({**self.deposit, key: None}, {**missing, key: "0"},
                        {k: v for k, v in missing.items() if k != key}, {**self.deposit, key: "9"*39}):
                with self.assertRaises(ValueError):
                    ops.validate(self.models, bad, target, "partial")
        with self.assertRaises(ValueError):
            ops.validate(self.models, {**missing, "count": "0", "proof": ""}, target, "empty")

    def test_aggregate_may_not_point_to_one_of_several_journals(self):
        page = {**self.deposit, "proof": "", "count": "2", "nextCursor": "lot-2"}
        target = ops.ref("Deposit")
        ops.validate(self.models, page, target, "page")
        redacted = {k: v for k, v in page.items() if k not in ("items", "nextCursor")}
        ops.validate(self.models, redacted, target, "summary")
        for bad in (
            {**redacted, "nextCursor": "lot-2"}, {**page, "count": "1"},
            {**page, "proof": "J-8"}, {**page, "count": "02"}, {**page, "items": []},
            {**page, "nextCursor": ""}, {**page, "items": page["items"] * 101},
            {**page, "items": [{**page["items"][0], "journal": "J-0"}]},
        ):
            with self.assertRaises(ValueError):
                ops.validate(self.models, bad, target, "bad")


if __name__ == "__main__":
    unittest.main()

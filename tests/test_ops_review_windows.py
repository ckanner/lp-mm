"""Strict source and cursor domains for live and archived fill windows."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class ReviewDeliveryContract(unittest.TestCase):
    def setUp(self):
        self.contract = json.loads(ops.TARGET.read_text())
        self.models = self.contract["components"]["schemas"]
        self.fixture = json.loads(ops.FIXTURES.read_text())
        self.current = self.models["Receipt"]["properties"]["current"]
        self.live = ops.ref("ReviewCase")

    def test_window(self):
        item = deepcopy(self.fixture["reviewCase"])
        page = dict(source="LIVE", offset=0, take=50, bookedCount=52, previewCount=100,
                    snapshot="c" * 64, nextCursor="L.F1.50." + "d" * 64)
        item["page"] = page
        ops.validate(self.models, item, self.live, "live")
        with self.assertRaises(ValueError):
            ops.validate(self.models, item, self.current, "live-in-archive")
        for key, value in [
            ("source", "RECEIPT"), ("source", "OTHER"), ("offset", -1), ("offset", "0"),
            ("take", 0), ("take", 51), ("take", True), ("bookedCount", 2**31),
            ("previewCount", -1), ("snapshot", "f" * 63), ("nextCursor", "L.50." + "a" * 64),
            ("nextCursor", "R.F1.50." + "a" * 64), ("nextCursor", "L.F1.01." + "c" * 64),
        ]:
            with self.subTest(key=key, value=value), self.assertRaises(ValueError):
                ops.validate(self.models, dict(item, page=dict(page, **{key: value})), self.live, "invalid")
        page.update(source="RECEIPT", nextCursor="")
        ops.validate(self.models, item, self.current, "receipt")
        with self.assertRaises(ValueError):
            ops.validate(self.models, item, self.live, "archive-in-live")
        del item["clientId"], item["preview"]
        ops.validate(self.models, item, self.current, "legacy")
        page.update(source="LIVE")
        with self.assertRaises(ValueError):
            ops.validate(self.models, item, self.current, "wrong-legacy-origin")

    def test_routes(self):
        for path, prefix, wrong in [
            ("/ops/v1/external-orders/{id}/review", "L", "R"),
            ("/ops/v1/operations/{id}", "R", "L"),
        ]:
            routes = self.contract["paths"][path]
            params = routes["get"]["parameters"]
            spec = next(v["schema"] for v in params if v["name"] == "cursor")
            suffix = ".F1.50." + "3" * 64
            ops.validate(self.models, prefix + suffix, spec, "cursor")
            for token in (wrong + suffix, "", "L.50." + "a" * 64):
                with self.assertRaises(ValueError):
                    ops.validate(self.models, token, spec, "wrong-cursor")
            self.assertFalse(any(v["name"] == "cursor" for v in routes.get("post", {}).get("parameters", [])))


if __name__ == "__main__":
    unittest.main()

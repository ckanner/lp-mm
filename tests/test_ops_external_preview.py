"""ReviewCase previews on live GETs and immutable operation receipts."""
from copy import deepcopy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import operations as ops


class PreviewWire(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.models = json.loads(ops.TARGET.read_text())["components"]["schemas"]
        cls.case = json.loads(ops.FIXTURES.read_text())["reviewCase"]
        cls.current = cls.models["Receipt"]["properties"]["current"]
        cls.live = ops.ref("ReviewCase")

    def reject_both(self, document):
        for target in (self.live, self.current):
            with self.assertRaises(ValueError):
                ops.validate(self.models, document, target, "external")

    def test_only_immutable_receipts_allow_both_fields_absent(self):
        legacy = dict(self.case)
        del legacy["clientId"], legacy["preview"]
        ops.validate(self.models, legacy, self.current, "legacy")
        with self.assertRaises(ValueError):
            ops.validate(self.models, legacy, self.live, "live")
        for key in ("clientId", "preview"):
            broken = dict(self.case)
            del broken[key]
            self.reject_both(broken)

    def test_raw_proof_and_malformed_previews_are_not_responses(self):
        for path, value in [
            (("preview", "fills", 0, "comparison"), "OK"), (("preview",), None), (("proof",), ""), (("clientId",), ""), (("checkedAt",), None),
            (("preview", "verifier"), "not permitted"), (("preview", "status"), "UNKNOWN"),
            (("preview", "remoteId"), ""), (("preview", "filled"), 0),
            (("preview", "fills", 0, "quantity"), "0"), (("preview", "fills", 0, "feeAsset"), "BTC"),
            (("preview", "fills", 1, "feeAsset"), ""), (("preview", "fills", 1, "fee"), "1e-9"),
            (("preview", "fills", 1, "fee"), "0.0000000000000000001"), (("preview", "fills", 1, "price"), "-1"),
        ]:
            with self.subTest(path=path):
                broken = deepcopy(self.case)
                target = broken
                for key in path[:-1]:
                    target = target[key]
                target[path[-1]] = value
                self.reject_both(broken)


if __name__ == "__main__":
    unittest.main()

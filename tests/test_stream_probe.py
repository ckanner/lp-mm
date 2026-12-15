"""T44 measurement controls. No server, user database or secret files."""
import argparse
import io
import json
from contextlib import redirect_stdout
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import stream_probe as probe  # noqa: E402
import stream_staircase as stairs  # noqa: E402


class StreamEvidence(unittest.TestCase):
    def test_levels(self):
        self.assertEqual(stairs.levels("10,30,50"), (10, 30, 50))
        for raw in ("0", "1", "30,10", "10,10", "61", "40,50,60", "2,"):
            with self.subTest(raw=raw), self.assertRaises((ValueError, argparse.ArgumentTypeError)):
                stairs.levels(raw)

    def test_closed_loop_burst(self):
        samples = [(0, 1000*i, 200, {"fake": "discard"}) for i in range(1, 21)]
        out = io.StringIO()
        with redirect_stdout(out):
            stairs.report("quote", 20, samples)
        data = json.loads(out.getvalue())
        self.assertNotIn("discard", out.getvalue())
        self.assertEqual(data["peak"], 20)
        self.assertEqual(data["p50_us"], 10)
        self.assertEqual(data["p95_us"], 19)
        self.assertEqual(data["p99_us"], 20)
        self.assertEqual(data["requests_per_sec_x1000"], 10**9)
        with self.assertRaises(probe.LocalError):
            stairs.report("missing", 21, samples)
        with self.assertRaises(probe.LocalError):
            stairs.report("serial", 2, [(0, 10, 200, {}), (10, 20, 200, {})])

    def test_overload_requires_expected_cause(self):
        class Results:
            def map(self, send, indexes):
                return [(0, 100, 200, {}), (0, 200, 429, {"code": "WRONG"})]
        with redirect_stdout(io.StringIO()), self.assertRaises(probe.LocalError):
            stairs.burst(Results(), None, "overload", [{}, {}], "trader/depth")

    def test_uncertain_order_read_only(self):
        class Results:
            def map(self, send, indexes):
                return [(0, 100, 200, {}), (0, 200, 0, {})]
        auth = {"id": "second"}
        with redirect_stdout(io.StringIO()), patch.object(probe.local, "request", return_value=(200, {}, b"")) as lookup:
            with self.assertRaises(probe.LocalError):
                stairs.burst(Results(), None, "order", [{}, auth], "orders",
                             [{"clientOrderId": "first"}, {"clientOrderId": "second"}])
            lookup.assert_called_once_with(None, probe.PORTS[1], probe.HOST, "/v1/orders/by-client-id/second", headers=auth)

    def test_incomplete_measurement(self):
        rows = [(None, {"quote": (1000, 2001)}) for _ in range(15)]
        self.assertEqual(probe.summarize(rows, "quote"), {"count": 15, "p95_us": 2, "max_us": 2})
        with self.assertRaises(probe.LocalError):
            probe.summarize(rows[:-1], "quote")
        with self.assertRaises(probe.LocalError):
            probe.summarize(rows, "depth")


if __name__ == "__main__":
    unittest.main()

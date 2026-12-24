"""T44 measurement controls. No server, user database or secret files."""
import argparse
import io
import json
from contextlib import nullcontext, redirect_stdout
from decimal import Decimal
from http.client import IncompleteRead
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import compare_orders  # noqa: E402
import decision_probe  # noqa: E402
import stream_probe as probe  # noqa: E402
import stream_staircase as stairs  # noqa: E402


class StreamEvidence(unittest.TestCase):
    def test_lookup_must_finish_inside_lock_window(self):
        ok = [3, 3, True, 3000, {"orderId": "O7"}, [{"orderId": "O7"}]]
        decision_probe.check(*ok)
        for index, value in [(0, 1), (1, 0), (1, 5), (2, False), (3, 0), (3, 1_000_000),
                             (5, []), (5, [{"orderId": "O8"}])]:
            with self.subTest(index=index, value=value), self.assertRaises(stairs.LocalError):
                decision_probe.check(*ok[:index], value, *ok[index+1:])

    def test_levels(self):
        self.assertEqual(stairs.levels("10,30,50"), (10, 30, 50))
        for raw in ("0", "1", "30,10", "10,10", "61", "40,50,60", "2,"):
            with self.subTest(raw=raw), self.assertRaises((ValueError, argparse.ArgumentTypeError)):
                stairs.levels(raw)

    def test_depth_requires_position_revision_count_and_matching_legs(self):
        with patch.object(stairs.svc, "sql_command", return_value=[]), patch.object(stairs.local, "run") as run:
            run.return_value = b"[25,25,25]"
            compare_orders.check_lots(None, 25)
            for bad in ([], [None, 0, 0], [24, 25, 25], [25, 24, 24], [25, 26, 25], [25, 25, 24]):
                run.return_value = json.dumps(bad)
                with self.subTest(bad=bad), self.assertRaisesRegex(stairs.LocalError, "批次"):
                    compare_orders.check_lots(None, 25)

    def test_growth_alternates_at_equal_depth_and_checks_each_book(self):
        names = list(range(50))
        args = ("BA", [("new", (1, 2)), ("old", (3, 4))], [(None, names)]*2, names, 2)
        cuts, calls = [], []

        def trade(root, pool, group, wave, ports, *, quantity):
            self.assertEqual(quantity, "0.001")
            calls.append((wave, root, group))
            return [(root, wave, user) for user in group]

        def verify(root, batches, receipts):
            self.assertEqual(receipts, [(root, wave, user) for wave, group in enumerate(batches) for user in group])
            cuts.append((root, len(receipts)))
            return {"orders": len(receipts)}

        with patch.object(stairs, "trade", trade), patch.object(compare_orders, "check_lots") as check, \
                patch.object(compare_orders.soak, "snapshot", verify), \
                patch.object(compare_orders.time, "sleep"), redirect_stdout(io.StringIO()):
            compare_orders.compare_growth(*args)
            self.assertEqual([call.args for call in check.call_args_list],
                             [(arm, 25*min(w+1, 3) + 50*max(w-2, 0)) for w, arm, _ in calls])
            self.assertEqual(cuts, [(arm, n) for n in (75, 225, 525, 1725) for arm in ("new", "old")])
            self.assertEqual(calls, [(wave, arm, group)
                                     for wave, group in enumerate([names[:25], names[25:], names[:25]] + [names]*33)
                                     for arm in (("new", "old") if wave % 2 == 0 else ("old", "new"))])
            with patch.object(stairs, "trade", return_value=[]), self.assertRaisesRegex(stairs.LocalError, "不完整"):
                compare_orders.compare_growth(*args)
            with patch.object(compare_orders.soak, "LONG", ()), self.assertRaisesRegex(stairs.LocalError, "缺少"):
                compare_orders.compare_growth(*args)

    def test_read_pairs_keep_the_receipt_and_check_both_ledgers(self):
        receipt = [dict(clientOrderId="stairs-0", quoteId="Q1", quantity="0.01", price="70070")]
        args = ("AB", [("a", (1, 2)), ("b", (3, 4))], [(None, [{}])]*2, ["client"], 1)
        with patch.object(stairs, "trade", return_value=receipt), patch.object(
                stairs, "burst", return_value=receipt) as burst, patch.object(
                stairs, "verify_books") as verify, patch.object(stairs.local, "run", return_value=b"{}"), patch.object(
                stairs.svc, "sql_command", return_value=[]), patch.object(compare_orders.time, "sleep"), redirect_stdout(io.StringIO()):
            compare_orders.compare_reads(*args)
            self.assertEqual(verify.call_count, 2)
            self.assertEqual(burst.call_count, 40)
            calls = [(call.args[1], call.args[2]) for call in burst.call_args_list]
            self.assertEqual(calls[::2], [(root, "replay" if n % 4 < 2 else "lookup")
                                          for n in range(10) for root in ("ab" if n % 2 == 0 else "ba")])
            self.assertEqual(burst.call_args_list[0].args[5][0]["seenPrice"], "70070")
            burst.return_value = [dict(receipt[0], quoteId="Q2")]
            with self.assertRaisesRegex(probe.LocalError, "回执"):
                compare_orders.compare_reads(*args)
            self.assertEqual(verify.call_count, 2)

    def test_paired_order_and_failure(self):
        out = io.StringIO()
        calls = []
        def install(names, ports, binary):
            self.assertEqual(len(names), 50)
            return nullcontext((binary, ports))

        def run(site, session, names, steps, readers):
            self.assertEqual((site[0], steps, readers), (session, (10, 30, 50), 96))
            calls.append(site)

        with patch.object(stairs, "installation", install), patch.object(
                stairs, "sign_in", lambda sites, names: [s[0] for s in sites]), patch.object(
                stairs, "exercise", run), redirect_stdout(out):
            compare_orders.compare({"A": "old", "B": "new"}, 2)
        left, right = compare_orders.PORT_PAIRS
        self.assertEqual(calls, [("old", left), ("new", right), ("new", left), ("old", right)])
        self.assertEqual(json.loads(out.getvalue().splitlines()[-1]), dict(completed=2, canScale=False))
        failed = io.StringIO()
        with patch.object(stairs, "installation", install), patch.object(
                stairs, "sign_in", return_value=[1, 2]), patch.object(
                stairs, "exercise", side_effect=probe.LocalError("no receipt")) as exercise, redirect_stdout(failed):
            with self.assertRaises(probe.LocalError):
                compare_orders.compare({"A": "old", "B": "new"}, 2)
        exercise.assert_called_once()
        self.assertNotIn("completed", failed.getvalue())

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

    def test_partial_overlap_is_not_a_full_order_burst(self):
        samples = [(i*1000, i*1000+1500, 200, {}) for i in range(50)]
        with self.assertRaisesRegex(probe.LocalError, "成交峰值"):
            stairs.report("order", 50, samples)
        for group in ("quote", "replay", "lookup"):
            with self.subTest(group=group), self.assertRaisesRegex(probe.LocalError, "峰值"):
                stairs.report(group, 50, samples)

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

    def test_unknowns_checked_before_peak_failure(self):
        class Results:
            def map(self, send, indexes):
                return [(0, 100, 0, {}), (101, 200, 502, {})]
        auth = [{"id": "first"}, {"id": "second"}]
        out = io.StringIO()
        with redirect_stdout(out), patch.object(probe.local, "request", side_effect=[
                IncompleteRead(b""), (200, {}, b"")]) as lookup, self.assertRaises(probe.LocalError):
            stairs.burst(Results(), None, "order", auth, "orders",
                         [{"clientOrderId": "x"}, {"clientOrderId": "y"}])
        self.assertEqual([c.args[3] for c in lookup.call_args_list],
                         ["/v1/orders/by-client-id/x", "/v1/orders/by-client-id/y"])
        self.assertEqual([c.kwargs["headers"] for c in lookup.call_args_list], auth)
        self.assertEqual(json.loads(out.getvalue()), dict(unknown_orders=2, unknown_orders_found=1))

    def test_incomplete_measurement(self):
        rows = [(None, {"quote": (1000, 2001)}) for _ in range(15)]
        self.assertEqual(probe.summarize(rows, "quote"), {"count": 15, "p95_us": 2, "max_us": 2})
        with self.assertRaises(probe.LocalError):
            probe.summarize(rows[:-1], "quote")
        with self.assertRaises(probe.LocalError):
            probe.summarize(rows, "depth")

    def test_staircase_reconciles_each_customer_and_trade(self):
        receipts = [dict(quoteId=f"Q{i}", orderId=f"O{i}", fillId=f"F{i}") for i in range(5)]
        orders = [["a", "stairs-0", "Q0", "O0", "F0"], ["b", "stairs-0", "Q1", "O1", "F1"],
                  ["a", "stairs-1", "Q2", "O2", "F2"], ["b", "stairs-1", "Q3", "O3", "F3"],
                  ["c", "stairs-1", "Q4", "O4", "F4"]]
        usage = [["c", "USD", Decimal("700.78"), Decimal("0.01")],
                 ["a", "USD", Decimal("1401.56"), Decimal("0.02")],
                 ["b", "USD", Decimal("1401.56"), Decimal("0.02")]]
        books = dict(orders=orders[::-1], counts=[5]*7, journals=7, entries=24, settled=0, sent=0,
                     lines=20, balances=0, usage=usage, days=0, net="-0.05")

        def verify(**overrides):
            stairs.verify_books(["a", "b", "c"], (2, 3), receipts, books | overrides)

        verify()
        # The totals still match when two merchant keys or amounts are swapped.
        swapped = [["b", *orders[0][1:]], ["a", *orders[1][1:]], *orders[2:]]
        mixed = [["a", *usage[0][1:]], ["c", *usage[1][1:]], usage[2]]
        even = [[name, "USD", Decimal("70070")*size, size] for name, _, _, size in usage]
        for field, bad in (("orders", swapped), ("orders", None), ("counts", [5]*6+[6]),
                           ("journals", 8), ("entries", 25), ("settled", 1), ("sent", 1),
                           ("lines", 19), ("balances", 1), ("usage", mixed), ("usage", even), ("usage", None),
                           ("days", 1), ("net", "-0.050000000000000001"), ("net", None)):
            with self.subTest(field=field), self.assertRaises(probe.LocalError):
                verify(**{field: bad})


if __name__ == "__main__":
    unittest.main()

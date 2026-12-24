"""Scheduler tests and negative controls. No network or user database."""
from collections import Counter
from contextlib import redirect_stdout
from decimal import Decimal
import io
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import soak_orders as soak  # noqa: E402
import stream_staircase as stairs  # noqa: E402


class SoakEvidence(unittest.TestCase):
    def schedule(self, *, omit_renewal=False, short=False):
        names = [f"merchant{i}" for i in range(50)]
        auth = [(name, -130) for name in names]
        last = dict(auth)
        times, renewed, checks, cuts = [], [], Counter(), []
        clock = 0
        rotations = dict(soak.ROTATIONS)
        if omit_renewal:
            rotations.pop(135*60+20)

        def active(account):
            name, start = account
            soak.require(clock-start < 3600, "绝对时限")
            soak.require(clock-last[name] < 600, "闲置时限")
            last[name] = clock

        def trade(root, pool, group, wave, ports, *, quantity, latency):
            times.append((clock, len(group)))
            self.assertEqual(quantity, "0.001")
            for account in group:
                active(account)
            for key in ("quote", "order", "replay", "lookup"):
                latency[key].extend([1]*len(group))
            return [a[0] for a in group]

        def history(site, account, receipt, samples):
            active(account)
            self.assertEqual(receipt, account[0])
            checks[receipt] += 1
            samples["historical_lookup"].append(4)
            samples["historical_replay"].append(3)

        def login(root, role, name, *, ports):
            renewed.append((clock, name))
            return name, clock

        def snapshot(root, batches, receipts):
            cuts.append(len(receipts))
            return {"orders": len(receipts)}

        def sleep(delay):
            nonlocal clock
            clock += delay
            if short and clock == 9900:
                clock -= 1

        with patch.object(soak, "ROTATIONS", rotations), patch.object(stairs, "trade", trade), \
                patch.object(soak, "check_history", history), patch.object(stairs, "login", login), \
                patch.object(soak, "snapshot", snapshot), patch.object(soak.time, "sleep", sleep), \
                patch.object(soak.time, "monotonic", lambda: clock), redirect_stdout(io.StringIO()):
            summary = soak.exercise((None, soak.PORTS), names, auth, False)
        self.assertEqual(summary, {"result": "LOCAL_SOAK_ONLY", "elapsed_ms": 9_900_000, "waves": 36,
                                   "orders": 1725, "history_pairs": 1944, "renewed": 150,
                                   "canScale": False, "canTrade": False, "canRelease": False})
        self.assertEqual(cuts, [75, 225, 525, 1725])
        self.assertEqual(times, [(t, 25) for t in range(0, 900, 300)]
                         + [(t, 50) for t in range(900, 1800, 300)]
                         + [(t, 50) for t in range(1800, 2700, 150)]
                         + [(t, 50) for t in range(2700, 9900, 300)])
        self.assertEqual(Counter(n for _, n in renewed), Counter({n: 3 for n in names}))
        self.assertEqual(max(Counter(t//60 for t, _ in renewed).values()), 10)
        self.assertEqual(set(checks), set(names))
        self.assertEqual(sum(checks.values()), 1944)

    def test_whole_run_including_idle_and_absolute_expiry(self):
        self.schedule()
        with self.assertRaisesRegex(soak.LocalError, "绝对时限"):
            self.schedule(omit_renewal=True)
        with self.assertRaisesRegex(soak.LocalError, "提前"):
            self.schedule(short=True)

    def test_missed_tick_and_empty_report(self):
        with patch.object(soak.time, "monotonic", return_value=11), patch.object(soak.time, "sleep"):
            with self.assertRaisesRegex(soak.LocalError, "节拍缺失"):
                soak.wait_until(1, 5, 5)
        empty = dict.fromkeys(("quote", "order", "lookup", "replay", "historical_lookup", "historical_replay"), [])
        for missing in ({}, empty):
            with self.assertRaises(soak.LocalError):
                soak.statistics(missing, 0, 0)
        samples = {k: list(range(1, 21)) for k in empty}
        actual = soak.statistics(samples, 20, 20)
        self.assertEqual(actual["order"], dict(count=20, p50_us=10, p95_us=19, p99_us=20, max_us=20))
        for bad in ([1]*19, [0]*20, [1]*21):
            with self.assertRaises(soak.LocalError):
                soak.statistics(samples | {"lookup": bad}, 20, 20)

    def test_history_timeout_records_operation_without_retry_or_identifiers(self):
        receipt = dict(clientOrderId="private-order", quoteId="private-quote")
        ok = (200, {}, json.dumps(receipt))
        failure = TimeoutError("private detail")
        for group, replies in (("historical_lookup", [failure]), ("historical_replay", [ok, failure])):
            samples = {"historical_lookup": [], "historical_replay": []}
            with patch.object(stairs.local, "request", side_effect=replies) as send, \
                    patch.object(soak.time, "monotonic_ns", side_effect=[0, 4_000_000_001]*2):
                with self.assertRaisesRegex(soak.LocalError, f"^{group} TimeoutError elapsed_us=4000001$"):
                    soak.check_history((None, soak.PORTS), {}, receipt, samples)
            self.assertEqual(send.call_count, len(replies))
            self.assertEqual(samples[group], [])

    def test_history_failure_preserves_tick_and_fails_run(self):
        out = io.StringIO()
        with patch.object(stairs, "trade", return_value=[{}, {}]), \
                patch.object(soak, "wait_until", return_value=1), redirect_stdout(out), \
                patch.object(soak, "check_history", side_effect=soak.LocalError("history failure")) as read:
            with self.assertRaisesRegex(soak.LocalError, "history failure"):
                soak.exercise((None, soak.PORTS), ["a", "b"], [{}, {}], True)
        read.assert_called_once()
        self.assertEqual(json.loads(out.getvalue().splitlines()[-1]), {
            "failed_phase": "half", "failed_tick_s": 1, "completed_waves": 1,
            "completed_history_pairs": 0, **soak.NEVER})

    def test_history_requires_unchanged_original(self):
        r = dict(clientOrderId="stairs-0", quoteId="quote", orderId="committed")
        exact = (200, {}, json.dumps(r))
        samples = {"historical_lookup": [], "historical_replay": []}
        with patch.object(stairs.local, "request", return_value=exact) as request:
            soak.check_history((None, soak.PORTS), {}, r, samples)
            self.assertEqual(request.call_args_list[0].args[3:5], ("/v1/orders/by-client-id/stairs-0", None))
            self.assertEqual(request.call_args.args[4],
                             dict(clientOrderId="stairs-0", quoteId="quote", quantity="0.001", seenPrice="70070"))
        for replies in ((exact, (200, {}, "{}")), ((201, {}, json.dumps(r)), exact)):
            with patch.object(stairs.local, "request", side_effect=replies), self.assertRaises(soak.LocalError):
                soak.check_history((None, soak.PORTS), {}, r, samples)

    def test_smaller_notional_and_alternating_merchants(self):
        order = dict(quoteId="q", orderId="o", fillId="f")
        other = dict(quoteId="p", orderId="n", fillId="e")
        batches = [["b"], ["a"]]
        usage = [[n, "USD", Decimal("70.08"), Decimal("0.001")] for n in ("a", "b")]
        books = dict(orders=[["b", "stairs-0", "q", "o", "f"], ["a", "stairs-1", "p", "n", "e"]],
                     counts=[2]*7, journals=4, entries=12, settled=0, sent=0,
                     lines=8, balances=0, usage=usage, days=0, net="-0.002")
        stairs.verify_batches(batches, [order, other], books, "0.001")
        with self.assertRaisesRegex(soak.LocalError, "梯度"):
            stairs.verify_books(["b"], [2], [order, other], books)
        for names, quantity in ((batches, "0.01"), (batches[::-1], "0.001"), ([["b", "b"]], "0.001")):
            with self.assertRaises(soak.LocalError):
                stairs.verify_batches(names, [order, other], books, quantity)
        with self.assertRaises(KeyError):
            stairs.book_query("0.0010")
        self.assertEqual(stairs.BOOKS.replace(b"0.01", b"0.001").replace(b"700.78", b"70.08").replace(b"700.7", b"70.07"),
                         stairs.book_query("0.001"))


if __name__ == "__main__":
    unittest.main()

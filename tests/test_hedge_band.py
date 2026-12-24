"""Synthetic-only tests. No transport, process, filesystem or database calls."""
from datetime import datetime, timedelta
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import Mock, call, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import hedge_band as band

_BASE = datetime(2026, 12, 12, 9)
_US = (_BASE-datetime(1970, 1, 1)) // timedelta(microseconds=1)
_ROW = ["1"*19, "2"*64] + [True] * len(band._CHECKS)


def _time(ms):
    return (_BASE+timedelta(milliseconds=ms)).isoformat(timespec="milliseconds")+"Z"


def _receipt(n):
    buy = n == 1
    side, qty, price = ("BUY", "0.15", "70110.02") if buy else ("SELL", "0.05", "69920.01")
    return dict(clientOrderId=f"hedge-{n}", orderId=f"O{n}", fillId=f"F{n}", quoteId=f"Quote{n}",
                pair="BTC/USDT", side=side, quantity=qty, price=price, usedQuantity=qty, revision="2",
                amount="10516.51" if buy else "3496", remainingQuantity="0.05" if buy else "0.15",
                filledAt=_time(0 if buy else 10000), remainingLevels=[dict(quantity="0.05", price="70120.02")]
                if buy else [dict(quantity=q, price=price) for q in ("0.05", "0.15")])


def _order(path):
    n = int(path.split("/")[-2][2:])
    levels = [("70000",), ("70039.96", "70079.96"), ("69990",)][n-1]
    qty = "0.1" if n == 2 else "0.05"
    return dict(externalId=f"H-{n}", clientId="H-"+str(n)*34, account="demo", venue="alpha",
                pair="BTC/USDT", state="FILLED", side="SELL" if n == 3 else "BUY", held="0", released="0",
                requested=qty, confirmed=qty, fills=[dict(fillId=f"sim-50-{n}-{i}", quantity="0.05", price=p,
                    at=_time((250,8250,18250)[n-1]+i), proof=f"probe:{n}") for i, p in enumerate(levels, 1)])


def _note(n):
    return dict(mode="auto", sends=n, writes=n, lookups=n, fillQueries=n, open=False, pending=False,
                empty=0, reconnects=0, rebuilds=0, writeUs=_US+(250000, 8250000, 18250000)[n-1],
                writeHash=str(n)*64)


class BandTest(unittest.TestCase):
    def setUp(self):
        self.root, self.tools = Path("/private/tmp/local"), Path("/only-local/pg")
        self.enterContext(patch.object(band.ledger, "_local", return_value=("same",)))
        self.psql = self.enterContext(patch.object(band.ledger, "_psql", return_value=json.dumps(_ROW).encode()))
        self.place = Mock(side_effect=lambda buyer, n, *args: _receipt(n))
        self.wait = Mock(side_effect=lambda root, service, mode, n, *args: _note(n))
        self.waiting = dict(reason="WAITING", since=_time(0), dueAt=_time(8000), band="0.1", sendable="0")
        self.settled = dict(reason="SETTLED", band="0.1", sendable="0")
        self.pos = Mock(side_effect=lambda dealer, qty: self.settled if qty == "0" else self.waiting)
        self.reader = Mock(side_effect=_order)
        self.buyer = Mock(side_effect=lambda path, account: _receipt(int(path[-1])))
        self.dealer = Mock(return_value=dict(scope="ALL", revision="1", commandId="", requestedAt="", phase="RUNNING",
            required=["simulation-1"], nodes=[dict(id="simulation-1", state="RUNNING", at="")]))

    def run_band(self):
        with patch("builtins.print"):
            band.exercise(self.root, self.tools, None, "auto", self.buyer, self.dealer, self.reader,
                          place=self.place, wait_cut=self.wait, position=self.pos)

    def test_same_cut_three_writes_two_customer_orders(self):
        self.run_band()
        self.assertEqual(self.place.call_args_list, [call(self.buyer, 1, "BUY", "0.15", "70110.02"),
                                                      call(self.buyer, 2, "SELL", "0.05", "69920.01")])
        self.assertEqual(self.wait.call_args_list, [call(self.root, None, "auto", n, n, False) for n in (1, 2, 3)])
        self.assertEqual(self.pos.call_args_list, [call(self.dealer, q) for q in ("-0.1", "0", "0")])
        self.assertEqual((self.reader.call_count, self.buyer.call_count, self.psql.call_count), (6, 4, 3))
        for n, item in enumerate(self.psql.call_args_list, 1):
            run, sql = item.args
            self.assertFalse(item.kwargs)
            self.assertEqual(run.cluster, "" if n == 1 else _ROW[0])
            self.assertEqual(run.client, self.tools / "psql")
            for i in (1, 2, 3):
                self.assertEqual(band.hedge.wire_values(_note(i)) in sql, i <= n)
            for value in ("Quote1", _time(0), "H-"+"1"*34):
                self.assertNotIn(value, sql)
            for value in ("w.at_us>=d.claimed_us AND w.at_us<d.deadline_us", "w.digest=encode(sha256",
                          "z.delta=l.quantity", "d.consumed=", "x.net=(SELECT sum(delta) FROM position_events)",
                          "10516.51,10517.57,", "3496,3496.35,", "=('client','USD',c.held)", "b.notional=c.held",
                          "z.customer_trade_id", "Asia/Hong_Kong", "7005.996", "EXCEPT ALL", "h.held=0", "h.sequence_no>", "f.executed_at"):
                self.assertIn(value, sql)

    def test_late_early_or_extra_write_rejected(self):
        for n, field, value in ((1, "writeUs", _US+1001000), (2, "writeUs", _US+7999999),
                                (3, "writeUs", _US+19001000), (1, "writeHash", "'bad"),
                                (2, "writes", 3), (2, "fillQueries", 1), (3, "pending", True)):
            self.wait.side_effect = [{**_note(k), **({field: value} if k == n else {})} for k in (1, 2, 3)]
            with self.subTest(n=n, field=field), self.assertRaises(band.LocalError):
                self.run_band()
        self.wait.side_effect = [_note(1)]
        self.waiting["dueAt"] = _time(8001)
        with self.assertRaises(band.LocalError):
            self.run_band()

    def test_wrong_band_stale_or_still_sendable_is_not_settled(self):
        for n, change in [(1, {"band": "0.2"}), (1, {"sendable": "0.05"}), (1, {"sendable": None}),
                          (2, {"reason": "WAITING"}), (3, {"reason": "UNVERIFIED"})]:
            self.pos.side_effect = [{**r, **(change if i == n else {})}
                                    for i, r in enumerate([self.waiting, self.settled, self.settled], 1)]
            with self.subTest(n=n, change=change), self.assertRaises(band.LocalError):
                self.run_band()

    def test_changed_original_and_misbooked_tier(self):
        for field, value in (("amount", "10516.5"), ("remainingLevels", []), ("price", "70070")):
            with self.assertRaises(band.LocalError):
                band._receipt(1, {**_receipt(1), field: value})
        for altered in ("extra", "missing", "price", "order", "client"):
            def read(path):
                item = _order(path)
                if path.endswith("H-1/review") and self.wait.call_count == 2 and altered == "client":
                    item["clientId"] = "H-"+"a"*34
                if path.endswith("H-2/review"):
                    if altered == "extra":
                        item["fills"].append(item["fills"][0])
                    if altered == "missing":
                        item["fills"].pop()
                    if altered == "order":
                        item["fills"].reverse()
                    if altered == "price":
                        item["fills"][0]["price"] = "70079.96"
                return item
            self.reader.side_effect = read
            self.wait.reset_mock()
            with self.subTest(altered=altered), self.assertRaises(band.LocalError):
                self.run_band()
        self.reader.side_effect = _order
        self.buyer.side_effect = [_receipt(1), {**_receipt(1), "quoteId": "other"}]
        with self.assertRaises(band.LocalError):
            self.run_band()

    def test_only_fixed_scope_and_wire_values(self):
        self.wait.side_effect = [_note(1), _note(2)]
        with patch.object(band.hedge, "wire_values", return_value="(1,0,''); SELECT 1;"):
            with self.assertRaises(band.LocalError):
                self.run_band()
        self.psql.assert_not_called()
        with patch.object(band.ledger, "_local", side_effect=[("original",), ("new",)]):
            with self.assertRaises(band.LocalError):
                self.run_band()
        self.psql.assert_not_called()

    def test_false_incomplete_or_cross_cluster_witness_fails(self):
        for i in range(len(_ROW)):
            changed = _ROW.copy()
            changed[i] = ("3"*19 if i == 0 else "4"*64 if i == 1 else 1)
            self.psql.side_effect = [json.dumps(v).encode() for v in (_ROW, changed)]
            with self.assertRaises(band.LocalError):
                self.run_band()
        for raw in (b"{}", b"[]", b"bad"):
            self.psql.side_effect = [raw]
            with self.assertRaises(band.LocalError):
                self.run_band()

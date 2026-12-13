"""Refuse mismatched IDs, partial evidence, wrong modes and out-of-time successes."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, call, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import rehearse_hedge as run
from local_demo import LocalError


def cut(mode="auto", writes=0, queries=0, active=False):
    empty = int(mode != "auto" and queries > 0)
    return {"mode": mode, "sends": writes, "writes": writes, "lookups": queries, "fillQueries": queries-empty,
            "writeUs": 1797145123000000 if writes else 0, "writeHash": "d"*64 if writes else "",
            "open": active, "pending": active, "empty": empty, "rebuilds": empty, "reconnects": empty}


class IsolatedLauncher(unittest.TestCase):
    def test_selection_off_by_default_and_materials_mutually_exclusive(self):
        with patch.object(run.app.shutil, "which", return_value="/tools/go"), patch.object(run.app, "run") as invoked:
            for mode in [None, "auto", "lost", "partial"]:
                run.app.build(Path("/private"), b"synthetic", hedge=mode)
                args, kw = invoked.call_args
                flags = args[0][args[0].index("-ldflags")+1]
                self.assertEqual("localHedge=" in flags, mode is not None)
                if mode:
                    self.assertIn(f".localHedge={mode}", flags)
                self.assertEqual(kw["env"]["GOPROXY"], "off")
            for invalid in ("", "live", "AUTO", "auto rest", 1):
                with self.assertRaises(LocalError):
                    run.app.build(Path("/private"), b"synthetic", hedge=invalid)
            with self.assertRaises(LocalError):
                run.app.build(Path("/private"), b"synthetic", hedge="lost", materials="3:"+"0"*64)
            self.assertEqual(invoked.call_count, 4)

    def test_no_smoke_or_ambient_database(self):
        with patch.object(sys, "argv", ["demo", "--smoke", "--hedge", "partial"]), \
                patch.object(run.app, "launch") as launch, self.assertRaises(LocalError):
            run.app.main()
        launch.assert_not_called()
        with patch.object(run.app, "build") as build:
            for key in ("PGUSER", "lpmm_test_dsn", "DATABASE_URL"):
                with patch.dict(os.environ, {key: "unused"}, clear=True), self.assertRaises(LocalError), \
                        run.sites(Path("/private"), "auto"):
                    self.fail("foreign settings reached local site")
            with self.assertRaises(LocalError), run.sites(Path("/private"), "live"):
                self.fail("unexpected mode")
            build.assert_not_called()

    def test_explicit_and_default_modes(self):
        with patch.object(run.os, "umask"), patch.object(run.signal, "signal"), patch.object(run, "run_case") as test:
            self.assertEqual(run.main(["--mode", "lost"]), 0)
            test.assert_called_once_with("lost")
            test.reset_mock()
            self.assertEqual(run.main([]), 0)
            self.assertEqual(test.call_args_list, [call("auto"), call("lost"), call("partial"), call("band")])
            with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                run.main(["--mode", "production"])


class Observation(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.path = self.root / "hedge.json"
        self.enterContext(patch.object(run.app, "STOP", False))

    def write(self, value):
        self.path.write_bytes(value if isinstance(value, bytes) else json.dumps(value).encode("ascii"))
        self.path.chmod(0o600)

    def test_file_is_private_regular_bounded_and_unique(self):
        value = cut()
        self.write(value)
        self.assertEqual(run.note(self.root, "auto"), value)
        self.path.chmod(0o644)
        with self.assertRaises(LocalError):
            run.note(self.root, "auto")
        self.path.chmod(0o600)
        other = self.root / "other"
        os.link(self.path, other)
        with self.assertRaises(LocalError):
            run.note(self.root, "auto")
        self.path.unlink()
        self.path.symlink_to(other)
        with self.assertRaises(LocalError):
            run.note(self.root, "auto")
        self.path.unlink()
        for invalid in (b"", b"[]", b"{", b"x"*513, b'{"writes": 1,'+json.dumps(value).encode()[1:]):
            self.write(invalid)
            with self.assertRaises(LocalError):
                run.note(self.root, "auto")

    def test_reject_ambiguous_or_missing_counter(self):
        value = cut("lost", 1, 1, True)
        self.write(value)
        self.assertEqual(run.note(self.root, "lost"), value)
        for change in ({"sends": True}, {"sends": 2}, {"lookups": -1}, {"mode": "auto"}, {"extra": 1},
                       {"fillQueries": 1}, {"pending": False}, {"open": 1}, {"writeUs": 0}, {"writeHash": "z"*64}):
            self.write({**value, **change})
            with self.assertRaises(LocalError):
                run.note(self.root, "lost")

    def wait(self, cut, readings, settle=False):
        with patch.object(run.app, "healthy"), patch.object(run, "note", return_value=cut), \
                patch.object(run.time, "monotonic", side_effect=readings), patch.object(run.time, "sleep") as pause:
            current = run.wait_cut(self.root, None, "auto", 0, 0, False, settle=settle)
            return current, pause.call_count

    def test_late_read_is_not_success(self):
        for t in [25, 25.1, 90]:
            with self.assertRaisesRegex(LocalError, "未按期"):
                self.wait(cut(), [0, t])
        self.assertEqual(self.wait(cut(), [0, 24.9]), (cut(), 0))
        self.assertEqual(self.wait(cut(), [0, 7.9, 8.1, 9], settle=True), (cut(), 2))
        with self.assertRaisesRegex(LocalError, "额外委托"):
            self.wait(cut(writes=1), [0, 0.1], settle=True)
        with patch.object(run.app, "STOP", True), self.assertRaisesRegex(LocalError, "中断"):
            self.wait(cut(), [0, 1])


class Journey(unittest.TestCase):
    def test_replay_price_and_time(self):
        quote = dict(pair="BTC/USDT", side="BUY", quoteId="Q", revision="1", usedQuantity="0",
                     serverTime="2026-12-13T01:00:00.000Z", expiresAt="2026-12-13T01:00:02.000Z",
                     levels=[dict(quantity="0.01", price="1"), dict(quantity="0.05", price="70070")])
        trade = dict(pair="BTC/USDT", side="BUY", quoteId="Q", quantity="0.05", clientOrderId="hedge-1",
                     filledAt="2026-12-13T01:00:00.123Z", price="70070")
        def purchase(rows):
            return run.place(Mock(side_effect=rows), 1, "BUY", "0.05", "70070")
        self.assertEqual(purchase([quote, trade, trade, trade]), trade)
        other = dict(trade, clientOrderId="other")
        for rows in [[dict(quote, levels=[])], [dict(quote, usedQuantity="0.05")], [quote, other],
                     [quote, dict(trade, filledAt="2026-12-13T01:00:02.001Z")],
                     [quote, trade, other], [quote, trade, trade, other]]:
            with self.assertRaises(LocalError):
                purchase(rows)

    def test_position_and_review_must_refer_to_the_original(self):
        row = dict(pair="BTC/USDT", net="-0.03", pending="0.03", sendable="0",
                   reason="UNVERIFIED", externalOrderId="ext")
        for change in ({}, {"sendable": "0.03"}, {"externalOrderId": ""}, {"net": "0"}, {"pending": "0"}):
            dealer = Mock(return_value={"positions": [{**row, **change}]})
            if change:
                with self.assertRaises(LocalError):
                    run.position(dealer, "-0.03", "0.03")
            else:
                self.assertEqual(run.position(dealer, "-0.03", "0.03"), row)
        order = dict(pair="BTC/USDT", side="BUY", externalId="ext", clientId="orig", venue="alpha", account="demo",
                     held="0.03", confirmed="0.02", released="0", fills=[{}])
        self.assertEqual(run.original_order(Mock(return_value=order), "ext", "0.02", "0.03"), "orig")
        for change in ({"released": "0.03"}, {"fills": []}, {"externalId": "wrong"}, {"side": "SELL"}):
            with self.assertRaises(LocalError):
                run.original_order(Mock(return_value={**order, **change}), "ext", "0.02", "0.03")

    def test_refusal_before_stop_and_write_identity(self):
        for mode in ("lost", "partial"):
            initial = cut(mode, 1, 1, True)
            changed = dict(cut(mode, 1, 2, mode == "partial"), writeUs=initial["writeUs"]+1)
            for different in (True, False):
                calls = []
                permission = {"stopped": True}
                def buyer(path, *args, **kwargs):
                    if path == "/quotes":
                        self.assertEqual([kwargs["want"], kwargs["error"]], [422, "NO_QUOTE"])
                        calls.append("rejected")
                        return {"requestId": "rq"}
                    self.assertEqual(path, "/orders/by-client-id/hedge-1")
                    return {"receipt": 1}
                def stop(*args):
                    calls.append("stop")
                    return permission
                def wait(*args, **kwargs):
                    query = args[4]
                    return changed if different and query > 1 else cut(mode, 1, query, args[5])
                with patch.object(run, "place", return_value={"receipt": 1}), patch.object(run.policy, "control"), \
                        patch.object(run.policy, "stopped", side_effect=stop), patch.object(run, "wait_cut", side_effect=wait), \
                        patch.object(run, "position", return_value={"externalOrderId": "ext", "dueAt": "due"}), \
                        patch.object(run, "original_order", return_value="orig"), patch.object(run, "note", return_value=initial), \
                        patch.object(run.hedge_ledger, "check") as check, redirect_stdout(io.StringIO()):
                    args = (None, None, None, mode, buyer, Mock(return_value=permission), None)
                    if different:
                        with self.assertRaisesRegex(LocalError, "原写出"):
                            run.exercise(*args)
                        check.assert_not_called()
                    else:
                        run.exercise(*args)
                        self.assertEqual(check.call_args.kwargs, {"rejection": "rq"})
                self.assertEqual(calls, ["rejected", "stop"] if mode == "partial" else ["rejected"])

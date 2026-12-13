"""Only synthetic accounts and private child pipes. No database or browser required."""
import base64
import contextlib
import hashlib
import hmac
import json
import os
from pathlib import Path
import socket
import sys
import tempfile
import unittest
from unittest.mock import Mock, call, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_statement as source
import rehearse_local as drill


class StatementProcess(unittest.TestCase):
    def test_child_only_publishes_its_preset_and_waits_for_each_outcome(self):
        with tempfile.TemporaryDirectory() as folder, drill.issuer(Path(folder)) as (proc, channel, run):
            channel.settimeout(5)
            with channel.makefile("rb") as inputs:
                secret = inputs.read(32)
                self.assertEqual(len(secret), 32)
                self.assertTrue(hashlib.sha256(secret).hexdigest() == run)
                drill.command(proc, b"SETTLE\n")
                rows = []
                for i, status in enumerate([b"DENIED"] * 17 + [b"RECORDED", b"DENIED", b"REPLAY"]):
                    line = inputs.readline(8193)
                    self.assertTrue(0 < len(line) < 8193 and line.endswith(b"\n"))
                    tag, raw = line[:-1].split(b" ", 1)
                    valid = hmac.compare_digest(tag, hmac.digest(secret, b"lpmm/local/v1\n" + raw, "sha256").hex().encode())
                    self.assertEqual(valid, i >= 2)
                    rows.append(json.loads(raw))
                    channel.sendall(status + b"\n")
                self.assertEqual(drill.receive(proc, 5, "未完成"), b"SETTLED")
                accepted, repeated, replay = rows[-3:]
                self.assertTrue(accepted == repeated)
                self.assertTrue(replay == {**accepted, "Sequence": 12})
                self.assertTrue(accepted["Run"] == run)
                self.assertEqual((accepted["Entity"], accepted["Purpose"], accepted["Sequence"]),
                                 ("issuer", "SETTLEMENT_PAIR", 11))
                self.assertTrue(rows[2]["Run"] != run)
                self.assertEqual(rows[3]["Sequence"], 2)
                self.assertNotEqual(rows[4]["Entity"], accepted["Entity"])
                self.assertLess(rows[5]["IssuedMS"], accepted["IssuedMS"] - 30000)
                self.assertGreater(rows[6]["IssuedMS"], accepted["IssuedMS"])
                self.assertNotEqual(rows[7]["Purpose"], accepted["Purpose"])
                self.assertEqual([x["Sequence"] for x in rows[7:18]], list(range(1, 12)))
                doc = json.loads(accepted["Document"])
                self.assertEqual(doc, dict(Party="client", External="alpha-demo", Version="1", Source="user-credit",
                                           Recipient="wallet", RecipientVersion="1", Received="3503.5", Delivered="-0.05",
                                           IncomingRef="a"*64, OutgoingRef="b"*64, AtMS=accepted["IssuedMS"]))
                mismatches = [json.loads(row["Document"]) for row in rows[8:17]]
                self.assertEqual(len({tuple(d.items()) for d in mismatches}), 9)
                self.assertNotIn(doc, mismatches)
        self.assertEqual(proc.returncode, 0)

    def test_source_rejects_missing_trigger_and_mismatched_reply(self):
        for trigger in (b"RECORD\n", b"SETTLE\n"):
            with self.subTest(trigger=trigger), tempfile.TemporaryDirectory() as folder:
                with self.assertRaises(drill.LocalError):
                    with drill.issuer(Path(folder)) as (proc, channel, _):
                        channel.settimeout(5)
                        drill.command(proc, trigger)
                        if trigger == b"SETTLE\n":
                            with channel.makefile("rb") as inputs:
                                self.assertEqual(len(inputs.read(32)), 32)
                                self.assertTrue(inputs.readline(8193).endswith(b"\n"))
                                channel.sendall(b"RECORDED\n")
                        self.assertEqual(proc.wait(timeout=5), 1)
                        drill.receive(proc, 1, "意外成功")
                self.assertTrue(channel.fileno() < 0 and proc.stdin.closed and proc.stdout.closed)

    def test_error_during_startup_stops_issuer_and_closes_all_handles(self):
        with tempfile.TemporaryDirectory() as folder, self.assertRaisesRegex(drill.LocalError, "测试中止"):
            with drill.issuer(Path(folder)) as (proc, channel, _):
                raise drill.LocalError("测试中止")
        self.assertIsNotNone(proc.poll())
        self.assertTrue(proc.stdin.closed and proc.stdout.closed and channel.fileno() < 0)

    def test_control_pipe_has_length_deadline_and_exact_boundaries(self):
        with contextlib.ExitStack() as group:
            read, write = os.pipe()
            stream = group.enter_context(os.fdopen(read, "rb", buffering=0))
            group.callback(os.close, write)
            proc = Mock(stdout=stream)
            proc.poll.return_value = None
            os.write(write, b"one\ntwo\npartial")
            self.assertEqual(drill.receive(proc, 1, "stage"), b"one")
            self.assertEqual(drill.receive(proc, 1, "stage"), b"two")
            with self.assertRaisesRegex(drill.LocalError, "^stage$"):
                drill.receive(proc, 0.02, "stage")
            os.write(write, b"x"*80+b"\n")
            with self.assertRaisesRegex(drill.LocalError, "^stage$"):
                drill.receive(proc, 1, "stage")
            proc.stdin.write.side_effect = BrokenPipeError()
            with self.assertRaises(drill.LocalError):
                drill.command(proc, b"END\n")

    def test_acknowledgement_is_exact_and_bounded(self):
        for ack in (b"", b"OK", b"OK\nunexpected\n", b"OK\r\n", b"X"*17):
            with self.subTest(ack=ack), contextlib.ExitStack() as group:
                a, b = socket.socketpair()
                group.enter_context(a)
                group.enter_context(b)
                a.settimeout(1)
                b.sendall(ack)
                b.shutdown(socket.SHUT_WR)
                with self.assertRaises(ValueError):
                    source.check(a, b"synthetic\n", b"OK")


class ReceiptBarrier(unittest.TestCase):
    """Run the real launcher sequence with no browser, server or database."""
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.sync = self.root / "after-sync"
        (self.root / "package.json").write_text('{"engines":{"node":"test"}}')
        for app in ("platform", "ops"):
            index = self.root / "apps" / app / "dist" / "index.html"
            index.parent.mkdir(parents=True)
            index.touch()
        self.enterContext(patch.object(drill.app, "WEB", self.root))
        self.enterContext(patch.object(drill.app, "run", return_value=b"vtest"))
        self.enterContext(patch.object(drill.shutil, "which", return_value="node"))
        self.enterContext(patch.object(drill.app, "healthy"))
        self.enterContext(patch.object(drill, "next_login"))
        self.enterContext(patch.object(drill, "trade", return_value="receipt"))
        self.enterContext(patch.object(drill, "fixture", return_value=self.root / "fixture"))
        self.enterContext(patch.object(drill, "command"))
        self.enterContext(patch.object(drill, "receive", return_value=b"SETTLED"))
        self.enterContext(patch.object(drill, "stop_browser"))
        self.browser = self.enterContext(patch.object(drill.subprocess, "Popen", side_effect=self.launch))
        self.ledger = self.enterContext(patch.object(drill, "ledger"))
        self.ledger.before.return_value = "original"
        self.ledger.recorded.return_value = "proofs"
        self.ledger.collected.side_effect = self.collected
        self.ledger.settled.side_effect = self.settled
        self.final = self.sync / "settled"
        self.skip = False
        self.early_exit = False

    def launch(self, args, *, env, **kwargs):
        self.assertEqual(args[-1], "materials.spec.ts")
        phase = env["LPMM_MATERIALS_PHASE"]
        child = Mock(returncode=0)
        child.poll.return_value = 0 if self.skip else None
        if phase == "after":
            self.assertEqual(env["LPMM_AFTER_SYNC"], str(self.sync))
            self.assertEqual(list(self.sync.iterdir()), [])
            if not self.skip:
                self.signal(self.sync)
                child.poll.side_effect = self.advance
        else:
            self.assertEqual(phase, "before")
            self.assertNotIn("LPMM_AFTER_SYNC", env)
        self.assertFalse(set(env) & {"PGHOST", "PGDATABASE", "LPMM_TEST_PG_BIN", "LPMM_TEST_DSN"})
        output = ("passed · 独立原件与同笔客户成交 · 注销、清理与跨站检查 · 120 ms\n"
                  f"LPMM_MATERIALS_{phase.upper()}_OK\n联调 passed\n")
        child.communicate.return_value = (output.encode(), None)
        return child

    @staticmethod
    def signal(path):
        fd = os.open(path / "ready", os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(fd, "wb") as out:
            out.write(b"READY\n")

    def advance(self):
        if not (self.sync / "done").exists():
            self.assertFalse(self.final.exists())
            return None
        self.assertEqual((self.sync / "done").read_bytes(), b"VERIFIED\n")
        if self.early_exit:
            return 0
        if not (self.final / "ready").exists():
            self.signal(self.final)
        return None

    def settled(self, collected):
        self.assertEqual(collected, "collected")
        self.assertEqual((self.final / "ready").read_bytes(), b"READY\n")
        self.assertFalse((self.final / "done").exists())
        self.ledger.replayed.assert_not_called()
        return "settled"

    def collected(self, proofs):
        self.assertEqual(proofs, "proofs")
        self.assertEqual((self.sync / "ready").read_bytes(), b"READY\n")
        self.assertFalse((self.sync / "done").exists())
        self.ledger.settled.assert_not_called()
        return "collected"

    def exercise(self, *, api_only=False):
        drill.exercise(self.root, "tools", {}, Mock(), Mock(), api_only=api_only, rollback=False)

    def test_receipt_read_precedes_acknowledgement_and_final_read(self):
        self.exercise()
        self.assertEqual(self.browser.call_count, 2)
        self.assertEqual(self.ledger.method_calls, [call.before(self.root, "tools", "receipt"),
                         call.unchanged("original"), call.recorded("original"),
                         call.collected("proofs"), call.settled("collected"), call.replayed("settled")])
        self.assertEqual((self.sync / "done").read_bytes(), b"VERIFIED\n")
        self.assertEqual((self.sync / "done").stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.final / "done").read_bytes(), b"VERIFIED\n")
        self.assertEqual((self.final / "done").stat().st_mode & 0o777, 0o600)

    def test_green_report_after_first_barrier_is_not_complete(self):
        self.early_exit = True
        with self.assertRaisesRegex(drill.LocalError, "缺少交付核销截点"):
            self.exercise()
        self.ledger.settled.assert_not_called()
        self.ledger.replayed.assert_not_called()

    def test_failed_delivery_snapshot_cannot_start_replay(self):
        self.ledger.settled.side_effect = drill.LocalError("结清异常")
        with self.assertRaisesRegex(drill.LocalError, "结清异常"):
            self.exercise()
        self.assertFalse((self.final / "done").exists())
        self.ledger.replayed.assert_not_called()

    def test_replay_drift_fails_after_both_barriers(self):
        self.ledger.replayed.side_effect = drill.LocalError("回放改写")
        with self.assertRaisesRegex(drill.LocalError, "回放改写"):
            self.exercise()
        self.assertEqual((self.final / "done").read_bytes(), b"VERIFIED\n")

    def test_rejected_snapshot_cannot_resume_browser(self):
        self.ledger.collected.side_effect = drill.LocalError("核验失败")
        with self.assertRaisesRegex(drill.LocalError, "核验失败"):
            self.exercise()
        self.assertFalse((self.sync / "done").exists())
        self.ledger.settled.assert_not_called()

    def test_green_report_without_ready_cannot_pass(self):
        self.skip = True
        with self.assertRaisesRegex(drill.LocalError, "缺少收款核销截点"):
            self.exercise()
        self.ledger.collected.assert_not_called()
        self.ledger.settled.assert_not_called()

    def test_api_only_stops_at_proof_import(self):
        self.exercise(api_only=True)
        self.browser.assert_not_called()
        self.assertFalse(self.sync.exists())
        self.assertEqual(self.ledger.method_calls, [call.before(self.root, "tools", "receipt"), call.recorded("original")])

    def test_sync_is_required_only_after_import(self):
        for phase, coordinate in (("after", None), ("before", Mock())):
            with self.assertRaisesRegex(drill.LocalError, "网页核验阶段无效"):
                drill.browser(self.root, "fixture", phase, coordinate=coordinate)
        self.browser.assert_not_called()


class MaterialGate(unittest.TestCase):
    def test_exact_browser_receipt_and_diagnostics(self):
        def output(phase):
            return ("passed · 独立原件与同笔客户成交 · 注销、清理与跨站检查 · 120 ms\n"
                    f"LPMM_MATERIALS_{phase.upper()}_OK\n联调 passed\n")
        for phase in ("before", "after"):
            raw = output(phase)
            drill.check_browser(0, raw.encode(), phase)
            for code, value in [(1, raw), (0, raw.replace("120", "-1")), (0, raw.replace("注销、清理与跨站检查", "初始化")),
                                (0, raw.splitlines()[0]+"\n联调 passed\n"), (0, raw + "extra"),
                                (0, output("after" if phase == "before" else "before"))]:
                with self.subTest(code=code, phase=phase), self.assertRaises(drill.LocalError):
                    drill.check_browser(code, value.encode(), phase)
        with self.assertRaises(drill.LocalError) as err:
            drill.check_browser(1, b"private detail materials.spec.ts:151:9\n", "before")
        self.assertNotIn("private detail", str(err.exception))
        self.assertIn("materials.spec.ts:151:9", str(err.exception))

    def test_fixed_roles_private_file_and_no_overwrite(self):
        records = {role: dict(username=role, password="temporary", totpSha256Base32=base64.b32encode(bytes(32)).decode().rstrip("="))
                   for role in drill.ROLES}
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            with self.assertRaises(drill.LocalError):
                drill.fixture(root, {}, {})
            path = drill.fixture(root, records, dict(id="example"))
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
            self.assertEqual(set(json.loads(path.read_text())["users"]), drill.ROLES)
            with self.assertRaises(FileExistsError):
                drill.fixture(root, records, {})

    def test_launch_rejects_external_database_before_start(self):
        for key in ("PGHOST", "customer_dsn", "DATABASE_URL"):
            with patch.dict(os.environ, {key: "invalid"}), patch.object(drill, "issuer") as issuer:
                with self.assertRaisesRegex(drill.LocalError, "数据库环境变量"):
                    drill.launch(Path("unused"), True)
                issuer.assert_not_called()

    def test_two_isolated_runs_are_required_even_without_browser(self):
        for api_only in (False, True):
            with patch.object(drill, "run_case") as execute, patch.object(drill.signal, "signal"), \
                    patch.object(drill.os, "umask"), patch("builtins.print"):
                self.assertEqual(drill.main(["--api-only"] if api_only else []), 0)
                self.assertEqual([call.args for call in execute.call_args_list], [(True,), (api_only,)])
                self.assertEqual([call.kwargs for call in execute.call_args_list], [{"rollback": True}, {"rollback": False}])
                execute.reset_mock()
                execute.side_effect = drill.LocalError("未能证明双侧回滚")
                with self.assertRaises(drill.LocalError):
                    drill.main([])
                self.assertEqual(execute.call_count, 1)

    def test_new_browser_login_needs_another_time_window(self):
        with patch.object(drill.time, "time", side_effect=[59, 60]), patch.object(drill.time, "sleep") as pause:
            drill.next_login(1)
            pause.assert_called_once()
        with patch.object(drill.time, "time", return_value=59), \
                patch.object(drill.time, "monotonic", side_effect=[100, 136]):
            with self.assertRaises(drill.LocalError):
                drill.next_login(1)


if __name__ == "__main__":
    unittest.main()

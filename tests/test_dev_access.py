import base64
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import tomllib
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import dev_access as ui
import services as svc


class TestDevAccess(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory(dir="/tmp")
        self.addCleanup(work.cleanup)
        self.root = svc.home(Path(work.name).resolve() / "local", True)
        self.out = io.StringIO()
        self.out.isatty = lambda: True
        self.sample = {role: {"username": name, "password": "A" * 26, "totpSha256Base32":
                        base64.b32encode(b"12345678901234567890123456789012").decode().rstrip("=")}
                       for role, name in ui.PRIMARY.items()}
        self.path = self.root / "users.json"
        self.path.write_text(json.dumps(self.sample))
        self.path.chmod(0o600)

    def test_roles_and_subcommands(self):
        tasks = tomllib.loads((ROOT / "mise.toml").read_text())["tasks"]
        for cmd in ("accounts", "otp", "password", "cert"):
            self.assertEqual(tasks["dev:" + cmd]["run"], "python3 -B scripts/dev_access.py " + cmd)
        with patch.object(ui, "accounts", return_value=self.sample):
            ui.show(self.root, "accounts", None, "", self.out)
            for v in self.sample.values():
                self.assertIn(v["username"], self.out.getvalue())
                self.assertNotIn(v["password"], self.out.getvalue())
                self.assertNotIn(v["totpSha256Base32"], self.out.getvalue())
            with self.assertRaises(svc.LocalError):
                ui.show(self.root, "otp", "unregistered", "", self.out)

    def test_sha256_six_digits_and_rollover(self):
        with patch.object(ui, "accounts", return_value=self.sample), \
                patch.object(ui.time, "time", side_effect=[59, 60, 60]), patch.object(ui.time, "sleep") as sleep:
            ui.show(self.root, "otp", "operator", "", self.out)
            ui.show(self.root, "otp", "customer", "", self.out)
            sleep.assert_called_once_with(1)
        # Independent fixed HMAC-SHA-256 counter=2. No reusable secret or password in the output.
        import hmac
        raw = hmac.digest(b"12345678901234567890123456789012", (2).to_bytes(8, "big"), "sha256")
        offset = raw[-1] % 16
        expected = (int.from_bytes(raw[offset:offset+4], "big") & 0x7FFFFFFF) % 1000000
        self.assertEqual(self.out.getvalue().count(f"{expected:06}"), 2)
        self.assertNotIn("A" * 26, self.out.getvalue())
        self.assertNotIn(self.sample["customer"]["totpSha256Base32"], self.out.getvalue())

    def test_secrets_only_on_interactive_terminal(self):
        with patch.object(ui, "accounts", return_value=self.sample) as read:
            for action in ["otp", "password"]:
                with self.assertRaises(svc.LocalError):
                    ui.show(self.root, action, "customer", "", io.StringIO())
            read.assert_not_called()
            ui.show(self.root, "password", "customer", "", self.out)
            self.assertEqual(self.out.getvalue(), "测试密码 " + "A" * 26 + "\n")
            for action, key in [("otp", "totpSha256Base32"), ("password", "password")]:
                self.sample["customer"][key] = "invalid"
                with self.assertRaises(svc.LocalError):
                    ui.show(self.root, action, "customer", "", self.out)

    def test_local_receipt_and_merchant(self):
        tool = self.root / "psql"
        tool.touch()
        with patch.object(svc, "pg_tools", return_value=self.root), patch.object(ui, "run") as run:
            run.return_value = hashlib.sha256(self.path.read_bytes()).hexdigest().encode()
            self.assertEqual(ui.accounts(self.root, ""), self.sample)
            args = run.call_args.args[0]
            self.assertEqual(args[args.index("-h")+1], self.root)
            self.assertIn(b"BEGIN READ ONLY", run.call_args.kwargs["payload"])
            self.assertIn(b"lpmm_runtime_seed", run.call_args.kwargs["payload"])
            merchant = self.root / "users-test-alpha.json"
            other = {"customer": {"username": "buyer-test-alpha"}, "platform-reader": {"username": "viewer-test-alpha"}}
            merchant.write_text(json.dumps(other))
            merchant.chmod(0o600)
            with self.assertRaises(svc.LocalError):
                ui.accounts(self.root, "test-alpha")
            run.return_value = hashlib.sha256(merchant.read_bytes()).hexdigest().encode()
            self.assertEqual(ui.accounts(self.root, "test-alpha"), other)
            self.assertIn(b"lpmm_runtime_merchants", run.call_args.kwargs["payload"])
            for invalid in ("../prod", "test-x'", "test-foo12345678", "/tmp/db"):
                with self.assertRaises(svc.LocalError):
                    ui.accounts(self.root, invalid)
            self.path.chmod(0o644)
            with self.assertRaises(svc.LocalError):
                ui.accounts(self.root, "")
            self.path.unlink()
            self.path.symlink_to(merchant)
            with self.assertRaises(OSError):
                ui.accounts(self.root, "")

    def test_system_opener_single_and_dual(self):
        for system, opener in [("darwin", "/usr/bin/open"), ("linux", "xdg-open")]:
            for selection in (None, "platform", "ops"):
                expected = [f"https://{k}.localhost:{svc.SITES[k][0]}/app"
                            for k in svc.SITES if selection in (k, None)]
                with patch.object(sys, "platform", system), patch.object(svc, "check_sites", return_value=expected) as check, \
                        patch.object(subprocess, "run") as run, patch("sys.stdout", self.out):
                    svc.execute(self.root, "browser", selection)
                    check.assert_called_once_with(self.root, selection)
                    self.assertEqual([c.args[0] for c in run.call_args_list], [[opener, url] for url in expected])

    def test_site_certificate_and_origin(self):
        import ssl
        (self.root / "crt").write_text(ssl.DER_cert_to_PEM_cert(b"leaf"))
        with patch.object(svc.ssl, "SSLContext") as ctx, patch.object(svc.socket, "create_connection") as connect:
            client = ctx.return_value
            peer = client.wrap_socket.return_value.__enter__.return_value
            peer.getpeercert.return_value = b"leaf"
            self.assertEqual(svc.check_sites(self.root, "ops"), ["https://ops.localhost:5174/app"])
            self.assertEqual(connect.call_args.args[0], ("127.0.0.1", 5174))
            self.assertEqual(client.wrap_socket.call_args.kwargs["server_hostname"], "ops.localhost")
            peer.getpeercert.return_value = b"different"
            with self.assertRaises(svc.LocalError):
                svc.check_sites(self.root)
            connect.side_effect = OSError
            with self.assertRaises(svc.LocalError):
                svc.check_sites(self.root)
            with self.assertRaises(svc.LocalError):
                svc.check_sites(self.root, "foreign")

    def test_trust_scoped_to_leaf(self):
        import ssl
        leaf = self.root / "crt"
        leaf.write_text(ssl.DER_cert_to_PEM_cert(b"leaf"))
        valid = (b"CA:FALSE\nX509v3 Subject Alternative Name:\n"
                 b" DNS:platform.localhost, DNS:ops.localhost, IP Address:127.0.0.1\n")
        with patch.object(sys, "platform", "darwin"), patch.object(ui, "run", return_value=valid) as run, \
                patch.object(svc, "check_sites") as active, patch.object(subprocess, "run") as security, \
                patch("sys.stdout", self.out):
            security.return_value.returncode = 0
            keychain = self.root / "Library/Keychains/login.keychain-db"
            with patch.object(Path, "home", return_value=self.root), self.assertRaises(svc.LocalError):
                ui.certificate(self.root, "trust")
            security.assert_not_called()
            active.reset_mock()
            keychain.parent.mkdir(parents=True)
            keychain.touch()
            with patch.object(Path, "home", return_value=self.root):
                ui.certificate(self.root, "trust")
            active.assert_called_once_with(self.root, None)
            self.assertEqual(security.call_args_list[0].args[0][:-1],
                             ["/usr/bin/security", "add-trusted-cert", "-r", "trustAsRoot", "-p", "ssl", "-k", keychain])
            self.assertEqual(len(security.call_args_list), 3)
            with patch.object(Path, "home", return_value=self.root):
                ui.certificate(self.root, "trust", "ops")
            active.assert_called_with(self.root, "ops")
            ui.certificate(self.root, "remove")
            self.assertEqual(security.call_args.args[0][1], "remove-trusted-cert")
            security.reset_mock()
            for text in (valid.replace(b"FALSE", b"TRUE"), valid.replace(b"ops.localhost", b"foreign")):
                run.return_value = text
                with self.assertRaises(svc.LocalError):
                    ui.certificate(self.root, "trust")
            security.assert_not_called()

    def test_partial_start_never_runs_maintenance(self):
        with svc.lock(self.root, "web-ops"), patch.object(svc, "build_web") as web, \
                patch.object(svc, "backend") as go, patch.object(svc, "maintenance") as migrate:
            with self.assertRaisesRegex(svc.LocalError, "web-ops"):
                svc.execute(self.root, "dev")
            web.assert_not_called()
            go.assert_not_called()
            migrate.assert_not_called()

    def test_repeated_dev_never_restarts_healthy_stack(self):
        from contextlib import ExitStack
        self.assertFalse(svc.running(self.root))
        with ExitStack() as stack:
            for role in svc.ROLES:
                stack.enter_context(svc.lock(self.root, role))
            with patch.object(svc, "check_sites", return_value=[]), patch.object(svc.local, "request") as req, \
                    patch.object(svc, "backend") as build, patch("sys.stdout", self.out):
                req.return_value = (200, {}, b"")
                svc.execute(self.root, "dev")
                self.assertEqual(req.call_count, 2)
                build.assert_not_called()
                req.return_value = (503, {}, b"")
                with self.assertRaises(svc.LocalError):
                    svc.execute(self.root, "dev")
                build.assert_not_called()

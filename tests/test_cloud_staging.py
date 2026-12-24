"""T43. All fixtures are in memory. No access to a real cloud or database."""
import base64
import json
from pathlib import Path
import sys
import tempfile
import tomllib
import unittest
from unittest.mock import patch
import zipfile

DEPLOY = Path(__file__).resolve().parents[1] / "deploy"
sys.path.insert(0, str(DEPLOY / "staging"))
import launch
import review


class StartupTests(unittest.TestCase):
    digest = "b" * 64
    addresses = {"database": "10.20.20.10", "worker": "10.20.10.23",
                 "platform-web": "10.20.0.31", "ops-web": "10.20.0.32",
                 "platform-api": "10.20.0.21", "ops-api": "10.20.0.22"}

    def setup_role(self, role):
        site = None
        names = {"ca", "crt", "key"}
        if "-" in role:
            name = role.split("-")[0]
            site = dict(host=f"{name}.example.test", web=self.addresses[name + "-web"],
                        api=self.addresses[name + "-api"] + (":8080" if name == "platform" else ":8081"))
        if role.endswith("-api") or role == "worker":
            if role == "worker":
                names = {"ca"}
            names.update({"keys.json", "client.key", "client.crt"})
        digest = None if role == "database" else self.digest
        data = dict(role=role, site=site, database=self.addresses["database"], address=self.addresses[role],
                    release=digest, db_clients=[self.addresses[k] for k in ("worker", "ops-api", "platform-api")])
        secret = {name: base64.b64encode(f"fixture-{name}".encode()).decode() for name in names}
        return data, secret, digest

    def test_role_bindings(self):
        for role, address in self.addresses.items():
            data, secret, digest = self.setup_role(role)
            files, args, env = launch.prepare(data, secret, digest)
            self.assertNotIn("users.json", files)
            self.assertEqual("--market" in args, role == "worker")
            if role == "database":
                self.assertIn("ssl=on", args)
                self.assertIn("unix_socket_directories=", args)
                self.assertEqual(files["hba"].decode().splitlines(),
                                 [f"hostssl postgres lpmm_app {ip}/32 cert" for ip in data["db_clients"]])
            elif role.endswith("-web"):
                self.assertEqual(set(files), {"key", "crt", "ca"})
                self.assertEqual(env["LPMM_SITE_LISTEN"], address)
                self.assertEqual(env["LPMM_SITE_API"], "https://" + data["site"]["api"])
                self.assertEqual(env["LPMM_SITE_ORIGIN"], "https://" + data["site"]["host"] + ":8443")
            else:
                self.assertEqual(env, {"LPMM_ENABLE_OTC_DESK": "true", "LPMM_ENABLE_INSTITUTION_CREDIT": "true"}
                                 if role == "platform-api" else {})
                self.assertIn(b"@10.20.20.10:59871/postgres?sslmode=verify-full", files["db"])
                self.assertIn(b"&sslkey=/run/lpmm/client.key", files["db"])
                if role == "worker":
                    self.assertEqual(args[-4:], ["--action", "worker", "--market", "multi"])
                    self.assertNotIn("crt", files)
                else:
                    self.assertEqual(args[-3], data["site"]["web"])
                    self.assertIn(data["site"]["api"], args)

    def test_wrong_config_rejected(self):
        for role in self.addresses:
            manifest, secret, digest = self.setup_role(role)
            for extra in ("users.json", "testnet", "../unexpected"):
                with self.subTest(role=role, extra=extra), self.assertRaises(ValueError):
                    launch.prepare(manifest, dict(secret, **{extra: "MQ=="}), digest)
            with self.assertRaises(ValueError):
                launch.prepare(manifest, secret, "c" * 64)
            with self.assertRaises(ValueError):
                launch.prepare(manifest, dict(secret, ca=""), digest)
            if role.endswith("-api"):
                manifest["site"]["api"] = self.addresses["worker"] + ":8080"
            elif role.endswith("-web"):
                manifest["site"]["web"] = self.addresses["worker"]
            elif role == "worker":
                manifest["database"] = "8.8.8.8"
            else:
                manifest["db_clients"].append("10.20.10.24")
            with self.assertRaises(ValueError):
                launch.prepare(manifest, secret, digest)

    def test_runtime_mock_no_secret_in_argv_or_environment(self):
        data, secret, digest = self.setup_role("worker")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "manifest").write_text(json.dumps(dict(data, region="example", secret="worker", log_group="log")))
            (root / "release.sha256").write_text(digest)
            response = json.dumps({"SecretString": json.dumps(secret)}).encode()
            with patch.object(launch, "RUN", root), patch.object(launch, "APP", root), \
                    patch.dict(launch.os.environ, CREDENTIALS_DIRECTORY=directory), \
                    patch.object(launch.subprocess, "check_output", return_value=response) as invoke, \
                    patch.object(launch.os, "execve") as execute:
                previous = launch.os.umask(0o077)
                try:
                    launch.start()
                finally:
                    launch.os.umask(previous)
                self.assertEqual((root / "keys.json").stat().st_mode & 0o777, 0o600)
                self.assertEqual((root / "keys.json").read_bytes(), b"fixture-keys.json")
                self.assertEqual(invoke.call_count, 3)
                self.assertEqual(execute.call_args.args[2], {})
                self.assertNotIn("fixture-", str(invoke.call_args_list) + str(execute.call_args))


class ReviewTests(unittest.TestCase):
    def test_approval_binds_reviewed_plan_and_bundle(self):
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            bundle = base / "bundle"
            bundle.mkdir()
            target = base / "artifact.zip"
            tools = tomllib.loads((DEPLOY.parent / "mise.toml").read_text())["tools"]
            commit = "a" * 40
            (bundle / "release.json").write_text(json.dumps(dict(commit=commit, tools=tools, arch="amd64")))
            for package in ["lpmm-linux-amd64.tar", "platform.tar", "ops.tar", "wallet.tar"]:
                (bundle / package).write_bytes(b"fixture")
            release = review.release
            sums = release.checksums(bundle)
            (bundle / "SHA256SUMS").write_bytes(sums)
            args = (bundle, target, commit, release.digest(sums), "c" * 64)
            self.assertEqual(review.run("create", *args), review.run("compare", *args))
            with zipfile.ZipFile(target) as archive:
                self.assertEqual(archive.namelist(), ["review.json"])
                self.assertEqual(json.loads(archive.read("review.json"))["plan"], args[-1])
            with self.assertRaises(FileExistsError):
                review.run("create", *args)
            for plan in ("d" * 64, "main"):
                with self.assertRaises(ValueError):
                    review.run("compare", *args[:-1], plan)
            with self.assertRaises(ValueError):
                review.run("compare", bundle, target, "c" * 40, *args[-2:])
            (bundle / "ops.tar").write_bytes(b"changed")
            with self.assertRaises(ValueError):
                review.run("compare", *args)


class MonitoringTests(unittest.TestCase):
    def test_dashboard_and_scrape_contract(self):
        directory = DEPLOY / "monitoring"
        expected = {line.split()[2] for line in (directory / "fixtures/metrics").read_text().splitlines()
                    if line.startswith("# TYPE")}
        actual = json.loads((directory / "lpmm.json").read_text())
        self.assertEqual(len(expected), 10)
        self.assertEqual({p["targets"][0]["expr"] for p in actual["panels"]}, expected)
        self.assertTrue(all(p["datasource"]["uid"] == "lpmm" for p in actual["panels"]))
        compose = (directory / "compose.yml").read_text().splitlines()
        ports = [line.strip() for line in compose if "ports:" in line]
        self.assertEqual(len(ports), 3)
        self.assertTrue(all(p.startswith('ports: ["127.0.0.1:') for p in ports))
        for image in [line for line in compose if "image:" in line]:
            self.assertRegex(image, r"@sha256:[a-f0-9]{64}$")

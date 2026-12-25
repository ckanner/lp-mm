import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import tomllib
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import check_services as checks  # noqa: E402
import services as svc  # noqa: E402


FENCE = re.compile(r"(?ms)^[ \t]*(```+|~~~+)([^\n`]*)\n(.*?)^[ \t]*\1[ \t]*$")


def settings(text, markdown=False):
    if markdown:
        # In prose a switch stands alone in backticks. Every other mention sets it.
        spans = rf"`(?:{'|'.join(svc.local.SWITCHES)})`"
        text = "\n".join([re.sub(spans, "", FENCE.sub("", text)), *(body for _, _, body in FENCE.findall(text))])
    counts = {name: len(re.findall(rf"(?<!\w){name}(?!\w)", text)) for name in svc.local.SWITCHES}
    return {name: count for name, count in counts.items() if count}


def launch_settings(root):
    """Count the switches of every text file under deploy and scripts, whatever
    its name, and of every command block in the documents."""
    found = {}
    listed = subprocess.check_output(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard",
                                      "--", "deploy", "scripts", "docs"], cwd=root)
    for name in sorted(set(filter(None, listed.decode().split("\0")))):
        path = root / name
        data = path.read_bytes() if path.is_file() else b""
        if b"\0" in data or name.startswith("docs/") and path.suffix != ".md":
            continue
        text = data.decode()
        if name.startswith("docs/"):
            # A diagram names a switch without setting it.
            parts = {f"{name}#{n}": settings(body) for n, (_, language, body) in enumerate(FENCE.findall(text), 1)
                     if language.strip() != "mermaid"}
        else:
            parts = {name: settings(text, path.suffix == ".md")}
        found.update({part: counts for part, counts in parts.items() if counts})
    return found


class TestServices(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(dir="/tmp")
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.root = svc.home(self.base / "persistent home", True)

    def test_tasks_run_separate_processes(self):
        tasks = tomllib.loads((ROOT / "mise.toml").read_text())["tasks"]
        for name, action in {
            "db:migrate": "migrate", "db:seed": "seed", "db:start": "db", "db:onboard": "onboard",
            "api:platform": "platform", "api:ops": "ops", "worker": "worker",
            "web:platform": "web-platform", "web:ops": "web-ops", "dev": "dev", "dev:browser": "browser",
            "api:wallet": "wallet", "web:wallet": "web-wallet",
        }.items():
            self.assertEqual(tasks[name]["run"], "python3 -B scripts/services.py " + action)
        self.assertEqual(tasks["dev:check"]["run"], "python3 -B scripts/check_services.py")
        self.assertIn("scripts/check_services.py", (ROOT / "scripts/ci_materials.sh").read_text())
        # Read where the program states it, and still one number there.
        self.assertGreater(checks.wallet_tables(), 0)

    def test_one_time_code_is_spent_once(self):
        (self.root / "users.json").write_text(json.dumps({"ops-reader": {"username": "reader"}}))
        denied = (401, {}, b'{"code":"UNAUTHENTICATED"}')
        with patch.object(checks, "SIGNED_IN", set()), patch.object(checks.local, "login_body", return_value={}), \
                patch.object(checks, "request", return_value=denied) as sent:
            with self.assertRaisesRegex(checks.LocalError, "ops-reader 登录失败 HTTP 401 UNAUTHENTICATED"):
                checks.sign_in(self.root, "ops-reader", 5574)
            with self.assertRaisesRegex(checks.LocalError, "重复登录"):
                checks.sign_in(self.root, "ops-reader", 5574)
            sent.assert_called_once()
        self.assertEqual([checks.problem(body) for body in (b"", b"[]", b"{}")], ["无错误码"] * 3)

    def test_check_ports_are_isolated_end_to_end(self):
        browser = (ROOT / "web/test/service-browser.mjs").read_text()
        self.assertEqual(set(checks.PORTS), set(svc.SITES))
        used = {port for site in svc.SITES.values() for port in site[:2]}
        used.update(port + 10000 for port in tuple(used))  # split deployment rehearsal
        for site, (port, api) in checks.PORTS.items():
            self.assertTrue(used.isdisjoint({port, api}))
            self.assertNotEqual(port, api)
            used.update((port, api))
            host = f"{site}.localhost:{port}"
            self.assertIn(f'"https://{host}"', browser)
            with patch.object(subprocess, "Popen") as launch, patch.object(svc.local, "wait_for") as wait, \
                    patch("builtins.print"):
                proc = launch.return_value
                proc.stdout = None
                with checks.check_service(self.root, site):
                    args = launch.call_args.args[0]
                    self.assertEqual(args[args.index(f"--{site}") + 1], f"127.0.0.1:{api}")
                    self.assertEqual(args[args.index(f"--{site}-origin") + 1], f"https://{host}")
                    wait.assert_called_once_with(self.root, [proc], api, host, svc.SITES[site][2])
                wait.reset_mock()
                with checks.check_service(self.root, "web-" + site):
                    env = launch.call_args.kwargs["env"]
                    self.assertEqual(env["LPMM_SITE_PORT"], str(port))
                    self.assertEqual(env["LPMM_SITE_ORIGIN"], f"https://{host}")
                    self.assertEqual(env["LPMM_SITE_API"], f"https://127.0.0.1:{api}")
                    wait.assert_called_once_with(self.root, [proc], port, host, "/app")
                # No override can survive in the ordinary launcher.
                with svc.service(self.root, site):
                    self.assertEqual(launch.call_args.args[0], svc.go_command(self.root, site))
                _, default = svc.web_command(self.root, site)
                self.assertEqual(default["LPMM_SITE_PORT"], str(svc.SITES[site][0]))

    def test_no_adoption_or_reset(self):
        self.assertEqual(svc.home(self.root, True), self.root)
        link = self.base / "foreign"
        link.symlink_to(self.root)
        for path in (self.base, Path("relative"), link, self.base / "bad,name", self.base / ("x" * 100)):
            with self.subTest(path=path), self.assertRaises(svc.LocalError):
                svc.home(path, True)
        self.root.chmod(0o755)
        with self.assertRaises(svc.LocalError):
            svc.home(self.root)
        self.root.chmod(0o700)
        (self.root / ".lpmm-local").write_text("different cluster")
        with self.assertRaises(svc.LocalError):
            svc.home(self.root, True)

    def test_locks_release_after_failure(self):
        with svc.lock(self.root, "worker"), svc.lock(self.root, "ops"):
            with self.assertRaises(svc.LocalError):
                with svc.lock(self.root, "worker"):
                    self.fail("second owner")
        with svc.lock(self.root, "worker"):
            pass

    def test_external_config_not_forwarded(self):
        with patch.dict(os.environ, {"PGHOST": "foreign", "LPMM_SITE_API": "http://foreign.invalid"}):
            for name, (web, api, _) in svc.SITES.items():
                args, env = svc.web_command(self.root, name)
                self.assertEqual(args[-1], name)
                self.assertEqual(args[-2].parent.name, name)
                self.assertNotIn("PGHOST", env)
                self.assertEqual(env["LPMM_SITE_ORIGIN"], f"https://{name}.localhost:{web}")
                self.assertEqual(env["LPMM_SITE_API"], f"https://127.0.0.1:{api}")
                self.assertNotIn("PGHOST", svc.environment(self.root))
        with patch.dict(os.environ, {"LPMM_TEST_PG_BIN": ""}), self.assertRaises(svc.LocalError):
            svc.pg_tools()

    def test_does_not_stop_an_independent_database(self):
        data = self.root / "data"
        data.mkdir()
        (data / "PG_VERSION").write_text("19")
        with patch.object(svc, "pg_tools", return_value=self.base), \
                patch.object(svc, "run", return_value=b"postgres (PostgreSQL) 19.0") as run, \
                patch.object(subprocess, "run", return_value=Mock(returncode=0)) as status:
            with svc.database(self.root):
                pass
            with self.assertRaises(svc.LocalError):
                with svc.database(self.root, dedicated=True):
                    self.fail("second instance")
            self.assertEqual(run.call_count, 2)  # only version checks
            status.return_value.returncode = 3
            with self.assertRaisesRegex(ValueError, "mock"):
                with svc.database(self.root):
                    raise ValueError("mock")
            self.assertEqual([c.args[0][-1] for c in run.call_args_list[-2:]], ["start", "stop"])
            self.assertTrue((data / "PG_VERSION").exists())

            with svc.database(self.root):
                with self.assertRaises(svc.LocalError), svc.database(self.root, share=True):
                    self.fail("borrowed a short-lived maintenance process")
            with svc.database(self.root, share=True):
                status.return_value.returncode = 0
                with svc.database(self.root):
                    pass

    def test_shell_launcher_for_independent_builds(self):
        launcher = self.base / "pnpm"
        launcher.write_text('echo "$@" >> commands\n')
        launcher.chmod(0o700)
        with patch.object(svc, "WEB", self.root), patch.dict(os.environ, {"PATH": str(self.base) + ":" + os.environ["PATH"]}):
            svc.build_web("ops")
            svc.build_web("platform")
            svc.build_web()
        self.assertEqual((self.root / "commands").read_text().splitlines(),
                         [line for role in ("build:ops", "build:platform", "build")
                          for line in ("exec node scripts/runtime.mjs", "run " + role)])

    def test_worker_readiness_requires_a_live_leader(self):
        for ready, line, status in (([], b"", None), ([1], b"", 1), ([1], b"LPMM_WORKER_READY\n", 1)):
            proc = Mock()
            proc.poll.return_value = status
            proc.stdout.readline.return_value = line
            with patch.object(subprocess, "Popen", return_value=proc), \
                    patch.object(svc.select, "select", return_value=(ready, [], [])), \
                    self.assertRaisesRegex(svc.LocalError, "未就绪"), svc.service(self.root, "worker"):
                self.fail("worker reported ready")
            proc.stdout.close.assert_called_once()
            if status is None:
                proc.terminate.assert_called_once()

    def test_only_a_harness_binary_names_the_fixed_book(self):
        plain = svc.go_command(self.root, "worker")
        self.assertEqual(svc.worker_command(self.root), plain)
        for content, expected in ((b"ELF SyntheticBids", plain),
                                  (b"ELF" + svc.local.FIXTURE_FLAGS.encode(), [*plain, "--market", "synthetic"])):
            (self.root / "lpmm").write_bytes(content)
            self.assertEqual(svc.worker_command(self.root), expected)
        # The caller's own source always wins.
        with patch.object(subprocess, "Popen", side_effect=OSError) as launch, self.assertRaises(OSError),                 svc.service(self.root, "worker", flags=["--market", "kraken"]):
            self.fail("not started")
        self.assertEqual(launch.call_args.args[0], [*plain, "--market", "kraken"])

    def test_fixed_book_is_linked_only_on_request(self):
        def compiled(args, **_):
            Path(args[args.index("-o") + 1]).touch()
        for fixture in (False, True):
            with patch.object(svc.subprocess, "run", side_effect=compiled) as build:
                svc.backend(self.root, **({"fixture": True} if fixture else {}))
            args = build.call_args.args[0]
            for part in ("-tags=simulation", "-ldflags", svc.local.FIXTURE_FLAGS):
                self.assertEqual(part in args, fixture)
            # Any other build has the settings of a release.
            self.assertEqual("-trimpath" in args, not fixture)

    def test_standalone_website_does_not_start_a_backend(self):
        with patch.object(svc, "build_web") as build, patch.object(svc, "backend") as backend, \
                patch.object(svc, "start") as start, patch.object(svc, "database") as database:
            svc.execute(self.root, "web-ops")
            build.assert_called_once_with("ops")
            start.assert_called_once_with(self.root, ["web-ops"], flags=())
            database.assert_not_called()
            backend.assert_not_called()
            svc.execute(self.root, "worker")
            database.assert_not_called()
            backend.assert_called_once_with(self.root)
            start.assert_called_with(self.root, ["worker"], flags=["--market", "multi"])

    def test_wallet_starts_only_on_its_own(self):
        self.assertTrue(set(svc.WALLET).isdisjoint(svc.ROLES))
        ports = [port for site in svc.KNOWN.values() for port in site[:2]]
        self.assertEqual(sorted(ports), [5173, 5174, 5175, 8080, 8081, 8082])
        shifted = {port + 10000 for port in ports}
        taken = {port for pair in checks.PORTS.values() for port in pair}
        self.assertTrue(taken.union(ports, shifted).isdisjoint(checks.WALLET_PORTS))
        with patch.object(subprocess, "Popen") as launch, patch.object(svc.local, "wait_for") as wait, \
                patch("builtins.print"):
            proc = launch.return_value
            proc.stdout = None
            with svc.service(self.root, "wallet"):
                self.assertEqual(launch.call_args.args[0], svc.go_command(self.root, "wallet"))
                wait.assert_called_once_with(self.root, [proc], 8082, "wallet.localhost:5175", "/wallet/healthz")
            with svc.service(self.root, "web-wallet"):
                env = launch.call_args.kwargs["env"]
                self.assertEqual(env["LPMM_SITE_API"], "https://127.0.0.1:8082")
                self.assertNotIn("LPMM_ENABLE_OTC_DESK", env)
        with patch.object(svc, "build_web") as build, patch.object(svc, "backend") as backend, \
                patch.object(svc, "start") as start, patch.object(svc, "run", return_value=b"DNS:ops.localhost") as info:
            for command in svc.WALLET:
                with self.assertRaisesRegex(svc.LocalError, "dev:cert init"):
                    svc.execute(self.root, command)
            (self.root / "crt").touch()
            for command in svc.WALLET:
                with self.assertRaisesRegex(svc.LocalError, "早于钱包站点"):
                    svc.execute(self.root, command)
            build.assert_not_called()
            start.assert_not_called()
            info.return_value = b"DNS:ops.localhost, DNS:wallet.localhost"
            svc.execute(self.root, "web-wallet")
            build.assert_called_once_with("wallet")
            svc.execute(self.root, "wallet")
            backend.assert_called_once_with(self.root)

    def test_every_launcher_names_both_switches(self):
        self.assertEqual(svc.local.SWITCHES, {"LPMM_ENABLE_OTC_DESK": "true", "LPMM_ENABLE_INSTITUTION_CREDIT": "true"})
        # As in the cluster, the other processes start without any switch.
        ready = Mock(return_value=([1], [], []))
        with patch.object(subprocess, "Popen") as launch, patch.object(svc.local, "wait_for"), \
                patch.object(svc.select, "select", ready), patch("builtins.print"):
            launch.return_value.stdout.readline.return_value = b"LPMM_WORKER_READY\n"
            launch.return_value.poll.return_value = None
            for role in (*svc.ROLES, *svc.WALLET):
                with svc.service(self.root, role):
                    env = launch.call_args.kwargs["env"]
                    self.assertEqual({k: v for k, v in env.items() if k.startswith("LPMM_ENABLE_")},
                                     svc.local.SWITCHES if role == "platform" else {}, role)
        starts = 0
        for path in (ROOT / "scripts").glob("*.py"):
            source = path.read_text(encoding="utf-8")
            for call in source.split('"--local-demo"], root,')[1:]:
                starts += 1
                self.assertRegex(call, r"^\s*(app\.)?api_environment\(root\)", path.name)
        self.assertEqual(starts, 3)

    def test_each_launcher_sets_a_switch_once(self):
        # The Go runtime drops the second of two equal names before main, so the
        # process cannot refuse a repeated switch. The launch files must not have one.
        launchers = {"scripts/local_demo.py", "deploy/README.md", "deploy/docker/README.md",
                     "deploy/seoul/nomad/lpmm.nomad.hcl", "deploy/staging/launch.py",
                     "deploy/seoul/check_nomad.py"}  # Asserts the rendered job, so it names both as well.
        once = dict.fromkeys(svc.local.SWITCHES, 1)
        self.assertEqual(launch_settings(ROOT), dict.fromkeys(launchers, once))
        # The guard notices a repeated or a missing one in every format in use.
        for path in launchers:
            text, markdown = (ROOT / path).read_text(encoding="utf-8"), path.endswith(".md")
            for name in svc.local.SWITCHES:
                start = re.search(rf'["\']?(?<!`){name}(?!`)["\']?', text)
                again = start.group() + ("=false " if markdown else ", ")
                self.assertEqual(settings(text[:start.start()] + again + text[start.start():], markdown)[name], 2, path)
                self.assertNotIn(name, settings(text[:start.start()] + text[start.end():], markdown), path)
        for line in ('LPMM_ENABLE_OTC_DESK = "true"', "LPMM_ENABLE_OTC_DESK: true", "Environment=LPMM_ENABLE_OTC_DESK=true",
                     "export LPMM_ENABLE_OTC_DESK=true", "-e LPMM_ENABLE_OTC_DESK=true", "`LPMM_ENABLE_OTC_DESK=true lpmm`"):
            for markdown in (False, True):
                self.assertEqual(settings(line + "\n" + line, markdown), {"LPMM_ENABLE_OTC_DESK": 2}, line)
        self.assertEqual(settings("把 `LPMM_ENABLE_OTC_DESK` 设为 `true`", True), {})

    def test_switches_are_found_in_every_text_file_and_command_block(self):
        twice = "LPMM_ENABLE_OTC_DESK=true\nLPMM_ENABLE_OTC_DESK=false\n"
        fenced = "```{}\n" + twice + "```\n"
        files = {
            # No suffix, a template, an environment file and a script of another language.
            "deploy/docker/run": twice, "deploy/seoul/job.tpl": twice, "deploy/lpmm.env": twice, "scripts/start.mjs": twice,
            # Backticks mean a command in a shell, not prose.
            "scripts/run.sh": "x=`LPMM_ENABLE_OTC_DESK`\ny=`LPMM_ENABLE_OTC_DESK`\n",
            "deploy/note.md": "`LPMM_ENABLE_OTC_DESK` 缺省关闭\n" + fenced.format("sh"),
            "docs/guide.md": "`LPMM_ENABLE_OTC_DESK` 缺省关闭\n" + fenced.format("sh") + "  " + fenced.format("").replace("\n`", "\n  `")
            + "~~~\nLPMM_ENABLE_OTC_DESK=true\n~~~\n" + fenced.format("mermaid"),
            "docs/page.html": twice, "web/run.sh": twice,
        }
        subprocess.run(["git", "init", "-q", self.base], check=True)
        for name, text in files.items():
            (self.base / name).parent.mkdir(parents=True, exist_ok=True)
            (self.base / name).write_text(text, encoding="utf-8")
        (self.base / "deploy/image").write_bytes(b"\0" + twice.encode())
        (self.base / ".gitignore").write_text("scripts/run.sh\n")
        subprocess.run(["git", "add", "-f", "scripts/run.sh", "deploy/docker/run"], cwd=self.base, check=True)
        two = {"LPMM_ENABLE_OTC_DESK": 2}
        self.assertEqual(launch_settings(self.base), {
            **dict.fromkeys(("deploy/docker/run", "deploy/seoul/job.tpl", "deploy/lpmm.env", "scripts/start.mjs",
                             "scripts/run.sh", "deploy/note.md", "docs/guide.md#1", "docs/guide.md#2"), two),
            "docs/guide.md#3": {"LPMM_ENABLE_OTC_DESK": 1}})

    def test_failed_upgrade_stops_bootstrap(self):
        with patch.object(svc, "build_web"), patch.object(svc, "backend"), patch.object(svc, "tls"), \
                patch.object(svc, "database"), patch.object(svc, "start") as start, \
                patch.object(svc, "maintenance", side_effect=svc.LocalError("migration")) as migrate:
            with self.assertRaisesRegex(svc.LocalError, "migration"):
                svc.execute(self.root, "dev")
            migrate.assert_called_once_with(self.root, "migrate")
            start.assert_not_called()

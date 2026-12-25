"""Check all four CI install paths without running apt or downloading browsers."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
from unittest import TestCase, mock

from scripts import ci_chromium as ci

# SHA-256 of first occurrences in tools + engine, newline-separated,
# from the Playwright 1.66.0 ubuntu24.04-x64 native dependency lists.
PACKAGES = {
    "chromium": (33, "c9f1643f6cbbb7a96dbcc29b839af2069632dcef980fc4d08b4ab5dbf17dea0d"),
    "firefox": (35, "147028bd3b12e372e37e45eb4f816fbed409cc6a4aee21a445a1711216f43d50"),
    "webkit": (61, "e5103438fc0b5d7a9d74fa769e83a224961fa777795cd8eda7d72b582d1338d7"),
}
VARIANTS = {"--only-shell": "chromium", "--no-shell": "chromium",
            "firefox": "firefox", "webkit": "webkit"}


class ChromiumInstall(TestCase):
    def setUp(self):
        env = {"GITHUB_ACTIONS": "true", "RUNNER_OS": "Linux", "RUNNER_ARCH": "X64"}
        patch = mock.patch.dict(os.environ, env, clear=True)
        patch.start()
        self.addCleanup(patch.stop)
        # Never invoke apt, sudo or browser downloads from this test.
        patch = mock.patch.object(ci.subprocess, "run")
        self.run_command = patch.start()
        self.addCleanup(patch.stop)

    def test_two_jobs_keep_browser_variants(self):
        workflow = (ci.WEB.parent / ".github/workflows/quality.yml").read_text()
        web = workflow.split("\n  web:\n", 1)[1].split("\n  web-probes:", 1)[0]
        connected = workflow.split("\n  connected:\n", 1)[1].split("\n  contracts:", 1)[0]
        for job in (web, connected):
            self.assertIn("runs-on: ubuntu-24.04", job)
        self.assertIn("working-directory: web", web)
        shared = "PLAYWRIGHT_BROWSERS_PATH: ${{ runner.temp }}/connected-browser"
        for command in ("ci_chromium.py --no-shell", "check_connected.sh", "ci_materials.sh"):
            steps = [s for s in connected.split("\n      - ") if command in s]
            self.assertEqual(len(steps), 1)
            self.assertIn(shared, steps[0])
        self.assertIn("python3 -B ../scripts/ci_chromium.py --only-shell", web)
        self.assertIn("python3 -B scripts/ci_chromium.py --no-shell", connected)
        self.assertNotIn("--with-deps", workflow)
        self.assertIn("pnpm run e2e", web)
        self.assertIn("scripts/check_connected.sh", connected)
        self.assertEqual(json.loads((ci.WEB / "package.json").read_text())
                         ["devDependencies"]["@playwright/test"], "1.66.0")

    def test_isolated_engine_jobs_upload_verified_summary_and_failed_wallet_traces(self):
        workflow = (ci.WEB.parent / ".github/workflows/quality.yml").read_text()
        job = workflow.split("\n  web-engines:\n", 1)[1].split("\n  connected:", 1)[0]
        for setting in ("name: web-${{ matrix.engine }}", "runs-on: ubuntu-24.04",
                        "timeout-minutes: 45", "fail-fast: false", "engine: [firefox, webkit]",
                        "working-directory: web", "LPMM_E2E_BROWSER: ${{ matrix.engine }}",
                        "node-version: '26.15.0'", "if-no-files-found: error",
                        "name: web-${{ matrix.engine }}-${{ github.sha }}-${{ github.run_attempt }}"):
            self.assertIn(setting + "\n", job)
        self.assertEqual([line.strip() for line in job.splitlines() if "run: " in line], [
            "- run: npm install --global --ignore-scripts pnpm@12.29.0",
            "- run: pnpm install --frozen-lockfile --strict-peer-dependencies",
            "- run: pnpm run build",
            "- run: pnpm run build:demo",
            '- run: python3 -B ../scripts/ci_chromium.py "$LPMM_E2E_BROWSER"',
            "- run: pnpm run e2e --workers=1 --retries=0",
            'run: python3 -B ../scripts/ci_browser_results.py > "$RUNNER_TEMP/results.json"',
        ])
        # Only the wallet pages, whose values are all made up, and only after a failure.
        self.assertEqual([line.strip() for line in job.splitlines() if "path:" in line],
                         ["path: web/artifacts/browser/traces/wallet*/",
                          "path: ${{ runner.temp }}/results.json"])
        uploads = job.split("      - uses: actions/upload-artifact@")[1:]
        self.assertEqual(["        if: failure()\n" in step.split("\n      - ")[0] for step in uploads],
                         [True, False])
        self.assertNotIn("always()", job)
        self.assertNotIn("continue-on-error", job)

    def test_ubuntu_and_browser_checks(self):
        for mode, engine in VARIANTS.items():
            with self.subTest(mode=mode), mock.patch.object(Path, "is_file", return_value=True):
                self.run_command.reset_mock()
                ci.install([mode])
                calls = self.run_command.call_args_list
                self.assertTrue(all(c.kwargs["check"] for c in calls))
                update, install, verify, download = [c.args[0] for c in calls]
                for command in (update, install):
                    self.assertEqual(command[:3], ["sudo", "-n", "apt-get"])
                    self.assertIn("Dir::Etc::sourcelist=/etc/apt/sources.list.d/ubuntu.sources", command)
                    self.assertIn("Dir::Etc::sourceparts=-", command)
                self.assertIn("update", update)
                self.assertIn("--no-list-cleanup", update)
                self.assertIn("--error-on=any", update)
                self.assertIn("install", install)
                self.assertIn("--no-remove", install)
                packages = install[install.index("--no-remove") + 1:]
                count, digest = PACKAGES[engine]
                self.assertEqual(len(set(packages)), count)
                self.assertEqual(hashlib.sha256("\n".join(packages).encode()).hexdigest(), digest)
                cli = ["node", "node_modules/@playwright/test/cli.js"]
                self.assertEqual(verify, [*cli, "install-deps", "--dry-run", engine])
                args = [mode, engine] if engine == "chromium" else [engine]
                self.assertEqual(download, [*cli, "install", *args])
                self.assertEqual(calls[-1].kwargs["cwd"], ci.WEB)
                self.assertEqual(calls[-2].kwargs["cwd"], ci.WEB)

    def test_no_browser_on_apt_or_validation_failure(self):
        with mock.patch.object(Path, "is_file", return_value=True):
            for mode in VARIANTS:
                for step in range(4):
                    with self.subTest(mode=mode, step=step):
                        self.run_command.reset_mock()
                        self.run_command.side_effect = [None] * step + [subprocess.CalledProcessError(1, "step")]
                        with self.assertRaises(subprocess.CalledProcessError):
                            ci.install([mode])
                        self.assertEqual(self.run_command.call_count, step + 1)

    def test_requires_runner_and_explicit_variant(self):
        for args in ([], ["chromium"], ["--no-shell", "--only-shell"], ["firefox", "webkit"],
                     ["webkit", "--only-shell"], ["safari"]):
            with self.assertRaises(ValueError):
                ci.install(args)
        for flag in tuple(os.environ):
            with mock.patch.dict(os.environ, {flag: "other"}), self.assertRaises(ValueError):
                ci.install(["--only-shell"])
        self.run_command.assert_not_called()

    def test_missing_ubuntu_source_never_enables_other_repositories(self):
        with mock.patch.object(Path, "is_file", return_value=False):
            with self.assertRaisesRegex(ValueError, "Ubuntu source"):
                ci.install(["--no-shell"])
        self.run_command.assert_not_called()

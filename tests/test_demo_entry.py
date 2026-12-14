import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import tomllib
import unittest


ROOT = Path(__file__).resolve().parents[1]
CONFIG = tomllib.loads((ROOT / "mise.toml").read_text())


class DemoEntryTest(unittest.TestCase):
    def test_tools_match_project_manifests(self):
        web = json.loads((ROOT / "web/package.json").read_text())
        tools = CONFIG["tools"]
        for tool in ("node", "pnpm"):
            self.assertEqual(tools[tool], web["engines"][tool])
        self.assertEqual("pnpm@" + tools["pnpm"], web["packageManager"])
        self.assertIn("go " + tools["go"], (ROOT / "backend/go.mod").read_text().splitlines())

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="lpmm demo ")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.bin = self.root / "scripts"
        self.bin.mkdir()
        shutil.copy(ROOT / "scripts/demo.sh", self.bin)
        self.pg = self.root / ".local/pg19/bin"
        self.pg.mkdir(parents=True)
        for name in ("postgres", "pg_ctl", "initdb"):
            (self.pg / name).touch(mode=0o700)
        self.cli = self.root / "web/node_modules/@playwright/test/cli.js"
        self.cli.parent.mkdir(parents=True)
        self.cli.touch()
        for name, body in {
            "pnpm": 'echo "web:${PWD##*/}:$*"\nif [ "$1" = run ]; then exit "${BUILD_STATUS:-0}"; fi',
            "python3": 'echo "demo:$LPMM_TEST_PG_BIN:$LPMM_CHROME:$*"',
        }.items():
            path = self.bin / name
            path.write_text("#!/bin/sh\n" + body + "\n")
            path.chmod(0o700)

    def invoke(self, task, *args, **env):
        return subprocess.run(
            [*CONFIG["tasks"][task]["run"].split(), *args],
            cwd=self.root, text=True, capture_output=True, check=False,
            env={"PATH": f"{self.bin}:/usr/bin:/bin", "LPMM_CHROME": "0", **env},
        )

    def test_build_before_browser_and_forward_options(self):
        for task, args in (("demo-check", []), ("demo", ["--hedge", "auto"])):
            with self.subTest(task=task):
                result = self.invoke(task, *args)
                self.assertEqual(result.returncode, 0, result.stderr)
                flags = "--smoke --observe-cycle" if task == "demo-check" else "--hedge auto"
                self.assertEqual(result.stdout.splitlines(), [
                    "web:web:exec node scripts/runtime.mjs",
                    "web:web:run build",
                    f"demo:{self.pg}:0:-B scripts/local_demo.py --browser {flags}",
                ])

    def test_invalid_explicit_pg_never_falls_back(self):
        for path in ("", ".local/pg19/bin", str(self.root / "missing")):
            result = self.invoke("demo", LPMM_TEST_PG_BIN=path)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("LPMM_TEST_PG_BIN", result.stderr)
            self.assertEqual(result.stdout, "")

    def test_no_stale_build_or_missing_dependencies(self):
        result = self.invoke("demo", BUILD_STATUS="9")
        self.assertEqual(result.returncode, 9)
        self.assertNotIn("demo:", result.stdout)
        self.cli.unlink()
        result = self.invoke("demo")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pnpm install", result.stderr)
        self.assertEqual(result.stdout, "")

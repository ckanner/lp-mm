"""The retired brand must not reach production source, templates or shipped copy."""
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
# assets/ and docs/ keep the original material and are deliberately not listed.
# Build output is not tracked; web/scripts/brand.mjs scans it after the build.
SCOPES = ("backend", "web", "contracts", "deploy")
TESTS = {"test", "tests", "testdata", "e2e"}
RETIRED = re.compile(rb"(?i:honestcoin)|HNC")


def scanned(root):
    """Every tracked file that is not a test: code, templates, SQL, YAML and copy."""
    listed = subprocess.check_output(["git", "ls-files", "-z", "--", *SCOPES], cwd=root)
    for row in listed.decode().split("\0")[:-1]:
        name = Path(row)
        if TESTS.intersection(name.parts) or name.name.endswith("_test.go") or ".test." in name.name:
            continue
        yield root / name


def offenders(root):
    return sorted(file.relative_to(root).as_posix() for file in scanned(root)
                  if RETIRED.search(file.read_bytes()) or RETIRED.search(file.name.encode()))


class BrandTest(unittest.TestCase):
    def test_repository(self):
        files = {file.relative_to(ROOT).as_posix() for file in scanned(ROOT)}
        self.assertTrue({"contracts/brand.json", "contracts/i18n/zh-CN.json",
                         "web/packages/contracts/src/wallet.ts", "web/scripts/build.mjs",
                         "web/package.json", "backend/go.mod",
                         "backend/internal/adapters/wire/wallet.go"} <= files)
        self.assertTrue(any(name.endswith(".sql") for name in files))
        self.assertEqual(offenders(ROOT), [])

    def test_planted_brand_is_found(self):
        planted = {
            "backend/internal/mail/template.go": 'const subject = "HonestCoin"',
            "backend/internal/mail/welcome.tmpl": "HonestCoin",
            "backend/db/schema.sql": "-- HNC",
            "backend/config.yaml": "issuer: honestcoin",
            "web/apps/wallet/src/App.tsx": "<title>honestcoin</title>",
            "web/apps/wallet/public/manifest.json": '{"name":"HNC"}',
            "web/packages/ui/src/HNC.ts": "export {};",
            "web/scripts/build.mjs": "// HonestCoin",
            "contracts/i18n/en-US.json": '{"a":"Welcome to HNC"}',
            "deploy/site.conf": "server_name HONESTCOIN.example;",
        }
        ignored = {
            "assets/original.md": "HonestCoin",
            "docs/history.md": "HNC",
            "backend/internal/mail/template_test.go": "HonestCoin",
            "backend/internal/mail/testdata/old.txt": "HonestCoin",
            "web/scripts/brand.test.mjs": "HNC",
            "web/packages/ui/test/unit/a.ts": "HNC",
        }
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, text in {**planted, **ignored}.items():
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text(text)
            subprocess.run(["git", "init", "-q"], cwd=root, check=True)
            self.assertEqual(offenders(root), [])
            subprocess.run(["git", "add", "--", *planted, *ignored], cwd=root, check=True)
            self.assertEqual(offenders(root), sorted(planted))


if __name__ == "__main__":
    unittest.main()

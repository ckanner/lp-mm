"""The retired brand must not reach production source, templates or shipped copy."""
from pathlib import Path
import re
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
# assets/ and docs/ keep the original material and are deliberately not listed.
SCOPES = ("backend", "web/apps", "web/packages", "contracts", "deploy")
SKIPPED = {"node_modules", "dist", "artifacts", "bin"}
RETIRED = re.compile(rb"(?i:honestcoin)|HNC")


def scanned(root):
    for scope in SCOPES:
        for file in (root / scope).rglob("*"):
            name = file.relative_to(root)
            if not file.is_file() or SKIPPED.intersection(name.parts):
                continue
            # Of the backend only shipped Go counts; tests may name the old brand.
            if scope == "backend" and (file.suffix != ".go" or file.name.endswith("_test.go")):
                continue
            yield file


def offenders(root):
    return sorted(file.relative_to(root).as_posix() for file in scanned(root)
                  if RETIRED.search(file.read_bytes()) or RETIRED.search(file.name.encode()))


class BrandTest(unittest.TestCase):
    def test_repository(self):
        files = {file.relative_to(ROOT).as_posix() for file in scanned(ROOT)}
        self.assertTrue({"contracts/brand.json", "contracts/i18n/zh-CN.json",
                         "web/packages/contracts/src/wallet.ts",
                         "backend/internal/adapters/wire/wallet.go"} <= files)
        self.assertEqual(offenders(ROOT), [])

    def test_planted_brand_is_found(self):
        planted = {
            "backend/internal/mail/template.go": 'const subject = "HonestCoin"',
            "web/apps/wallet/src/App.tsx": "<title>honestcoin</title>",
            "web/packages/ui/src/HNC.ts": "export {};",
            "contracts/i18n/en-US.json": '{"a":"Welcome to HNC"}',
            "deploy/site.conf": "server_name HONESTCOIN.example;",
        }
        ignored = {
            "assets/original.md": "HonestCoin",
            "docs/history.md": "HNC",
            "backend/internal/mail/template_test.go": "HonestCoin",
            "web/packages/ui/node_modules/x.js": "HNC",
        }
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, text in {**planted, **ignored}.items():
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text(text)
            self.assertEqual(offenders(root), sorted(planted))


if __name__ == "__main__":
    unittest.main()

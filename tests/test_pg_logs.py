"""A refused row must not reach the log of any database that this repository starts."""
import re
import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).parents[1]
# How a cluster is made, or how a container makes one.
STARTS = re.compile(r'initdb"?,? *"?-|POSTGRES_PASSWORD:|bin/postgres", "-D"')
TERSE = re.compile(r"log_error_verbosity ?= ?terse")


def unsafe(files):
    """Names of the files that start a database whose log would carry its rows."""
    return sorted(name for name, text in files.items() if len(STARTS.findall(text)) > len(TERSE.findall(text)))


class LogTest(unittest.TestCase):
    def test_every_database(self):
        names = subprocess.run(["git", "ls-files", "-z", "scripts", "deploy", ".github", "backend"], cwd=ROOT,
                               check=True, stdout=subprocess.PIPE).stdout.decode().split("\0")
        files = {name: (ROOT / name).read_text(encoding="utf8", errors="ignore") for name in names
                 if name.endswith((".sh", ".py", ".yml", ".go", ".md")) and (ROOT / name).is_file()}
        found = {name for name, text in files.items() if STARTS.search(text)}
        self.assertEqual(found, {
            ".github/workflows/quality.yml", "backend/internal/bootstrap/testnet_pg_test.go", "backend/tests/integration/restart_test.go",
            "deploy/seoul/README.md", "deploy/seoul/access/test.sh", "deploy/seoul/check_container.py", "deploy/seoul/check_stop.py",
            "deploy/staging/launch.py", "scripts/local_demo.py", "scripts/services.py", "scripts/with_pg19.sh"})
        self.assertEqual(unsafe(files), [])

    def test_missing_setting(self):
        for start in ('initdb -D data', '[tools / "initdb", "-D", data]', 'run("initdb", "-D", data)', '"$bin/initdb" --auth=trust',
                      "POSTGRES_PASSWORD: x", '"/opt/pgsql/bin/postgres", "-D", data'):
            self.assertEqual(unsafe({"a": start}), ["a"], start)
            self.assertEqual(unsafe({"a": start + "\nlog_error_verbosity = terse"}), [], start)
            self.assertEqual(unsafe({"a": start + "\n" + start + "\nlog_error_verbosity=terse"}), ["a"], start)
            self.assertEqual(unsafe({"a": start + "\nlog_error_verbosity = default"}), ["a"], start)


if __name__ == "__main__":
    unittest.main()

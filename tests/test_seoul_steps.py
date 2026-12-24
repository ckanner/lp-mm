"""The shape of the command blocks in the Seoul README. check_steps.py runs them."""
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "deploy/seoul"))
import check_steps as check  # noqa: E402

BACKUP = re.compile(r'set -eu\numask 077\nB="\$\{B:\?[^}]+\}"\ncase "\$B" in /srv/lpmm/backup-\?\*\) ;; '
                    r'\*\) echo "[^"]+"; exit 1 ;; esac\ntest -d "\$B"\n')


class TestBlocks(unittest.TestCase):
    def test_each_block_stands_alone(self):
        for name, (user, text) in check.blocks().items():
            with self.subTest(name=name):
                self.assertTrue(text.startswith("set -eu\n"))
                self.assertNotIn("rm -r", text)
                self.assertIn(user, ("root", "lpmm", "隔离端"))
                # Upper case names come from outside and are checked, or are set here.
                used = set(re.findall(r"\$\{?([A-Z][A-Z_]*)", text))
                known = set(re.findall(r'^\s*([A-Z][A-Z_]*)=', text, re.M))
                self.assertEqual(used - known, set())
                for given in re.findall(r'\b([A-Z][A-Z_]*)="\$\{\1', text):
                    self.assertRegex(text, rf'(?m)^{given}="\$\{{{given}:\?[^}}]+\}}"$')

    def test_backup_is_checked_first(self):
        blocks = check.blocks()
        users = {name for name, (_, text) in blocks.items() if '"$B' in text}
        self.assertEqual(users, {"U3", "U5", "U6", "U7", "R2", "R3"})
        for name in users - {"U3"}:
            with self.subTest(name=name):
                self.assertRegex(blocks[name][1], BACKUP)

    def test_space_before_the_stop(self):
        text = check.blocks()["U1"][1]
        self.assertIn('if [ "$free" -lt "$((used * 4))" ]; then', text)
        self.assertLess(check.NAMES.index("U1"), check.NAMES.index("U2"))


if __name__ == "__main__":
    unittest.main()

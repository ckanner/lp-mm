"""The shape of the command blocks in the Seoul README. check_steps.py runs them."""
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "deploy/seoul"))
import check_steps as check  # noqa: E402

FAIL = 'fail() { echo "停止：$1" >&2; exit 1; }\n'
BACKUP = re.compile(r'set -eu\numask 077\n' + re.escape(FAIL) + r'B="\$\{B:\?[^}]+\}"\ncase "\$B" in /srv/lpmm/backup-\?\*\) ;; '
                    r'\*\) fail "[^"]+" ;; esac\ntest -d "\$B" \|\| fail "[^"]+"\n')
CHECK = re.compile(r"^(?:test |\[ |cmp |diff |\(cd .*sha256sum -c)|\| grep -q")


def silent(text):
    """Checks that would stop a block without a reason and a next step."""
    lines = text.replace("\\\n", " ").replace("||\n", "|| ").splitlines()
    return [line for line in lines if CHECK.search(line.strip()) and not re.search(r'\|\| +fail "[^"]{12,}"', line)
            and not re.match(r"\s*(?:if|elif) ", line)]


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
                # The only one that may be left out. U2 reads it when Nomad knows no such job.
                self.assertEqual("JOB_ABSENT" in known, name == "U2")
                text = text.replace('JOB_ABSENT="${JOB_ABSENT:-}"\n', "")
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

    def test_each_check_says_why(self):
        for name, (_, text) in check.blocks().items():
            with self.subTest(name=name):
                self.assertEqual(silent(text), [])
                self.assertIn('停止：$1" >&2', text)
        for line in ('test -d "$B"', '(cd "$B" && sha256sum -c --quiet SHA256SUMS)', "  cmp a b", "x | grep -q y",
                     'test -d "$B" || fail "no"', 'test -d "$B" || exit 1'):
            with self.subTest(line=line):
                self.assertEqual(silent(line + "\n"), [line])

    def test_stop_asks_nomad_and_nobody_else(self):
        text = check.blocks()["U2"][1]
        order = [text.index(part) for part in ("systemctl stop", "timeout -k 5 30 nomad job stop -namespace=default -detach octoport-test", "docker ps", "runuser -u lpmm -- psql")]
        self.assertEqual(order, sorted(order))
        self.assertIn("for _ in $(seq 90)", text)

    def test_nomad_never_follows_the_environment(self):
        text = (ROOT / "deploy/seoul/README.md").read_text(encoding="utf-8")
        calls = re.findall(r"\bnomad (?:job|node) [a-z]+(?: [^\s`]+)?", text)
        self.assertGreater(len(calls), 9)
        for call in calls:
            with self.subTest(call=call):
                self.assertRegex(call, r" -namespace=default$")

    def test_nomad_and_docker_end(self):
        # Publishing follows a deployment and is the one command without a limit.
        call = re.compile(r"(\S+ \S+ \S+ \S+ )?(nomad (?:job|node) (?!run )[a-z]+|docker (?:ps|network [a-z]+))")
        text = (ROOT / "deploy/seoul/README.md").read_text(encoding="utf-8")
        found = call.findall(text)
        self.assertGreater(len(found), 16)
        for before, command in found:
            with self.subTest(command=command):
                self.assertRegex(before, r"timeout -k 5 \d+ $")
        for line in ("left=$(docker ps)", "timeout 5 docker ps", "a b c d nomad job stop x"):
            self.assertNotRegex(call.findall(line)[0][0], r"timeout -k 5 \d+ $")

    def test_database_reads_end(self):
        limited = re.compile(r"PGCONNECT_TIMEOUT=5 (PGOPTIONS='-c statement_timeout=\d+s' )?timeout -k 5 \d+ (?:runuser -u lpmm -- )?(psql|pg_dump|pg_dumpall) ")
        count = 0
        for name, (_, text) in check.blocks().items():
            for line in re.sub(r"\\\n\s*", "", text).splitlines():
                if "-p 59871" in line:
                    count += 1
                    with self.subTest(name=name, line=line):
                        found = limited.search(line)
                        self.assertTrue(found and (found[1] or found[2] != "psql"))
        self.assertEqual(count, 10)

    def test_copy_before_the_renames(self):
        text = check.blocks()["R2"][1]
        order = [text.index(part) for part in ('cp -a "$B/data" "$PART"', 'mv -T "$PART" "$NEXT"', 'mv -T "$DATA" "$ISOLATED"', 'mv -T "$NEXT" "$DATA"')]
        self.assertEqual(order, sorted(order))

    def test_space_before_the_stop(self):
        text = check.blocks()["U1"][1]
        self.assertIn('if [ "$free" -lt "$((used * 4))" ]; then', text)
        self.assertLess(check.NAMES.index("U1"), check.NAMES.index("U2"))


if __name__ == "__main__":
    unittest.main()

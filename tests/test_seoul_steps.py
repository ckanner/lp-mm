"""The shape of the command blocks in the Seoul README. check_steps.py runs them."""
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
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


README = (ROOT / "deploy/seoul/README.md").read_text(encoding="utf-8")
UNIT = (ROOT / "deploy/seoul/octo-pg.service").read_text(encoding="utf-8")
# Seconds. The README shows the same table.
LIMITS = {"nomad": 30, "docker": 15, "docker network create": 60, "psql": 600, "statement_timeout": 300, "pg_dumpall": 60, "pg_dump": 1800}
CALL = re.compile(r"(?<![\w./-])(?:/[\w./-]+/)?(nomad|docker)[ \t]+((?:-\S+[ \t]+)*[a-z][a-z-]*(?:[ \t]+[a-z][a-z-]*)*)")
LIMIT = re.compile(r"timeout -k (\d+) (\d+) $")


def table(text):
    return {name: int(value) for name, value in re.findall(r"^  \| `([\w ]+)` \| (\d+) \|$", text, re.M)}


def commands(text):
    """Each nomad and docker command, with its limit in seconds or None."""
    text = re.sub(r"^  \| `.*\n", "", text.replace("\\\n", " "), flags=re.M)
    # Quotes around one word change nothing for the shell.
    text = re.sub(r"""(["'])((?:/[\w./-]+/)?[a-z][a-z-]*)\1(?=[\s;)|]|$)""", r"\2", text)
    for call in CALL.finditer(text):
        command = " ".join([call[1], *call[2].split()])
        # Publishing follows a deployment and is the one command without a limit.
        if command != "nomad job run":
            limit = LIMIT.search(text[:call.start()])
            yield command, limit and (int(limit[1]), int(limit[2]))


def endless(text):
    """The nomad and docker commands that may hang, or wait longer than the table says."""
    return [command for command, limit in commands(text)
            if not limit or not 0 < limit[0] <= 5 or not 0 < limit[1] <= LIMITS.get(command, LIMITS[command.split()[0]])]


def unbounded(text):
    """Reads of a database without a limit, or with one outside the table."""
    found = []
    for line in re.sub(r"\\\n\s*", "", text).splitlines():
        if not re.search(r"-p (59871|59873)", line):
            continue
        call = re.search(r"PGCONNECT_TIMEOUT=5 (?:PGOPTIONS='-c statement_timeout=(\d+)s' )?timeout -k 5 (\d+) (?:runuser -u lpmm -- )?(psql|pg_dump|pg_dumpall) ", line)
        if not call or not 0 < int(call[2]) <= LIMITS[call[3]] or (call[1] or call[3] == "psql") and not 0 < int(call[1] or 0) <= LIMITS["statement_timeout"]:
            found.append(line)
    return found


def stops_cleanly(unit):
    """Raise unless systemd leaves the shutdown to the main process and waits for a long recovery."""
    service = unit.split("[Service]\n")[1].split("\n[")[0]
    lines = [line for line in service.splitlines() if line and not line.startswith("#")]
    values = {}
    for line in lines:
        values.setdefault(line.split("=")[0], []).append(line.split("=", 1)[1])
    for name, value in (("KillMode", "mixed"), ("KillSignal", "SIGINT"), ("Type", "simple"), ("Restart", "on-failure"),
                        ("RestartSec", "10"), ("TimeoutStartSec", "900"), ("TimeoutStopSec", "120")):
        if values.get(name) != [value]:
            raise ValueError(name)
    if set(values) & {"TimeoutSec", "SendSIGKILL", "FinalKillSignal", "ExecStop", "ExecStopPost", "RestartKillSignal"}:
        raise ValueError("stops in another way")
    if 'kill -0 "$MAINPID" || exit 1' not in values["ExecStartPost"][0]:
        raise ValueError("ExecStartPost")


class TestUnit(unittest.TestCase):
    def test_only_the_main_process_gets_the_signal(self):
        stops_cleanly(UNIT)
        for old, new in (
            ("KillMode=mixed\n", ""), ("KillMode=mixed", "KillMode=control-group"), ("KillMode=mixed", "KillMode=process"),
            ("KillMode=mixed\n", "KillMode=mixed\nKillMode=control-group\n"), ("KillMode=mixed\n", "#KillMode=mixed\n"),
            ("KillSignal=SIGINT", "KillSignal=SIGQUIT"), ("KillSignal=SIGINT", "KillSignal=SIGTERM"),
            ("TimeoutStopSec=120", "TimeoutStopSec=5"), ("TimeoutStartSec=900\n", ""), ("Restart=on-failure", "Restart=no"),
            ("KillMode=mixed\n", "KillMode=mixed\nExecStop=/bin/kill -INT 0\n"), ('kill -0 "$MAINPID" || exit 1; ', ""),
        ):
            with self.subTest(new=new):
                changed = UNIT.replace(old, new)
                self.assertNotEqual(changed, UNIT)
                with self.assertRaises(ValueError):
                    stops_cleanly(changed)


class TestBlocks(unittest.TestCase):
    def test_one_check_of_the_stop(self):
        blocks = check.blocks()
        texts = {name: re.search(r"^# 停库是否干净.*?^ending\(\) \{\n.*?^\}\nclean\(\) \{\n.*?^\}\n", text, re.M | re.S) for name, (_, text) in blocks.items()}
        self.assertEqual({name for name, text in texts.items() if text}, {"U4", "U5", "U7", "U8", "R3", "W4"})
        self.assertEqual(len({text[0] for text in texts.values() if text}), 1)
        # It comes before the first command that changes or starts something.
        for name, change in (("U5", 'cp -a '), ("U7", "pg_ctl -w -D \"$DATA\" -l"), ("U8", "systemctl start"), ("R3", "pg_ctl -w -D \"$DATA\" -l"), ("W4", 'cp -a "$DATA/pg_hba.conf"')):
            with self.subTest(name=name):
                text = blocks[name][1]
                called = re.search(r"^clean$|ending \|\| echo unreadable\)\" in clean \| recover\)", text, re.M)
                self.assertLess(called.start(), text.index(change, texts[name].end()))
        text = blocks["U4"][1]
        self.assertLess(text.index("systemctl show -p KillMode --value octo-pg.service"), text.index("systemctl stop"))
        self.assertTrue(text.endswith('clean\necho "主库已停"\n'))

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
        self.assertEqual(table(README), LIMITS)
        self.assertGreater(len(list(commands(README))), 18)
        self.assertEqual(endless(README), [])
        good = "timeout -k 5 15 docker ps"
        self.assertEqual(endless(good), [])
        for line in ("left=$(docker ps)", "timeout 5 docker ps", "timeout -k 5 0 docker ps", "timeout -k 0 15 docker ps", "timeout -k 5 16 docker ps",
                     "timeout -k 5 61 docker network create x", "timeout -k 5 31 nomad job plan x", "nomad job stop x", "docker  ps",
                     "/usr/bin/docker ps", "docker container ls", "docker --context x ps", "nomad operator raft list-peers",
                     "/usr/local/bin/nomad  node status", "nomad alloc status", 'docker "ps"', "docker 'ps' --quiet", '"docker" ps', '"/usr/bin/docker" "container" ls', '$("nomad" "job" stop x)', "nomad config validate x", good + "; docker ps"):
            with self.subTest(line=line):
                self.assertEqual(len(endless(line)), 1)

    def test_database_reads_end(self):
        texts = [text for _, text in check.blocks().values()]
        self.assertEqual(sum(len(re.findall(r"-p (?:59871|59873)", text)) for text in texts), 11)
        for text in texts:
            self.assertEqual(unbounded(text), [])
        good = "PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 psql -p 59871"
        self.assertEqual(unbounded(good), [])
        for old, new in (("=5s", "=0s"), ("=5s", "=301s"), ("=5s", "=5"), ("5 15 ", "5 0 "), ("5 15 ", "5 601 "), ("timeout -k 5 15 ", ""),
                         ("PGCONNECT_TIMEOUT=5 ", ""), ("PGOPTIONS='-c statement_timeout=5s' ", ""), ("5 15 psql", "5 1801 pg_dump")):
            with self.subTest(new=new):
                self.assertEqual(len(unbounded(good.replace(old, new))), 1)

    def test_copy_before_the_renames(self):
        text = check.blocks()["R2"][1]
        order = [text.index(part) for part in ('cp -a "$B/data" "$PART"', 'mv -T "$PART" "$NEXT"', 'mv -T "$DATA" "$ISOLATED"', 'mv -T "$NEXT" "$DATA"')]
        self.assertEqual(order, sorted(order))

    def test_missing_tool_before_the_stop(self):
        # The text of U1 with another path and stand-ins for the tools.
        tools = ("pg_waldump", "pg_controldata", "pg_ctl", "pg_dump", "pg_dumpall", "pg_restore", "initdb", "psql")
        for missing, says in ((None, None), ("pg_waldump", "首次发布清单第 0 条安装与 postgresql19-server 完全同版本的 postgresql19-contrib"),
                              ("pg_restore", "缺少 pg_restore")):
            with self.subTest(missing=missing), tempfile.TemporaryDirectory() as directory:
                (Path(directory) / "data").mkdir()
                (Path(directory) / "data/PG_VERSION").write_text("19\n")
                (Path(directory) / "bin").mkdir()
                for name in tools:
                    if name != missing:
                        (Path(directory) / "bin" / name).write_text("#!/bin/sh\n")
                        (Path(directory) / "bin" / name).chmod(0o755)
                for name in ("du", "cut", "df", "awk"):
                    (Path(directory) / "bin" / name).symlink_to(shutil.which(name))
                done = subprocess.run([shutil.which("bash"), "-c", check.blocks()["U1"][1].replace("/srv/lpmm", directory)],
                                      env={"PATH": directory + "/bin"}, capture_output=True, text=True, timeout=30)
                self.assertEqual(done.returncode == 0, missing is None, done.stderr)
                if says:
                    self.assertIn(says, done.stderr)

    def test_first_item_before_any_stop(self):
        item = re.search(r"^- \[ \] 0\. .*?(?=^- \[ \] 1\. )", README, re.M | re.S)[0]
        package = "postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64"
        order = [item.index(part) for part in (
            "git show cceb2a3:deploy/seoul/octo-pg.service", "/etc/systemd/system/octo-pg.service.d/socket.conf", "systemctl daemon-reload", "DropInPaths",
            "dnf install --assumeno " + package, "出现任何升级、降级、重装或删除即停下", "dnf install " + package,
            "postgresql19 postgresql19-server postgresql19-contrib", "pg_waldump --version")]
        self.assertEqual(order, sorted(order))
        for part in ("不得重启或升级 docker", "不得卸载 `/srv/lpmm`", "Requires=docker.service"):
            self.assertIn(part, item)
        # Always the locked version, never whatever the repository has today.
        self.assertEqual(set(re.findall(r"dnf install (?:--assumeno )?(\S+?)`", item)), {package})

    def test_space_before_the_stop(self):
        text = check.blocks()["U1"][1]
        self.assertIn('if [ "$free" -lt "$((used * 4))" ]; then', text)
        self.assertLess(check.NAMES.index("U1"), check.NAMES.index("U2"))


if __name__ == "__main__":
    unittest.main()

"""The shape of the command blocks in the Seoul README. check_steps.py runs them."""
from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
import re
import subprocess
import sys
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "deploy/seoul"))
import check_egress  # noqa: E402
import check_steps as check  # noqa: E402

CHECK = re.compile(r"^(?:test |\[ |cmp |diff |\(cd .*sha256sum -c)|\| grep -q")


def silent(text):
    """Checks that would stop a block without a reason and a next step."""
    lines = text.replace("\\\n", " ").replace("||\n", "|| ").splitlines()
    return [line for line in lines if CHECK.search(line.strip()) and not re.search(r'\|\| +fail "[^"]{12,}"', line)
            and not re.match(r"\s*(?:if|elif) ", line)]


README = (ROOT / "deploy/seoul/README.md").read_text(encoding="utf-8")
UNIT = (ROOT / "deploy/seoul/octo-pg.service").read_text(encoding="utf-8")
# Seconds. The README shows the same table.
LIMITS = {"nomad": 30, "docker": 15, "docker network create": 60, "docker run": 120, "psql": 15, "statement_timeout": 5}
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
        if "-p 59871" not in line:
            continue
        call = re.search(r"PGCONNECT_TIMEOUT=5 (?:PGOPTIONS='-c statement_timeout=(\d+)s' )?timeout -k 5 (\d+) (?:runuser -u \S+ -- )?psql ", line)
        if not call or not 0 < int(call[2]) <= LIMITS["psql"] or not 0 < int(call[1] or 0) <= LIMITS["statement_timeout"]:
            found.append(line)
    return found


def stops_cleanly(unit):
    """Raise unless systemd leaves the shutdown to the main process and waits for a long recovery."""
    service = unit.split("[Service]\n")[1].split("\n[")[0]
    lines = [line for line in service.splitlines() if line and not line.startswith("#")]
    values = {}
    for line in lines:
        values.setdefault(line.split("=")[0], []).append(line.split("=", 1)[1])
    for name, value in (("KillMode", "mixed"), ("KillSignal", "SIGINT"), ("Type", "exec"), ("Restart", "on-failure"),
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
            ("Type=exec", "Type=simple"), ("KillMode=mixed\n", "KillMode=mixed\nExecStop=/bin/kill -INT 0\n"), ('kill -0 "$MAINPID" || exit 1; ', ""),
        ):
            with self.subTest(new=new):
                changed = UNIT.replace(old, new)
                self.assertNotEqual(changed, UNIT)
                with self.assertRaises(ValueError):
                    stops_cleanly(changed)


class TestBlocks(unittest.TestCase):
    def test_stop_is_checked(self):
        text = check.blocks()["U4"][1]
        self.assertLess(text.index("systemctl show -p KillMode --value octo-pg.service"), text.index("systemctl stop"))
        self.assertTrue(text.endswith('clean\necho "主库已停"\n'))

    def test_old_data_moves_after_the_checks(self):
        text = check.blocks()["N1"][1]
        order = [text.index(part) for part in ("grep -lx postgres", "-checkip", "-noout -pubkey", 'chain ||', 'chain -attime', 'mkdir "$OLD"', 'mv "$path" "$OLD/"',
                                               "chmod 0700 /srv/lpmm", "initdb ", "listen_addresses = ''", "--action migrate", "--action seed", 'rm "$COPY"\n', "listen_addresses = '$LISTEN'")]
        self.assertEqual(order, sorted(order))
        # The rules that N1 writes are the addresses of the job, each with a certificate, and the three local users.
        rules = [line.split() for line in text.split("pg_hba.conf\" >/dev/null <<'END'\n")[1].split("END\n")[0].splitlines()]
        self.assertEqual({(line[2], *line[3:]) for line in rules if line[0] == "local"},
                         {("lpmm_test", "peer", "map=owner"), ("lpmm_app", "peer", "map=telemetry"), ("octologin", "peer")})
        remote = [line for line in rules if line[0] != "local"]
        self.assertTrue(all((line[0], line[1], line[2], line[4:]) == ("hostssl", "postgres", "lpmm_app", ["cert"]) for line in remote))
        job = (ROOT / "deploy/seoul/nomad/lpmm.nomad.hcl").read_text(encoding="utf-8")
        for line in remote:
            self.assertRegex(job, '"' + re.escape(line[3].removesuffix("/32")) + '[":]')
        gateways = re.search(r"^LISTEN=(\S+)$", text, re.M)[1].split(",")
        self.assertEqual(sorted(ip.rsplit(".", 1)[0] for ip in gateways), sorted(line[3].rsplit(".", 1)[0] for line in remote))
        self.assertTrue(all(ip.endswith(".1") for ip in gateways))

    def test_the_program_of_the_image_is_checked_before_it_runs(self):
        call = 'timeout -k 5 90 python3 -B /opt/octoport/release.py image "$IMAGE" || fail '

        def checked(text):
            order = [text.index(part) for part in ('"$IMAGE" in *@sha256:*', 'docker image inspect "$IMAGE"', call, 'mkdir "$OLD"', "initdb ", "--action migrate")]
            return order == sorted(order) and text.count(call) == 1

        text = check.blocks()["N1"][1]
        self.assertTrue(checked(text))
        # A check that comes after the data has moved, or whose answer nobody reads, is none.
        line = next(line for line in text.splitlines(keepends=True) if line.startswith(call))
        for late in (text.replace(line, "") + line, text.replace(line, "").replace("initdb ", line + "initdb ", 1)):
            self.assertFalse(checked(late))
        self.assertNotIn(call, text.replace(line, line.replace("|| fail", "|| true ||")))
        # The limit of the block leaves room for the limits inside, and the file is put there first.
        source = (ROOT / "deploy/release.py").read_text(encoding="utf-8")
        body = source.split("def image(name):")[1].split("\ndef ")[0]
        self.assertLess(sum(map(int, re.findall(r"limit=(\d+)", body))) + 2 * 15, 90)
        self.assertIn("test -s /opt/octoport/release.py || fail", text)
        command = "`timeout -k 5 90 python3 -B /opt/octoport/release.py image <引用>`"
        self.assertIn(command, README.split("- [ ] 2. ")[1].split("\n")[0])
        # A change without migrations never sees N1.
        self.assertIn("停作业之前先对新 backend 镜像执行 " + command, README.split("- 不带迁移的换版执行 U2")[1].split("\n")[0])

    def test_first_data_takes_the_way_of_the_worker(self):
        text = check.blocks()["N1"][1].replace("\\\n", " ")
        seed = next(line for line in text.splitlines() if "--market testnet" in line)
        self.assertEqual(re.findall(r"--(?:network|ip|add-host) (\S+)", seed), ["octoport-worker", "172.28.22.23", "testnet.binance.vision:172.28.22.1"])
        # The program asks this one name for the first data, and the proxy lets it through.
        self.assertIn("testnet.binance.vision", check_egress.domains("testnet"))
        source = (ROOT / "backend/internal/adapters/cex/testnet.go").read_text(encoding="utf-8")
        self.assertIn('const testnetOrigin = "https://testnet.binance.vision"\n', source)
        # Nothing else gets a network, and the credentials are copied to memory for this one run.
        others = [line for line in text.splitlines() if line.strip().startswith("once ") and line not in seed]
        self.assertEqual(len(others), 2)
        self.assertTrue(all("once --network none " in line for line in others))
        self.assertIn("COPY=/run/octo-seed/spot-testnet.json\n", text)
        self.assertIn('rm -f "$COPY"\n', text.split("trap '")[1].split("' EXIT")[0])

    def test_orders_stay_off_until_the_preflight(self):
        steps = README.split("**允许测试网下单**")[1].split("**稳定之后**")[0]
        order = [steps.index(part) for part in ("双向预检", "以 `ORDERS=true` 执行 N3", "nomad alloc restart -namespace=default", "以 `ORDERS=false` 执行 N3")]
        self.assertEqual(order, sorted(order))
        self.assertIn("`allowOrders` 为 `false`，`batch` 从未下过单", README)
        # The line that the runbook waits for is the one that the worker prints.
        self.assertIn("LPMM_WORKER_READY", steps)
        self.assertIn('"LPMM_WORKER_READY\\n"', (ROOT / "backend/internal/bootstrap/persistent.go").read_text(encoding="utf-8"))

    def test_a_batch_opens_one_database(self):
        blocks = check.blocks()
        first, switch = blocks["N1"][1], blocks["N3"][1]
        # Checked before anything moves, and written down before any order is allowed.
        self.assertLess(first.index('[ "$used" = 0 ] || fail'), first.index('as mkdir "$OLD"'))
        self.assertLess(first.index("one allowOrders '(true|false)')\" = false"), first.index('as mkdir "$OLD"'))
        order = [switch.index(part) for part in ('echo "$batch" >> "$USED"', 'sync "$USED" /etc/octoport', '"$ORDERS/" "$GRANT"', 'mv -T "$GRANT.new" "$GRANT"')]
        self.assertEqual(order, sorted(order))
        # Also when somebody has set it to true by hand. Two at once would leave an empty file.
        self.assertIn('if [ "$ORDERS" = true ] || [ "$now" = true ]; then\n', switch)
        order = [switch.index(part) for part in ("exec 9< /etc/octoport\nflock -n 9 || fail", 'stat -c \'%u %a %h %F\' "$GRANT"', "now=$(one", '>> "$USED"')]
        self.assertEqual(order, sorted(order))
        # Both read the batch in the same way, and it is what the order number is made of.
        shared = [text.split("# 订单号由账户与批次决定")[1].split("  fi\n")[0] for text in (first, switch)]
        self.assertEqual(shared[0], shared[1])
        self.assertIn("printf '%s/%s' \"$uid\" \"$name\"", shared[0])
        source = (ROOT / "backend/internal/bootstrap/testnet_hedge.go").read_text(encoding="utf-8")
        self.assertIn('fmt.Sprintf("%d/%s", w.client.UID(), w.client.Batch())', source)
        # The list stays where no rebuild moves it.
        for text in (first, switch):
            self.assertIn("USED=/etc/octoport/used-batches\n", text)
        self.assertNotIn("used-batches", first.split("for path in ")[1].split("; do")[0])

    def test_open_orders_come_before_every_change(self):
        self.assertIn("主线：U2 停作业 → U3 确认没有未决委托 → U4 停主库", README)
        for line in ("- [ ] 10. 执行 U2", "- **退回旧版本**", "- 不带迁移的换版执行 U2"):
            text = README.split(line)[1].split("\n")[0]
            self.assertIn("U3", text)
        # What the runbook says about the ready line holds in the program.
        source = (ROOT / "backend/internal/bootstrap/testnet_hedge.go").read_text(encoding="utf-8")
        self.assertIn('postgres.OpenEnding("b.entity_id", "b.venue", "b.venue_account")', source)
        lease = (ROOT / "backend/internal/adapters/postgres/market_lease.go").read_text(encoding="utf-8")
        self.assertIn('return "EXISTS(SELECT FROM hedge_endings e " + sentPlan("e") + " WHERE e.entity_id=" + entity + " AND e.command_id IS NULL AND " + TradingPlan(venue, account) + ")"', lease)
        # Every hedge of the institutions counts. Only a conversion from another account does not.
        self.assertIn("return \"(p.instrument<>'\" + market.StableDollar + \"' OR \" + account + \"='' OR (p.venue,p.venue_account)=(\" + venue + \",\" + account + \"))\"", lease)
        ends = (ROOT / "backend/db/migrations/00044_hedge_endings.sql").read_text(encoding="utf-8")
        self.assertIn("NEW.state IN ('CANCELED','REJECTED')", ends)
        self.assertEqual(README.count("未经确认的撤销、被拒委托"), 2)
        # A disputed end has left the queue. The block has to find it by its latest report.
        self.assertIn("ORDER BY n.id DESC LIMIT 1) r ON true\nWHERE NOT q.closed OR r.review OR o.plan_id", check.blocks()["U3"][1])
        self.assertIn("w.client.PreflightOnly() && !cut.stopped", source)

    def test_new_keys_reach_every_backend(self):
        text = check.blocks()["N2"][1]
        self.assertIn("for role in platform-api ops-api worker wallet-api; do\n", text)
        self.assertLess(text.index("/etc/octo-login/auth\n"), text.index("systemctl start octo-pg.service"))
        self.assertLess(text.index("setfacl -m u:octologin:x /srv/lpmm"), text.index("systemctl start octo-pg.service"))

    def test_each_block_stands_alone(self):
        for name, (user, text) in check.blocks().items():
            with self.subTest(name=name):
                self.assertTrue(text.startswith("set -eu\n"))
                self.assertNotIn("rm -r", text)
                self.assertIn(user, ("root", "lpmm", "隔离端"))
                # Upper case names come from outside and are checked, or are set here.
                used = set(re.findall(r"\$\{?([A-Z][A-Z_]*)", text))
                known = set(re.findall(r'^\s*([A-Z][A-Z_]*)=', text, re.M))
                # The only ones that may be left out: Nomad knows no such job, the database no such tables.
                for optional, block in (("JOB_ABSENT", "U2"), ("ORDERS_ABSENT", "U3")):
                    self.assertEqual(optional in known, name == block)
                    text = text.replace(f'{optional}="${{{optional}:-}}"\n', "")
                self.assertEqual(used - known, set())
                for given in re.findall(r'\b([A-Z][A-Z_]*)="\$\{\1', text):
                    self.assertRegex(text, rf'(?m)^{given}="\$\{{{given}:\?[^}}]+\}}"$')

    def test_each_block_parses(self):
        for shell in ("dash", "bash"):
            for name, (_, text) in check.blocks().items():
                with self.subTest(shell=shell, name=name):
                    done = subprocess.run([shell, "-n"], input=text, capture_output=True, text=True)
                    self.assertEqual(done.returncode, 0, done.stderr)
            self.assertNotEqual(subprocess.run([shell, "-n"], input="if true; then\n", capture_output=True, text=True).returncode, 0)

    def test_customer_keys_are_never_replaced(self):
        make, mail = check.blocks()["W6"][1], check.blocks()["W7"][1]
        # A link fails where the name is taken. A move or a copy would replace the keys.
        self.assertIn('ln -T "$NEW" "$FILE" || fail', make)
        self.assertNotRegex(make, r'(?m)^\s*(?:mv|cp|install) |> "\$FILE"')
        order = [mail.index(part) for part in ("flock -n 9 || fail", '| tr \'\\n\' \' \')" = "{ A B C } " ]', "sed '/^  \"smtp\": /d' \"$NEW\"", 'mv -T "$NEW" "$FILE"')]
        self.assertEqual(order, sorted(order))
        # Always TLS from the first byte on 465, the only port that is let out.
        self.assertIn('"port": 465, "security": "tls"', mail)
        self.assertNotIn("authorityFile", mail)
        for text in (make, mail):
            # No secret is an argument of a program, where every user of the host could read it.
            for line in text.splitlines():
                if re.search(r"\$secret|quoted password", line):
                    self.assertRegex(line, r"^\s*(?:printf |\"\$\(quoted )")

    def test_new_certificates_leave_the_keys(self):
        install, make, renew = (check.blocks()[name][1] for name in ("W2", "W6", "W8"))
        # Before the hint that would move the directory away, keys and all.
        self.assertLess(install.index("-e /etc/octoport/wallet-api/wallet.json ]"), install.index(".bad-$(date"))
        order = [make.index(part) for part in ('"$DIR".bad-*/wallet.json', "SELECT count(*) FROM wallet_users", '[ "$users" = 0 ] || fail', "openssl rand")]
        self.assertEqual(order, sorted(order))
        paths = re.search(r"^for path in (.*); do swap ", renew, re.M)[1].split()
        self.assertEqual(paths, ["wallet-api/crt", "wallet-api/key", "wallet-api/client.crt", "wallet-api/client.key", "wallet-site/crt", "wallet-site/key"])
        # The checks come first, and nothing but swap writes.
        self.assertLess(renew.rindex("pair "), renew.index("swap()"))
        self.assertEqual(re.findall(r"(?m)^\s*(?:install|mv|cp|rm) .*$", renew),
                         ['  install -o 65532 -g 65532 -m 0600 "$SRC/$1" "/etc/octoport/$1.new"', '  mv -T "/etc/octoport/$1.new" "/etc/octoport/$1"'])
        # dash runs no EXIT trap for a signal, so the signal has to end the block itself.
        for name in ("W6", "W7", "W8"):
            text = check.blocks()[name][1]
            self.assertLess(text.index("' EXIT\ntrap 'exit 1' HUP INT TERM\n"), text.index('mktemp "$DIR/' if name != "W8" else "; do swap"))

    def test_each_registration_has_its_own_address(self):
        asked = []

        def ask(_address, path, body):
            asked.append((path, body["email"]))
            return 'HTTP/1.1 401 "INVALID_CREDENTIALS"' if path.endswith("/login") else "HTTP/1.1 200"

        with patch.multiple(check, ask=ask, docker=lambda *_, **__: None, serving=lambda *_, **__: ("true 0", "HTTP/1.1 200")), redirect_stdout(StringIO()):
            for _ in range(4):
                check.customers("演练", 200)
        emails = [email for path, email in asked if path.endswith("/registration")]
        self.assertEqual((len(emails), len(set(emails))), (4, 4))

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
        self.assertEqual(len(list(commands(README))), 30)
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
        self.assertEqual(sum(len(re.findall(r"-p 59871", text)) for text in texts), 6)
        for text in texts:
            self.assertEqual(unbounded(text), [])
        good = "PGCONNECT_TIMEOUT=5 PGOPTIONS='-c statement_timeout=5s' timeout -k 5 15 psql -p 59871"
        self.assertEqual(unbounded(good), [])
        for old, new in (("=5s", "=0s"), ("=5s", "=6s"), ("=5s", "=5"), ("5 15 ", "5 0 "), ("5 15 ", "5 16 "), ("timeout -k 5 15 ", ""),
                         ("PGCONNECT_TIMEOUT=5 ", ""), ("PGOPTIONS='-c statement_timeout=5s' ", "")):
            with self.subTest(new=new):
                self.assertEqual(len(unbounded(good.replace(old, new))), 1)

    def test_first_item_before_any_stop(self):
        item = re.search(r"^- \[ \] 0\. .*?(?=^- \[ \] 1\. )", README, re.M | re.S)[0]
        package = "postgresql19-contrib-19.0-1.amzn2023.0.1.x86_64"
        order = [item.index(part) for part in (
            "systemctl daemon-reload", "/etc/systemd/system/octo-pg.service.d/socket.conf", "DropInPaths",
            "dnf install --assumeno " + package, "出现任何升级、降级、重装或删除即停下", "dnf install " + package, "pg_waldump --version")]
        self.assertEqual(order, sorted(order))
        # Always the locked version, never whatever the repository has today.
        self.assertEqual(set(re.findall(r"dnf install (?:--assumeno )?(\S+?)`", item)), {package})


if __name__ == "__main__":
    unittest.main()

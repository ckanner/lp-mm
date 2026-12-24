"""The host firewall names the same addresses as the job, the database and the exporter. check_firewall.py runs it."""
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[1]
SEOUL = ROOT / "deploy/seoul"
sys.path.insert(0, str(SEOUL))
import check_firewall as check  # noqa: E402
import check_steps  # noqa: E402

RULES = (SEOUL / "firewall/rules").read_text(encoding="utf-8")
UNIT = (SEOUL / "firewall/octo-firewall.service").read_text(encoding="utf-8")
README = (SEOUL / "README.md").read_text(encoding="utf-8")
RANGES = ("172.28.20.0/22", "172.28.24.0/24")


def closed(text):
    """The connections to the host that the file lets through. Raise unless it drops all others."""
    lines = [line for line in text.splitlines() if line and not line.startswith("#")]
    if lines[:3] != ["*mangle", ":OCTO-INPUT - [0:0]", ":OCTO-FORWARD - [0:0]"] or lines[-1] != "COMMIT" or lines.count("COMMIT") != 1:
        raise ValueError("other chains")
    into = [line.removeprefix("-A OCTO-INPUT ") for line in lines[3:-1] if line.startswith("-A OCTO-INPUT ")]
    across = [line.removeprefix("-A OCTO-FORWARD ") for line in lines[3:-1] if line.startswith("-A OCTO-FORWARD ")]
    if len(into) + len(across) != len(lines) - 4:
        raise ValueError("other chains")
    if into[:2] != ["-i lo -j RETURN", "-m conntrack --ctstate ESTABLISHED,RELATED -j RETURN"] or into[-2:] != [f"-s {net} -j DROP" for net in RANGES]:
        raise ValueError("host")
    doors = [re.fullmatch(r"-s (172\.28\.\d+\.\d+/\d+) -d (172\.28\.\d+\.1)/32 -p tcp -m tcp --dport (\d+) -j RETURN", line) for line in into[2:-2]]
    if not all(doors):
        raise ValueError("door")
    same = [f"-s 172.28.{n}.0/24 -d 172.28.{n}.0/24 -j RETURN" for n in range(20, 25)]
    if across != same + [f"-{way} {net} -j DROP" for way in "sd" for net in RANGES]:
        raise ValueError("across")
    return {(door[1], door[2], int(door[3])) for door in doors}


def mailed(unit):
    """The one connection that the unit adds while a mail server is named. Raise if it adds it otherwise."""
    if "\nEnvironmentFile=-/etc/octo-egress/mail\n" not in unit:
        raise ValueError("file")
    start, reload = (re.findall(rf"(?m)^Exec{name}=(.+)$", unit) for name in ("Start", "Reload"))
    if start != reload or len(start) != 3:
        raise ValueError("start and reload differ")
    # Filled first, then the way into the chain. Whatever happens to the exception, the rest holds.
    if "iptables-restore" not in start[0] or "for chain in INPUT FORWARD" not in start[1]:
        raise ValueError("order")
    line = re.fullmatch(r"""/bin/sh -c 'test -z "\$\$OCTO_EGRESS_SMTP_HOST" \|\| iptables -w 30 -t mangle -I OCTO-INPUT 3 """
                        r"""-s (\S+) -d (\S+)/32 -p tcp -m tcp --dport (\d+) -j RETURN'""", start[2])
    if not line:
        raise ValueError("rule")
    return line[1], line[2], int(line[3])


class TestFirewall(unittest.TestCase):
    def test_doors(self):
        doors = closed(RULES)
        hba = re.findall(r"^hostssl postgres lpmm_app\s+(\S+) cert$", check_steps.blocks()["N1"][1], re.M)
        self.assertEqual(len(hba), 4)
        self.assertEqual(doors, {(address, check.gateway(address), 59871) for address in hba}
                         | {("172.28.22.23/32", "172.28.22.1", 443), ("172.28.23.0/24", "172.28.23.1", 9464)})
        self.assertIn("  bind 172.28.22.1:443\n", (SEOUL / "egress/haproxy.cfg").read_text(encoding="utf-8"))
        self.assertIn('HTTPServer(("172.28.23.1", 9464)', (SEOUL / "monitor/exporter.py").read_text(encoding="utf-8"))
        # The check asks for each of them, and for the management ports from everywhere.
        self.assertEqual({(target, port) for _, target, port in check.ALLOWED if target.endswith(".1")}, {(target, port) for _, target, port in doors})
        host, through = check.blocked("192.0.2.1")
        for source in check.CONTAINERS:
            self.assertTrue({(source, check.gateway(source), port) for port in (22, 4646, 4647, 4648, 15000, 15174)} <= set(host))
            self.assertIn((source, "169.254.169.254", 80), through)
        self.assertFalse(set(check.ALLOWED) & {*host, *through})

    def test_weaker_rules(self):
        for old, new in (
            ("-A OCTO-INPUT -s 172.28.24.0/24 -j DROP\n", ""), ("-A OCTO-INPUT -s 172.28.20.0/22 -j DROP", "-A OCTO-INPUT -s 172.28.20.0/24 -j DROP"),
            ("-A OCTO-FORWARD -d 172.28.20.0/22 -j DROP\n", ""), ("-A OCTO-FORWARD -s 172.28.24.0/24 -j DROP\n", ""),
            ("--dport 443 -j RETURN", "-j RETURN"), ("-i lo -j RETURN", "-j RETURN"), ("ESTABLISHED,RELATED", "NEW,ESTABLISHED,RELATED"),
            ("-d 172.28.24.0/24 -j RETURN", "-j RETURN"), (":OCTO-FORWARD - [0:0]", ":OCTO-FORWARD - [0:0]\n:DOCKER-USER - [0:0]"),
            ("COMMIT\n", "-A DOCKER-USER -j RETURN\nCOMMIT\n"), ("*mangle", "*filter"), ("COMMIT\n", "COMMIT\n*filter\nCOMMIT\n"),
        ):
            with self.subTest(new=new):
                changed = RULES.replace(old, new, 1)
                self.assertNotEqual(changed, RULES)
                with self.assertRaises(ValueError):
                    closed(changed)

    def test_mail_opens_with_a_name_only(self):
        door = (check.MAILED[0] + "/32", *check.MAILED[1:])
        self.assertEqual(mailed(UNIT), door)
        self.assertNotIn(door, closed(RULES))
        self.assertNotIn(" --dport 465 ", RULES)
        # The proxy listens there, for that address and nobody else.
        proxy = (SEOUL / "egress/mail.cfg").read_text(encoding="utf-8")
        self.assertIn(f"  bind {door[1]}:{door[2]}\n  tcp-request connection reject unless {{ src {check.MAILED[0]} }}\n", proxy)
        self.assertTrue((SEOUL / "egress/mail").read_text(encoding="utf-8").endswith("\nOCTO_EGRESS_SMTP_HOST=\n"))
        # Without a name nobody reaches the port, not even the wallet API.
        host, _ = check.blocked("192.0.2.1")
        self.assertEqual({source for source, target, port in host if port == 465}, set(check.CONTAINERS))
        self.assertIn(check.MAILED, host)
        for old, new in (
            ('test -z "$$OCTO_EGRESS_SMTP_HOST" || ', ""), ("test -z", "test -n"), ("-s 172.28.24.21/32", "-s 172.28.24.0/24"),
            ("--dport 465 ", ""), ("--dport 465", "--dport 587"), ("-d 172.28.24.1/32 ", ""), ("OCTO-INPUT 3", "OCTO-INPUT 1"),
            ("-I OCTO-INPUT 3", "-I INPUT 1"), ("EnvironmentFile=-/etc/octo-egress/mail\n", ""), ("EnvironmentFile=-", "EnvironmentFile="),
        ):
            with self.subTest(new=new):
                changed = UNIT.replace(old, new)
                self.assertNotEqual(changed, UNIT)
                try:
                    self.assertNotEqual(mailed(changed), door)
                except ValueError:
                    pass
        # The exception before the way into the chain, as it was.
        lines = UNIT.splitlines()
        for i in [i for i, line in enumerate(lines) if " 'test -z " in line]:
            lines[i - 1], lines[i] = lines[i], lines[i - 1]
        with self.assertRaises(ValueError):
            mailed("\n".join(lines) + "\n")
        # Only one of the two commands changed.
        with self.assertRaises(ValueError):
            mailed(UNIT.replace("--dport 465", "--dport 25", 1))

    def test_unit(self):
        self.assertIn("Before=docker.service octoport-nomad.service\n", UNIT)
        # Neither needs the other, so Docker starts and stops without this unit.
        self.assertNotRegex(UNIT, r"(?m)^(After|Requires|BindsTo|PartOf)=")
        start, reload = (re.findall(rf"(?m)^Exec{name}=(.+)$", UNIT) for name in ("Start", "Reload"))
        self.assertEqual(start, reload)
        self.assertIn("iptables-restore -w 30 --noflush /etc/octo-firewall/rules", start[0])
        self.assertNotIn("DOCKER", UNIT + RULES.replace("Docker", ""))
        # The node has no nft command.
        self.assertNotRegex(UNIT, r"\bnft\b")

    def test_runbook(self):
        for part in ("systemctl enable --now octo-firewall.service", "systemctl reload octo-firewall.service", "systemctl disable --now octo-firewall.service",
                     "iptables -t mangle -S", "python3 -B deploy/seoul/check_firewall.py"):
            self.assertIn(part, README)
        workflow = (ROOT / ".github/workflows/staging.yml").read_text(encoding="utf-8")
        self.assertIn("          python3 -B deploy/seoul/check_firewall.py\n", workflow)


if __name__ == "__main__":
    unittest.main()

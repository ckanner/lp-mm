"""The way out of the worker: configuration, unit, job and monitoring. check_egress.py runs them."""
from pathlib import Path
import re
import socket
import sys
import tempfile
from threading import Thread
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
SEOUL = ROOT / "deploy/seoul"
sys.path[:0] = [str(ROOT / "scripts"), str(SEOUL), str(SEOUL / "monitor")]
import check_egress as check  # noqa: E402
import exporter  # noqa: E402

CONFIG = (SEOUL / "egress/haproxy.cfg").read_text(encoding="utf-8")
UNIT = (SEOUL / "egress/octo-egress.service").read_text(encoding="utf-8")
COMMON = ["www.bitstamp.net", "api.kraken.com", "api.exchange.coinbase.com"]
MULTI = ["data-stream.binance.vision"]
TESTNET = ["stream.testnet.binance.vision", "testnet.binance.vision"]
CLOSED = {"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
          "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3"}
# In this order. A rule that comes too late does not protect anything.
RULES = """  tcp-request connection reject unless { src 172.28.22.23 }
  tcp-request inspect-delay 5s
  tcp-request content set-var(sess.sni) req.ssl_sni,lower if hello
  tcp-request content reject unless hello known
  tcp-request content do-resolve(sess.ip,vpc,ipv4) var(sess.sni)
  tcp-request content reject unless { var(sess.ip) -m found } !{ var(sess.ip) -m sub : }
  tcp-request content reject if private
  tcp-request content set-dst var(sess.ip)
"""


def closed(text):
    """Raise unless the proxy serves the worker alone, the named sites alone and public addresses alone."""
    if re.findall(r"^\s*bind (.*)$", text, re.M) != ["172.28.22.1:443"] or re.findall(r"^(?:frontend|listen) .*$", text, re.M) != ["frontend worker"]:
        raise ValueError("listener")
    front = text.split("\nfrontend worker\n")[1].split("\nbackend ")[0]
    if "".join(line + "\n" for line in front.splitlines() if line.startswith("  tcp-request")) != RULES:
        raise ValueError("rules")
    always, _, own = front.replace("\n.endif", "").partition('\n.if streq("$OCTO_EGRESS_MARKET",multi)\n')
    multi, _, testnet = own.partition("\n.else\n")
    name = r"^  acl known req\.ssl_sni -i -m str (\S+)$"
    if [re.findall(name, part, re.M) for part in (always, multi, testnet)] != [COMMON, MULTI, TESTNET] or len(re.findall("acl known", front)) != 6:
        raise ValueError("names")
    if set(" ".join(re.findall(r"^  acl private var\(sess\.ip\) -m ip (.*)$", front, re.M)).split()) != CLOSED:
        raise ValueError("private addresses")
    if "acl hello req.ssl_hello_type 1\n" not in front or "\nbackend site\n  server resolved 0.0.0.0:443\n" not in text:
        raise ValueError("port or protocol")
    if re.findall(r"^  nameserver .*$", text, re.M) != ["  nameserver vpc 10.20.0.2:53"] or "ssl crt" in text:
        raise ValueError("resolver or decryption")
    if not text.split("\nglobal\n")[0].rstrip().endswith('.alert "OCTO_EGRESS_MARKET must be multi or testnet"\n.endif'):
        raise ValueError("silent default")


def confined(unit):
    values = {}
    for line in unit.split("[Service]\n")[1].split("\n[")[0].splitlines():
        if line and not line.startswith("#"):
            values.setdefault(line.split("=")[0], []).append(line.split("=", 1)[1])
    for name, value in (("User", "haproxy"), ("EnvironmentFile", "/etc/octo-egress/market"), ("MemoryMax", "64M"), ("MemorySwapMax", "0"),
                        ("NoNewPrivileges", "yes"), ("CapabilityBoundingSet", "CAP_NET_BIND_SERVICE"), ("Restart", "always"),
                        ("ProtectSystem", "strict"), ("RestrictAddressFamilies", "AF_INET AF_UNIX"), ("IPAddressAllow", "172.28.22.23 10.20.0.2")):
        if values.get(name) != [value]:
            raise ValueError(name)
    if len(values["IPAddressDeny"]) != 1 or set(values["IPAddressDeny"][0].split()) != CLOSED:
        raise ValueError("IPAddressDeny")


class TestProxy(unittest.TestCase):
    def test_configuration(self):
        closed(CONFIG)
        self.assertEqual((check.domains("multi"), check.domains("testnet")), (COMMON + MULTI, COMMON + TESTNET))
        known = "  acl known req.ssl_sni -i -m str api.kraken.com\n"
        for old, new in (
            ("bind 172.28.22.1:443", "bind :443"), ("bind 172.28.22.1:443", "bind 172.28.22.1:443\n  bind 172.28.20.1:443"),
            ("frontend worker\n", "frontend open\n  bind 172.28.22.1:80\nfrontend worker\n"),
            ("  tcp-request connection reject unless { src 172.28.22.23 }\n", ""), ("{ src 172.28.22.23 }", "{ src 172.28.22.0/24 }"),
            ("unless hello known", "unless hello"), ("  tcp-request content reject if private\n", ""),
            (known, known.replace("-m str", "-m end")), (known, known + known.replace("api.kraken.com", "api.binance.com")), (known, ""),
            ("169.254.0.0/16", ""), (" !{ var(sess.ip) -m sub : }", ""), ("server resolved 0.0.0.0:443", "server resolved 0.0.0.0:0"),
            ("10.20.0.2:53", "8.8.8.8:53"), ("  .alert", "  .notice"), ('.if streq("$OCTO_EGRESS_MARKET",multi)\n  acl', '.if defined(PATH)\n  acl'),
        ):
            with self.subTest(new=new):
                changed = CONFIG.replace(old, new)
                self.assertNotEqual(changed, CONFIG)
                with self.assertRaises((ValueError, IndexError)):
                    closed(changed)

    def test_unit(self):
        confined(UNIT)
        for old, new in (("User=haproxy", "User=root"), ("MemoryMax=64M\n", ""), ("MemoryMax=64M", "MemoryMax=1G"), (" 169.254.0.0/16", ""),
                         ("IPAddressAllow=172.28.22.23 10.20.0.2", "IPAddressAllow=172.28.0.0/16 10.20.0.2"), ("Restart=always", "Restart=no"),
                         ("IPAddressDeny=", "#IPAddressDeny="), ("EnvironmentFile=", "EnvironmentFile=-"), ("CAP_NET_BIND_SERVICE", "CAP_NET_ADMIN")):
            with self.subTest(new=new):
                changed = UNIT.replace(old, new)
                self.assertNotEqual(changed, UNIT)
                with self.assertRaises((ValueError, KeyError)):
                    confined(changed)

    def test_job_names_the_same_sites(self):
        # check_nomad.py compares the rendered job. This one needs no Nomad.
        job = (SEOUL / "nomad/lpmm.nomad.hcl").read_text(encoding="utf-8")
        sources = job.split("  sources = concat(\n")[1].split("\n  )\n")[0].splitlines()
        self.assertEqual([re.findall(r'"([a-z0-9.-]+\.[a-z]+)"', line) for line in sources], [COMMON, MULTI, TESTNET])
        self.assertNotIn("default", job.split('variable "market" {')[1].split("\n}\n")[0])

    def test_public_entrance_leaves_the_port(self):
        # Caddy on every address would keep the proxy from starting.
        sites = re.split(r"^(?=https://)", (SEOUL / "edge/Caddyfile").read_text(encoding="utf-8"), flags=re.M)[1:]
        self.assertEqual(len(sites), 3)
        for site in sites:
            self.assertEqual(re.findall(r"^  bind (.*)$", site, re.M), ["127.0.0.1" if site.startswith("https://ops.localhost") else "{$OCTO_EDGE_ADDRESS}"])
        unit = (SEOUL / "edge/octo-edge.service").read_text(encoding="utf-8")
        self.assertIn("\nEnvironmentFile=/etc/octo-edge/address\n", unit)
        self.assertLess(unit.index("ExecStartPre=/bin/sh -c 'case \"$OCTO_EDGE_ADDRESS\" in 10.20.10.*)"), unit.index("ExecStart=/usr"))

    def test_versions(self):
        text = (SEOUL / "README.md").read_text(encoding="utf-8")
        self.assertTrue(f"dnf install --assumeno {check.PACKAGE}.x86_64`" in text and f"dnf install {check.PACKAGE}.x86_64`" in text)
        self.assertRegex(check.IMAGE, r"^amazonlinux:2023@sha256:[0-9a-f]{64}$")


class TestExporter(unittest.TestCase):
    def ask(self, answer):
        with tempfile.TemporaryDirectory(dir="/tmp") as directory, socket.socket(socket.AF_UNIX) as door:
            door.bind(directory + "/stats")
            door.listen()

            def serve():
                link, _ = door.accept()
                with link:
                    self.assertEqual(link.recv(100), b"show stat\n")
                    link.sendall(answer)
            thread = Thread(target=serve)
            thread.start()
            try:
                return exporter.egress(directory + "/stats")
            finally:
                thread.join()

    def test_sources(self):
        head = b"# pxname,svname,status,\n"
        rows = b"worker,FRONTEND,OPEN,\nsite,resolved,no check,\nprobe,binance,UP,\nprobe,bitstamp,UP 1/2,\nprobe,kraken,DOWN,\nprobe,coinbase,MAINT (resolution),\nprobe,BACKEND,UP,\n\n"
        text = self.ask(head + rows)
        self.assertEqual(text.splitlines(), ["# TYPE lpmm_egress_up gauge", *(f'lpmm_egress_up{{venue="{name}"}} {value}' for name, value in
                                             (("binance", 1), ("bitstamp", 1), ("kraken", 0), ("coinbase", 0)))])
        self.assertIn('venue="binance-api"} 1', self.ask(head + rows.replace(b"probe,BACKEND", b"probe,binance-api,UP,\nprobe,BACKEND")))
        # No answer, or one that nobody understands, never reads as reachable.
        down = [f'lpmm_egress_up{{venue="{name}"}} 0' for name in exporter.SOURCES]
        for broken in (b"", b"\xff\xfe", b"Permission denied\n", b"# pxname,svname,\nprobe,binance,\n", head + b"probe,binance\n"):
            with self.subTest(broken=broken):
                self.assertEqual(self.ask(broken).splitlines()[1:], down)
        self.assertEqual(exporter.egress("/tmp/lpmm-none/stats").splitlines()[1:], down)
        # Both modes name these four, so a silent proxy is an outage of each of them.
        probe = CONFIG.split("\nbackend probe\n")[1].split("\n.endif")[0]
        both, own = probe.split("\n.if ")
        for part, more in zip(own.split("\n.else\n"), ([], ["binance-api"])):
            self.assertEqual(sorted(re.findall(r"^  server (\S+) \S+:443$", both + "\n" + part, re.M)), sorted([*exporter.SOURCES, *more]))

    def test_firewall(self):
        """Anything but an active unit reads as not loaded. The exporter gets no right to look at the chains."""
        for outcome, value in ({"return_value": Mock(returncode=0)}, 1), ({"return_value": Mock(returncode=3)}, 0), \
                ({"side_effect": FileNotFoundError}, 0), ({"side_effect": exporter.subprocess.TimeoutExpired("systemctl", 1)}, 0):
            with self.subTest(outcome=outcome), patch.object(exporter.subprocess, "run", **outcome) as run:
                self.assertEqual(exporter.firewall(), f"# TYPE lpmm_firewall_up gauge\nlpmm_firewall_up {value}\n")
                self.assertEqual(run.call_args.args[0], ["/usr/bin/systemctl", "is-active", "--quiet", "octo-firewall.service"])
        unit = (SEOUL / "monitor/octo-metrics.service").read_text(encoding="utf-8")
        self.assertNotIn("Capabilit", unit)
        self.assertIn("egress() + firewall()", (SEOUL / "monitor/exporter.py").read_text(encoding="utf-8"))

    def test_alert(self):
        rules = (ROOT / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        self.assertIn("alert: LPEgressDown\n        expr: lpmm_egress_up == 0\n", rules)
        self.assertIn("alert: LPFirewallDown\n        expr: lpmm_firewall_up == 0\n", rules)
        self.assertIn("lpmm_(egress_up|firewall_up|", (ROOT / "deploy/monitoring/collector.yml").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()

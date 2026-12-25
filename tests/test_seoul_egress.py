"""The ways out of the worker and of the wallet's mail: configuration, units, job and monitoring. check_egress.py runs them."""
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import re
import socket
import ssl
import sys
import tempfile
from threading import Barrier, Thread
import time
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
SEOUL = ROOT / "deploy/seoul"
sys.path[:0] = [str(ROOT / "scripts"), str(SEOUL), str(SEOUL / "monitor")]
import check_egress as check  # noqa: E402
import exporter  # noqa: E402

CONFIG = (SEOUL / "egress/haproxy.cfg").read_text(encoding="utf-8")
UNIT = (SEOUL / "egress/octo-egress.service").read_text(encoding="utf-8")
MAIL_CONFIG = (SEOUL / "egress/mail.cfg").read_text(encoding="utf-8")
MAIL_UNIT = (SEOUL / "egress/octo-egress-mail.service").read_text(encoding="utf-8")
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


def posted(text):
    """Raise unless the mail proxy serves the wallet API alone and one server alone, on the port of implicit TLS."""
    if re.findall(r"^\s*bind (.*)$", text, re.M) != ["172.28.24.1:465"] or re.findall(r"^(?:frontend|listen) .*$", text, re.M) != ["frontend mail"]:
        raise ValueError("listener")
    front = text.split("\nfrontend mail\n")[1].split("\nbackend ")[0]
    # The same rules in the same order as for the worker.
    if "".join(line + "\n" for line in front.splitlines() if line.startswith("  tcp-request")) != RULES.replace("172.28.22.23", "172.28.24.21"):
        raise ValueError("rules")
    if re.findall(r"^  acl known (.*)$", front, re.M) != ['req.ssl_sni -i -m str "$OCTO_EGRESS_SMTP_HOST"'] or "\n." in front:
        raise ValueError("names")
    if set(" ".join(re.findall(r"^  acl private var\(sess\.ip\) -m ip (.*)$", front, re.M)).split()) != CLOSED:
        raise ValueError("private addresses")
    if "acl hello req.ssl_hello_type 1\n" not in front or re.findall(r"^\s+server .*$", text, re.M) != ["  server resolved 0.0.0.0:465"]:
        raise ValueError("port or protocol")
    if re.findall(r"^  nameserver .*$", text, re.M) != ["  nameserver vpc 10.20.0.2:53"] or "ssl crt" in text:
        raise ValueError("resolver or decryption")
    if '.if !defined(OCTO_EGRESS_SMTP_HOST) || streq("$OCTO_EGRESS_SMTP_HOST","")\n  .alert ' not in text:
        raise ValueError("starts without a name")


def skips(unit):
    """Raise unless the unit stays down without a name, fails with a bad one, and is as confined as the other."""
    lines = unit.splitlines()
    starts = [line for line in lines if line.startswith("Exec")]
    if starts[:1] != ["ExecCondition=/bin/sh -c 'test -n \"$$OCTO_EGRESS_SMTP_HOST\"'"] or len(starts) != 3:
        raise ValueError("condition")
    shape = re.fullmatch(r"""ExecStartPre=/bin/sh -c 'echo "\$\$OCTO_EGRESS_SMTP_HOST" \| grep -qxE "([^"]+)"'""", starts[1])
    job = (SEOUL / "nomad/lpmm.nomad.hcl").read_text(encoding="utf-8")
    if not shape or f'regex_replace(var.wallet_smtp_host, "^{shape[1]}$", "")' not in job:
        raise ValueError("shape of the name")
    if starts[2] != "ExecStart=/usr/sbin/haproxy -db -f /etc/octo-egress/mail.cfg":
        raise ValueError("start")
    same = UNIT.replace("172.28.22.23", "172.28.24.21").replace("EnvironmentFile=/etc/octo-egress/market", "EnvironmentFile=-/etc/octo-egress/mail")
    own = ("#", "Exec", "Description=", "RuntimeDirectory")
    if [line for line in lines if not line.startswith(own)] != [line for line in same.splitlines() if not line.startswith(own)]:
        raise ValueError("less confined")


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

    def test_mail(self):
        posted(MAIL_CONFIG)
        skips(MAIL_UNIT)
        for old, new in (
            ("bind 172.28.24.1:465", "bind :465"), ("{ src 172.28.24.21 }", "{ src 172.28.24.0/24 }"), ("frontend mail\n", "frontend open\n  bind 172.28.24.1:587\nfrontend mail\n"),
            ("  tcp-request connection reject unless { src 172.28.24.21 }\n", ""), ("unless hello known", "unless hello"), ("-m str ", "-m end "),
            ("  acl known req.ssl_sni", "  acl known req.ssl_sni -i -m str api.kraken.com\n  acl known req.ssl_sni"),
            ("  tcp-request content reject if private\n", ""), ("169.254.0.0/16", ""), (" !{ var(sess.ip) -m sub : }", ""),
            ("0.0.0.0:465", "0.0.0.0:0"), ("0.0.0.0:465", "0.0.0.0:587"), ("10.20.0.2:53", "8.8.8.8:53"), ("  .alert", "  .notice"),
        ):
            with self.subTest(new=new):
                changed = MAIL_CONFIG.replace(old, new)
                self.assertNotEqual(changed, MAIL_CONFIG)
                with self.assertRaises((ValueError, IndexError)):
                    posted(changed)
        for old, new in (
            ("ExecCondition=", "ExecStartPre="), ("test -n", "test -z"), ("grep -qxE", "grep -qE"), ("[a-z]([a-z0-9-]*[a-z0-9])?\"", "[a-z0-9]+\""),
            ("User=haproxy", "User=root"), ("MemoryMax=64M\n", ""), (" 169.254.0.0/16", ""), ("IPAddressAllow=172.28.24.21", "IPAddressAllow=172.28.24.0/24"),
            ("CAP_NET_BIND_SERVICE", "CAP_NET_ADMIN"), ("EnvironmentFile=-", "EnvironmentFile="), ("InaccessiblePaths=-/srv/lpmm -/etc/octoport", "InaccessiblePaths=-/srv/lpmm"),
        ):
            with self.subTest(new=new):
                changed = MAIL_UNIT.replace(old, new)
                self.assertNotEqual(changed, MAIL_UNIT)
                with self.assertRaises(ValueError):
                    skips(changed)
        # The shipped file names nobody. The program verifies the certificate itself, also with TLS from the first byte.
        self.assertTrue((SEOUL / "egress/mail").read_text(encoding="utf-8").endswith("\nOCTO_EGRESS_SMTP_HOST=\n"))
        source = (ROOT / "backend/internal/adapters/smtp/smtp.go").read_text(encoding="utf-8")
        self.assertIn("ServerName: cfg.Host", source)
        self.assertNotIn("InsecureSkipVerify", source)
        self.assertIn('["${var.wallet_smtp_host}:172.28.24.1"]', (SEOUL / "nomad/lpmm.nomad.hcl").read_text(encoding="utf-8"))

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
        # Whatever the seed leaves beside the database holds keys or passwords.
        hidden = re.search(r"^InaccessiblePaths=(.*)$", unit, re.M)[1].split()
        for name in ("keys.json", "users.json", "wallet-staff.json"):
            self.assertIn("/srv/lpmm/" + name, [path.removeprefix("-") for path in hidden])

    def test_wallet(self):
        """A verified answer with status 200 and nothing else. Without an authority the wallet is closed."""
        with tempfile.TemporaryDirectory(dir="/tmp") as directory:
            root = Path(directory)
            for name, where in (("own", "IP:127.0.0.1"), ("other", "IP:127.0.0.9")):
                exporter.subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-days", "1", "-subj", "/CN=" + name,
                                         "-addext", "subjectAltName=" + where, "-keyout", root / (name + ".key"), "-out", root / name], check=True, capture_output=True)
            seen = []

            class Api(BaseHTTPRequestHandler):
                protocol_version = "HTTP/1.1"

                def do_GET(self):
                    seen.append((self.path, self.headers["Host"]))
                    self.send_response(self.server.status)
                    self.send_header("Content-Length", "0")
                    self.end_headers()

                def log_message(self, *_):
                    pass

            def ask(cert="own", authority="own", status=200):
                context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                context.load_cert_chain(root / cert, root / (cert + ".key"))
                with HTTPServer(("127.0.0.1", 0), Api) as api:
                    api.status, api.handle_error = status, lambda *_: None
                    api.socket = context.wrap_socket(api.socket, server_side=True)
                    thread = Thread(target=api.handle_request)
                    thread.start()
                    text = exporter.wallet(root / authority, api.server_address)
                    thread.join()
                return text

            gauge = "# TYPE lpmm_wallet_up gauge\nlpmm_wallet_up "
            self.assertEqual(ask(), gauge + "1\n")
            self.assertEqual(seen, [("/wallet/healthz", "wallet.localhost:15175")])
            # The answer of a site in trouble, another issuer, and a certificate for another address.
            for given in ({"status": 503}, {"status": 404}, {"authority": "other"}, {"cert": "other", "authority": "other"}):
                with self.subTest(given=given):
                    self.assertEqual(ask(**given), gauge + "0\n")
            # A process that hangs, and none at all.
            with socket.create_server(("127.0.0.1", 0)) as silent:
                address = silent.getsockname()
                self.assertEqual(exporter.wallet(root / "own", address), gauge + "0\n")
            self.assertEqual(exporter.wallet(root / "own", address), gauge + "0\n")
            (root / "empty").write_text("")
            self.assertEqual(exporter.wallet(root / "empty"), gauge + "0\n")
            self.assertEqual(exporter.wallet(root / "none"), "")
        # The address of the job, and the only thing beside the collector that the unit lets the exporter reach.
        job = (SEOUL / "nomad/lpmm.nomad.hcl").read_text(encoding="utf-8")
        self.assertIn('"%s:%d"' % exporter.WALLET, job)
        unit = (SEOUL / "monitor/octo-metrics.service").read_text(encoding="utf-8")
        self.assertEqual(re.findall(r"^IPAddress.*$", unit, re.M), ["IPAddressDeny=any", "IPAddressAllow=172.28.23.10 172.28.24.21"])

    def test_a_slow_wallet_has_two_seconds(self):
        """Byte after byte, each in time. The bound is on the whole answer."""
        with tempfile.TemporaryDirectory(dir="/tmp") as directory:
            root = Path(directory)
            exporter.subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-days", "1", "-subj", "/CN=own",
                                     "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", root / "key", "-out", root / "own"], check=True, capture_output=True)
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(root / "own", root / "key")

            def trickle(door):
                raw, _ = door.accept()
                try:
                    with context.wrap_socket(raw, server_side=True) as link:
                        for byte in b"HTTP/1.1 200 OK\r\n":
                            link.sendall(bytes([byte]))
                            time.sleep(0.4)
                except OSError:
                    pass

            with socket.create_server(("127.0.0.1", 0)) as door:
                thread = Thread(target=trickle, args=(door,))
                thread.start()
                begun = time.monotonic()
                self.assertEqual(exporter.wallet(root / "own", door.getsockname()), "# TYPE lpmm_wallet_up gauge\nlpmm_wallet_up 0\n")
                self.assertLess(time.monotonic() - begun, 3)
                thread.join()

    def test_sources_do_not_wait_for_each_other(self):
        """One that hangs until its own limit takes no time from the others."""
        together = Barrier(4, timeout=5)

        def slow(name):
            def source():
                together.wait()
                return name + "\n"
            return source
        names = ("database", "egress", "firewall", "wallet")
        with patch.multiple(exporter, **{name: slow(name) for name in names}):
            self.assertEqual(exporter.collect(), "".join(name + "\n" for name in names))
        # A database that does not answer is reported beside the rest.
        for outcome in (exporter.subprocess.TimeoutExpired("psql", 3), FileNotFoundError()):
            with patch.object(exporter.subprocess, "run", side_effect=outcome), patch.multiple(exporter, egress=lambda: "e\n", wallet=lambda: "w\n"):
                self.assertEqual(exporter.collect(), "# TYPE lpmm_database_up gauge\nlpmm_database_up 0\ne\n# TYPE lpmm_firewall_up gauge\nlpmm_firewall_up 0\nw\n")
        source = (SEOUL / "monitor/exporter.py").read_text(encoding="utf-8")
        wait = int(re.search(r"scrape_timeout: (\d+)s", (ROOT / "deploy/monitoring/collector.yml").read_text(encoding="utf-8"))[1])
        limits = [int(part) for part in re.findall(r"(?:timeout=|settimeout\(|monotonic\(\) \+ )(\d+)", source)]
        self.assertEqual(sorted(limits), [1, 1, 2, 2, 3])
        self.assertLess(max(limits), wait)
        self.assertIn("        body = collect().encode()\n", source)

    def test_alert(self):
        rules = (ROOT / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        self.assertIn("alert: LPEgressDown\n        expr: lpmm_egress_up == 0\n", rules)
        self.assertIn("alert: LPFirewallDown\n        expr: lpmm_firewall_up == 0\n", rules)
        self.assertIn("alert: LPWalletDown\n        expr: lpmm_wallet_up == 0\n", rules)
        self.assertIn("lpmm_(egress_up|firewall_up|wallet_up|", (ROOT / "deploy/monitoring/collector.yml").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()

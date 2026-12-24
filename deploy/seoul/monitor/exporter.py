"""Read one PostgreSQL snapshot for the private OTel collector."""
import csv
from http.client import HTTPException, HTTPSConnection
from http.server import HTTPServer
from pathlib import Path
import socket
import ssl
import subprocess

import metrics

# Servers of "backend probe" in egress/haproxy.cfg in every mode. A mode may add its own.
SOURCES = ("binance", "bitstamp", "kraken", "coinbase")
STATS = "/run/octo-egress/stats"
# The authority of the wallet API, a copy of /etc/octoport/wallet-site/ca. While the wallet is
# closed there is none, and nothing is asked or reported.
AUTHORITY = "/opt/octo-monitor/wallet-ca"
WALLET = ("172.28.24.21", 8082)


def egress(path=STATS):
    """Which market sources the outbound proxy reaches. A silent proxy reaches none."""
    up = dict.fromkeys(SOURCES, 0)
    try:
        with socket.socket(socket.AF_UNIX) as link:
            link.settimeout(2)
            link.connect(path)
            link.sendall(b"show stat\n")
            with link.makefile("rb") as stream:
                text = stream.read(1 << 20).decode()
        for row in csv.DictReader(text.removeprefix("# ").splitlines()):
            if row["pxname"] == "probe" and row["svname"] != "BACKEND":
                up[row["svname"]] = int(row["status"].startswith("UP"))
    except (OSError, ValueError, KeyError, AttributeError):
        up = dict.fromkeys(SOURCES, 0)
    return "# TYPE lpmm_egress_up gauge\n" + "".join(f'lpmm_egress_up{{venue="{name}"}} {value}\n' for name, value in up.items())


def firewall():
    """Whether the rules for containers are loaded, by the state of their unit. Reading the chains takes root."""
    try:
        up = subprocess.run(["/usr/bin/systemctl", "is-active", "--quiet", "octo-firewall.service"], timeout=1,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
    except (OSError, subprocess.SubprocessError):
        up = False
    return f"# TYPE lpmm_firewall_up gauge\nlpmm_firewall_up {int(up)}\n"


def wallet(authority=AUTHORITY, address=WALLET):
    """Whether the wallet API answers over verified TLS. It says nothing about logins or mail."""
    if not Path(authority).exists():
        return ""
    up = False
    try:
        link = HTTPSConnection(*address, timeout=1, context=ssl.create_default_context(cafile=authority))
        try:
            link.request("GET", "/wallet/healthz", headers={"Host": "wallet.localhost:15175"})
            up = link.getresponse().status == 200
        finally:
            link.close()
    except (OSError, HTTPException):
        up = False
    return f"# TYPE lpmm_wallet_up gauge\nlpmm_wallet_up {int(up)}\n"


class CollectorOnly(metrics.Handler):
    def do_GET(self):
        if self.client_address[0] != "172.28.23.10" or self.path != "/metrics":
            self.send_error(404)
            return
        prefix = "# TYPE lpmm_database_up gauge\nlpmm_database_up "
        try:
            result = subprocess.run(
                ["/usr/bin/psql", "-XwqAt", "-v", "ON_ERROR_STOP=1", "-h", "/srv/lpmm",
                 "-p", "59871", "-U", "lpmm_app", "-d", "postgres", "-v", "installation=/srv/lpmm"],
                input=metrics.QUERY, timeout=3, check=True, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL)
            data = "1\n" + "\n".join(metrics.lines(result.stdout)) + "\n"
        except (ValueError, OSError, subprocess.SubprocessError):
            data = "0\n"
        body = (prefix + data + egress() + firewall() + wallet()).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    with HTTPServer(("172.28.23.1", 9464), CollectorOnly) as http:
        http.serve_forever()

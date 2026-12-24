"""Run the outbound proxies of the worker and of the wallet's mail with their real units in throwaway containers.

The node is Amazon Linux with the locked haproxy package. It needs the Amazon Linux
mirror once, then leaves the Internet. Name server and sites are stand-ins on
internal networks, so no exchange and no mail server is contacted.
"""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

SEOUL = Path(__file__).resolve().parent
sys.path.insert(0, str(SEOUL.parents[1] / "scripts"))
from local_demo import LocalError, require  # noqa: E402

EGRESS = SEOUL / "egress"
PACKAGE = "haproxy-3.0.31-1.amzn2023.0.2"
IMAGE = "amazonlinux:2023@sha256:420626b3a88df1e5f87b9edb925aabe5ba35d1637b7ada340221f84895b61586"
CONTAINERS = tuple("lpmm-egress-" + name for name in ("node", "worker", "other", "site", "names", "wallet", "side"))
NODE, WORKER, OTHER, SITE, NAMES, WALLET, SIDE = CONTAINERS
# The gateways of 172.28.22.0/24, 172.28.20.0/24 and 172.28.24.0/24 belong to the node here, as on the host.
NETWORKS = {"lpmm-egress-a": "172.28.22.0/24", "lpmm-egress-b": "172.28.20.0/24",
            "lpmm-egress-c": "10.20.0.0/24", "lpmm-egress-d": "203.0.113.0/24", "lpmm-egress-e": "172.28.24.0/24"}
GATEWAY, PUBLIC, PRIVATE, RESOLVER = "172.28.22.1", "203.0.113.10", "10.20.0.9", "10.20.0.2"
# The wallet API has a proxy of its own, on its own gateway, to one mail server.
POST, MAIL = "172.28.24.1", "smtp.example.test"
BOOT = (f"dnf -y -q install {PACKAGE} >/tmp/dnf 2>&1 || {{ cat /tmp/dnf; exit 1; }}; "
        "ln -sf /dev/null /etc/systemd/system/systemd-networkd.service; "
        "exec /usr/lib/systemd/systemd")

# A name server and a TLS site, which is the mail server as well. /tmp/names maps a name to an address, "drop" or nothing.
STUB = r'''
import json, socket, ssl, sys, threading
def names():
    link = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    link.bind(("0.0.0.0", 53))
    while True:
        query, peer = link.recvfrom(2048)
        labels, at = [], 12
        while query[at]:
            labels.append(query[at + 1:at + 1 + query[at]].decode().lower())
            at += query[at] + 1
        question, kind = query[12:at + 5], query[at + 2]
        answer = json.load(open("/tmp/names")).get(".".join(labels))
        if answer == "drop":
            continue
        family = {1: socket.AF_INET, 28: socket.AF_INET6}.get(kind)
        try:
            data = socket.inet_pton(family, answer)
        except (OSError, TypeError):
            data = b""
        reply = query[:2] + (b"\x81\x80" if answer else b"\x81\x83") + b"\0\1" + (b"\0\1" if data else b"\0\0") + b"\0\0\0\0" + question
        if data:
            reply += b"\xc0\x0c\0" + bytes([kind]) + b"\0\1\0\0\0\1" + len(data).to_bytes(2, "big") + data
        link.sendto(reply, peer)
def serve(raw, context):
    try:
        with context.wrap_socket(raw, server_side=True) as link:
            link.settimeout(60)
            request = link.recv(4096).decode()
            open("/tmp/served", "a").write("x")
            size = 20 << 20 if " /big " in request else 0
            link.sendall(b"HTTP/1.1 200 OK\r\n\r\n" + b"x" * size + socket.gethostname().encode())
    except OSError:
        pass
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/tmp/crt", "/tmp/key")
def listen(port):
    door = socket.create_server(("0.0.0.0", port), backlog=128)
    while True:
        raw, _ = door.accept()
        raw.settimeout(10)
        threading.Thread(target=serve, args=(raw, context), daemon=True).start()
threading.Thread(target=names, daemon=True).start()
threading.Thread(target=listen, args=(465,), daemon=True).start()
listen(443)
'''
# One request the way the worker makes it. /etc/hosts and the certificate decide.
ASK = r'''
import socket, ssl, sys, time
host, address, port, mode = sys.argv[1:]
context = ssl.create_default_context(cafile="/tmp/ca")
context.check_hostname = mode != "nameless"
try:
    with socket.create_connection((address or host, int(port)), timeout=9) as raw:
        if mode == "plain":
            raw.sendall(b"GET / HTTP/1.1\r\nHost: " + host.encode() + b"\r\n\r\n")
            print("answer" if raw.recv(100) else "closed")
        elif mode == "split":
            # Go offers a post-quantum key, so its first message takes two packets.
            write = ssl.MemoryBIO()
            link = context.wrap_bio(ssl.MemoryBIO(), write, server_hostname=host)
            try:
                link.do_handshake()
            except ssl.SSLWantReadError:
                hello = write.read()
            raw.sendall(hello[:60])
            time.sleep(0.5)
            raw.sendall(hello[60:])
            print("answer" if raw.recv(100) else "closed")
        else:
            with context.wrap_socket(raw, server_hostname=None if mode == "nameless" else host) as link:
                link.sendall(b"GET " + (b"/big" if mode == "big" else b"/") + b" HTTP/1.1\r\n\r\n")
                size = 0
                while data := link.recv(65536):
                    size += len(data)
                print("answer", size)
except OSError as error:
    print("failed", type(error).__name__, error)
'''


def domains(market):
    """The names that the configuration lets through."""
    text = (EGRESS / "haproxy.cfg").read_text(encoding="utf-8")
    both, own = text.split("frontend worker\n")[1].split("\n.endif")[0].split('\n.if streq("$OCTO_EGRESS_MARKET",multi)\n')
    multi, testnet = own.split("\n.else\n")
    find = r"^  acl known req\.ssl_sni -i -m str (\S+)$"
    return re.findall(find, both + "\n" + {"multi": multi, "testnet": testnet}[market], re.M)


# The stand-ins answer for both modes, whichever is on.
ALL = sorted({*domains("multi"), *domains("testnet")})
FIRST = "stream.testnet.binance.vision"


def docker(*args, check=True, **options):
    done = subprocess.run(["docker", *map(str, args)], capture_output=True, text=True, **options)
    require(not check or done.returncode == 0, f"docker {args[0]} 失败 {done.stderr[-600:]}")
    return done


def must(name, text):
    return docker("exec", name, "bash", "-c", "set -eu\n" + text).stdout.strip()


def put(name, target, text):
    docker("exec", "-i", name, "sh", "-c", f"cat > {target}.new && mv {target}.new {target}", input=text)


def ask(host, *, address="", port=443, mode="tls", source=WORKER):
    return docker("exec", source, "python3", "-c", ASK, host, address, port, mode).stdout.strip()


def served():
    """Requests that any of the sites answered."""
    return sum(len(must(name, "cat /tmp/served 2>/dev/null || true")) for name in (SITE, NAMES))


def passes(host, label, **options):
    answer = ask(host, **options)
    require(answer.startswith("answer"), f"{label} 应当放行：{answer}")


def refused(host, label, **options):
    before = served()
    answer = ask(host, **options)
    require(not answer.startswith("answer") and served() == before, f"{label} 没有被拦截：{answer}")
    print(f"拦截　{label}　{answer[:90]}", flush=True)


def resolve(**changes):
    put(NAMES, "/tmp/names", json.dumps({**dict.fromkeys([*ALL, MAIL], PUBLIC), **changes}))


def install(market="testnet", text=None):
    put(NODE, "/etc/octo-egress/haproxy.cfg", text or (EGRESS / "haproxy.cfg").read_text(encoding="utf-8"))
    put(NODE, "/etc/octo-egress/market", (EGRESS / "market").read_text(encoding="utf-8").replace("=testnet", "=" + market))
    must(NODE, "systemctl restart octo-egress.service")
    listening()


def posting():
    """Whether anything listens on the mail port of the wallet's gateway."""
    return docker("exec", NODE, "grep", "-q", " 01181CAC:01D1 00000000:0000 0A ", "/proc/net/tcp", check=False).returncode == 0


def post(host, text=None):
    """Restart the mail proxy with this server. None is a node without the file."""
    put(NODE, "/etc/octo-egress/mail.cfg", text or (EGRESS / "mail.cfg").read_text(encoding="utf-8"))
    lines = (EGRESS / "mail").read_text(encoding="utf-8")
    require(lines.endswith("\nOCTO_EGRESS_SMTP_HOST=\n"), "发信服务器缺省应为空")
    if host is None:
        must(NODE, "rm -f /etc/octo-egress/mail")
    else:
        put(NODE, "/etc/octo-egress/mail", lines.removesuffix("\n") + host + "\n")
    docker("exec", NODE, "systemctl", "reset-failed", "octo-egress-mail.service", check=False)
    return docker("exec", NODE, "systemctl", "restart", "octo-egress-mail.service", check=False).returncode


def posted(host=MAIL, text=None):
    require(post(host, text) == 0, "发信出网服务没有启动 " + must(NODE, "journalctl -u octo-egress-mail --no-pager | tail -20"))
    for _ in range(40):
        if posting():
            return
        time.sleep(0.5)
    raise LocalError("发信出网服务没有监听 " + must(NODE, "journalctl -u octo-egress-mail --no-pager | tail -20"))


def listening():
    for _ in range(60):
        if docker("exec", NODE, "test", "-S", "/run/octo-egress/stats", check=False).returncode == 0:
            return
        time.sleep(0.5)
    raise LocalError("出网服务没有启动 " + must(NODE, "journalctl -u octo-egress --no-pager | tail -20"))


def seen(expected):
    """What the exporter reports, until it is as expected."""
    text = ""
    for _ in range(45):
        text = must(NODE, "cd /opt/octo-monitor; runuser -u nobody -G haproxy -- python3 -B -c 'import exporter; print(exporter.egress())'")
        found = {name: int(value) for name, value in re.findall(r'venue="([^"]+)"} (\d)', text)}
        if found == expected:
            return
        time.sleep(1)
    raise LocalError(f"采集结果不符 {text}，应为 {expected}")


def certificates(work):
    def openssl(*args):
        subprocess.run(["openssl", *map(str, args)], cwd=work, check=True, capture_output=True)
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "ca.key", "-out", "ca", "-days", "2", "-subj", "/CN=fixture")
    names = ",".join("DNS:" + name for name in [*ALL, MAIL, "other.example.test", "sub.api.kraken.com", "api.kraken.com.example.test"])
    (work / "san").write_text("subjectAltName=" + names)
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-keyout", "key", "-out", "csr", "-subj", "/CN=site")
    openssl("x509", "-req", "-in", "csr", "-CA", "ca", "-CAkey", "ca.key", "-CAcreateserial", "-out", "crt", "-days", "2", "-extfile", "san")


def started(name):
    for _ in range(300):
        if docker("exec", name, "systemctl", "is-system-running", check=False).stdout.strip() in ("running", "degraded"):
            return
        require(docker("inspect", "--format", "{{.State.Running}}", name).stdout.strip() == "true",
                "节点没有启动 " + docker("logs", "--tail", "20", name, check=False).stdout[-900:])
        time.sleep(1)
    raise LocalError("systemd 没有启动")


def build(work):
    for name, subnet in NETWORKS.items():
        docker("network", "create", "--internal", "--subnet", subnet, "--gateway", subnet.replace(".0/24", ".254"), name)
    docker("run", "-d", "--privileged", "--cgroupns=private", "--name", NODE, "--tmpfs", "/run", IMAGE, "bash", "-c", BOOT)
    # extra_hosts of the job does the same. check_nomad.py compares the two lists.
    hosts = [part for name in ALL for part in ("--add-host", f"{name}:{GATEWAY}")]
    letters = ["--add-host", f"{MAIL}:{POST}"]
    for name, network, ip, extra in ((WORKER, "a", "172.28.22.23", hosts), (OTHER, "a", "172.28.22.24", hosts),
                                     (WALLET, "e", "172.28.24.21", letters), (SIDE, "e", "172.28.24.31", letters),
                                     (SITE, "d", PUBLIC, []), (NAMES, "c", RESOLVER, [])):
        docker("run", "-d", "--init", "--name", name, "--network", "lpmm-egress-" + network, "--ip", ip, *extra, IMAGE, "sleep", "infinity")
    docker("network", "connect", "--ip", PRIVATE, "lpmm-egress-c", SITE)
    docker("network", "connect", "--ip", "172.28.20.31", "lpmm-egress-b", SITE)
    for name in (WORKER, OTHER, WALLET, SIDE):
        put(name, "/tmp/ca", (work / "ca").read_text())
    for name in (SITE, NAMES):
        put(name, "/tmp/crt", (work / "crt").read_text())
        put(name, "/tmp/key", (work / "key").read_text())
        put(name, "/tmp/names", "{}")
        docker("exec", "-d", name, "python3", "-c", STUB)
    started(NODE)
    for network, ip in (("a", GATEWAY), ("b", "172.28.20.1"), ("c", "10.20.0.5"), ("d", "203.0.113.5"), ("e", POST)):
        docker("network", "connect", "--ip", ip, "lpmm-egress-" + network, NODE)
    docker("network", "disconnect", "bridge", NODE)
    must(NODE, "mkdir -p /etc/octo-egress /opt/octo-monitor")
    for unit in ("octo-egress.service", "octo-egress-mail.service"):
        put(NODE, "/etc/systemd/system/" + unit, (EGRESS / unit).read_text(encoding="utf-8"))
    for path in (SEOUL / "monitor/exporter.py", *(SEOUL.parents[1] / "scripts" / name for name in ("metrics.py", "services.py", "local_demo.py"))):
        put(NODE, "/opt/octo-monitor/" + path.name, path.read_text(encoding="utf-8"))
    must(NODE, "systemctl daemon-reload")


def inward(host, unit, addresses, **options):
    """The name leads to an address that is not public."""
    for address in addresses:
        resolve(**{host: address})
        # The last answer is kept for ten seconds. Refused has to mean refused for this address.
        for _ in range(15):
            time.sleep(1)
            answer = ask(host, **options)
            require(not answer.startswith("answer"), f"解析到 {address} 没有被拦截")
            last = must(NODE, f"journalctl -u {unit} --no-pager -o cat | grep ' ip=' | tail -n 1")
            if f" ip={address} " in last:
                break
        else:
            raise LocalError(f"没有核对 {address}：{last}")
        print(f"拦截　{host} 解析到 {address}", flush=True)


def rules():
    resolve()
    common = ("binance", "bitstamp", "kraken", "coinbase")
    up = dict.fromkeys((*common, "binance-api"), 1)
    # A process on every address holds port 443, as the public entrance did.
    docker("exec", "-d", NODE, "python3", "-c", "import os, socket, time; s = socket.create_server(('', 443), reuse_port=True); "
           "open('/tmp/holder', 'w').write(str(os.getpid())); time.sleep(600)")
    put(NODE, "/etc/octo-egress/haproxy.cfg", (EGRESS / "haproxy.cfg").read_text(encoding="utf-8"))
    put(NODE, "/etc/octo-egress/market", (EGRESS / "market").read_text(encoding="utf-8"))
    docker("exec", NODE, "systemctl", "restart", "octo-egress.service", check=False)
    time.sleep(3)
    require("Address already in use" in must(NODE, "journalctl -u octo-egress --no-pager"), "公网入口占着全部地址时，出网服务应当不能监听")
    print("公网入口监听全部地址时，出网服务不能启动", flush=True)
    must(NODE, "kill $(cat /tmp/holder)")

    install()
    first = FIRST
    for name in domains("testnet"):
        passes(name, name)
    passes(first, "分成两个包的握手", mode="split")
    print(f"放行　测试网模式 {len(domains('testnet'))} 个域名，证书由调用方核对", flush=True)
    refused("data-stream.binance.vision", "测试网模式下的正式网行情")
    for name in ("other.example.test", "sub.api.kraken.com", "api.kraken.com.example.test"):
        resolve(**{name: PUBLIC})
        refused(name, "名单以外的 " + name, address=GATEWAY)
    refused(first, "没有 SNI", mode="nameless")
    refused(first, "明文请求", mode="plain")
    refused(first, "80 端口", port=80, mode="plain")
    refused(first, "直连公网地址", address=PUBLIC)
    refused(first, "直连 VPC 地址", address=PRIVATE)
    refused(first, "直连其他容器网段", address="172.28.20.31")
    refused(first, "元数据地址", address="169.254.169.254", port=80, mode="plain")
    refused(first, "同网段的其他容器", source=OTHER)
    refused(first, "网关上别的网段", address="172.28.20.1")
    # The first one is open in the unit, because names are asked there.
    inward(first, "octo-egress", (RESOLVER, PRIVATE, "172.28.20.31", "169.254.169.254", "127.0.0.1", "192.168.1.1", "100.64.0.1", "::1", "64:ff9b::1"))
    seen({**up, "binance": 0})

    # Each failure and its way back.
    for label, answer in (("域名不存在", None), ("DNS 不应答", "drop"), ("该来源连不上", "203.0.113.99")):
        resolve(**{first: answer})
        time.sleep(11)
        refused(first, label)
        passes("api.kraken.com", f"{label}时的其他来源")
        seen({**up, "binance": 0})
        resolve()
        seen(up)
        passes(first, f"{label}恢复后")
    must(NODE, "systemctl stop octo-egress.service")
    refused(first, "出网服务已停止")
    seen(dict.fromkeys(common, 0))
    must(NODE, "systemctl start octo-egress.service")
    listening()
    passes(first, "出网服务重新启动后")
    must(NODE, "systemctl kill -s KILL octo-egress.service")
    time.sleep(7)
    passes(first, "出网服务被强制结束后")
    print("恢复　域名、DNS、来源与服务恢复后都重新放行，采集结果随之变化", flush=True)

    install("multi")
    for name in domains("multi"):
        passes(name, name)
    for name in set(domains("testnet")) - set(domains("multi")):
        refused(name, "公开行情模式下的 " + name)
    seen(dict.fromkeys(common, 1))
    print(f"放行　公开行情模式 {len(domains('multi'))} 个域名", flush=True)


def mail():
    """The mail of the wallet: one server, one port, one source, and nothing at all without a name."""
    resolve()
    install()
    own = {"port": 465, "source": WALLET}
    for host, label in ((None, "没有配置文件"), ("", "没有填发信服务器")):
        # Longer than RestartSec. A skipped unit stays down and is no failure.
        require(post(host) == 0, f"{label}时单元应当跳过而不是失败")
        time.sleep(7)
        state = docker("exec", NODE, "systemctl", "is-active", "octo-egress-mail.service", check=False).stdout.strip()
        require(state == "inactive" and not posting(), f"{label}时不应监听 {state}")
        refused(MAIL, label, **own)
    for host in ("192.0.2.1", "mail", "smtp.example.test:465", "a.example.test b.example.test"):
        require(post(host) != 0 and not posting(), f"发信服务器写成 {host} 时不应监听")
    print("发信　没有主机时不监听也不算失败，主机写错时不能启动", flush=True)

    posted()
    passes(MAIL, "发信服务器", **own)
    passes(MAIL, "分成两个包的握手", mode="split", **own)
    for name in ("other.example.test", FIRST):
        resolve(**{name: PUBLIC})
        refused(name, "发信端口上的 " + name, address=POST, **own)
    refused(MAIL, "发信端口上没有 SNI", mode="nameless", **own)
    refused(MAIL, "发信端口上的明文", mode="plain", **own)
    refused(MAIL, "钱包站点使用发信出口", port=465, source=SIDE)
    refused(MAIL, "worker 使用发信出口", address=POST, port=465)
    for label, address, port in (("公网 465", PUBLIC, 465), ("公网 443", PUBLIC, 443), ("VPC 地址", PRIVATE, 465), ("自己网关的 443", POST, 443),
                                 ("自己网关的 587", POST, 587), ("worker 的出网服务", GATEWAY, 443), ("其他容器网段", "172.28.20.31", 443)):
        refused(MAIL, "钱包 API 直连" + label, address=address, port=port, source=WALLET)
    refused(MAIL, "钱包 API 访问元数据地址", address="169.254.169.254", port=80, mode="plain", source=WALLET)
    inward(MAIL, "octo-egress-mail", (RESOLVER, PRIVATE, "169.254.169.254", "::1"), **own)
    resolve()
    time.sleep(11)
    passes(MAIL, "发信服务器恢复后", **own)

    # Neither proxy needs the other.
    must(NODE, "systemctl stop octo-egress.service")
    passes(MAIL, "worker 出网停止时的发信", **own)
    must(NODE, "systemctl start octo-egress.service")
    listening()
    must(NODE, "systemctl kill -s KILL octo-egress-mail.service")
    passes(FIRST, "发信出网中断时的行情")
    time.sleep(7)
    passes(MAIL, "发信出网被强制结束后", **own)

    text = (EGRESS / "mail.cfg").read_text(encoding="utf-8")
    drop = "/run/systemd/system/octo-egress-mail.service.d"
    for label, old, new, changes, options in (
        ("不核对域名", "reject unless hello known", "reject unless hello", {"other.example.test": PUBLIC}, {"host": "other.example.test", "address": POST, **own}),
        ("不核对解析结果", "  tcp-request content reject if private\n", "", {MAIL: RESOLVER}, {"host": MAIL, **own}),
        ("不核对来源地址", "  tcp-request connection reject unless { src 172.28.24.21 }\n", "", {}, {"host": MAIL, "port": 465, "source": SIDE}),
    ):
        require(text.count(old) == 1, f"反例没有对应内容 {label}")
        if "来源" in label:
            # The unit blocks the address as well. Open it to see the configuration alone.
            must(NODE, f"mkdir -p {drop}; printf '[Service]\\nIPAddressAllow=172.28.24.31\\n' > {drop}/test.conf; systemctl daemon-reload")
        posted(text=text.replace(old, new))
        resolve(**changes)
        answer = ask(**options)
        require(answer.startswith("answer"), f"反例没有暴露发信{label}：{answer}")
        print(f"反例　发信{label}时请求会通过，检查能够发现", flush=True)
    must(NODE, f"rm -r {drop}; systemctl daemon-reload")
    resolve()
    posted()
    require(post("") == 0 and not posting(), "清空发信服务器后仍在监听")
    print("发信　清空主机并重启后停止监听", flush=True)


def load():
    """As many large transfers at once as the configuration admits."""
    resolve()
    install()
    group = "/sys/fs/cgroup/system.slice/octo-egress.service/"
    clients = [subprocess.Popen(["docker", "exec", WORKER, "python3", "-c", ASK, name, "", "443", "big"], stdout=subprocess.PIPE, text=True)
               for name in (domains("testnet") * 7)[:32]]
    answers = [client.communicate(timeout=300)[0].strip() for client in clients]
    require(all(answer.startswith("answer ") and int(answer.split()[1]) > 20 << 20 for answer in answers), f"并发传输未完成 {set(answers)}")
    peak, limit, killed = must(NODE, f"cat {group}memory.peak {group}memory.max; grep ^oom_kill {group}memory.events").split("\n")
    require(killed == "oom_kill 0" and int(peak) < int(limit) * 3 / 4, f"内存峰值 {peak}，上限 {limit}，{killed}")
    now = must(NODE, f"cat {group}memory.current")
    print(f"内存　{len(clients)} 路各下载 20 MiB，峰值 {int(peak) / 2**20:.1f} MiB，结束后 {int(now) / 2**20:.1f} MiB，上限 {int(limit) / 2**20:.0f} MiB", flush=True)


def mutations():
    """The same checks have to notice a weaker configuration."""
    text = (EGRESS / "haproxy.cfg").read_text(encoding="utf-8")
    first = FIRST
    for label, old, new, options in (
        ("不核对域名", "reject unless hello known", "reject unless hello", {"host": "other.example.test", "address": GATEWAY}),
        ("不核对解析结果", "  tcp-request content reject if private\n", "", {"host": first}),
        ("不核对来源地址", "  tcp-request connection reject unless { src 172.28.22.23 }\n", "", {"host": first, "source": OTHER}),
    ):
        require(text.count(old) == 1, f"反例没有对应内容 {label}")
        install(text=text.replace(old, new))
        resolve(**({first: RESOLVER} if "解析" in label else {"other.example.test": PUBLIC}))
        if "来源" in label:
            # The unit blocks the address as well. Open it to see the configuration alone.
            must(NODE, "mkdir -p /run/systemd/system/octo-egress.service.d; printf '[Service]\\nIPAddressAllow=172.28.22.24\\n' "
                       "> /run/systemd/system/octo-egress.service.d/test.conf; systemctl daemon-reload; systemctl restart octo-egress.service")
            listening()
        answer = ask(**options)
        require(answer.startswith("answer"), f"反例没有暴露 {label}：{answer}")
        if "解析" in label:
            # The unit still keeps every other private address closed.
            resolve(**{first: PRIVATE})
            time.sleep(11)
            refused(first, "配置漏掉核对时，单元仍拦截 " + PRIVATE)
        print(f"反例　{label}时请求会通过，检查能够发现", flush=True)
    must(NODE, "rm -r /run/systemd/system/octo-egress.service.d; systemctl daemon-reload")


def main():
    for kind, name in [("container", name) for name in CONTAINERS] + [("network", name) for name in NETWORKS]:
        require(docker(kind, "inspect", name, check=False).returncode, f"{name} 已存在，请先核对并删除")
    with tempfile.TemporaryDirectory(prefix="lpmm-egress-") as directory:
        work = Path(directory)
        try:
            certificates(work)
            build(work)
            rules()
            mutations()
            mail()
            load()
        finally:
            for name in CONTAINERS:
                docker("rm", "--force", "--volumes", name, check=False)
            for name in NETWORKS:
                docker("network", "rm", name, check=False)
    print("通过", flush=True)


if __name__ == "__main__":
    os.umask(0o077)
    try:
        main()
    except (LocalError, subprocess.SubprocessError) as error:
        sys.exit(f"失败　{error}")

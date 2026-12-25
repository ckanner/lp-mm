"""Load the host firewall with its real unit and try it from real containers.

The node is a throwaway Amazon Linux with systemd and a Docker daemon of its own, which
has the five networks of the runbook. It needs the Amazon Linux mirror once. Nothing
outside the node is contacted, and the metadata address belongs to a stand-in.
"""
import json
import os
import subprocess
import sys

from check_egress import IMAGE, SEOUL, LocalError, docker, must, put, require, started

NODE = "lpmm-firewall-node"
FIREWALL = SEOUL / "firewall"
BOOT = ("dnf -y -q install docker iptables-nft iproute >/tmp/dnf 2>&1 || { cat /tmp/dnf; exit 1; }; "
        "systemctl disable docker.service docker.socket >/dev/null 2>&1; "
        "ln -sf /dev/null /etc/systemd/system/systemd-networkd.service; ln -sf /dev/null /etc/systemd/system/systemd-networkd-wait-online.service; exec /usr/lib/systemd/systemd")
NETWORKS = {"platform": 20, "ops": 21, "worker": 22, "monitor": 23, "wallet": 24}
# Every container is named by its address. The last one stands for everything outside.
CONTAINERS = ("172.28.20.21", "172.28.20.31", "172.28.21.22", "172.28.21.32", "172.28.22.23", "172.28.22.24",
              "172.28.23.10", "172.28.24.21", "172.28.24.31")
OUTSIDE, METADATA = "203.0.113.10", "169.254.169.254"
PG, METRICS, PROXY, SUBMIT = 59871, 9464, 443, 465
MANAGEMENT = (22, 4646, 4647, 4648, 15000, 15174)
LISTEN = r"""
import selectors, socket, sys
doors = selectors.DefaultSelector()
for port in sys.argv[1:]:
    doors.register(socket.create_server(("0.0.0.0", int(port)), backlog=128), selectors.EVENT_READ)
while True:
    for key, _ in doors.select():
        key.fileobj.accept()[0].close()
"""
# All at once, because a dropped packet is only known by its silence.
PROBE = r"""
import concurrent.futures, json, socket, sys
def reach(target):
    try:
        socket.create_connection(target, timeout=3).close()
        return True
    except OSError:
        return False
targets = json.loads(sys.argv[1])
with concurrent.futures.ThreadPoolExecutor(len(targets)) as pool:
    print(json.dumps(list(pool.map(reach, map(tuple, targets)))))
"""


def gateway(address):
    return address.rsplit(".", 1)[0] + ".1"


ALLOWED = [("172.28.20.21", "172.28.20.1", PG), ("172.28.21.22", "172.28.21.1", PG), ("172.28.22.23", "172.28.22.1", PG),
           ("172.28.24.21", "172.28.24.1", PG), ("172.28.22.23", "172.28.22.1", PROXY), ("172.28.23.10", "172.28.23.1", METRICS),
           # A site and its API, and two containers of the monitoring network's kind.
           ("172.28.20.31", "172.28.20.21", 8443), ("172.28.21.32", "172.28.21.22", 8443), ("172.28.24.31", "172.28.24.21", 8443)]

# Only while /etc/octo-egress/mail names a server.
MAILED = ("172.28.24.21", "172.28.24.1", SUBMIT)


def blocked(node):
    """What must not be reached: first on the host itself, then through it."""
    host, through = [], []
    for source in CONTAINERS:
        near = gateway(source)
        host += [(source, near, port) for port in (*MANAGEMENT, PG, PROXY, METRICS, SUBMIT) if (source, near, port) not in ALLOWED]
        # The address of the node, and a port that is open only on the gateway of another network.
        host += [(source, node, 22), (source, node, PG)]
        host += [(source, f"172.28.{n}.1", PG) for n in NETWORKS.values() if f"172.28.{n}.1" != near]
        through += [(source, METADATA, 80), (source, OUTSIDE, 443)]
        through += [(source, other, 8443) for other in CONTAINERS if gateway(other) != near]
    return host, through + [(OUTSIDE, target, 8443) for target in CONTAINERS]


def probe(cases):
    """Whether each target answers, asked from the container in question."""
    found = {}
    for source in dict.fromkeys(case[0] for case in cases):
        targets = [case[1:] for case in cases if case[0] == source]
        where = [] if source == "host" else ["docker", "exec", source]
        answers = json.loads(docker("exec", NODE, *where, "python3", "-c", PROBE, json.dumps(targets)).stdout)
        found.update({(source, *target): answer for target, answer in zip(targets, answers)})
    return found


def expect(label, cases, reached):
    wrong = [case for case, answer in probe(cases).items() if answer != reached]
    require(not wrong, f"{label}：{len(wrong)} 项不符，如 {wrong[:6]}")
    print(f"{label}　{len(cases)} 项", flush=True)


def table(name):
    """The rules without their counters."""
    return must(NODE, f"iptables -t {name} -S")


def reports(expected):
    """What the exporter says, as an unprivileged user inside the sandbox of its own unit."""
    unit = (SEOUL / "monitor/octo-metrics.service").read_text(encoding="utf-8")
    box = [line for line in unit.splitlines() if line.startswith(("Protect", "NoNew", "Private", "IPAddress", "UMask", "MemoryMax"))]
    require(len(box) == 9, "采集单元的限制项有变，请核对本检查 " + " ".join(box))
    text = docker("exec", NODE, "systemd-run", "--wait", "--pipe", "--quiet", "-p", "User=nobody", *(part for line in box for part in ("-p", line)),
                  "-p", "WorkingDirectory=/opt/octo-monitor", "/usr/bin/python3", "-B", "-c", "import exporter; print(exporter.firewall())").stdout
    require(text.split() == ["#", "TYPE", "lpmm_firewall_up", "gauge", "lpmm_firewall_up", str(expected)], f"采集结果应为 {expected}，实为 {text}")
    print(f"采集项 lpmm_firewall_up 为 {expected}", flush=True)


def build():
    docker("run", "-d", "--privileged", "--cgroupns=private", "--name", NODE, "--tmpfs", "/run", "--volume", "/var/lib/docker", IMAGE, "bash", "-c", BOOT)
    started(NODE)
    must(NODE, "mkdir -p /etc/octo-firewall /etc/octo-egress /opt/octo-monitor")
    for path in (SEOUL / "monitor/exporter.py", *(SEOUL.parents[1] / "scripts" / name for name in ("metrics.py", "services.py", "local_demo.py"))):
        put(NODE, "/opt/octo-monitor/" + path.name, path.read_text(encoding="utf-8"))
    must(NODE, "chmod 0755 /opt/octo-monitor; chmod 0644 /opt/octo-monitor/*")
    put(NODE, "/etc/octo-firewall/rules", (FIREWALL / "rules").read_text(encoding="utf-8"))
    put(NODE, "/etc/systemd/system/octo-firewall.service", (FIREWALL / "octo-firewall.service").read_text(encoding="utf-8"))
    # A chain of somebody else, which has to survive.
    must(NODE, "iptables -t mangle -N OTHERS; iptables -t mangle -A INPUT -j OTHERS")
    before = table("mangle")
    reports(0)
    must(NODE, "systemctl daemon-reload; systemctl enable --now octo-firewall.service; systemctl start docker.service")
    docker("exec", "-d", NODE, "python3", "-c", LISTEN, *map(str, (*MANAGEMENT, PG, PROXY, METRICS, SUBMIT)))
    networks = "".join(f"docker network create --internal --subnet 172.28.{n}.0/24 --gateway 172.28.{n}.1 octoport-{name} >/dev/null\n"
                       for name, n in NETWORKS.items())
    # The containers use the programs of the node. Each gets a way to the host for everything, which
    # an internal network does not give, so that only the rules are left to stop it.
    runs = "".join(f"docker run -d --restart always --name {ip} --network {net} --ip {ip} -v /usr:/usr:ro -v /lib:/lib:ro -v /lib64:/lib64:ro box "
                   f"/usr/bin/python3 -c \"$LISTEN\" 80 443 8443 >/dev/null\n"
                   for ip, net in [*((ip, "octoport-" + next(name for name, n in NETWORKS.items() if ip.startswith(f"172.28.{n}."))) for ip in CONTAINERS),
                                   (OUTSIDE, "outside")])
    must(NODE, f"LISTEN=$(cat <<'END'\n{LISTEN}\nEND\n)\ntar -c --files-from /dev/null | docker import - box >/dev/null\n"
               f"docker network create --subnet 203.0.113.0/24 --gateway 203.0.113.1 outside >/dev/null\n{networks}{runs}")
    routes()
    return before


def routes():
    """The way through the node. Docker gives it to the outside container only."""
    inside = lambda ip: f"nsenter -t $(docker inspect --format '{{{{.State.Pid}}}}' {ip}) -n ip"  # noqa: E731
    must(NODE, "\n".join([
        *(f"{inside(ip)} route replace default via {gateway(ip)}" for ip in CONTAINERS),
        f"{inside(OUTSIDE)} addr replace {METADATA}/32 dev eth0",
        f"ip route replace {METADATA} via {OUTSIDE}",
        "for file in /proc/sys/net/ipv4/conf/*/rp_filter; do echo 0 > $file; done"]))


def mail(loaded, host):
    """The way of the wallet API to the mail proxy opens and closes with the name of the server."""
    text = (SEOUL / "egress/mail").read_text(encoding="utf-8")
    put(NODE, "/etc/octo-egress/mail", text)
    must(NODE, "systemctl reload octo-firewall.service")
    require(table("mangle") == loaded, "发信服务器为空时规则有变")
    put(NODE, "/etc/octo-egress/mail", text.removesuffix("\n") + "smtp.example.test\n")
    must(NODE, "systemctl reload octo-firewall.service")
    opened = table("mangle").splitlines()
    line = "-A OCTO-INPUT -s 172.28.24.21/32 -d 172.28.24.1/32 -p tcp -m tcp --dport 465 -j RETURN"
    require(opened.count(line) == 1 and sorted(opened) == sorted([*loaded.splitlines(), line]), "填了发信服务器后应当恰好多一条规则")
    expect("放行　填了发信服务器，名单内的连接", [*ALLOWED, MAILED], True)
    expect("拦截　填了发信服务器，容器到主机", [case for case in host if case != MAILED], False)
    must(NODE, "systemctl reload octo-firewall.service; systemctl restart octo-firewall.service; systemctl reload octo-firewall.service")
    require(table("mangle").splitlines() == opened, "填了发信服务器后，重复加载时规则有变")
    put(NODE, "/etc/octo-egress/mail", text)
    must(NODE, "systemctl reload octo-firewall.service")
    require(table("mangle") == loaded, "清空发信服务器后规则没有还原")
    expect("拦截　清空发信服务器后的发信端口", [MAILED], False)
    must(NODE, "rm /etc/octo-egress/mail")


def rules(before):
    node = must(NODE, "ip -4 -o addr show dev eth0 | awk '{ print $4 }' | cut -d/ -f1")
    host, through = blocked(node)
    # Sites through the public entrance, the wallet API for the exporter, the database by its gateway and the port that SSM forwards to.
    own = [("host", "172.28.20.31", 8443), ("host", "172.28.24.31", 8443), ("host", "172.28.24.21", 8443), ("host", "172.28.22.1", PG), ("host", "172.28.23.1", METRICS), ("host", "127.0.0.1", 15174)]
    addresses = must(NODE, "\n".join(f"docker exec {ip} python3 -c \"print(open('/proc/net/if_inet6').read())\" | grep -v ' lo$' || true" for ip in CONTAINERS))
    require(not addresses, "容器有 IPv6 地址，规则只管 IPv4 " + addresses)

    def holds(when):
        expect(f"放行　{when}，名单内的连接", ALLOWED, True)
        expect(f"放行　{when}，本机发起的连接", own, True)
        expect(f"拦截　{when}，容器到主机", host, False)
        expect(f"拦截　{when}，跨网段、外网与元数据", through, False)

    holds("先于 Docker 加载")
    reports(1)
    print("同网段流量经过规则：" + ("是" if must(NODE, "cat /proc/sys/net/bridge/bridge-nf-call-iptables 2>/dev/null || echo 0") == "1" else "否，内核未开启"), flush=True)
    loaded, docker_rules = table("mangle"), (table("filter"), table("nat"))
    must(NODE, "systemctl reload octo-firewall.service; systemctl restart octo-firewall.service; systemctl reload octo-firewall.service")
    require(table("mangle") == loaded, "重复加载后规则有变")
    mail(loaded, host)
    must(NODE, "systemctl stop octo-firewall.service")
    require(table("mangle") == before, "停用后没有恢复原状，或动了别人的链")
    reports(0)
    # Rules that cannot be loaded are the same as none.
    must(NODE, "cd /etc/octo-firewall; cp rules kept; sed -i 's/^COMMIT$/nonsense\\n&/' rules; grep -qx nonsense rules; ! systemctl start octo-firewall.service 2>/dev/null")
    reports(0)
    must(NODE, "systemctl stop octo-firewall.service; systemctl reset-failed octo-firewall.service; mv /etc/octo-firewall/kept /etc/octo-firewall/rules")
    require(table("mangle") == before, "没有加载成功的规则留下了内容")
    require((table("filter"), table("nat")) == docker_rules, "动了 Docker 的规则")
    print("重复加载不变，停用后只去掉自己的两条链，Docker 的规则始终未动", flush=True)

    # Without the rules the same connections succeed. Docker alone still keeps the networks apart, so
    # its forwarding rules go as well to see what ours are worth.
    expect("反例　不加载规则时可以到达主机", host, True)
    kept = must(NODE, "iptables-save -t filter")
    must(NODE, "iptables -P FORWARD ACCEPT; iptables -F FORWARD")
    expect("反例　不加载规则、也没有 Docker 的隔离时可以跨网段", through, True)
    must(NODE, "systemctl start octo-firewall.service")
    holds("没有 Docker 的隔离")
    docker("exec", "-i", NODE, "iptables-restore", input=kept + "\n")
    require((table("filter"), table("nat")) == docker_rules, "没有还原 Docker 的规则")
    holds("后于 Docker 加载")
    must(NODE, "systemctl restart docker.service; for _ in $(seq 60); do [ $(docker ps -q | wc -l) != 10 ] || exit 0; sleep 1; done; exit 1")
    routes()
    require(sorted(table("mangle").splitlines()) == sorted(loaded.splitlines()), "重启 Docker 后规则有变")
    holds("重启 Docker 之后")

    # One rule less, and the check sees it.
    text = (FIREWALL / "rules").read_text(encoding="utf-8")
    # Leaving a network and the answer coming back are two rules.
    for old, cases in (((" -s 172.28.24.0/24 -j DROP",), [case for case in host if case[0].startswith("172.28.24.")]),
                       ((" -s 172.28.20.0/22 -j DROP", " -d 172.28.20.0/22 -j DROP"),
                        [case for case in through if case[1] == METADATA and not case[0].startswith("172.28.24.")])):
        lines = [("-A OCTO-FORWARD" if len(old) == 2 else "-A OCTO-INPUT") + part + "\n" for part in old]
        require(all(text.count(line) == 1 for line in lines), "反例没有对应内容 " + lines[0])
        weaker = text
        for line in lines:
            weaker = weaker.replace(line, "")
        put(NODE, "/etc/octo-firewall/rules", weaker)
        must(NODE, "systemctl reload octo-firewall.service; iptables -I FORWARD 1 -j ACCEPT")
        expect("反例　去掉 " + "".join(lines).strip().replace("\n", " 与 "), cases, True)
        must(NODE, "iptables -D FORWARD -j ACCEPT")


def main():
    require(docker("container", "inspect", NODE, check=False).returncode, f"{NODE} 已存在，请先核对并删除")
    try:
        rules(build())
    finally:
        docker("rm", "--force", "--volumes", NODE, check=False)
    print("通过", flush=True)


if __name__ == "__main__":
    os.umask(0o077)
    try:
        main()
    except (LocalError, subprocess.SubprocessError) as error:
        sys.exit(f"失败　{error}")

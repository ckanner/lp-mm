"""Measure the wallet images under the limits of the Nomad job. Nothing is deployed.

The job itself is rendered, so address, arguments, options, user and memory are
the ones a node would use. The network is internal: no container has a way out.
The peak is what the kernel charged to the container, page cache included. What
decides is the memory that cannot be reclaimed: nothing may run out of memory,
and a quarter of the limit has to stay clear of it. The kernel does not itemize
every charged page, so the sampled sum alone could be too low. A second pass
therefore runs with three quarters of each limit, and must survive as well.

With --accounts the API gets a wallet.json made for this run, and customers sign
in while others upload. Nobody has an account, which costs the same hash as a
wrong password. Without --api-memory it looks for the smallest limit that holds.
"""
import argparse
import base64
from contextlib import contextmanager
import copy
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

SEOUL = Path(__file__).resolve().parent
ROOT = SEOUL.parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
from local_demo import LocalError, require  # noqa: E402

POSTGRES = re.search(r"^image=(\S+)$", (SEOUL / "access/ci.sh").read_text(), re.M)[1]
NODE = re.search(r"^FROM (node:\S+) AS node$", (ROOT / "deploy/docker/site.Dockerfile").read_text(), re.M)[1]
NAME = "lpmm-container-check"
# The job is rendered with the network that W3 builds. --subnet moves the whole check beside it.
WALLET = "172.28.24."
DATABASE = WALLET + "11"
HOLDER = "65532:65532"
MIB = 1 << 20
# Unreclaimable memory may take three quarters of a limit, never more.
SHARE = (3, 4)
# Attachments and sign-ins at once, the hardest first. Four attachments, one hash and eight
# more in line are what the program admits, so ten of each already fill every place.
MIXED = ((40, 40), (20, 20), (10, 10), (0, 40))
LIMITS = range(112, 257, 16)
DETAILS = False

# Runs next to the containers, because nothing outside the network can reach
# them. All bodies stop one byte short for a moment, so that they overlap.
LOAD = r"""
import {request} from "node:https";
import {readFileSync} from "node:fs";
import {setTimeout as sleep} from "node:timers/promises";
const [address, origin, count, seconds, client, logins] = process.argv.slice(1);
// With accounts an attachment without a session ends with 401 instead of 503.
const accounts = logins !== undefined;
const [hostname, port] = address.split(":");
const {host, hostname: servername} = new URL(origin);
const until = Date.now() + seconds * 1000;
const body = Buffer.alloc(5 << 20, "a");
const seen = {read: 0, refused: 0, closed: 0, slowest: 0, judged: 0, busy: 0, wrong: []};
const call = (method, path, headers, send, from = client) => new Promise(resolve => {
  const req = request({hostname, port, servername, ca: readFileSync("/srv/lpmm/ca"), agent: false, method, path,
    headers: {host, origin, ...headers, ...from && {"x-lpmm-client-ip": from}}}, res => {
    let text = "";
    res.on("data", part => text += part).on("error", () => {}).on("close", () => resolve([res, text]));
  });
  req.on("error", () => resolve([null, ""]));
  send(req);
});
async function visitor() {
  while (Date.now() < until) {
    const [res] = await call("PUT", "/wallet/v1/recovery/attachments/item-1", {"content-length": body.length}, req =>
      req.write(body.subarray(1), () => setTimeout(() => req.end("a"), 300)));
    if (res === null) seen.closed++;
    else if (res.statusCode === 503 && res.headers["retry-after"] === "10") seen.refused++;
    else if (res.statusCode === (accounts ? 401 : 503)) seen.read++;
    else seen.wrong.push(res.statusCode);
    await sleep(50);
  }
}
async function ordinary() {
  while (Date.now() < until) {
    const begun = Date.now();
    const [res, text] = accounts ? await call("GET", "/wallet/v1/session", {}, req => req.end())
      : await call("POST", "/wallet/v1/session/login",
        {"content-type": "application/json", "content-length": 2}, req => req.end("{}"));
    seen.slowest = Math.max(seen.slowest, Date.now() - begun);
    if (res?.statusCode !== (accounts ? 401 : 503) || res.headers["retry-after"]
        || JSON.parse(text).code !== (accounts ? "UNAUTHENTICATED" : "UNAVAILABLE"))
      seen.wrong.push("login " + res?.statusCode);
    await sleep(100);
  }
}
// Every attempt comes from another network and names another address, so that no limit but
// that of the hashes is met.
let attempts = 0;
async function customer() {
  while (Date.now() < until) {
    const n = ++attempts;
    const text = JSON.stringify({email: `nobody-${n}@example.test`, password: "nobody has this one"});
    const [res, answer] = await call("POST", "/wallet/v1/session/login",
      {"content-type": "application/json", "content-length": Buffer.byteLength(text)}, req => req.end(text),
      `10.${n >> 8 & 255}.${n & 255}.1`);
    const code = res && JSON.parse(answer).code;
    if (res?.statusCode === 401 && code === "INVALID_CREDENTIALS") seen.judged++;
    else if (res?.statusCode === 503 && code === "UNAVAILABLE" && !res.headers["retry-after"]) seen.busy++;
    else seen.wrong.push("customer " + res?.statusCode);
  }
}
await Promise.all([ordinary(), ...Array.from({length: +count}, visitor), ...Array.from({length: +(logins ?? 0)}, customer)]);
console.log(JSON.stringify(seen));
"""

# Unreclaimable memory has no peak counter of its own. Read it every 10 ms until
# the input closes, then print the highest value of each container in bytes.
SAMPLER = r"""
use strict;
my %folder = @ARGV;
my %top = map { $_ => 0 } keys %folder;
while (1) {
  for my $name (keys %folder) {
    open(my $file, "<", "$folder{$name}/memory.stat") or next;
    my $sum = 0;
    while (<$file>) { $sum += $1 if /^(?:anon|kernel|sock|shmem) (\d+)$/ }
    $top{$name} = $sum if $sum > $top{$name};
  }
  vec(my $ready = "", 0, 1) = 1;
  last if select($ready, undef, undef, 0.01);
}
print "$_ $top{$_}\n" for keys %top;
"""


class Short(LocalError):
    """The limit is too small. Everything else is a fault, which more memory would only hide."""


def enough(value, message):
    if not value:
        raise Short(message)


def detail(text):
    # Logs of a tool or container are for a terminal, never for a public run.
    return " " + (text.decode(errors="replace") if isinstance(text, bytes) else text)[-900:] if DETAILS else ""


def docker(*args, **options):
    done = subprocess.run(["docker", *map(str, args)], capture_output=True, **options)
    require(done.returncode == 0, f"docker {args[0]} 失败" + detail(done.stderr))
    return done.stdout.decode().strip()


def subnet(text):
    """The first three numbers of a /24 that no network of the node uses."""
    try:
        net = ipaddress.ip_network(text)
    except ValueError:
        net = None
    used = [ipaddress.ip_network(n) for n in ("10.20.0.0/16", "172.17.0.0/16", "172.28.20.0/22", WALLET + "0/24")]
    if net is None or net.version != 4 or net.prefixlen != 24 or not net.is_private or any(net.overlaps(n) for n in used):
        raise argparse.ArgumentTypeError("须是节点未使用的私网 /24，例如 172.28.25.0/24")
    return str(net.network_address).removesuffix("0")


def job(images, *more):
    # The reference is only read back from the job and replaced by a local image.
    text = {name: f"registry.example.test/{name}@sha256:" + "1" * 64 for name in ("backend", "platform", "ops", "wallet")}
    done = subprocess.run(["nomad", "job", "run", "-output", "-var", "market=testnet", "-var", "wallet_enabled=true", "-var",
                           "images=" + json.dumps(text), *(part for item in more for part in ("-var", item)), SEOUL / "nomad/lpmm.nomad.hcl"],
                          capture_output=True, text=True, check=True)
    tasks = {}
    # Addresses stand in arguments and variables as well.
    for group in json.loads(done.stdout.replace(WALLET, DATABASE.removesuffix("11")))["Job"]["TaskGroups"]:
        if group["Name"].startswith("wallet-"):
            task = group["Tasks"][0]
            role = next(name for name in images if text[name] == task["Config"]["image"])
            tasks[group["Name"].removeprefix("wallet-")] = {**task, "local": images[role]}
    require(set(tasks) == {"api", "site"}, "作业没有钱包的两个服务")
    return tasks


def certificates(root, tasks):
    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=root, check=True, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    (root / "leaf").write_text("basicConstraints=critical,CA:FALSE\nsubjectAltName=DNS:wallet.localhost,"
                               + ",".join(f"IP:{ip}" for ip in (DATABASE, *(t["Config"]["ipv4_address"] for t in tasks.values()))))
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=wallet container check",
            "-addext", "basicConstraints=critical,CA:TRUE", "-keyout", "ca.key", "-out", "ca")
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=wallet.localhost", "-keyout", "key", "-out", "csr")
    openssl("x509", "-req", "-in", "csr", "-CA", "ca", "-CAkey", "ca.key", "-set_serial", "2", "-days", "1",
            "-extfile", "leaf", "-out", "crt")
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=lpmm_app",
            "-keyout", "client.key", "-out", "client.crt")


@contextmanager
def cluster(root, tasks, platform):
    """A fresh database, one volume for each service, and a reader of the kernel counters."""
    network, volumes = NAME, {name: f"{NAME}-{name}" for name in ("db", "api", "site")}
    names = [f"{NAME}-{name}" for name in ("postgres", "admin", "api", "site", "load")]
    taken = docker("ps", "-aq", "--filter", f"name=^{NAME}") + docker("volume", "ls", "-q", "--filter", f"name=^{NAME}")
    require(not taken, "上次的容器或卷仍在，请先核对并删除")
    certificates(root, tasks)
    api = tasks["api"]["Config"]["ipv4_address"]
    (root / "passwd").write_text(f"postgres:x:{HOLDER}::/srv/lpmm:/bin/sh\n")
    (root / "passwd").chmod(0o644)
    query = "sslmode=verify-full&sslrootcert=/srv/lpmm/ca&sslcert=/srv/lpmm/client.crt&sslkey=/srv/lpmm/client.key"
    (root / "db").write_text(f"postgresql://lpmm_app@{DATABASE}:59871/postgres?{query}")
    shared = ["--mount", f"type=volume,src={volumes['db']},dst=/srv/lpmm"]
    keys = ["wallet.json"] if "--wallet-file" in tasks["api"]["Config"]["args"] else []
    if keys:
        secret = base64.b64encode(os.urandom(32)).decode()
        (root / "wallet.json").write_text(json.dumps({"currentKey": 1, "keys": [{"version": 1, "secret": secret}], "supportEmail": "help@example.test"}))
    try:
        docker("network", "create", "--internal", "--subnet", ".".join(api.split(".")[:3]) + ".0/24", network)
        for volume in volumes.values():
            docker("volume", "create", volume)

        def fill(volume, files, script="true"):
            pack = subprocess.run(["tar", "cf", "-", *files], cwd=root, check=True, stdout=subprocess.PIPE,
                                  env={**os.environ, "COPYFILE_DISABLE": "1"}).stdout
            docker("run", "--rm", "-i", "--name", names[1], "--network=none", "--user=0", "--entrypoint=sh", *shared,
                   "--mount", f"type=volume,src={volume},dst=/to", POSTGRES, "-ec",
                   f"cd /to; tar xf - --no-same-owner; {script}; chmod 0700 .; find . -type f -exec chmod 0600 {{}} +; "
                   f"chown -R {HOLDER} .", input=pack)

        fill(volumes["db"], ["ca", "crt", "key", "client.crt"])
        server = f"""
[ ! -d data ] || exec postgres -D data
initdb -D data --encoding=UTF8 --locale=C -U lpmm_test --auth-local=trust --auth-host=reject >/dev/null
echo "hostssl postgres lpmm_app {api}/32 cert" >> data/pg_hba.conf
sed -i '/^host .*reject$/d' data/pg_hba.conf
cat >> data/postgresql.conf <<END
listen_addresses = ''
port = 59871
unix_socket_directories = '/srv/lpmm'
unix_socket_permissions = 0700
lpmm.runtime = '/srv/lpmm'
ssl = on
ssl_cert_file = '/srv/lpmm/crt'
ssl_key_file = '/srv/lpmm/key'
ssl_ca_file = '/srv/lpmm/client.crt'
END
exec postgres -D data
"""
        docker("run", "-d", "--name", names[0], "--network", network, "--ip", DATABASE, "--user", HOLDER,
               "--cap-drop=ALL", "--security-opt=no-new-privileges", "--cgroupns=host",
               "--mount", "type=bind,src=/sys/fs/cgroup,dst=/host,readonly",
               "--mount", f"type=bind,src={root / 'passwd'},dst=/etc/passwd,readonly", *shared,
               "--workdir=/srv/lpmm", "--entrypoint=bash", POSTGRES, "-ec", server)

        def ready():
            for _ in range(150):
                if subprocess.run(["docker", "exec", names[0], "pg_isready", "-q", "-h", "/srv/lpmm", "-p", "59871"],
                                  capture_output=True).returncode == 0:
                    return
                time.sleep(0.2)
            require(False, "数据库未就绪" + detail(docker("logs", names[0])))

        ready()
        for action in ("migrate", "seed"):
            docker("run", "--rm", "--name", names[1], "--pull=never", "--platform", platform, "--network=none", *shared,
                   "--entrypoint=/lpmm", tasks["api"]["local"], "--runtime", "/srv/lpmm", "--action", action)
        # Maintenance accepts a database without any listener only.
        docker("exec", names[0], "sh", "-ec", f"echo \"listen_addresses = '{DATABASE}'\" >> data/postgresql.conf")
        docker("restart", names[0])
        ready()
        fill(volumes["api"], ["ca", "crt", "key", "client.crt", "client.key", "db", *keys], "cp /srv/lpmm/keys.json .")
        fill(volumes["site"], ["ca", "crt", "key"])
        yield volumes
    finally:
        # Only what was named above. A missing one is not an error here.
        for name in names:
            subprocess.run(["docker", "rm", "--force", "--volumes", name], capture_output=True)
        for volume in volumes.values():
            subprocess.run(["docker", "volume", "rm", volume], capture_output=True)
        subprocess.run(["docker", "network", "rm", network], capture_output=True)


def folder(container):
    # The first is the cgroupfs driver of Docker Desktop, the second systemd.
    name = docker("inspect", "--format", "{{.Id}}", container)
    return docker("exec", f"{NAME}-postgres", "sh", "-c",
                  f"for f in /host/docker/{name} /host/system.slice/docker-{name}.scope; do [ ! -d $f ] || echo $f; done")


def counters(path):
    text = docker("exec", f"{NAME}-postgres", "sh", "-ec",
                  f"cd {path}; echo peak $(cat memory.peak); echo limit $(cat memory.max); echo swap $(cat memory.swap.max); "
                  "cat memory.events")
    return {k: int(v) for k, v in (line.split() for line in text.splitlines())}


def evict(image, path):
    """Whoever reads a file first is charged for it. Make every start the first.

    Older engines cannot mount an image. The peak of later starts is then lower,
    while unreclaimable memory, which decides, stays the same.
    """
    return subprocess.run(
        ["docker", "run", "--rm", "--name", f"{NAME}-admin", "--network=none", "--entrypoint=dd",
         "--mount", f"type=image,src={image},dst=/image", POSTGRES, f"if=/image{path}", "iflag=nocache", "count=0"],
        capture_output=True).returncode == 0


def start(name, task, volume, platform):
    config, memory = task["Config"], task["Resources"]["MemoryMB"]
    require(config["readonly_rootfs"] and config["cap_drop"] == ["ALL"] and task["User"] == HOLDER, "作业约束已变化，须复核")
    env = [part for k, v in (task["Env"] or {}).items() for part in ("-e", f"{k}={v}")]
    # As the driver does: no swap on top of the limit.
    docker("run", "-d", "--name", f"{NAME}-{name}", "--pull=never", "--platform", platform, "--network", NAME,
           "--ip", config["ipv4_address"], "--read-only", "--cap-drop=ALL", "--security-opt", config["security_opt"][0],
           "--user", task["User"], "--memory", f"{memory}m", "--memory-swap", f"{memory}m",
           "--cpu-shares", task["Resources"]["CPU"],
           "--mount", f"type=volume,src={volume},dst=/srv/lpmm,readonly", *env, task["local"], *(config["args"] or []))


def status(name):
    container = f"{NAME}-{name}"
    logs = subprocess.run(["docker", "logs", "--tail", "25", container], capture_output=True)
    return (docker("inspect", "--format", "{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}", container)
            + detail(logs.stdout + logs.stderr))


def reduced(tasks):
    tasks = copy.deepcopy(tasks)
    for task in tasks.values():
        task["Resources"]["MemoryMB"] = task["Resources"]["MemoryMB"] * SHARE[0] // SHARE[1]
    return tasks


def judge(name, used, memory, whole=True):
    """The accepted standard: no kill, and a quarter of the limit left."""
    require(used["limit"] == memory * MIB and used["swap"] == 0, "容器限额与作业不符")
    enough(used["oom"] == used["oom_kill"] == 0, f"{name} 内存不足")
    require(used["fixed"] > 0, f"{name} 没有采样到内存")
    enough(not whole or used["fixed"] * SHARE[1] <= used["limit"] * SHARE[0], f"{name} 不可回收内存超过限额的 75%")


def measure(tasks, volumes, platform, target, count, seconds, logins=None):
    """Fresh containers for each number, because a peak never goes back."""
    site = tasks["site"]["Config"]["ipv4_address"]
    api = tasks["api"]["Config"]["args"]
    # The API answers nobody but the site. To press it alone, speak as the site.
    names = ("api", "site") if target == "site" else ("api",)
    address, place = (f"{site}:8443", []) if target == "site" else (api[api.index("--wallet") + 1], ["--ip", site])

    def load(clients, duration, customers):
        return subprocess.Popen(
            ["docker", "run", "--rm", "--name", f"{NAME}-load", "--network", NAME, *place, "--user", HOLDER,
             "--mount", f"type=volume,src={volumes['site']},dst=/srv/lpmm,readonly", "--entrypoint=node", NODE,
             "--input-type=module", "-e", LOAD, address, tasks["site"]["Env"]["LPMM_SITE_ORIGIN"], str(clients), str(duration), *([DATABASE] if target == "api" else []),
             *([] if customers is None else [str(customers)])],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def result(work):
        out, err = work.communicate(timeout=120)
        require(work.returncode == 0, "负载程序失败" + detail(err))
        return json.loads(out)

    cold = True
    try:
        for name in names:
            cold &= evict(tasks[name]["local"], {"api": "/lpmm", "site": "/usr/local/bin/node"}[name])
            start(name, tasks[name], volumes[name], platform)
        for _ in range(30):
            seen = result(load(0, 0.1, None if logins is None else 0))
            if not seen["wrong"]:
                break
            time.sleep(0.5)
        else:
            require(False, "服务未就绪 " + "，".join(f"{name} {status(name)}" for name in names))
        paths = {name: folder(f"{NAME}-{name}") for name in names}
        require(all(path and len(path.splitlines()) == 1 for path in paths.values()), "找不到容器的 cgroup")
        with subprocess.Popen(["docker", "exec", "-i", f"{NAME}-postgres", "perl", "-e", SAMPLER,
                               *(part for pair in paths.items() for part in pair)],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as sampler:
            seen = result(load(count, seconds, logins))
            text = sampler.communicate(timeout=30)[0].decode()
        fixed = {name: int(value) for name, value in (line.split() for line in text.splitlines())}
        require(sampler.returncode == 0 and set(fixed) == set(names), "内存采样失败")
        for name in names:
            # A container that ended took its counters along.
            running, killed = docker("inspect", "--format", "{{.State.Running}} {{.State.OOMKilled}}", f"{NAME}-{name}").split()
            gone = f"{target} 并发 {count} 时 {name} 已退出，状态、退出码、OOMKilled 为 " + status(name)
            enough(killed == "false", gone)
            require(running == "true", gone)
        return seen, {name: {**counters(paths[name]), "fixed": fixed[name]} for name in names}, cold
    finally:
        for name in ("load", "site", "api"):
            subprocess.run(["docker", "rm", "--force", f"{NAME}-{name}"], capture_output=True)


def told(name, c):
    return (f"{name} 峰值 {c['peak'] / MIB:.0f}/{c['limit'] / MIB:.0f} MiB（余量 {1 - c['peak'] / c['limit']:.0%}，"
            f"不可回收 {c['fixed'] / MIB:.0f}，占 {c['fixed'] / c['limit']:.0%}，触顶 {c['max']}，OOM {c['oom_kill']}）")


def signing(tasks, volumes, platform, seconds):
    """Every mixture under the limit of these tasks, then under three quarters of it."""
    for full, limits in ((True, tasks), (False, reduced(tasks))):
        memory = limits["api"]["Resources"]["MemoryMB"]
        for count, logins in MIXED:
            got, final, _ = measure(limits, volumes, platform, "api", count, seconds, logins)
            print(f"API 限额 {memory}，附件并发 {count}、登录并发 {logins}：" + told("api", final["api"])
                  + f"，登录已比对 {got['judged']}、名额已满 {got['busy']}，附件读完 {got['read']}、拒绝 {got['refused'] + got['closed']}，"
                  f"普通请求最慢 {got['slowest']} ms", flush=True)
            judge("api", final["api"], memory, full)
            require(not full or not got["wrong"], "登录或附件的应答不符" + detail(str(got["wrong"][:4])))
            require(got["judged"] and (logins < 40 or got["busy"]), "登录没有散列，或散列的并发上限没有生效")
            require(not count or got["read"] and got["refused"] + got["closed"], "附件的并发上限没有生效")


def advise(tasks, volumes, platform, seconds, limits):
    """The first of the limits under which customers can sign in while others upload."""
    for limit in limits:
        tasks = copy.deepcopy(tasks)
        tasks["api"]["Resources"]["MemoryMB"] = limit
        try:
            signing(tasks, volumes, platform, seconds)
            return limit
        except Short as error:
            print(f"API 限额 {limit} MiB 不够：{error}", flush=True)
    raise Short(f"API 限额 {limits[-1]} MiB 仍不够，不得启用钱包配置")


def main():
    global DETAILS, DATABASE
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", required=True, help="images.py 输出的本地镜像")
    parser.add_argument("--wallet", required=True, help="images.py 输出的本地镜像")
    parser.add_argument("--seconds", type=int, default=6)
    parser.add_argument("--memory", help="对照用，覆盖站点与 API 限额，如 96,128")
    parser.add_argument("--node-options", help="对照用，覆盖站点的 NODE_OPTIONS")
    parser.add_argument("--native", action="store_true", help="拒绝模拟执行其他架构")
    parser.add_argument("--accounts", action="store_true", help="启用钱包配置，测并发登录与附件，只测 API")
    parser.add_argument("--api-memory", type=int, choices=LIMITS, help="与 --accounts 同用，只核对这一个限额，不足即失败。不填则从小到大找出够用的值")
    parser.add_argument("--subnet", type=subnet, help="临时网段，节点已有 octoport-wallet 网络时使用，如 172.28.25.0/24")
    parser.add_argument("--details", action="store_true", help="失败时附上 docker 与容器日志，只用于本机")
    args = parser.parse_args()
    DETAILS = args.details
    if args.api_memory and not args.accounts or args.accounts and (args.memory or args.node_options):
        parser.error("--api-memory 只与 --accounts 同用，--memory 与 --node-options 不与它同用")
    if args.subnet:
        DATABASE = args.subnet + "11"
    arch = {docker("image", "inspect", "--format", "{{.Architecture}}", image) for image in (args.backend, args.wallet)}
    require(len(arch) == 1, "两个镜像架构不同")
    platform = "linux/" + arch.pop()
    host = docker("version", "--format", "{{.Server.Arch}}")
    require(not args.native or platform == "linux/" + host, "镜像架构与运行环境不同")
    print(platform, "本机执行" if platform == "linux/" + host else f"在 {host} 上模拟执行", flush=True)
    for image in (POSTGRES, NODE):
        if subprocess.run(["docker", "image", "inspect", image], capture_output=True).returncode:
            docker("pull", "--quiet", image)
    tasks = job({"backend": args.backend, "wallet": args.wallet}, *(["wallet_file=true"] if args.accounts else []))
    if args.memory is not None:
        for name, limit in zip(("site", "api"), args.memory.split(","), strict=True):
            tasks[name]["Resources"]["MemoryMB"] = int(limit)
    if args.node_options is not None:
        tasks["site"]["Env"]["NODE_OPTIONS"] = args.node_options
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-container-", dir="/tmp") as directory:
        root = Path(directory).resolve()
        with cluster(root, tasks, platform) as volumes:
            if args.accounts:
                limit = advise(tasks, volumes, platform, args.seconds, [args.api_memory] if args.api_memory else LIMITS)
                print(f"通过　启用钱包配置时 API 限额 {limit} MiB 够用，wallet_api_memory 须不小于它", flush=True)
                return
            for whole, limits in ((True, tasks), (False, reduced(tasks))):
                print("按作业限额" if whole else "限额降为四分之三，只判定能否存活", flush=True)
                for target in ("site", "api"):
                    for count in (0, 10, 20, 40) if whole else (10, 20, 40):
                        seen, final, cold = measure(limits, volumes, platform, target, count, args.seconds)
                        print(f"{target} 并发 {count}：" + "，".join(told(name, c) for name, c in final.items())
                            + f"，读完 {seen['read']}、带 Retry-After 拒绝 {seen['refused']}、未见应答即断开 {seen['closed']}，"
                            f"普通请求最慢 {seen['slowest']} ms" + ("" if cold else "，程序文件缓存未清"), flush=True)
                        require(not whole or not seen["wrong"], "请求受附件影响" + detail(str(seen["wrong"][:4])))
                        for name, c in final.items():
                            judge(name, c, limits[name]["Resources"]["MemoryMB"], whole)
                        require(not count or seen["read"] and seen["refused"] + seen["closed"], "并发上限没有生效")
    print("通过　没有 OOM，不可回收部分距限额至少 25%，限额降为四分之三仍存活", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as error:
        if DETAILS:
            raise
        sys.exit(f"失败　{error}" if isinstance(error, LocalError) else "失败　工具或环境异常，用 --details 查看")

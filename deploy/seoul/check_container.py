"""Measure the wallet images under the limits of the Nomad job. Nothing is deployed.

The job itself is rendered, so address, arguments, options, user and memory are
the ones a node would use. The network is internal: no container has a way out.
The peak is what the kernel charged to the container, page cache included. What
decides is the memory that cannot be reclaimed: nothing may run out of memory,
and a quarter of the limit has to stay clear of it. The kernel does not itemize
every charged page, so the sampled sum alone could be too low. A second pass
therefore runs with three quarters of each limit, and must survive as well.

Nobody else gets as far as the body of an attachment, so four customers of this
run register and sign in first. Mail and documents go to a container of the check.

With --accounts others sign in while those customers upload, on the API alone.
Nobody of them has an account, which costs the same hash as a wrong password.
Without --api-memory it looks for the smallest limit that holds. "--api-memory job" takes
the one that the job gives the API by default.
"""
import argparse
import base64
from collections import Counter
from contextlib import contextmanager
import copy
import ipaddress
import itertools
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
# Takes the documents and the mail of the API, and sends the load.
STORE, LOADER = WALLET + "41", WALLET + "42"
HOLDER = "65532:65532"
MIB = 1 << 20
# Unreclaimable memory may take three quarters of a limit, never more.
SHARE = (3, 4)
# Attachments and sign-ins at once, the hardest first. Four attachments, one hash and eight
# more in line are what the program admits, so ten of each already fill every place.
MIXED = ((40, 40), (20, 20), (10, 10), (0, 40))
LIMITS = range(112, 257, 16)
# A report waits this long for each thing it wants to show. The daemon may be what hangs.
GLANCE = 10
# Names and numbers only. The text of a query may quote a customer.
ACTIVITY = ("SELECT coalesce(string_agg(concat_ws('/', state, wait_type, wait) || '=' || n, ' ' ORDER BY state, wait_type, wait), '没有连接') FROM ("
            "SELECT coalesce(state, '-') AS state, coalesce(wait_event_type, '-') AS wait_type, coalesce(wait_event, '-') AS wait, count(*) AS n "
            "FROM pg_stat_activity WHERE usename = 'lpmm_app' GROUP BY 1, 2, 3) t")
DETAILS = False

# Takes every document without keeping it, and hands out what the mails say.
STUB = r"""
import {createServer} from "node:https";
import {createServer as submission} from "node:tls";
import {readFileSync} from "node:fs";
const tls = {key: readFileSync("/srv/lpmm/key"), cert: readFileSync("/srv/lpmm/crt")};
const letters = [], waiting = [];
const deliver = () => { while (letters.length && waiting.length) waiting.shift().end(letters.shift()); };
createServer(tls, (req, res) => {
  if (req.method === "GET" && req.url === "/mail") return waiting.push(res), deliver();
  req.resume().on("end", () => res.writeHead(req.method === "PUT" && req.url.startsWith("/quarantine/") ? 200 : 403).end());
}).listen(9443);
submission(tls, socket => {
  let text = "", letter = false;
  const say = line => socket.write(line + "\r\n");
  say("220 check");
  socket.on("error", () => {}).on("data", part => {
    text += part;
    for (let end; (end = text.indexOf(letter ? "\r\n.\r\n" : "\r\n")) >= 0;) {
      const line = text.slice(0, end), verb = line.slice(0, 4).toUpperCase();
      text = text.slice(end + (letter ? 5 : 2));
      if (letter) {
        const [, token] = /verify-email\?token=([\w-]{43})/.exec(Buffer.from(line.split("\r\n\r\n")[1], "base64")) ?? [];
        letters.push(token ?? "");
        deliver();
        letter = false;
        say("250 queued");
      } else if (verb === "EHLO") say("250-check\r\n250 AUTH PLAIN");
      else if (verb === "AUTH") say("235 ok");
      else if (verb === "DATA") letter = true, say("354 go");
      else if (verb === "QUIT") say("221 bye"), socket.end();
      else say("250 ok");
    }
  });
}).listen(9465);
"""

# Four customers from two places are the least that fills every slot.
CUSTOMERS = r"""
import {request} from "node:https";
import {readFileSync} from "node:fs";
import {randomUUID} from "node:crypto";
import {setTimeout as sleep} from "node:timers/promises";
const [address, origin, store, schemaVersion] = process.argv.slice(1);
const {host, hostname: servername} = new URL(origin);
const ca = readFileSync("/srv/lpmm/ca");
const customers = [];
// A mail may wait for the next round of the courier. Whatever takes longer is a fault, not a reason to ask again.
const call = (base, options, body) => new Promise((resolve, reject) => {
  const what = (options.method ?? "GET") + " " + (options.path ?? new URL(base).pathname);
  // Whoever stops this script learns from the last line how far it came.
  console.error("第 " + (customers.length + 1) + " 位 " + what);
  const late = setTimeout(() => {
    reject(Object.assign(new Error("超时 " + what), {late: true}));
    req.destroy();
  }, 15000);
  const req = request(base, {ca, agent: false, ...options}, res => {
    let text = "";
    res.on("data", part => text += part).on("end", () => resolve([res, text]));
  });
  req.on("error", reject).on("close", () => { clearTimeout(late); reject(new Error("closed")); }).end(body);
});
async function ask(path, status, from, payload, who, method = payload ? "POST" : "GET") {
  const body = payload && JSON.stringify(payload);
  const [res, text] = await call("https://" + address + "/wallet/v1" + path, {servername, method, headers: {host, origin,
    "x-lpmm-client-ip": from, ...who, ...body && {"content-type": "application/json", "content-length": Buffer.byteLength(body)}}}, body);
  if (res.statusCode !== status) throw new Error(path + " " + res.statusCode);
  return [res, text];
}
for (let left = 60;; left--)
  try { await ask("/session", 401, "198.51.100.9"); break; } catch (error) { if (!left || error.late) throw error; await sleep(500); }
for (const place of ["192.0.2.1", "192.0.2.1", "2001:db8:1:2::1", "2001:db8:1:2::2"]) {
  const from = "198.51.100." + (customers.length + 1), form = {email: randomUUID() + "@example.test", password: randomUUID()};
  await ask("/registration", 200, from, {...form, locale: "en-US"});
  const [, token] = await call("https://" + store + "/mail", {});
  const [res, text] = await ask("/session/login", 200, from, form);
  const who = {cookie: res.headers["set-cookie"][0].split(";")[0], "x-csrf-token": JSON.parse(text).csrf};
  await ask("/email/verify", 204, from, {token}, who);
  await ask("/kyc/draft", 200, from, {baseRevision: "0", applicantType: "INDIVIDUAL", schemaVersion: +schemaVersion, fields: {}, owners: []}, who, "PUT");
  customers.push({...who, "x-lpmm-client-ip": place});
}
console.log(JSON.stringify(customers));
"""
SCHEMA = "3"

# Every attempt names another address and comes from another /48, in every round of a run. The
# counters of the API outlive its restarts, and only the limit of the hashes is to be met.
WHO = r"""
const who = (round, n) => {
  const hex = (round * 2 ** 24 + n).toString(16).padStart(10, "0");
  return [`nobody-${round}-${n}@example.test`, `fd${hex.slice(0, 2)}:${hex.slice(2, 6)}:${hex.slice(6)}::1`];
};
"""
ROUNDS = itertools.count(1)

# Runs next to the containers, because nothing outside the network can reach
# them. All bodies stop one byte short for a moment, so that they overlap.
LOAD = WHO + r"""
import {request} from "node:https";
import {readFileSync} from "node:fs";
import {setTimeout as sleep} from "node:timers/promises";
const [address, origin, count, seconds, logins, round] = process.argv.slice(1);
const customers = JSON.parse(readFileSync("/srv/lpmm/customers"));
const [hostname, port] = address.split(":");
const {host, hostname: servername} = new URL(origin);
const until = Date.now() + seconds * 1000;
const body = Buffer.alloc(5 << 20, "a");
body.write("%PDF-");
const seen = {read: 0, refused: 0, closed: 0, slowest: 0, judged: 0, busy: 0, wrong: [], late: []};
// The API ends an attachment after 28 seconds. Anything else has 8, and 1 more to take back an attempt.
const PATIENCE = {"附件": 35000, "普通请求": 15000, "登录": 15000};
// Resolves to null after the time of its kind. That counts on its own, and its client asks nothing more.
const call = (kind, method, path, headers, send) => new Promise(resolve => {
  let at = "等待连接", answered = false;
  const late = setTimeout(() => {
    seen.late.push(kind + " " + at);
    resolve(null);
    req.destroy();
  }, PATIENCE[kind]);
  const done = answer => { clearTimeout(late); resolve(answer); };
  const req = request({hostname, port, servername, ca: readFileSync("/srv/lpmm/ca"), agent: false, method, path,
    headers: {host, origin, ...headers}}, res => {
    let text = "";
    answered = true;
    at = "等待应答读完";
    res.on("data", part => text += part).on("error", () => {}).on("close", () => done([res, text]));
  });
  req.on("socket", socket => socket.on("connect", () => at = "等待握手").on("secureConnect", () => at = "等待发完"));
  // Not every end of a connection is an error.
  req.on("finish", () => { if (!answered) at = "已发完，等待应答"; }).on("error", () => done([null, ""])).on("close", () => answered || done([null, ""]));
  send(req);
});
let documents = 0;
async function visitor(_, i) {
  while (Date.now() < until) {
    const id = (++documents).toString(16).padStart(8, "0") + "-0000-4000-8000-000000000000";
    const got = await call("附件", "PUT", "/wallet/v1/kyc/attachments/" + id + "?slot=passport",
      {...customers[i % customers.length], "content-type": "application/pdf", "content-length": body.length}, req =>
        req.write(body.subarray(0, -1), () => setTimeout(() => req.end("a"), 300)));
    if (!got) return;
    const [res] = got;
    if (res === null) seen.closed++;
    else if (res.statusCode === 200) seen.read++;
    else if (res.statusCode === 503 && res.headers["retry-after"] === "10") seen.refused++;
    else seen.wrong.push(res.statusCode);
    await sleep(50);
  }
}
async function ordinary() {
  while (Date.now() < until) {
    const begun = Date.now();
    const got = await call("普通请求", "GET", "/wallet/v1/session", {"x-lpmm-client-ip": "192.0.2.9"}, req => req.end());
    if (!got) return;
    const [res, text] = got;
    seen.slowest = Math.max(seen.slowest, Date.now() - begun);
    if (res?.statusCode !== 401 || res.headers["retry-after"] || JSON.parse(text).code !== "UNAUTHENTICATED")
      seen.wrong.push("session " + res?.statusCode);
    await sleep(100);
  }
}
let attempts = 0;
async function stranger() {
  while (Date.now() < until) {
    const [email, from] = who(+round, ++attempts);
    const text = JSON.stringify({email, password: "nobody has this one"});
    const got = await call("登录", "POST", "/wallet/v1/session/login",
      {"content-type": "application/json", "content-length": Buffer.byteLength(text), "x-lpmm-client-ip": from}, req => req.end(text));
    if (!got) return;
    const [res, answer] = got;
    const code = res && JSON.parse(answer).code;
    if (res?.statusCode === 401 && code === "INVALID_CREDENTIALS") seen.judged++;
    else if (res?.statusCode === 503 && code === "UNAVAILABLE" && !res.headers["retry-after"]) seen.busy++;
    else seen.wrong.push("stranger " + res?.statusCode + " " + code);
  }
}
await Promise.all([ordinary(), ...Array.from({length: +count}, visitor), ...Array.from({length: +logins}, stranger)]);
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


def docker(*args, timeout=300, **options):
    try:
        done = subprocess.run(["docker", *map(str, args)], capture_output=True, timeout=timeout, **options)
    except subprocess.TimeoutExpired:
        raise LocalError(f"docker {args[0]} 超过 {timeout} 秒没有结束") from None
    require(done.returncode == 0, f"docker {args[0]} 失败" + detail(done.stderr))
    return done.stdout.decode().strip()


def remove(*args):
    """Clean up. A daemon that does not answer must not hold back the report either."""
    try:
        subprocess.run(["docker", *args], capture_output=True, timeout=60)
    except subprocess.TimeoutExpired:
        print(f"docker {args[0]} 超过 60 秒没有结束，须核对残留的容器、卷与网络", flush=True)


def megabytes(text):
    if text != "job" and (not text.isdecimal() or int(text) not in LIMITS):
        raise argparse.ArgumentTypeError(f"须为 job，或 {LIMITS[0]} 至 {LIMITS[-1]} 之间 {LIMITS.step} 的倍数")
    return text if text == "job" else int(text)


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


def job(images):
    # The reference is only read back from the job and replaced by a local image.
    text = {name: f"registry.example.test/{name}@sha256:" + "1" * 64 for name in ("backend", "platform", "ops", "wallet")}
    done = subprocess.run(["nomad", "job", "run", "-output", "-var", "market=testnet", "-var", "wallet_enabled=true", "-var", "wallet_file=true",
                           "-var", "images=" + json.dumps(text), SEOUL / "nomad/lpmm.nomad.hcl"],
                          capture_output=True, text=True, check=True)
    tasks = {}
    # Addresses stand in arguments and variables as well.
    for group in json.loads(done.stdout.replace(WALLET, DATABASE.removesuffix("11")))["Job"]["TaskGroups"]:
        if group["Name"].startswith("wallet-"):
            task = group["Tasks"][0]
            role = next(name for name in images if text[name] == task["Config"]["image"])
            tasks[group["Name"].removeprefix("wallet-")] = {**task, "local": images[role]}
    require(set(tasks) == {"api", "site"}, "作业没有钱包的两个服务")
    # Uploads need accounts and a store. The load speaks for customers from several places.
    require("--wallet-file" in tasks["api"]["Config"]["args"], "作业没有启用钱包配置")
    tasks["site"]["Env"]["LPMM_SITE_PROXY"] = LOADER
    return tasks


def listening(tasks):
    args = tasks["api"]["Config"]["args"]
    return args[args.index("--wallet") + 1]


def node(name, address, volumes, detached=False):
    """The start of a docker command that runs one of the scripts above."""
    return ["run", "-d" if detached else "--rm", "--name", f"{NAME}-{name}", "--network", NAME, "--ip", address, "--user", HOLDER,
            "--mount", f"type=volume,src={volumes['site']},dst=/srv/lpmm,readonly", "--entrypoint=node", NODE, "--input-type=module", "-e"]


def certificates(root, tasks):
    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=root, check=True, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    (root / "leaf").write_text("basicConstraints=critical,CA:FALSE\nsubjectAltName=DNS:wallet.localhost,"
                               + ",".join(f"IP:{ip}" for ip in (DATABASE, STORE, *(t["Config"]["ipv4_address"] for t in tasks.values()))))
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=wallet container check",
            "-addext", "basicConstraints=critical,CA:TRUE", "-keyout", "ca.key", "-out", "ca")
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=wallet.localhost", "-keyout", "key", "-out", "csr")
    openssl("x509", "-req", "-in", "csr", "-CA", "ca", "-CAkey", "ca.key", "-set_serial", "2", "-days", "1",
            "-extfile", "leaf", "-out", "crt")
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=lpmm_app",
            "-keyout", "client.key", "-out", "client.crt")


def enrol(tasks, volumes):
    """The customers of the load, each with a session and a draft. A failure names the step."""
    try:
        done = subprocess.run(["docker", *node("load", tasks["site"]["Config"]["ipv4_address"], volumes), CUSTOMERS, listening(tasks),
                               tasks["site"]["Env"]["LPMM_SITE_ORIGIN"], f"{STORE}:9443", SCHEMA], capture_output=True, timeout=120)
    except subprocess.TimeoutExpired as error:
        steps = re.findall(r"^第 \d+ 位 [A-Z]+ [/\w-]+$", (error.stderr or b"").decode(errors="replace"), re.M)
        raise LocalError(f"准备测试客户 120 秒没有结束，停在 {steps[-1] if steps else '脚本启动之前'}。{scene(['api'])}") from None
    said = done.stderr.decode(errors="replace")
    late = re.search(r"超时 [A-Z]+ [/\w-]+", said)
    require(done.returncode == 0, "准备测试客户失败" + (f"，请求{late[0]}。{scene(['api'])}" if late else "") + detail(said))
    return done.stdout


@contextmanager
def cluster(root, tasks, platform):
    """A fresh database, one volume for each service, and a reader of the kernel counters."""
    network, volumes = NAME, {name: f"{NAME}-{name}" for name in ("db", "api", "site")}
    names = [f"{NAME}-{name}" for name in ("postgres", "admin", "api", "site", "load", "store")]
    taken = docker("ps", "-aq", "--filter", f"name=^{NAME}") + docker("volume", "ls", "-q", "--filter", f"name=^{NAME}")
    require(not taken, "上次的容器或卷仍在，请先核对并删除")
    certificates(root, tasks)
    api = tasks["api"]["Config"]["ipv4_address"]
    (root / "passwd").write_text(f"postgres:x:{HOLDER}::/srv/lpmm:/bin/sh\n")
    (root / "passwd").chmod(0o644)
    query = "sslmode=verify-full&sslrootcert=/srv/lpmm/ca&sslcert=/srv/lpmm/client.crt&sslkey=/srv/lpmm/client.key"
    (root / "db").write_text(f"postgresql://lpmm_app@{DATABASE}:59871/postgres?{query}")
    secret = base64.b64encode(os.urandom(32)).decode()
    (root / "wallet.json").write_text(json.dumps({
        "currentKey": 1, "keys": [{"version": 1, "secret": secret}], "supportEmail": "help@example.test",
        "smtp": {"host": STORE, "port": 9465, "security": "tls", "username": "check", "password": "check",
                 "sender": "no-reply@example.test", "senderName": "Check", "authorityFile": "/srv/lpmm/ca"},
        "documents": {"endpoint": f"https://{STORE}:9443", "region": "check-region-1", "accessKey": "check", "secretKey": "check",
                      "authorityFile": "/srv/lpmm/ca"}}))
    shared = ["--mount", f"type=volume,src={volumes['db']},dst=/srv/lpmm"]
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
log_error_verbosity = terse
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
        fill(volumes["api"], ["ca", "crt", "key", "client.crt", "client.key", "db", "wallet.json"], "cp /srv/lpmm/keys.json .")
        fill(volumes["site"], ["ca", "crt", "key"])
        docker(*node("store", STORE, volumes, detached=True), STUB)
        # Room to spare: what the limit has to hold is measured afterwards.
        start("api", {**tasks["api"], "Resources": {**tasks["api"]["Resources"], "MemoryMB": LIMITS[-1]}}, volumes["api"], platform)
        (root / "customers").write_bytes(enrol(tasks, volumes))
        docker("rm", "--force", names[2])
        fill(volumes["site"], ["customers"])
        yield volumes
    finally:
        # Only what was named above. A missing one is not an error here.
        for name in names:
            remove("rm", "--force", "--volumes", name)
        for volume in volumes.values():
            remove("volume", "rm", volume)
        remove("network", "rm", network)


def folder(container, timeout=300):
    # The first is the cgroupfs driver of Docker Desktop, the second systemd.
    name = docker("inspect", "--format", "{{.Id}}", container, timeout=timeout)
    return docker("exec", f"{NAME}-postgres", "sh", "-c",
                  f"for f in /host/docker/{name} /host/system.slice/docker-{name}.scope; do [ ! -d $f ] || echo $f; done", timeout=timeout)


def counters(path, timeout=300):
    text = docker("exec", f"{NAME}-postgres", "sh", "-ec",
                  f"cd {path}; echo peak $(cat memory.peak); echo limit $(cat memory.max); echo swap $(cat memory.swap.max); "
                  "cat memory.events", timeout=timeout)
    return {k: int(v) for k, v in (line.split() for line in text.splitlines())}


def strain(path, timeout=300):
    """How long its processes have waited for memory, and what they had to read again. Not every kernel tells."""
    text = docker("exec", f"{NAME}-postgres", "sh", "-c",
                  f"cd {path} || exit 1; sed 's/^/pressure /' memory.pressure 2>/dev/null; "
                  "grep -E '^(pgfault|pgmajfault|workingset_refault_anon|workingset_refault_file|workingset_restore_file) ' memory.stat", timeout=timeout)
    return "，".join(text.splitlines())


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


def status(name, timeout=300):
    container, logs = f"{NAME}-{name}", b""
    if DETAILS:
        try:
            done = subprocess.run(["docker", "logs", "--tail", "25", container], capture_output=True, timeout=timeout)
            logs = done.stdout + done.stderr
        except subprocess.TimeoutExpired:
            logs = "日志读不到".encode()
    return docker("inspect", "--format", "{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}", container, timeout=timeout) + detail(logs)


def scene(names):
    """What is left to see of the containers, for a report of something that did not end."""
    def attempt(read):
        try:
            return read()
        except (LocalError, ValueError, KeyError):
            return "读不到"

    def events(path):
        now = counters(path, GLANCE)
        return (" ".join(f"{key}={value}" for key, value in now.items() if key not in ("peak", "limit", "swap"))
                + f"，峰值 {now['peak'] / MIB:.0f}/{now['limit'] / MIB:.0f} MiB")

    told = []
    for name in names:
        told.append(f"{name} 状态、退出码、OOMKilled 为 {attempt(lambda: status(name, GLANCE))}")
        # An ended container has no counters left.
        path = attempt(lambda: folder(f"{NAME}-{name}", GLANCE))
        told[-1] += f"，memory.events {attempt(lambda: events(path))}，memory.pressure 与 memory.stat {attempt(lambda: strain(path, GLANCE))}"
    told += [f"{name} 为 {attempt(lambda: status(name, GLANCE))}" for name in ("store", "postgres")]
    told.append("数据库连接按状态与等待计数 " + attempt(lambda: docker(
        "exec", f"{NAME}-postgres", "psql", "-h", "/srv/lpmm", "-p", "59871", "-U", "lpmm_test", "-d", "postgres", "-XAtc", ACTIVITY, timeout=GLANCE)))
    return "；".join(told)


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


def measure(tasks, volumes, platform, target, count, seconds, logins=0):
    """Fresh containers for each number, because a peak never goes back."""
    site = tasks["site"]["Config"]["ipv4_address"]
    # The API answers nobody but the site. To press it alone, speak as the site.
    names = ("api", "site") if target == "site" else ("api",)
    address, place = (f"{site}:8443", LOADER) if target == "site" else (listening(tasks), site)
    # A customer may send sixty documents a day. Every round starts a new day.
    docker("exec", f"{NAME}-postgres", "psql", "-h", "/srv/lpmm", "-p", "59871", "-U", "lpmm_test", "-d", "postgres", "-v", "ON_ERROR_STOP=1",
           "-qc", "SET session_replication_role=replica; DELETE FROM kyc_attachments")

    def load(clients, duration, strangers):
        return subprocess.Popen(["docker", *node("load", place, volumes), LOAD, address, tasks["site"]["Env"]["LPMM_SITE_ORIGIN"],
                                 str(clients), str(duration), str(strangers), str(next(ROUNDS))], stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def result(work):
        # Every request ends by itself before this. Only docker or the script can take longer.
        try:
            out, err = work.communicate(timeout=120)
        except subprocess.TimeoutExpired:
            work.kill()
            stuck("负载程序 120 秒没有结束")
        require(work.returncode == 0, "负载程序失败" + detail(err))
        seen = json.loads(out)
        if seen["late"]:
            stuck("请求超时 " + "，".join(f"{what} {n} 个" for what, n in Counter(seen["late"]).most_common()))
        return seen

    def stuck(what):
        """Never a result, whatever else went well. A kill for memory explains it, and only that is a lack of memory."""
        limits = "、".join(f"{name} {tasks[name]['Resources']['MemoryMB']}" for name in names)
        text = f"直连 {target}，限额 {limits} MiB，附件并发 {count}、登录并发 {logins}：{what}。{scene(names)}"
        for name in names:
            try:
                killed = docker("inspect", "--format", "{{.State.OOMKilled}}", f"{NAME}-{name}", timeout=GLANCE)
            except LocalError:
                continue  # Nobody knows. The report says so, and remains a fault.
            enough(killed != "true", text)
        require(False, text)

    cold = True
    try:
        for name in names:
            cold &= evict(tasks[name]["local"], {"api": "/lpmm", "site": "/usr/local/bin/node"}[name])
            start(name, tasks[name], volumes[name], platform)
        for _ in range(30):
            seen = result(load(0, 0.1, 0))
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
            try:
                seen = result(load(count, seconds, logins))
                text = sampler.communicate(timeout=30)[0].decode()
            except BaseException:
                sampler.kill()  # Leaving the block waits for it.
                raise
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
            remove("rm", "--force", f"{NAME}-{name}")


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
    global DETAILS, DATABASE, STORE, LOADER
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", required=True, help="images.py 输出的本地镜像")
    parser.add_argument("--wallet", required=True, help="images.py 输出的本地镜像")
    parser.add_argument("--seconds", type=int, default=6)
    parser.add_argument("--memory", help="对照用，覆盖站点与 API 限额，如 96,128")
    parser.add_argument("--node-options", help="对照用，覆盖站点的 NODE_OPTIONS")
    parser.add_argument("--native", action="store_true", help="拒绝模拟执行其他架构")
    parser.add_argument("--accounts", action="store_true", help="让陌生人登录与已登录客户的附件同时进行，只测 API")
    parser.add_argument("--api-memory", type=megabytes, help="与 --accounts 同用，只核对这一个限额，不足即失败。job 表示作业的缺省值。不填则从小到大找出够用的值")
    parser.add_argument("--subnet", type=subnet, help="临时网段，节点已有 octoport-wallet 网络时使用，如 172.28.25.0/24")
    parser.add_argument("--details", action="store_true", help="失败时附上 docker 与容器日志，只用于本机")
    args = parser.parse_args()
    DETAILS = args.details
    if args.api_memory and not args.accounts or args.accounts and (args.memory or args.node_options):
        parser.error("--api-memory 只与 --accounts 同用，--memory 与 --node-options 不与它同用")
    if args.subnet:
        DATABASE, STORE, LOADER = (args.subnet + part for part in ("11", "41", "42"))
    arch = {docker("image", "inspect", "--format", "{{.Architecture}}", image) for image in (args.backend, args.wallet)}
    require(len(arch) == 1, "两个镜像架构不同")
    platform = "linux/" + arch.pop()
    host = docker("version", "--format", "{{.Server.Arch}}")
    require(not args.native or platform == "linux/" + host, "镜像架构与运行环境不同")
    print(platform, "本机执行" if platform == "linux/" + host else f"在 {host} 上模拟执行", flush=True)
    for image in (POSTGRES, NODE):
        if subprocess.run(["docker", "image", "inspect", image], capture_output=True).returncode:
            docker("pull", "--quiet", image)
    tasks = job({"backend": args.backend, "wallet": args.wallet})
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
                given = {None: LIMITS, "job": [tasks["api"]["Resources"]["MemoryMB"]]}.get(args.api_memory, [args.api_memory])
                limit = advise(tasks, volumes, platform, args.seconds, given)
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

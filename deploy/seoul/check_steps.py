"""Run the command blocks of the Seoul README, word for word, in throwaway containers.

The blocks run with their real paths and users against a fresh PostgreSQL 19
cluster. Only systemd, Nomad and the Docker client of the node are stand-ins.
Every refusal is checked together with the data it must not touch. Nothing is
deployed and no host outside Docker is contacted.
"""
import argparse
from contextlib import contextmanager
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
BLOCK = re.compile(r"^\*\*([UNW]\d) [^\n]*?（(root|lpmm|隔离端)[^\n]*\n\n(?:[^\n]+\n\n)*?```sh\n(.*?)^```$", re.M | re.S)
NAMES = ["U2", "U4", "N1", "N2", "W1", "W2", "W3", "W5"]
HOST, CLIENT, VOLUME = "lpmm-steps-host", "lpmm-steps-client", "lpmm-steps-etc"
# The host owns the gateway address in each of them, as the node does.
NETWORKS = {f"lpmm-steps-{n}": f"172.28.{n}" for n in (24, 20, 21, 22)}
TOOLS = "/opt/stand-in:/usr/lib/postgresql/19/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# Units are files. Only the database really starts and stops.
# It stops the way systemd 257 was seen to stop octo-pg.service: SIGINT and SIGCONT to the main
# process, with KillMode=control-group to all of them, then SIGKILL to all after TimeoutStopSec,
# which is 10 seconds here and 120 there. octo-pg.deaf is a main process that never reacts.
# check_stop.py uses a real systemd.
SYSTEMCTL = r"""#!/bin/bash
set -eu
halt() {
  [ -e /srv/lpmm/data/postmaster.pid ] || return 0
  main=$(head -n 1 /srv/lpmm/data/postmaster.pid)
  others=$(awk -v main="$main" '$4 == main { print $1 }' /proc/[0-9]*/stat 2>/dev/null || true)
  heard=$main
  if [ -e /run/units/octo-pg.deaf ]; then kill -STOP "$main"; heard=; fi
  [ "$(cat /run/units/octo-pg.killmode)" = mixed ] || heard="$heard $others"
  [ -z "$heard" ] || { kill -INT $heard; kill -CONT $heard; } 2>/dev/null || true
  for _ in $(seq 100); do
    kill -0 "$main" 2>/dev/null || return 0
    /usr/bin/sleep 0.1
  done
  kill -KILL "$main" $others 2>/dev/null || true
}
[ "$*" != "show -p KillMode --value octo-pg.service" ] || exec cat /run/units/octo-pg.killmode
action=$1; shift
[ "${1:-}" != --quiet ] || shift
for unit in "$@"; do
  unit=${unit%.service}
  case "$action" in
  is-active) if [ -e "/run/units/$unit" ]; then echo active; else echo inactive; exit 3; fi ;;
  start)
    [ ! -e "/run/units/$unit" ] || continue
    if [ "$unit" = octo-pg ]; then
      su lpmm -s /bin/bash -c "PATH=$PATH pg_ctl -w -D /srv/lpmm/data -l /srv/lpmm/server.log start" >/dev/null
      # access/socket.conf
      chgrp octologin /srv/lpmm/.s.PGSQL.59871; chmod 0770 /srv/lpmm/.s.PGSQL.59871
    fi
    touch "/run/units/$unit" ;;
  stop)
    [ ! -e "/run/units/$unit.stuck" ] || { echo "Job for $unit.service failed."; exit 1; }
    [ "$unit" != octo-pg ] || [ ! -e /run/units/octo-pg ] || halt
    rm -f "/run/units/$unit" ;;
  esac
done
"""
# Exit codes and messages were taken from a real Nomad 2.1.1 agent (darwin/arm64, raw_exec,
# a job of two service groups) on 2026-12-24:
#   job state                                   job stop      job stop -detach
#   healthy, deployed                           0             0
#   deployment still running                    1, stopped    0
#   task crashing again and again               1, stopped    0
#   any of these stopped before                 as above      0
#   never registered, or stopped and collected  1, "No job(s) with prefix or ID ... found"
#   agent unreachable                           1, "Error querying job prefix ..."
#   running, but NOMAD_NAMESPACE is another     1, "No job(s) ..." unless -namespace=default is given
# Without -detach the command follows the deployment, which ends as "Cancelled because job is
# stopped". With -detach it prints an evaluation and returns while allocations still run.
# job allocs lists them as running, or as pending between two restarts of a crashing task.
# U2 itself was also run against that agent in each of these states.
NOMAD = r"""#!/bin/bash
mode=$(cat /run/units/nomad-mode 2>/dev/null || echo healthy)
namespace=${NOMAD_NAMESPACE:-default}
words=()
for word in "$@"; do
  case "$word" in -namespace=*) namespace=${word#*=} ;; *) words+=("$word") ;; esac
done
set -- "${words[@]}"
[ "$mode" = down ] || [ "$namespace" = default ] || mode=absent
# A suspended agent accepts the connection and never answers.
case "$mode $*" in hung*|mute' job allocs '*) exec /usr/bin/sleep 600 ;; esac
stop() {
  # The command returns before the allocations end.
  if [ "$mode" != stuck ]; then
    (sleep 1; rm -f /run/units/run-worker; sleep 2; rm -f /run/units/alloc) </dev/null >/dev/null 2>&1 &
  fi
}
case "$mode $*" in
down*) echo 'Error querying job prefix "octoport-test": Get "https://127.0.0.1:4646/v1/jobs?per_page=20&prefix=octoport-test": dial tcp 127.0.0.1:4646: connect: connection refused'; exit 1 ;;
absent*) echo 'No job(s) with prefix or ID "octoport-test" found'; exit 1 ;;
*' job stop -detach octoport-test') stop; echo 42a0a9dc-ebb7-f7ba-f782-564737ab4d37 ;;
*' job stop octoport-test')
  stop
  [ "$mode" != healthy ] || { echo 'Status      = successful'; exit 0; }
  printf '%s\n' 'Status      = cancelled' 'Description = Cancelled because job is stopped'; exit 1 ;;
*' job allocs -t '*' octoport-test')
  # The template decides. It lists an allocation only when it asks for the state that one is in.
  shape='^\{\{range \.\}\}\{\{if (or )?(\(?eq \.ClientStatus "[a-z]+"\)? ?)+\}\} \{\{\.ID\}\}\{\{end\}\}\{\{end\}\}$'
  [[ $4 =~ $shape ]] || { echo "unexpected template: $4"; exit 1; }
  state=$(cat /run/units/alloc 2>/dev/null || echo complete)
  [[ $4 != *"eq .ClientStatus \"$state\""* ]] || printf ' 36aaae01-e0d7-9335-a190-47f2dfe7408b'
  echo ;;
*) echo "unexpected: $*"; exit 1 ;;
esac
"""
# docker-hung holds the command that a suspended daemon never answers.
DOCKER = r"""#!/bin/bash
hung=$(cat /run/units/docker-hung 2>/dev/null || echo none)
case "$*" in "$hung"*) exec /usr/bin/sleep 600 ;; esac
case "$*" in
"ps --quiet --filter name=^run-") [ ! -e /run/units/run-worker ] || echo 1 ;;
"network ls --quiet --filter name=^octoport-wallet$" | "network create "* | "network inspect octoport-wallet "*) ;;
*) echo "unexpected: $*"; exit 1 ;;
esac
"""

# The image has no ACL tools. A real entry for octologin shows as mode 0710 too, seen on Amazon Linux 2023.
SETFACL = r"""#!/bin/bash
[ "$*" = "-m u:octologin:x /srv/lpmm" ] || { echo "unexpected: $*"; exit 1; }
chgrp octologin /srv/lpmm; chmod 0710 /srv/lpmm
"""

PREPARE = r"""
set -eu
useradd --uid 990 --home-dir /srv/lpmm --shell /bin/bash lpmm
useradd --uid 991 --no-create-home octologin
install -d /opt/octoport /opt/stand-in /run/units /work
install -d -o 65532 -g 65532 -m 0700 /etc/octoport/platform-api /etc/octoport/ops-api /etc/octoport/worker
echo mixed > /run/units/octo-pg.killmode
chown lpmm:lpmm /srv/lpmm
chmod 0700 /srv/lpmm
"""


def blocks():
    found = BLOCK.findall((SEOUL / "README.md").read_text(encoding="utf-8"))
    require([name for name, _, _ in found] == NAMES, "README 的命令段缺失、重复或顺序不符")
    return {name: (user, text) for name, user, text in found}


def docker(*args, check=True, **options):
    done = subprocess.run(["docker", *map(str, args)], capture_output=True, text=True, **options)
    require(not check or done.returncode == 0, f"docker {args[0]} 失败 {done.stderr[-400:]}")
    return done


def inside(user, text, *, path="", limit=900, **variables):
    # A block is a file of its own, as the README asks for. One that hangs ends with code 124.
    env = [part for k, v in variables.items() for part in ("-e", f"{k}={v}")]
    return docker("exec", "-i", "-u", user, "-e", f"PATH={path}{TOOLS}", "-e", f"LIMIT={limit}", *env, HOST, "bash", "-c",
                  # The image sets PG variables, which no node has and lpmm refuses.
                  'unset PGDATA PG_MAJOR PG_VERSION PG_SHA256; f=$(mktemp); cat > "$f"; code=0; timeout -k 5 ${LIMIT} bash "$f" </dev/null || code=$?; rm "$f"; exit $code', input=text, check=False)


def must(user, text, **variables):
    done = inside(user, text, **variables)
    require(done.returncode == 0, "准备或核对失败 " + (done.stdout + done.stderr)[-900:])
    return done.stdout.strip()


# While the database runs, its own files move. Then its rows are compared.
STATE = r"""
set -eu
cd /
places="srv/lpmm etc/octoport"
[ ! -d var/lib/octoport-compare ] || places="$places var/lib/octoport-compare"
if [ -e srv/lpmm/data/postmaster.pid ] && kill -0 "$(head -n 1 srv/lpmm/data/postmaster.pid)" 2>/dev/null; then
  runuser -u lpmm -- pg_dump -h /srv/lpmm -p 59871 -U lpmm_test postgres | grep -v '^\\\(un\)\?restrict ' | sha256sum
  sha256sum srv/lpmm/data/*.conf
  hide='srv/lpmm/data/*'
else
  hide=none
fi
find $places ! -path "$hide" ! -name server.log ! -name '.s.PGSQL.*' ! -path srv/lpmm -printf '%p %y %U %m\n' | sort
find $places ! -path "$hide" ! -name server.log -type f -print0 | sort -z | xargs -0 sha256sum
"""


class Steps:
    def __init__(self):
        self.blocks = blocks()

    def run(self, name, **variables):
        user, text = self.blocks[name]
        done = inside(user, text, **variables)
        require(done.returncode == 0, f"{name} 应当成功 " + (done.stdout + done.stderr)[-900:])
        print(f"{name} 通过", flush=True)
        return done.stdout

    def fails(self, name, label, says, verb="失败", **variables):
        """The block fails with the reason and the next step."""
        user, text = self.blocks[name]
        done = inside(user, text, **variables)
        output = done.stdout + done.stderr
        require(done.returncode not in (124, 137), f"{name} 在{label}时没有在限定时间内结束")
        require(done.returncode != 0, f"{name} 在{label}时没有失败")
        require(says in output, f"{name} 在{label}时没有说明原因与下一步 {output[-900:]}")
        print(f"{name} {verb}：{label}", flush=True)
        return output

    def refuse(self, name, label, says, **variables):
        """It also leaves every file, or every row, as it was."""
        before = must("root", STATE)
        output = self.fails(name, label, says, verb="拒绝", **variables)
        require(must("root", STATE) == before, f"{name} 在{label}时改动了数据")
        return output

    def empty(self, name, *required, **others):
        for key in required:
            rest = {k: v for k, v in others.items() if k != key}
            self.refuse(name, f"{key} 为空", f" {key}: ", **rest, **{key: ""})
            self.refuse(name, f"{key} 未设置", f" {key}: ", **rest)


def binary(work):
    source = ROOT / "backend"
    arch = docker("version", "--format", "{{.Server.Arch}}").stdout.strip()
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-o", work / "new", "./cmd/lpmm"], cwd=source,
                   env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch}, check=True)
    (work / "new").chmod(0o755)
    return len(list((source / "db/migrations").glob("*.sql")))


@contextmanager
def node(work):
    """A stand-in for the node."""
    for kind, name in (("container", HOST), ("container", CLIENT), ("volume", VOLUME), *(("network", name) for name in NETWORKS)):
        require(docker(kind, "inspect", name, check=False).returncode, f"{name} 已存在，请先核对并删除")
    try:
        docker("volume", "create", VOLUME)
        for name, prefix in NETWORKS.items():
            docker("network", "create", "--internal", "--subnet", prefix + ".0/24", "--gateway", prefix + ".254", name)
        docker("run", "-d", "--init", "--name", HOST, "--network", "lpmm-steps-24", "--ip", "172.28.24.1",
               "--tmpfs", "/srv/lpmm:size=1500m", "--mount", f"type=volume,src={VOLUME},dst=/etc/octoport",
               "--entrypoint=sleep", POSTGRES, "infinity")
        for name, prefix in list(NETWORKS.items())[1:]:
            docker("network", "connect", "--ip", prefix + ".1", name, HOST)
        must("root", PREPARE)
        for path, target in ((work / "new", "/work/new"), (SEOUL / "access/install.sql", "/opt/octoport/install.sql")):
            docker("cp", path, f"{HOST}:{target}")
        for name, text in (("systemctl", SYSTEMCTL), ("nomad", NOMAD), ("docker", DOCKER), ("setfacl", SETFACL)):
            must("root", f"cat > /opt/stand-in/{name} <<'END'\n{text}END\nchmod 0755 /opt/stand-in/{name}")
        must("root", "chmod 0755 /work/new; chmod 0644 /opt/octoport/install.sql")
        yield
    finally:
        for name in (CLIENT, HOST):
            docker("rm", "--force", "--volumes", name, check=False)
        for name in NETWORKS:
            docker("network", "rm", name, check=False)
        docker("volume", "rm", VOLUME, check=False)


def certificates(steps):
    must("root", """set -eu
install -d -m 0700 /work/ca
cd /work/ca
openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=steps check" -addext basicConstraints=critical,CA:TRUE \
  -keyout ca.key -out ca 2>/dev/null""")
    text = steps.blocks["W1"][1]
    given = {"CA": "/work/ca", "CLIENT_CA": "/work/ca", "PG_IPS": "172.28.20.1 172.28.21.1 172.28.22.1", "OUT": "/work/pki"}
    steps.blocks["W1"] = ("root", text)
    steps.empty("W1", "CA", "CLIENT_CA", "PG_IPS", "OUT", **given)
    steps.refuse("W1", "签发目录没有私钥", "缺少 ca", **{**given, "CA": "/work"})
    steps.run("W1", **given)
    steps.refuse("W1", "输出目录已存在", "换一个新的输出目录", **given)
    for path, check in (("pg/crt", "-checkip 172.28.24.1"), ("pg/crt", "-checkip 172.28.21.1"), ("wallet-api/crt", "-checkip 172.28.24.21"),
                        ("wallet-site/crt", "-checkhost wallet.localhost")):
        require("does match" in must("root", f"openssl x509 -in /work/pki/{path} -noout {check}"), f"{path} 的 SAN 不符")
    must("root", """set -eu
install -d -o lpmm /work/first
install -o lpmm -m 0600 /work/pki/pg/crt /srv/lpmm/postgres.crt
install -o lpmm -m 0600 /work/pki/pg/key /srv/lpmm/postgres.key
install -o lpmm -m 0600 /work/ca/ca /srv/lpmm/clients.crt
chown -R lpmm /work/pki /work/ca""")


SUSPEND = "kill -STOP $(head -n 1 /srv/lpmm/data/postmaster.pid)"
CONTROL = "LC_ALL=C pg_controldata /srv/lpmm/data | sed -n 's/^Database cluster state: *//p'"
RUNNING = "grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true"
SQL = "psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres"


def tool(name, text):
    """A tool that goes wrong. It is found first with path=/work/<name>:."""
    must("root", f"install -d /work/{name}; cat > /work/{name}/{name.split('-')[0]} <<'END'\n#!/bin/bash\n{text}\nEND\nchmod -R 0755 /work/{name}")
    return f"/work/{name}:"


def busy(mode, container=True):
    # Between two restarts of a crashing task there is no container and the allocation is pending.
    must("root", f"echo {mode} > /run/units/nomad-mode; echo {'pending' if mode == 'crashing' else 'running'} > /run/units/alloc"
                 f"{'; touch /run/units/run-worker' if container else ''}; systemctl start octo-edge octo-login octo-metrics")


def running():
    return must("root", "cd /run/units; ls -d octo-edge octo-login octo-metrics run-worker alloc 2>/dev/null || true").split()


def stopping(steps):
    """U2 stops all it can, whatever else is broken, and says what is left."""
    fast = tool("sleep", "exit 0")
    for mode, says in (("down", "Nomad 没有接受停止命令"), ("stuck", "仍有业务容器或未结束的分配")):
        busy(mode)
        steps.fails("U2", f"Nomad 状态为 {mode}", says, path=fast)
        require(running() == ["alloc", "run-worker"], "U2 没有停下其余各项")
    # Suspended, not dead: nothing fails by itself. The other services stop all the same.
    for mode, says in (("hung", "Nomad 没有接受停止命令，或 30 秒内没有应答"), ("mute", "无法确认已停：nomad"), ("docker", "无法确认已停：docker")):
        busy(mode)
        must("root", "echo ps > /run/units/docker-hung" if mode == "docker" else "true")
        output = steps.fails("U2", {"hung": "Nomad 被挂起", "mute": "Nomad 停止后被挂起", "docker": "docker 被挂起"}[mode], says, limit=90)
        require("业务连接为 0" in output and not {"octo-edge", "octo-login", "octo-metrics"} & set(running()), "没有应答时 U2 没有停下并核对其余各项")
        must("root", "rm -f /run/units/docker-hung /run/units/alloc /run/units/run-worker")
    for command, says in (("network ls", "docker 报错，或 15 秒内没有应答"), ("network create", "建网失败，或 60 秒内没有应答"),
                          ("network inspect", "网络已建但读不到配置")):
        must("root", f"echo {command} > /run/units/docker-hung")
        steps.fails("W3", f"docker {command} 被挂起", says, limit=90)
    must("root", "rm /run/units/docker-hung")
    busy("healthy")
    must("root", "touch /run/units/octo-login.stuck")
    steps.fails("U2", "登录服务停不下", "octo-login 仍为 active")
    require(running() == ["octo-login"], "登录服务停不下时 U2 没有停其余各项")
    must("root", "rm /run/units/octo-login.stuck")
    # An old command would have stopped here with exit code 1.
    require(must("root", "nomad job stop octoport-test >/dev/null || echo $?; echo deploying > /run/units/nomad-mode; "
                         "nomad job stop octoport-test >/dev/null || echo $?") == "1", "Nomad 替身的退出码不符")
    # The variable of the operator points elsewhere. The job has to stop all the same.
    for mode, container in (("deploying", True), ("deploying", False), ("crashing", False)):
        busy(mode, container)
        require("业务连接为 0" in steps.run("U2", NOMAD_NAMESPACE="other"), "U2 没有核对连接")
        require(running() == [], f"Nomad 状态为 {mode} 时 U2 提前结束")
    # No such job: the wrong node, a weak token, or really nothing there.
    busy("absent", False)
    must("root", "rm /run/units/alloc")
    for given in ({}, {"JOB_ABSENT": ""}, {"JOB_ABSENT": "yes"}):
        output = steps.fails("U2", f"Nomad 查无作业，{given or '没有确认'}", "再以 JOB_ABSENT=confirmed 重跑 U2", **given)
        require("业务进程已全部停止" not in output and running() == [], "Nomad 查无作业时 U2 报告已停，或没有停下其余各项")
    require("操作者已确认" in steps.run("U2", JOB_ABSENT="confirmed"), "U2 没有写明查无作业")
    busy("absent")
    steps.fails("U2", "已确认查无作业但仍有业务容器", "仍有业务容器", path=fast, JOB_ABSENT="confirmed")
    must("root", "rm /run/units/alloc /run/units/run-worker")
    busy("down", False)
    steps.fails("U2", "Nomad 连不上，确认变量不起作用", "Nomad 没有接受停止命令", path=fast, JOB_ABSENT="confirmed")
    must("root", "rm /run/units/alloc")
    busy("deploying")
    steps.run("U2")
    must("lpmm", f"nohup {SQL} -c 'SELECT pg_sleep(600)' >/dev/null 2>&1 & sleep 1")
    steps.fails("U2", "还有业务连接", "还有 1 个数据库连接", path=fast)
    must("lpmm", f"{SQL} -c \"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep%' AND pid <> pg_backend_pid()\"")
    steps.fails("U2", "主库在运行但读不到", "主库仍在运行但读不到", path=tool("psql", "exit 2"))
    frozen(steps)


def frozen(steps):
    """The database takes connections and never answers. No block may wait for ever."""
    before = must("root", STATE)
    says = (("U2", "主库仍在运行但读不到", {}), ("W5", "读不到主库，或 15 秒内没有应答", {"WHO": "operator"}))
    must("root", SUSPEND)
    try:
        for name, text, given in says:
            steps.fails(name, "主库进程被挂起", text, limit=40, **given)
    finally:
        must("root", "kill -CONT $(head -n 1 /srv/lpmm/data/postmaster.pid)")
    # The same when the connection is up and the answer never comes.
    hang = tool("psql-hang", "exec /usr/bin/sleep 600")
    for name, text, given in says:
        steps.fails(name, "查询没有应答", text, limit=40, path=hang, **given)
    require(must("root", STATE) == before, "主库没有应答时改动了数据")


def refused(steps, given):
    """N1 has not touched anything yet."""
    steps.empty("N1", "MARKET", "NEW", "SERVER_CA", **given)
    steps.refuse("N1", "MARKET 无效", "填 multi 或 testnet", **{**given, "MARKET": "kraken"})
    steps.refuse("N1", "没有测试网授权文件", "先放好测试网授权文件", **{**given, "MARKET": "testnet"})
    steps.refuse("N1", "没有新程序", "改用发布包中 backend 程序", **{**given, "NEW": "/work/none"})
    steps.refuse("N1", "SERVER_CA 不存在", "先完成清单第 11 条", **{**given, "SERVER_CA": "/work/none"})
    # Certificates: SAN, key, purpose, dates and issuer.
    must("root", """set -eu
cd /work/first
openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=steps check" -addext basicConstraints=critical,CA:TRUE -keyout other.key -out other 2>/dev/null
openssl req -new -newkey rsa:2048 -nodes -subj /CN=octo-pg -keyout key -out csr 2>/dev/null
all=IP:172.28.20.1,IP:172.28.21.1,IP:172.28.22.1,IP:172.28.24.1
sign() { # name purpose san issuer dates
  printf 'extendedKeyUsage=%s\\nsubjectAltName=%s\\n' "$2" "$3" > ext
  openssl x509 -req -in csr -CA "$4" -CAkey "$4.key" -set_serial 9 $5 -extfile ext -out "$1" 2>/dev/null
}
sign narrow serverAuth "${all%,*}" /work/ca/ca "-days 90"
sign client clientAuth "$all" /work/ca/ca "-days 90"
sign short serverAuth "$all" /work/ca/ca "-days 29"
sign expired serverAuth "$all" /work/ca/ca "-not_before 20250101000000Z -not_after 20250201000000Z"
sign foreign serverAuth "$all" other "-days 90"
chown -R lpmm /work/first""")
    put = "install -m 0600 /work/%s /srv/lpmm/postgres.crt && install -m 0600 /work/%s /srv/lpmm/postgres.key"
    for name, label, says in (("narrow", "主库证书没有钱包网关地址", "主库证书没有 172.28.24.1"), ("client", "证书用途不是服务端", "不能由 SERVER_CA 验证"),
                              ("foreign", "证书由别的 CA 签发", "不能由 SERVER_CA 验证"), ("expired", "证书已过期", "不能由 SERVER_CA 验证"),
                              ("short", "证书 29 天后到期", "30 天内到期")):
        must("lpmm", put % (f"first/{name}", "first/key"))
        steps.refuse("N1", label, says, **given)
    must("lpmm", put % ("pki/pg/crt", "first/key"))
    steps.refuse("N1", "证书与私钥不配对", "不配对", **given)
    must("lpmm", put % ("pki/pg/crt", "pki/pg/key"))


def build(steps, given, count):
    """N1 and N2. Returns where the data of before went."""
    output = steps.run("N1", **given)
    require(f"迁移 {count} 个" in output and not must("root", RUNNING), "迁移数不符，或 N1 之后主库还在运行")
    steps.run("N2")
    facts = must("lpmm", f"{SQL} -c 'SELECT count(*) FROM lpmm_runtime_versions; SHOW listen_addresses; SHOW ssl; SELECT count(*) FROM seoul_login.accounts'")
    require(facts == f"{count}\n172.28.20.1,172.28.21.1,172.28.22.1,172.28.24.1\non\n5", "新库的版本、监听或账号不符 " + facts)
    # Nobody but the three local users gets in, and none of them as somebody else.
    for user, role, allowed in (("lpmm", "lpmm_app", True), ("octologin", "octologin", True), ("octologin", "lpmm_test", False),
                                ("octologin", "lpmm_app", False), ("lpmm", "octologin", False)):
        done = inside(user, f"psql -X -qAt -h /srv/lpmm -p 59871 -U {role} -d postgres -c 'SELECT 1'")
        require((done.returncode == 0) == allowed, f"{user} 以 {role} 连接主库的结果不符")
    must("root", """set -eu
for role in platform-api ops-api worker; do cmp /srv/lpmm/keys.json /etc/octoport/$role/keys.json; done
[ "$(stat -c '%a %U' /etc/octo-login/auth) $(stat -c %s /etc/octo-login/auth)" = "400 octologin 32" ]
grep -qF "$(base64 -w 0 /etc/octo-login/auth)" /srv/lpmm/keys.json""")
    return re.search(r"/srv/lpmm/old-\S+Z", output)[0]


def rebuild(steps, given, count):
    """The answer to every failure. What was there before is moved and never written to."""
    before, keys = content("/srv/lpmm/data"), must("root", "sha256sum < /srv/lpmm/keys.json")
    still = tool("date", 'case "$*" in *%Y*) echo 20260101T000000Z ;; *) exec /usr/bin/date "$@" ;; esac')
    must("lpmm", "mkdir /srv/lpmm/old-20260101T000000Z")
    steps.refuse("N1", "留存目录已存在", "等一秒后重跑", path=still, **given)
    # A program that is not the one of this release, and one that dies half way.
    must("root", "printf '#!/bin/sh\\nexit 1\\n' > /work/broken; printf '#!/bin/sh\\ncase \"$*\" in *seed*) exit 1 ;; esac\\nexec /work/new \"$@\"\\n' > /work/half; chmod 0755 /work/broken /work/half")
    output = steps.fails("N1", "迁移失败", "直接重跑 N1", **{**given, "NEW": "/work/broken"})
    old = re.search(r"/srv/lpmm/old-\S+Z", output)[0]
    require(not must("root", RUNNING), "N1 失败后主库还在运行")
    steps.fails("N2", "新库没有建成", "先完成 N1")
    must("root", "sleep 1")
    steps.fails("N1", "初始数据失败", "直接重跑 N1", **{**given, "NEW": "/work/half"})
    require(not must("root", RUNNING), "N1 失败后主库还在运行")
    must("root", "sleep 1")
    build(steps, given, count)
    require(content(old + "/data") == before and must("root", f"sha256sum < {old}/keys.json") == keys, "旧数据没有原样留存")
    require(must("root", "sha256sum < /srv/lpmm/keys.json") != keys, "新库沿用了旧密钥")
    steps.run("N2")
    must("root", "cmp /srv/lpmm/keys.json /etc/octoport/wallet-api/keys.json")
    must("root", "rm /etc/octoport/worker/keys.json; mv /etc/octoport/worker /etc/octoport/away")
    steps.fails("N2", "缺少只读目录", "先完成「节点配置」第 4 步")
    must("root", "mv /etc/octoport/away /etc/octoport/worker")
    steps.run("N2")


def content(path):
    return must("root", f"cd {path} && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum")


def wallet(steps):
    given = {"SRC": "/work/pki"}
    steps.empty("W2", "SRC")
    steps.refuse("W2", "证书不全", "重新传送", SRC="/work/ca")
    must("root", "install -d /etc/octoport/wallet-site; touch /etc/octoport/wallet-site/crt")
    steps.refuse("W2", "目标目录已有内容", "已有内容", **given)
    must("root", "rm /etc/octoport/wallet-site/crt")
    steps.run("W2", **given)
    steps.refuse("W2", "重复执行", "跳过 W2", **given)
    listing = must("root", "cd /etc/octoport && find ./wallet-api ./wallet-site -printf '%p %U:%G %m\\n' | sort")
    expected = sorted(["./wallet-api 65532:65532 700", "./wallet-site 65532:65532 700",
                       *(f"./wallet-api/{n} 65532:65532 600" for n in ("ca", "client.crt", "client.key", "crt", "db", "key", "keys.json")),
                       *(f"./wallet-site/{n} 65532:65532 600" for n in ("ca", "crt", "key"))])
    require(sorted(listing.splitlines()) == expected, "只读目录的内容或权限不符 " + listing)


def connects(work, address, allowed):
    """The wallet API with the directory W2 filled, mounted as the job mounts it."""
    docker("run", "-d", "--name", CLIENT, "--network", "lpmm-steps-24", "--ip", address, "--user", "65532:65532", "--read-only",
           "--cap-drop=ALL", "--security-opt=no-new-privileges", "--mount", f"type=bind,src={work / 'new'},dst=/lpmm,readonly",
           "--mount", f"type=volume,src={VOLUME},dst=/srv/lpmm,volume-subpath=wallet-api,readonly", "--entrypoint=/usr/bin/env", POSTGRES,
           "-i", "/lpmm", "--runtime", "/srv/lpmm", "--database-file", "/srv/lpmm/db", "--action", "wallet", "--wallet", f"{address}:8082",
           "--wallet-origin", "https://wallet.localhost:15175", "--wallet-proxy", "172.28.24.31")
    try:
        for _ in range(60):
            time.sleep(0.5)
            state = docker("inspect", "--format", "{{.State.Running}} {{.State.ExitCode}}", CLIENT).stdout.strip()
            answer = inside("root", f"""printf 'GET /wallet/healthz HTTP/1.1\\r\\nHost: wallet.localhost:15175\\r\\nConnection: close\\r\\n\\r\\n' |
  timeout 5 openssl s_client -quiet -connect {address}:8082 -CAfile /work/ca/ca -verify_return_error -verify_ip {address} 2>/dev/null""").stdout
            if answer.startswith("HTTP/1.1 200") or not state.startswith("true"):
                break
        require((state == "true 0" and answer.startswith("HTTP/1.1 200")) if allowed else state == "false 1",
                f"{address} 连接主库的结果不符 {state}")
        print(f"钱包 API 从 {address} {'连上主库并应答 200' if allowed else '被 HBA 拒绝，未启动'}", flush=True)
    finally:
        docker("rm", "--force", "--volumes", CLIENT, check=False)


def switches(steps):
    if must("lpmm", f"{SQL} -c \"SELECT to_regclass('public.wallet_controls') IS NOT NULL\"") != "t":
        steps.refuse("W5", "当前版本没有停发开关表", "跳过 W5", WHO="operator")
        return
    steps.empty("W5", "WHO")
    steps.run("W5", WHO="operator")
    rows = must("lpmm", f"{SQL} -c 'SELECT control,version,halted,changed_by FROM wallet_control_events ORDER BY 1'")
    require(rows == "PAYOUT|1|t|operator\nWITHDRAWAL|1|t|operator", "停发开关或历史不符")
    steps.refuse("W5", "重复执行", "不重复写入", WHO="operator")


# How the database ends when its main process never reacts. With "late" a session still commits
# after the checkpointer wrote the shutdown checkpoint, which is what an old unit file allowed.
CUT = r"""set -eu
data=/srv/lpmm/data
main=$(head -n 1 $data/postmaster.pid)
others=$(awk -v main="$main" '$4 == main { print $1 }' /proc/[0-9]*/stat 2>/dev/null)
coproc S { exec runuser -u lpmm -- psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres; }
commit() { echo "INSERT INTO late VALUES ($1) RETURNING x;" >&"${S[1]}"; read -r -t 30 answer <&"${S[0]}"; [ "$answer" = "$1" ]; }
echo "CREATE TABLE IF NOT EXISTS late (x integer);" >&"${S[1]}"
commit 1
for pid in $others; do
  case "$(tr '\0' ' ' < /proc/$pid/cmdline)" in *checkpointer*) checkpointer=$pid ;; esac
done
kill -STOP "$main"
kill -INT "$checkpointer"
for _ in $(seq 100); do
  [ "$(LC_ALL=C pg_controldata $data | sed -n 's/^Database cluster state: *//p')" != "shut down" ] || break
  /usr/bin/sleep 0.1
done
if [ "$MODE" = late ]; then commit 2; fi
kill -KILL "$main" $(awk -v main="$main" '$4 == main { print $1 }' /proc/[0-9]*/stat 2>/dev/null)
rm /run/units/octo-pg
for _ in $(seq 100); do grep -lqx postgres /proc/[0-9]*/comm 2>/dev/null || exit 0; /usr/bin/sleep 0.1; done
exit 1
"""


def killed(steps):
    """The database did not stop by itself. U4 says what the log holds."""
    recovers = "让它重放日志，再执行 U4"
    must("root", "echo control-group > /run/units/octo-pg.killmode")
    steps.refuse("U4", "单元缺 KillMode=mixed", "换上新单元后重跑 U4")
    must("root", "echo mixed > /run/units/octo-pg.killmode; " + SUSPEND)
    steps.run("U4")
    # A killed block leaves a database that systemd does not know.
    must("lpmm", "pg_ctl -w -D /srv/lpmm/data -l /srv/lpmm/server.log start")
    steps.fails("U4", "留有不归 systemd 管的主库", "pg_ctl -w -D <数据目录> -m fast stop")
    must("lpmm", "pg_ctl -w -D /srv/lpmm/data -m fast stop")
    must("root", "systemctl start octo-pg; kill -KILL $(grep -lx postgres /proc/[0-9]*/comm | cut -d/ -f3); rm /run/units/octo-pg")
    for label, change in (("主库崩溃过", "true"), ("主库崩溃过且 pid 文件已删除", "rm /srv/lpmm/data/postmaster.pid")):
        must("root", change)
        steps.refuse("U4", label, recovers)
    must("root", "systemctl start octo-pg")
    steps.run("U4")
    must("root", "systemctl start octo-pg; touch /run/units/octo-pg.deaf")
    steps.fails("U4", "主库到时限后被强制结束", recovers)
    must("root", "rm /run/units/octo-pg.deaf; systemctl start octo-pg")
    must("root", CUT, MODE="idle")
    require(must("root", CONTROL + "; ls /srv/lpmm/data/postmaster.pid").startswith("shut down"), "没有重现空闲时被强制结束")
    steps.run("U4")
    must("root", "systemctl start octo-pg")
    must("root", CUT, MODE="late")
    require(must("root", CONTROL) == "shut down", "没有重现关闭检查点之后的提交")
    steps.refuse("U4", "关闭检查点之后还有提交", "最新检查点之后却还有日志")
    must("root", "mv /srv/lpmm/data/pg_wal /srv/lpmm/away")
    steps.refuse("U4", "日志目录不可读", "无法判断停库是否干净")
    must("root", "mv /srv/lpmm/away /srv/lpmm/data/pg_wal")


def network(steps):
    # This one is for the real Docker client.
    absent = ["docker", "network", "inspect", "octoport-wallet"]
    require(subprocess.run(absent, capture_output=True).returncode, "本机已有 octoport-wallet 网络")
    text = steps.blocks["W3"][1]
    try:
        first = subprocess.run(["bash", "-c", text], capture_output=True, text=True)
        require(first.returncode == 0 and first.stdout.splitlines()[-1].startswith("true ") and '"Gateway":"172.28.24.1"' in first.stdout,
                "W3 应当成功 " + first.stderr[-300:])
        again = subprocess.run(["bash", "-c", text], capture_output=True, text=True)
        require(again.returncode != 0 and "停止：网络已存在" in again.stderr, "W3 重复执行时没有拒绝")
        print("W3 通过，重复执行被拒绝", flush=True)
    finally:
        docker("network", "rm", "octoport-wallet", check=False)


def main():
    argparse.ArgumentParser(description=__doc__).parse_args()
    steps = Steps()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-steps-", dir="/tmp") as directory:
        work = Path(directory).resolve()
        count = binary(work)
        network(steps)
        with node(work):
            certificates(steps)
            given = {"MARKET": "multi", "NEW": "/work/new", "SERVER_CA": "/work/ca/ca"}
            refused(steps, given)
            build(steps, given, count)
            steps.refuse("N1", "主库未停", "执行 U2 与 U4", **given)
            stopping(steps)
            wallet(steps)
            connects(work, "172.28.24.21", True)
            connects(work, "172.28.24.22", False)
            switches(steps)
            killed(steps)
            rebuild(steps, given, count)
            connects(work, "172.28.24.21", True)
    print(f"通过　README 的 {len(NAMES)} 段命令均按原文执行，迁移 {count} 个", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, subprocess.CalledProcessError) as error:
        sys.exit(f"失败　{error}")

"""Run the command blocks of the Seoul README, word for word, in throwaway containers.

The blocks run with their real paths and users against a fresh PostgreSQL 19
cluster. Only systemd, Nomad and the Docker client of the node are stand-ins.
Every refusal is checked together with the data it must not touch. Nothing is
deployed and no host outside Docker is contacted.
"""
import argparse
from contextlib import contextmanager
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import time

SEOUL = Path(__file__).resolve().parent
ROOT = SEOUL.parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
from local_demo import LocalError, require  # noqa: E402

POSTGRES = re.search(r"^image=(\S+)$", (SEOUL / "access/ci.sh").read_text(), re.M)[1]
BLOCK = re.compile(r"^\*\*([UWR]\d) [^\n]*?（(root|lpmm|隔离端)[^\n]*\n\n(?:[^\n]+\n\n)*?```sh\n(.*?)^```$", re.M | re.S)
NAMES = ["U1", "U2", "U3", "U4", "U5", "U6", "U7", "U8", "R1", "R2", "R3", "R4", "W1", "W2", "W3", "W4", "W5"]
HOST, CLIENT, NETWORK, VOLUME = "lpmm-steps-host", "lpmm-steps-client", "lpmm-steps", "lpmm-steps-etc"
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
    [ "$unit" != octo-pg ] || su lpmm -s /bin/bash -c "PATH=$PATH pg_ctl -w -D /srv/lpmm/data -l /srv/lpmm/server.log start" >/dev/null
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

PREPARE = r"""
set -eu
useradd --uid 990 --home-dir /srv/lpmm --shell /bin/bash lpmm
install -d /opt/octoport /opt/stand-in /run/units /etc/octoport /work
echo mixed > /run/units/octo-pg.killmode
chown lpmm:lpmm /srv/lpmm
chmod 0700 /srv/lpmm
"""
INSTALL = r"""
set -eu
umask 077
cd /srv/lpmm
initdb -D data --encoding=UTF8 --locale=C -U lpmm_test --auth-local=trust --auth-host=reject >/dev/null
cat >> data/postgresql.conf <<END
listen_addresses = ''
port = 59871
unix_socket_directories = '/srv/lpmm'
unix_socket_permissions = 0700
lpmm.runtime = '/srv/lpmm'
END
pg_ctl -w -D data -l server.log start >/dev/null
/work/old --runtime /srv/lpmm --action migrate
/work/old --runtime /srv/lpmm --action seed
psql -X -q -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -f /work/install.sql
pg_ctl -w -D data -m fast stop >/dev/null
cp /work/pki/pg/crt postgres.crt
cp /work/pki/pg/key postgres.key
cp /work/ca/ca clients.crt
cat >> data/postgresql.conf <<END
listen_addresses = '127.0.0.1'
ssl = on
ssl_cert_file = '/srv/lpmm/postgres.crt'
ssl_key_file = '/srv/lpmm/postgres.key'
ssl_ca_file = '/srv/lpmm/clients.crt'
ssl_min_protocol_version = 'TLSv1.3'
END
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
  psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -f /opt/octoport/backup_check.sql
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

    def leftover(self, name, label, says, **variables):
        """The block refuses to run over its own leftovers. Follow what it says."""
        output = self.refuse(name, label, says, **variables)
        must("lpmm", re.search(r"执行 (mv \S+ \S+) 后重跑", output)[1])


def binary(work, target, commit=None):
    source = ROOT / "backend"
    if commit:
        archive = subprocess.run(["git", "archive", commit, "backend"], cwd=ROOT, check=True, stdout=subprocess.PIPE).stdout
        with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
            tar.extractall(work / (target + "-src"), filter="data")
        source = work / (target + "-src/backend")
    arch = docker("version", "--format", "{{.Server.Arch}}").stdout.strip()
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-o", work / target, "./cmd/lpmm"], cwd=source,
                   env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch}, check=True)
    return len(list((source / "db/migrations").glob("*.sql")))


@contextmanager
def node(work):
    """A stand-in for the node. It owns the gateway address of the wallet network."""
    for kind, name in (("container", HOST), ("container", CLIENT), ("volume", VOLUME), ("network", NETWORK)):
        require(docker(kind, "inspect", name, check=False).returncode, f"{name} 已存在，请先核对并删除")
    try:
        docker("volume", "create", VOLUME)
        docker("network", "create", "--internal", "--subnet", "172.28.24.0/24", "--gateway", "172.28.24.254", NETWORK)
        docker("run", "-d", "--init", "--name", HOST, "--network", NETWORK, "--ip", "172.28.24.1",
               "--tmpfs", "/srv/lpmm:size=1500m", "--mount", f"type=volume,src={VOLUME},dst=/etc/octoport",
               "--entrypoint=sleep", POSTGRES, "infinity")
        must("root", PREPARE)
        for path, target in ((work / "old", "/work/old"), (work / "new", "/work/new"), (SEOUL / "access/install.sql", "/work/install.sql"),
                             (SEOUL / "backup_check.sql", "/opt/octoport/backup_check.sql")):
            docker("cp", path, f"{HOST}:{target}")
        for name, text in (("systemctl", SYSTEMCTL), ("nomad", NOMAD), ("docker", DOCKER)):
            must("root", f"cat > /opt/stand-in/{name} <<'END'\n{text}END\nchmod 0755 /opt/stand-in/{name}")
        must("root", "chmod 0755 /work/old /work/new; chmod 0644 /work/install.sql /opt/octoport/backup_check.sql")
        yield
    finally:
        for name in (CLIENT, HOST):
            docker("rm", "--force", "--volumes", name, check=False)
        docker("network", "rm", NETWORK, check=False)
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
    # The installed certificate does not cover the wallet yet. That is a case of W4.
    must("root", "cp -a /work/pki /work/first; chown -R lpmm /work/pki /work/ca")


SUSPEND = "kill -STOP $(head -n 1 /srv/lpmm/data/postmaster.pid)"
CONTROL = "LC_ALL=C pg_controldata /srv/lpmm/data | sed -n 's/^Database cluster state: *//p'"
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
    steps.refuse("U3", "还有业务连接", "先执行 U2")
    must("lpmm", f"{SQL} -c \"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep%' AND pid <> pg_backend_pid()\"")
    steps.fails("U2", "主库在运行但读不到", "主库仍在运行但读不到", path=tool("psql", "exit 2"))
    frozen(steps)


def frozen(steps):
    """The database takes connections and never answers. No block may wait for ever."""
    must("root", "install -d -o lpmm -g lpmm -m 0700 /var/lib/octoport-compare")
    before = must("root", STATE)
    says = (("U2", "主库仍在运行但读不到", {}), ("U3", "读不到主库，或 15 秒内没有应答", {}), ("R1", "主库不可读时", {"PHASE": "upgraded"}),
            ("W5", "读不到主库，或 15 秒内没有应答", {"WHO": "operator"}))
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
    must("root", "rmdir /var/lib/octoport-compare")


def upgrade(steps, count, old):
    steps.run("U1")
    # Leave three times the size of the data. That is not enough.
    must("root", """set -eu
used=$(du -sk /srv/lpmm/data | cut -f1)
free=$(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }')
fallocate -l "$(((free - used * 3) * 1024))" /srv/lpmm/filler""")
    steps.refuse("U1", "剩余空间只有 3 倍", "空间不足，不要停写入")
    must("root", "rm /srv/lpmm/filler")

    must("root", "systemctl start octo-pg")
    stopping(steps)
    # A clock that stands still makes the next directory exist already.
    still = tool("date", "echo 20260101T000000Z")
    must("lpmm", "mkdir /srv/lpmm/backup-20260101T000000Z /srv/lpmm/isolated-20260101T000000Z")
    steps.refuse("U3", "备份目录已存在", "已存在", path=still)
    backup = re.search(r"^B=(/srv/lpmm/backup-\d{8}T\d{6}Z)$", steps.run("U3"), re.M)[1]

    given = {"B": backup}
    steps.empty("U5", "B")
    steps.refuse("U5", "主库未停", "执行 U4", **given)
    must("root", SUSPEND)
    steps.run("U4")
    steps.refuse("U3", "主库已停", "读不到主库")
    for wrong, label in (("/srv/lpmm", "B 不是备份目录"), ("/srv/lpmm/backup-none", "B 不存在")):
        for name, more in (("U5", {}), ("U6", {}), ("U7", {"NEW": "/work/new", "WANT": count}), ("R2", {}), ("R3", {})):
            steps.refuse(name, label, "改用 U3 打印的 B=", B=wrong, **more)
    steps.refuse("U5", "B 不是本次备份", "备份摘要不符", B="/srv/lpmm/backup-20260101T000000Z")
    steps.refuse("U6", "还没有冷备", "先执行 U5", **given)
    # Half a copy, then no space left.
    broken = tool("cp", 'mkdir "${@: -1}"; echo half > "${@: -1}/PG_VERSION"; echo "cp: No space left on device" >&2; exit 1')
    steps.fails("U5", "复制中断", "主库数据没有改动", path=broken, **given)
    steps.leftover("U5", "留有不完整的副本", "上次冷备中断", **given)
    steps.run("U5", **given)
    steps.refuse("U5", "冷备已存在", "接着执行 U6", **given)
    steps.empty("U6", "B")
    ready = {"B": backup, "NEW": "/work/new", "WANT": count}
    steps.refuse("U7", "还没有恢复核对", "先完成 U6", **ready)
    steps.fails("U6", "恢复中断", "U6 未完成，不得迁移", path=tool("pg_restore", "exit 1"), **given)
    require(must("root", "grep -lx postgres /proc/[0-9]*/comm 2>/dev/null || true") == "", "U6 失败后留下了临时实例")
    steps.leftover("U6", "留有上次的恢复目录", "恢复目录已存在", **given)
    steps.run("U6", **given)
    steps.refuse("U6", "恢复目录已存在", "接着执行 U7", **given)

    # What the volume looks like when the snapshot is taken.
    must("root", "cp -a /srv/lpmm /work/snapshot")
    failed_migration(steps, backup, count, old)
    must("root", "find /srv/lpmm -mindepth 1 -delete; cp -a /work/snapshot/. /srv/lpmm/")
    steps.empty("U7", "B", "NEW", "WANT", **ready)
    must("lpmm", f"echo changed >> {backup}/restore/dump/actual")
    steps.refuse("U7", "恢复核对不一致", "先完成 U6", **ready)
    must("lpmm", f"cp {backup}/expected {backup}/restore/dump/actual")
    must("root", "systemctl start octo-pg")
    steps.refuse("U7", "主库未停", "执行 U4", **ready)
    must("root", "systemctl stop octo-pg")
    steps.refuse("U7", "备份之后启动过主库", "从 U3 重做", **ready)
    must("root", "rm -r /srv/lpmm/data; cp -a /work/snapshot/data /srv/lpmm/data")
    steps.run("U7", **ready)
    require(must("root", "test ! -e /srv/lpmm/data/postmaster.pid && echo stopped") == "stopped", "U7 之后主库应已停止")
    steps.refuse("U7", "重复执行", "不要重试", **ready)
    return backup


def content(path):
    return must("root", f"cd {path} && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum")


def failed_migration(steps, backup, count, old):
    """U7 fails and nothing was published. The rollback starts with a stopped database."""
    given = {"B": backup}
    steps.fails("U7", "迁移失败", "不要重试", B=backup, NEW="/work/new", WANT=count + 1)
    steps.refuse("U7", "失败后重试", "不要重试", B=backup, NEW="/work/new", WANT=count)
    busy("deploying")
    require("主库已停" in steps.run("U2") and running() == [], "主库已停时 U2 没有停下全部服务")
    # A killed block leaves a database that systemd does not know.
    must("lpmm", "pg_ctl -w -D /srv/lpmm/data -l /srv/lpmm/server.log start")
    steps.fails("U4", "留有不归 systemd 管的主库", "pg_ctl -w -D <数据目录> -m fast stop")
    must("lpmm", "pg_ctl -w -D /srv/lpmm/data -m fast stop")
    steps.run("U4")

    migrated = content("/srv/lpmm/data")
    layout = "cd /srv/lpmm && ls -d data data.* isolated-* 2>/dev/null || true"
    before = must("root", layout).split()
    steps.fails("R2", "复制中断", "原数据仍在原位", path="/work/cp:", **given)
    require(content("/srv/lpmm/data") == migrated and must("root", layout).split() == sorted([*before, "data.copying"]), "复制失败后原数据不在原位")
    steps.leftover("R2", "留有不完整的副本", "上次复制中断", **given)
    before = must("root", layout).split()
    renames = 'if [ "$2" = %s ] && [ "$3" %s /srv/lpmm/data.restoring ]; then exit 1; fi; exec /usr/bin/mv "$@"'
    steps.fails("R2", "第一次改名中断", "从这里续做", path=tool("mv-first", renames % ("/srv/lpmm/data", "!=")), **given)
    require(content("/srv/lpmm/data") == migrated and must("root", layout).split() == sorted([*before, "data.restoring"]), "第一次改名失败后原数据不在原位")
    steps.fails("R2", "两次改名之间中断", "重跑 R2 续做", path=tool("mv-second", renames % ("/srv/lpmm/data.restoring", "!=")), **given)
    require("data" not in must("root", layout).split(), "没有停在两次改名之间")
    steps.refuse("U8", "data 不在原位", "先续做 R2")
    steps.refuse("R2", "续做时 B 不是上次的备份", "核对 B", B="/srv/lpmm/backup-20260101T000000Z")
    output = steps.run("R2", **given)
    require("续做" in output, "R2 没有从断点续做")
    isolated = re.search(r"/srv/lpmm/isolated-\S+", output)[0]
    require(content(isolated) == migrated and content("/srv/lpmm/data") == content(f"{backup}/data"), "续做后的数据不符")
    require("data.restoring" not in must("root", layout).split(), "续做后仍有残留")
    steps.refuse("R2", "已经换回", "直接执行 R3", **given)
    finish(steps, given, old)
    steps.run("U4")


def wallet(steps):
    given = {"SRC": "/work/pki"}
    steps.empty("W2", "SRC")
    steps.refuse("W2", "证书不全", "重新传送", SRC="/work/ca")
    must("root", "install -d /etc/octoport/wallet-site; touch /etc/octoport/wallet-site/crt")
    steps.refuse("W2", "目标目录已有内容", "已有内容", **given)
    must("root", "rm /etc/octoport/wallet-site/crt")
    steps.run("W2", **given)
    steps.refuse("W2", "重复执行", "跳过 W2", **given)
    listing = must("root", "cd /etc/octoport && find . -mindepth 1 -printf '%p %U:%G %m\\n' | sort")
    expected = sorted(["./wallet-api 65532:65532 700", "./wallet-site 65532:65532 700",
                       *(f"./wallet-api/{n} 65532:65532 600" for n in ("ca", "client.crt", "client.key", "crt", "db", "key", "keys.json")),
                       *(f"./wallet-site/{n} 65532:65532 600" for n in ("ca", "crt", "key"))])
    require(sorted(listing.splitlines()) == expected, "只读目录的内容或权限不符 " + listing)

    given = {"SERVER_CA": "/work/ca/ca"}
    # Certificates that must be refused before anything changes: SAN, key, purpose, dates and issuer.
    must("root", """set -eu
cd /work/first
openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=steps check" -addext basicConstraints=critical,CA:TRUE -keyout other.key -out other 2>/dev/null
openssl req -new -newkey rsa:2048 -nodes -subj /CN=octo-pg -keyout key -out csr 2>/dev/null
sign() { # name purpose san issuer dates
  printf 'extendedKeyUsage=%s\\nsubjectAltName=%s\\n' "$2" "$3" > ext
  openssl x509 -req -in csr -CA "$4" -CAkey "$4.key" -set_serial 9 $5 -extfile ext -out "$1" 2>/dev/null
}
sign narrow serverAuth IP:172.28.20.1 /work/ca/ca "-days 90"
sign client clientAuth IP:172.28.24.1 /work/ca/ca "-days 90"
sign short serverAuth IP:172.28.24.1 /work/ca/ca "-days 29"
sign expired serverAuth IP:172.28.24.1 /work/ca/ca "-not_before 20250101000000Z -not_after 20250201000000Z"
sign foreign serverAuth IP:172.28.24.1 other "-days 90"
chown -R lpmm /work/first""")
    steps.empty("W4", "SERVER_CA")
    steps.refuse("W4", "SERVER_CA 不存在", "填 CA 证书的绝对路径", SERVER_CA="/work/none")
    put = "install -m 0600 /work/%s /srv/lpmm/postgres.crt && install -m 0600 /work/%s /srv/lpmm/postgres.key"
    for name, label, says in (("narrow", "主库证书没有钱包网关地址", "主库证书没有 172.28.24.1"), ("client", "证书用途不是服务端", "不能由 SERVER_CA 验证"),
                              ("foreign", "证书由别的 CA 签发", "不能由 SERVER_CA 验证"), ("expired", "证书已过期", "不能由 SERVER_CA 验证"),
                              ("short", "证书 29 天后到期", "30 天内到期")):
        must("lpmm", put % (f"first/{name}", "first/key"))
        steps.refuse("W4", label, says, **given)
    must("lpmm", put % ("pki/pg/crt", "first/key"))
    steps.refuse("W4", "证书与私钥不配对", "不配对", **given)
    must("lpmm", put % ("pki/pg/crt", "pki/pg/key"))
    must("lpmm", "echo \"listen_addresses = '127.0.0.1,172.28.29.1'\" >> /srv/lpmm/data/postgresql.conf")
    steps.refuse("W4", "证书漏了现有的监听地址", "主库证书没有 172.28.29.1", **given)
    must("lpmm", "sed -i '$d' /srv/lpmm/data/postgresql.conf")
    for rule in ("host all all 0.0.0.0/0 reject", "host all all 0.0.0.0 0.0.0.0 reject", "host all all all reject", "host all all samenet reject",
                 "host all all samehost reject", "hostssl\tpostgres,other\tall\t172.28.0.0/16\treject", "hostnogssenc all +staff 172.28.24.0 255.255.255.0 reject",
                 "host all all ::/0 reject", "host all all .example.test reject", 'host "all" "all" "samenet" reject', "host sameuser all 172.28.24.21/32 reject",
                 "include extra.conf"):
        must("lpmm", f"cat >> /srv/lpmm/data/pg_hba.conf <<'END'\n{rule}\nEND")
        steps.refuse("W4", f"HBA 有「{rule}」", "放到它们之前", **given)
        must("lpmm", "sed -i '$d' /srv/lpmm/data/pg_hba.conf")
    # These never match the wallet. The API connects past them further down.
    must("lpmm", """cat >> /srv/lpmm/data/pg_hba.conf <<'END'
# host all all samenet reject
hostnossl all all 0.0.0.0/0 reject
host replication all 0.0.0.0/0 reject
host all someone 0.0.0.0/0 reject
host all all 172.28.23.0/24 reject
hostssl postgres lpmm_app 172.28.20.21/32 cert
host all all 172.28.21.0 255.255.255.0 reject
END""")
    must("lpmm", "echo \"listen_addresses = '*'\" >> /srv/lpmm/data/postgresql.auto.conf")
    steps.refuse("W4", "监听由 ALTER SYSTEM 设置", "ALTER SYSTEM", **given)
    must("lpmm", "sed -i '$d' /srv/lpmm/data/postgresql.auto.conf")
    steps.run("W4", **given)
    steps.refuse("W4", "重复执行", "接着执行 U8", **given)
    steps.run("U8")
    steps.refuse("W4", "主库未停", "执行 U4", **given)
    require(must("lpmm", f"{SQL} -c 'SHOW listen_addresses'") == "127.0.0.1,172.28.24.1", "监听地址不符")
    require(must("lpmm", f"{SQL} -c 'SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL'") == "0", "HBA 有错误行")


def connects(work, address, allowed):
    """The wallet API with the directory W2 filled, mounted as the job mounts it."""
    docker("run", "-d", "--name", CLIENT, "--network", NETWORK, "--ip", address, "--user", "65532:65532", "--read-only",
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


def rollback(steps, backup, old):
    given = {"B": backup}
    # The new job crashes, or its deployment never ends.
    for mode in ("crashing", "deploying"):
        busy(mode, mode == "deploying")
        require("业务连接为 0" in steps.run("U2") and running() == [], f"{mode} 时回滚没有停下全部服务")
    steps.refuse("R1", "目录未建", "先按「回滚」第 2 步", PHASE="upgraded")
    must("root", "install -d -o lpmm -g lpmm -m 0700 /var/lib/octoport-compare")
    steps.empty("R1", "PHASE")
    steps.refuse("R1", "PHASE 无效", "填 upgraded", PHASE="other")
    steps.run("R1", PHASE="upgraded")
    steps.refuse("R1", "已导出过", "不要重做", PHASE="upgraded")
    steps.empty("R2", "B")
    steps.refuse("R2", "主库未停", "执行 U4", **given)
    steps.refuse("R3", "主库未停", "执行 U4", **given)
    # Suspended before the rollback. It still stops cleanly, and R2 below goes on.
    must("root", SUSPEND)
    steps.run("U4")
    steps.refuse("R1", "主库不可读", "主库不可读时", PHASE="restored")
    must("lpmm", "mkdir /srv/lpmm/data.restoring")
    steps.refuse("R2", "可续做的副本与冷备不符", "不是同一时点", **given)
    must("lpmm", "rmdir /srv/lpmm/data.restoring")
    steps.refuse("R2", "隔离目录已存在", "已存在", path="/work/date:", **given)
    must("root", "fallocate -l \"$((($(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }') - 1024) * 1024))\" /srv/lpmm/filler")
    steps.refuse("R2", "空间不足", "先扩容", **given)
    must("root", "rm /srv/lpmm/filler")
    upgraded = content("/srv/lpmm/data")
    isolated = re.search(r"/srv/lpmm/isolated-\S+", steps.run("R2", **given))[0]
    require(content(isolated) == upgraded, "原数据没有原样保留")
    steps.empty("R3", "B")
    finish(steps, given, old)
    steps.run("R1", PHASE="restored")
    must("root", "diff -r /var/lib/octoport-compare/upgraded /var/lib/octoport-compare/restored")

    # The other way: a new volume from the snapshot. Nothing is renamed or copied.
    steps.run("U4")
    must("root", "find /srv/lpmm -mindepth 1 -delete; cp -a /work/snapshot/. /srv/lpmm/")
    finish(steps, given, old)
    steps.run("U4")

    # A restored copy that differs has to be noticed.
    steps.leftover("R3", "留有上次的核对结果", "已核对过", **given)
    must("root", "systemctl start octo-pg")
    must("lpmm", f"{SQL} -c \"SET session_replication_role=replica; UPDATE ledger_accounts SET balance=balance+1 WHERE id=(SELECT min(id) FROM ledger_accounts)\"")
    must("root", "systemctl stop octo-pg")
    steps.fails("R3", "一笔余额被改动", "恢复结果与升级前不一致", **given)
    killed(steps, given)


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


def killed(steps, given):
    """The database did not stop by itself. What the log holds decides whether it may start again."""
    recovers = "先执行 U8 让它恢复"
    must("root", "systemctl start octo-pg; echo control-group > /run/units/octo-pg.killmode")
    steps.refuse("U4", "单元缺 KillMode=mixed", "不要停库，不要重启主机")
    must("root", "echo mixed > /run/units/octo-pg.killmode; kill -KILL $(grep -lx postgres /proc/[0-9]*/comm | cut -d/ -f3); rm /run/units/octo-pg")
    # With or without the pid file. The blocks must not send the operator round in circles.
    for label, change in (("主库崩溃过", "true"), ("主库崩溃过且 pid 文件已删除", "rm /srv/lpmm/data/postmaster.pid")):
        must("root", change)
        for name in ("U4", "U5", "R3"):
            steps.refuse(name, label, recovers, **given)
    steps.run("U8")
    steps.run("U4")
    must("root", "systemctl start octo-pg; touch /run/units/octo-pg.deaf")
    steps.fails("U4", "主库到时限后被强制结束", recovers)
    must("root", "rm /run/units/octo-pg.deaf")
    steps.run("U8")
    must("root", CUT, MODE="idle")
    require(must("root", CONTROL + "; ls /srv/lpmm/data/postmaster.pid").startswith("shut down"), "没有重现空闲时被强制结束")
    steps.run("U4")
    must("root", "systemctl start octo-pg")
    must("root", CUT, MODE="late")
    require(must("root", CONTROL) == "shut down", "没有重现关闭检查点之后的提交")
    lost = "最新检查点之后却还有日志"
    ready = {**given, "NEW": "/work/new", "WANT": 1}
    for name, values in (("U4", {}), ("U5", given), ("U7", ready), ("U8", {}), ("R3", given), ("W4", {"SERVER_CA": "/work/ca/ca"})):
        steps.refuse(name, "关闭检查点之后还有提交", lost, **values)
    must("root", "rm /srv/lpmm/data/postmaster.pid")
    steps.refuse("U8", "同上且 pid 文件已删除", lost)
    must("root", "mv /srv/lpmm/data/pg_wal /srv/lpmm/away")
    steps.refuse("U4", "日志目录不可读", "无法判断停库是否干净")
    must("root", "mv /srv/lpmm/away /srv/lpmm/data/pg_wal")

    original = content("/srv/lpmm/data")
    rescue = {"SRC": "/srv/lpmm/data", "WORK": "/srv/lpmm/rescue"}
    steps.empty("R4", "SRC", "WORK", **rescue)
    steps.refuse("R4", "SRC 不是数据目录", "填停库后保留的原目录", **{**rescue, "SRC": "/srv/lpmm"})
    steps.refuse("R4", "WORK 在原数据之内", "改到原数据目录以外", **{**rescue, "WORK": "/srv/lpmm/isolated-none/../data/rescue"})
    must("root", "mv /srv/lpmm/data/pg_wal /srv/lpmm/away; ln -s /srv/lpmm/away /srv/lpmm/data/pg_wal")
    steps.refuse("R4", "pg_wal 是符号链接", "本段不能隔离", **rescue)
    must("root", "rm /srv/lpmm/data/pg_wal; mv /srv/lpmm/away /srv/lpmm/data/pg_wal; ln -s /srv/lpmm /srv/lpmm/data/pg_tblspc/1")
    steps.refuse("R4", "另有表空间", "本段不能隔离", **rescue)
    must("root", """rm /srv/lpmm/data/pg_tblspc/1
used=$(du -sk /srv/lpmm/data | cut -f1)
free=$(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }')
fallocate -l "$(((free - used * 3 / 2) * 1024))" /srv/lpmm/filler""")
    steps.refuse("R4", "剩余空间只有 1.5 倍", "空间不足", **rescue)
    must("root", "rm /srv/lpmm/filler")
    steps.run("R4", **rescue)
    steps.refuse("R4", "工作目录已存在", "换一个新的 WORK", **rescue)
    rows = must("root", "grep '^rows public.late ' /srv/lpmm/rescue/actual; test -s /srv/lpmm/rescue/venue_orders.csv; ls /srv/lpmm/rescue/data/postmaster.pid 2>/dev/null || true")
    require(rows == "rows public.late 3", "副本没有找回停库期间的提交 " + rows)
    require(content("/srv/lpmm/data") == original, "R4 改动了原数据")
    isolated = re.search(r"/srv/lpmm/isolated-\S+", steps.run("R2", **given))[0]
    require(content(isolated) == original, "原数据没有原样保留")


def finish(steps, given, old):
    steps.run("R3", **given)
    steps.refuse("R3", "已核对过", "接着执行 U8", **given)
    must("root", "systemctl start octo-login")
    steps.refuse("U8", "登录服务在运行", "执行 U2 停下")
    must("root", "systemctl stop octo-login")
    steps.run("U8")
    require(must("lpmm", f"{SQL} -c 'SELECT max(version) FROM lpmm_runtime_versions; SHOW listen_addresses'") == f"{old}\n127.0.0.1",
            "恢复后的版本或监听不符")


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
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--previous", required=True, help="当前运行版本的 Git 提交")
    parser.add_argument("--new", help="改用另一提交的程序，用于尚未合入的迁移")
    args = parser.parse_args()
    steps = Steps()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-steps-", dir="/tmp") as directory:
        work = Path(directory).resolve()
        old, new = binary(work, "old", args.previous), binary(work, "new", args.new)
        require(old < new, "新程序须有更多迁移")
        (work / "new").chmod(0o755)
        network(steps)
        with node(work):
            certificates(steps)
            must("lpmm", INSTALL)
            backup = upgrade(steps, new, old)
            wallet(steps)
            connects(work, "172.28.24.21", True)
            connects(work, "172.28.24.22", False)
            switches(steps)
            rollback(steps, backup, old)
    print(f"通过　README 的 {len(NAMES)} 段命令均按原文执行，迁移 {old} 到 {new}", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, subprocess.CalledProcessError) as error:
        sys.exit(f"失败　{error}")

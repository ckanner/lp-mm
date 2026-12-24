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
NAMES = ["U1", "U2", "U3", "U4", "U5", "U6", "U7", "U8", "R1", "R2", "R3", "W1", "W2", "W3", "W4", "W5"]
HOST, CLIENT, NETWORK, VOLUME = "lpmm-steps-host", "lpmm-steps-client", "lpmm-steps", "lpmm-steps-etc"
TOOLS = "/opt/stand-in:/usr/lib/postgresql/19/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# Units are files. Only the database really starts and stops.
SYSTEMCTL = r"""#!/bin/bash
set -eu
action=$1; shift
[ "${1:-}" != --quiet ] || shift
for unit in "$@"; do
  unit=${unit%.service}
  case "$action" in
  is-active) [ -e "/run/units/$unit" ] || exit 3 ;;
  start)
    [ "$unit" != octo-pg ] || su lpmm -s /bin/bash -c "PATH=$PATH pg_ctl -w -D /srv/lpmm/data -l /srv/lpmm/server.log start" >/dev/null
    touch "/run/units/$unit" ;;
  stop)
    [ "$unit" != octo-pg ] || su lpmm -s /bin/bash -c "PATH=$PATH pg_ctl -w -D /srv/lpmm/data -m fast stop" >/dev/null
    rm -f "/run/units/$unit" ;;
  esac
done
"""
NOMAD = '#!/bin/bash\n[ "$*" = "job stop octoport-test" ] && [ ! -e /run/units/nomad-broken ] || exit 1\nrm -f /run/units/run-worker\n'
DOCKER = '#!/bin/bash\n[ "$*" = "ps --quiet --filter name=^run-" ] || exit 1\n[ ! -e /run/units/run-worker ] || echo 1\n'

PREPARE = r"""
set -eu
useradd --uid 990 --home-dir /srv/lpmm --shell /bin/bash lpmm
install -d /opt/octoport /opt/stand-in /run/units /etc/octoport /work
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


def inside(user, text, *, path="", **variables):
    # A block is a file of its own, as the README asks for.
    env = [part for k, v in variables.items() for part in ("-e", f"{k}={v}")]
    return docker("exec", "-i", "-u", user, "-e", f"PATH={path}{TOOLS}", *env, HOST, "bash", "-c",
                  # The image sets PG variables, which no node has and lpmm refuses.
                  'unset PGDATA PG_MAJOR PG_VERSION PG_SHA256; f=$(mktemp); cat > "$f"; code=0; bash "$f" </dev/null || code=$?; rm "$f"; exit $code', input=text, check=False)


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
if [ -e srv/lpmm/data/postmaster.pid ]; then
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

    def refuse(self, name, label, **variables):
        """The block fails and leaves every file, or every row, as it was."""
        user, text = self.blocks[name]
        before = must("root", STATE)
        done = inside(user, text, **variables)
        require(done.returncode != 0, f"{name} 在{label}时没有拒绝")
        require(must("root", STATE) == before, f"{name} 在{label}时改动了数据")
        print(f"{name} 拒绝：{label}", flush=True)

    def empty(self, name, *required, **others):
        for key in required:
            rest = {k: v for k, v in others.items() if k != key}
            self.refuse(name, f"{key} 为空", **rest, **{key: ""})
            self.refuse(name, f"{key} 未设置", **rest)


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
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=steps check" -addext basicConstraints=critical,CA:TRUE \
  -keyout ca.key -out ca 2>/dev/null""")
    text = steps.blocks["W1"][1]
    given = {"CA": "/work/ca", "CLIENT_CA": "/work/ca", "PG_IPS": "172.28.20.1 172.28.21.1 172.28.22.1", "OUT": "/work/pki"}
    steps.blocks["W1"] = ("root", text)
    steps.empty("W1", "CA", "CLIENT_CA", "PG_IPS", "OUT", **given)
    steps.refuse("W1", "签发目录没有私钥", **{**given, "CA": "/work"})
    steps.run("W1", **given)
    steps.refuse("W1", "输出目录已存在", **given)
    for path, check in (("pg/crt", "-checkip 172.28.24.1"), ("pg/crt", "-checkip 172.28.21.1"), ("wallet-api/crt", "-checkip 172.28.24.21"),
                        ("wallet-site/crt", "-checkhost wallet.localhost")):
        require("does match" in must("root", f"openssl x509 -in /work/pki/{path} -noout {check}"), f"{path} 的 SAN 不符")
    # The installed certificate does not cover the wallet yet. That is a case of W4.
    must("root", "cp -a /work/pki /work/first; chown -R lpmm /work/pki /work/ca")


SQL = "psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres"


def upgrade(steps, count):
    steps.run("U1")
    # Leave three times the size of the data. That is not enough.
    must("root", """set -eu
used=$(du -sk /srv/lpmm/data | cut -f1)
free=$(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }')
fallocate -l "$(((free - used * 3) * 1024))" /srv/lpmm/filler""")
    steps.refuse("U1", "剩余空间只有 3 倍")
    must("root", "rm /srv/lpmm/filler")

    must("root", "systemctl start octo-pg octo-edge octo-login octo-metrics; touch /run/units/run-worker")
    must("lpmm", f"nohup {SQL} -c 'SELECT pg_sleep(600)' >/dev/null 2>&1 & sleep 1")
    steps.refuse("U3", "还有业务连接")
    must("lpmm", f"{SQL} -c \"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%pg_sleep%' AND pid <> pg_backend_pid()\"")
    must("root", "touch /run/units/nomad-broken")
    require(inside("root", steps.blocks["U2"][1]).returncode != 0, "Nomad 停止失败时 U2 没有失败")
    must("root", "rm /run/units/nomad-broken")
    steps.run("U2")
    # A clock that stands still makes the next directory exist already.
    must("root", "install -d /work/still; printf '#!/bin/bash\\necho 20260101T000000Z\\n' > /work/still/date; chmod -R 0755 /work/still")
    must("lpmm", "mkdir /srv/lpmm/backup-20260101T000000Z /srv/lpmm/isolated-20260101T000000Z")
    steps.refuse("U3", "备份目录已存在", path="/work/still:")
    backup = re.search(r"^B=(/srv/lpmm/backup-\d{8}T\d{6}Z)$", steps.run("U3"), re.M)[1]

    steps.empty("U5", "B")
    steps.refuse("U5", "主库未停", B=backup)
    steps.run("U4")
    for wrong, label in (("/srv/lpmm", "B 不是备份目录"), ("/srv/lpmm/backup-none", "B 不存在")):
        for name, more in (("U5", {}), ("U6", {}), ("U7", {"NEW": "/work/new", "WANT": count}), ("R2", {}), ("R3", {})):
            steps.refuse(name, label, B=wrong, **more)
    steps.refuse("U5", "B 不是本次备份", B="/srv/lpmm/backup-20260101T000000Z")
    steps.refuse("U6", "还没有冷备", B=backup)
    steps.run("U5", B=backup)
    steps.refuse("U5", "冷备已存在", B=backup)
    steps.empty("U6", "B")
    steps.refuse("U7", "还没有恢复核对", B=backup, NEW="/work/new", WANT=count)
    steps.run("U6", B=backup)
    steps.refuse("U6", "恢复目录已存在", B=backup)

    # What the volume looks like when the snapshot is taken.
    must("root", "cp -a /srv/lpmm /work/snapshot")
    ready = {"B": backup, "NEW": "/work/new", "WANT": count}
    steps.empty("U7", "B", "NEW", "WANT", **ready)
    must("lpmm", f"echo changed >> {backup}/restore/dump/actual")
    steps.refuse("U7", "恢复核对不一致", **ready)
    must("lpmm", f"cp {backup}/expected {backup}/restore/dump/actual")
    must("root", "systemctl start octo-pg")
    steps.refuse("U7", "主库未停", **ready)
    must("root", "systemctl stop octo-pg")
    steps.refuse("U7", "备份之后启动过主库", **ready)
    must("root", "rm -r /srv/lpmm/data; cp -a /work/snapshot/data /srv/lpmm/data")
    steps.run("U7", **ready)
    require(must("root", "test ! -e /srv/lpmm/data/postmaster.pid && echo stopped") == "stopped", "U7 之后主库应已停止")
    return backup


def wallet(steps):
    given = {"SRC": "/work/pki"}
    steps.empty("W2", "SRC")
    steps.refuse("W2", "证书不全", SRC="/work/ca")
    must("root", "install -d /etc/octoport/wallet-site; touch /etc/octoport/wallet-site/crt")
    steps.refuse("W2", "目标目录已有内容", **given)
    must("root", "rm /etc/octoport/wallet-site/crt")
    steps.run("W2", **given)
    steps.refuse("W2", "重复执行", **given)
    listing = must("root", "cd /etc/octoport && find . -mindepth 1 -printf '%p %U:%G %m\\n' | sort")
    expected = sorted(["./wallet-api 65532:65532 700", "./wallet-site 65532:65532 700",
                       *(f"./wallet-api/{n} 65532:65532 600" for n in ("ca", "client.crt", "client.key", "crt", "db", "key", "keys.json")),
                       *(f"./wallet-site/{n} 65532:65532 600" for n in ("ca", "crt", "key"))])
    require(sorted(listing.splitlines()) == expected, "只读目录的内容或权限不符 " + listing)

    must("root", """set -eu
cd /work/first
openssl req -new -newkey rsa:2048 -nodes -subj /CN=octo-pg -keyout key -out csr 2>/dev/null
printf 'subjectAltName=IP:172.28.20.1\\n' > ext
openssl x509 -req -in csr -CA /work/ca/ca -CAkey /work/ca/ca.key -set_serial 9 -days 1 -extfile ext -out crt 2>/dev/null
install -o lpmm -g lpmm -m 0600 crt /srv/lpmm/postgres.crt""")
    steps.refuse("W4", "主库证书没有钱包网关地址")
    must("lpmm", "cp /work/pki/pg/crt /srv/lpmm/postgres.crt")
    must("lpmm", "echo 'host all all 0.0.0.0/0 reject' >> /srv/lpmm/data/pg_hba.conf")
    steps.refuse("W4", "HBA 有总规则")
    must("lpmm", "sed -i '$d' /srv/lpmm/data/pg_hba.conf")
    must("lpmm", "echo \"listen_addresses = '*'\" >> /srv/lpmm/data/postgresql.auto.conf")
    steps.refuse("W4", "监听由 ALTER SYSTEM 设置")
    must("lpmm", "sed -i '$d' /srv/lpmm/data/postgresql.auto.conf")
    steps.run("W4")
    steps.refuse("W4", "重复执行")
    steps.run("U8")
    steps.refuse("W4", "主库未停")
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
        steps.refuse("W5", "当前版本没有停发开关表", WHO="operator")
        return
    steps.empty("W5", "WHO")
    steps.run("W5", WHO="operator")
    rows = must("lpmm", f"{SQL} -c 'SELECT control,version,halted,changed_by FROM wallet_control_events ORDER BY 1'")
    require(rows == "PAYOUT|1|t|operator\nWITHDRAWAL|1|t|operator", "停发开关或历史不符")
    steps.refuse("W5", "重复执行", WHO="operator")


def rollback(steps, backup, old):
    given = {"B": backup}
    steps.refuse("R1", "目录未建", PHASE="upgraded")
    must("root", "install -d -o lpmm -g lpmm -m 0700 /var/lib/octoport-compare")
    steps.empty("R1", "PHASE")
    steps.refuse("R1", "PHASE 无效", PHASE="other")
    steps.run("R1", PHASE="upgraded")
    steps.refuse("R1", "已导出过", PHASE="upgraded")
    steps.empty("R2", "B")
    steps.refuse("R2", "主库未停", **given)
    steps.refuse("R3", "主库未停", **given)
    steps.run("U4")
    must("lpmm", "mkdir /srv/lpmm/data.restoring")
    steps.refuse("R2", "复制目标已存在", **given)
    must("lpmm", "rmdir /srv/lpmm/data.restoring")
    steps.refuse("R2", "隔离目录已存在", path="/work/still:", **given)
    must("root", "fallocate -l \"$((($(df -Pk /srv/lpmm | awk 'NR == 2 { print $4 }') - 1024) * 1024))\" /srv/lpmm/filler")
    steps.refuse("R2", "空间不足", **given)
    must("root", "rm /srv/lpmm/filler")
    upgraded = must("root", "cd /srv/lpmm/data && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum")
    isolated = re.search(r"/srv/lpmm/isolated-\S+", steps.run("R2", **given))[0]
    require(must("root", f"cd {isolated} && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum") == upgraded, "原数据没有原样保留")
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
    must("lpmm", f"rm {backup}/rollback-actual")
    must("root", "systemctl start octo-pg")
    must("lpmm", f"{SQL} -c \"SET session_replication_role=replica; UPDATE ledger_accounts SET balance=balance+1 WHERE id=(SELECT min(id) FROM ledger_accounts)\"")
    must("root", "systemctl stop octo-pg")
    require(inside("lpmm", steps.blocks["R3"][1], **given).returncode != 0, "R3 没有发现被改动的余额")
    print("R3 发现一笔余额被改动", flush=True)


def finish(steps, given, old):
    steps.run("R3", **given)
    steps.refuse("R3", "已核对过", **given)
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
        require(subprocess.run(["bash", "-c", text], capture_output=True).returncode != 0, "W3 重复执行时没有拒绝")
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
            backup = upgrade(steps, new)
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

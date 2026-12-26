"""Run the command blocks of the Seoul README, word for word, in throwaway containers.

The blocks run with their real paths and users against a fresh PostgreSQL 19
cluster. Only systemd, Nomad and the Docker client of the node are stand-ins.
Every refusal is checked together with the data it must not touch. Nothing is
deployed and no host outside Docker is contacted.
"""
import argparse
import base64
from contextlib import contextmanager
import hashlib
import io
import itertools
import os
import json
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import threading
import time

SEOUL = Path(__file__).resolve().parent
ROOT = SEOUL.parents[1]
sys.path[:0] = [str(ROOT / "scripts"), str(ROOT / "deploy")]
from local_demo import LocalError, require  # noqa: E402
import release  # noqa: E402

POSTGRES = re.search(r"^image=(\S+)$", (SEOUL / "access/ci.sh").read_text(), re.M)[1]
BLOCK = re.compile(r"^\*\*([UNW]\d) [^\n]*?（(root|lpmm|隔离端)[^\n]*\n\n(?:[^\n]+\n\n)*?```sh\n(.*?)^```$", re.M | re.S)
NAMES = ["U2", "U3", "U4", "N1", "N2", "N3", "W1", "W2", "W3", "W5", "W6", "W7", "W8"]
HOST, CLIENT, VENUE, ONCE = "lpmm-steps-host", "lpmm-steps-client", "lpmm-steps-venue", "lpmm-steps-once"
VOLUME, DATA, SEED = "lpmm-steps-etc", "lpmm-steps-data", "lpmm-steps-seed"
# What the operator writes, and the local image that stands for it: one program and nothing else.
IMAGE, BACKEND = "registry.example.test/lpmm-backend@sha256:" + "0" * 64, "lpmm-steps-backend:check"
# Another one, built by mistake from the program of the tests.
WRONG, SIMULATED = "registry.example.test/lpmm-backend@sha256:" + "1" * 64, "lpmm-steps-simulated:check"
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
# "docker run" and the check of an image are handed out to Runner, which has the real Docker.
HAND = r"""
hand() {
  printf '%s\0' "$@" > /run/units/run.new; mv /run/units/run.new /run/units/run.args
  while [ ! -e /run/units/run.code ]; do /usr/bin/sleep 0.1; done
  code=$(cat /run/units/run.code); rm /run/units/run.code; exit "$code"
}
"""
# docker-hung holds the command that a suspended daemon never answers.
DOCKER = "#!/bin/bash" + HAND + r"""hung=$(cat /run/units/docker-hung 2>/dev/null || echo none)
case "$*" in "$hung"*) exec /usr/bin/sleep 600 ;; esac
case "$*" in
"ps --quiet --filter name=^run-") [ ! -e /run/units/run-worker ] || echo 1 ;;
"image inspect registry.example.test/"*) ;;
"image inspect "*) echo "No such image"; exit 1 ;;
"rm --force octo-once") ;;
"run "*) hand "$@" ;;
"network ls --quiet --filter name=^octoport-wallet$" | "network create "* | "network inspect octoport-wallet "*) ;;
*) echo "unexpected: $*"; exit 1 ;;
esac
"""

# The one use of Python on the node. The file is the one that the operator puts there.
PYTHON = "#!/bin/bash" + HAND + r"""[ "$1 $2 $3 $#" = "-B /opt/octoport/release.py image 4" ] && [ -s "$2" ] || { echo "unexpected: $*"; exit 1; }
hand image "$4"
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
install -d /opt/octoport /opt/stand-in /run/units /work /etc/octo-egress
echo OCTO_EGRESS_MARKET=testnet > /etc/octo-egress/market
touch /run/units/octo-egress
install -d -o 65532 -g 65532 -m 0700 /etc/octoport/platform-api /etc/octoport/ops-api /etc/octoport/worker
echo mixed > /run/units/octo-pg.killmode
chown lpmm:lpmm /srv/lpmm
chmod 0700 /srv/lpmm
"""

# The testnet as far as the first data and a worker without orders need it. It answers
# signed requests for one key only, and pushes one book twice a second.
STUB = r"""package main

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const discount = `"discount":{"enabledForAccount":false,"enabledForSymbol":true,"discountAsset":"BNB","discount":"0.25"}`
const none = `{"maker":"0","taker":"0","buyer":"0","seller":"0"}`

var replies = map[string]string{
	"/account": `{"uid":7,"accountType":"SPOT","canTrade":true,"requireSelfTradePrevention":false,"permissions":["SPOT"],"balances":[{"asset":"BTC","free":"1","locked":"0"},{"asset":"USDT","free":"10000","locked":"0"}]}`,
	"/exchangeInfo": `{"exchangeFilters":[],"symbols":[{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT","status":"TRADING","isSpotTradingAllowed":true,"orderTypes":["LIMIT"],"permissionSets":[["SPOT"]],"baseCommissionPrecision":8,"quoteCommissionPrecision":8,"filters":[{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"1000000","tickSize":"0.01"},{"filterType":"LOT_SIZE","minQty":"0.00001","maxQty":"100","stepSize":"0.00001"},{"filterType":"MIN_NOTIONAL","minNotional":"5"}]}]}`,
	"/account/commission": `{"symbol":"BTCUSDT","standardCommission":{"maker":"0.0004","taker":"0.0009","buyer":"0.0001","seller":"0.0001"},"specialCommission":` + none + `,"taxCommission":` + none + `,` + discount + `}`,
	// The first look at the account validates one order per side. Nothing here takes a real one.
	"/order/test": `{"standardCommissionForOrder":{"maker":"0.0005","taker":"0.001"},"specialCommissionForOrder":{"maker":"0","taker":"0"},"taxCommissionForOrder":{"maker":"0","taker":"0"},` + discount + `}`,
}

// Five levels on both sides, always the same prices and a new number.
func push(w http.ResponseWriter, r *http.Request) {
	accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		base64.StdEncoding.EncodeToString(accept[:]))
	for n := time.Now().UnixMilli(); err == nil; n++ {
		text := fmt.Sprintf(`{"stream":"btcusdt@depth5","data":{"lastUpdateId":%d,"bids":[["100","1"],["99","1"],["98","1"],["97","1"],["96","1"]],"asks":[["101","1"],["102","1"],["103","1"],["104","1"],["105","1"]]}}`, n)
		_, err = conn.Write(append(binary.BigEndian.AppendUint16([]byte{0x81, 126}, uint16(len(text))), text...))
		time.Sleep(500 * time.Millisecond)
	}
}

func main() {
	http.HandleFunc("stream.testnet.binance.vision/stream", push)
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		reply, status := replies[path], 200
		if path == "/time" {
			reply = fmt.Sprintf(`{"serverTime":%d}`, time.Now().UnixMilli())
		} else if strings.HasPrefix(path, "/account") || path == "/order/test" {
			signed := r.URL.RawQuery
			if r.Method == "POST" {
				body, _ := io.ReadAll(r.Body)
				signed = string(body)
			}
			query, given, _ := strings.Cut(signed, "&signature=")
			mac := hmac.New(sha256.New, []byte(strings.Repeat("b", 32)))
			_, _ = io.WriteString(mac, query)
			if r.Header.Get("X-MBX-APIKEY") != strings.Repeat("a", 32) || given != hex.EncodeToString(mac.Sum(nil)) {
				reply, status = "{}", 401
			}
		}
		if reply == "" || (r.Method == "POST") != (path == "/order/test") {
			reply, status = "{}", 404
		}
		fmt.Println(r.Method, path, status)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})
	panic(http.ListenAndServeTLS(":443", "/crt", "/key", nil))
}
"""


def blocks():
    found = BLOCK.findall((SEOUL / "README.md").read_text(encoding="utf-8"))
    require([name for name, _, _ in found] == NAMES, "README 的命令段缺失、重复或顺序不符")
    return {name: (user, text) for name, user, text in found}


def docker(*args, check=True, **options):
    done = subprocess.run(["docker", *map(str, args)], capture_output=True, text=True, **options)
    require(not check or done.returncode == 0, f"docker {args[0]} 失败 {done.stderr[-400:]}")
    return done


def inside(user, text, *, path="", limit=900, shell="bash", **variables):
    # A block is a file of its own, as the README asks for. One that hangs ends with code 124.
    env = [part for k, v in variables.items() for part in ("-e", f"{k}={v}")]
    return docker("exec", "-i", "-u", user, "-e", f"PATH={path}{TOOLS}", "-e", f"LIMIT={limit}", "-e", f"RUN={shell}", *env, HOST, "bash", "-c",
                  # The image sets PG variables, which no node has and lpmm refuses.
                  'unset PGDATA PG_MAJOR PG_VERSION PG_SHA256; f=$(mktemp); cat > "$f"; code=0; timeout -k 5 ${LIMIT} "$RUN" "$f" </dev/null || code=$?; rm "$f"; exit $code', input=text, check=False)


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
    env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch}
    # The same program that deploy/release.py packs, and nothing that serves tests.
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", work / "lpmm", "./cmd/lpmm"], cwd=source, env=env, check=True)
    release.program((work / "lpmm").read_bytes())
    # What shows the documents of customers belongs to it, where there is any.
    page = release.compile_page(work, source, env) if arch == "amd64" else {}
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-tags=simulation", "-o", work / "simulated", "./cmd/lpmm"], cwd=source, env=env, check=True)
    (work / "stub.go").write_text(STUB)
    subprocess.run(["go", "build", "-o", work / "venue", work / "stub.go"], cwd=work, env=env, check=True)
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=stand-in", "-addext",
                    "subjectAltName=DNS:testnet.binance.vision,DNS:stream.testnet.binance.vision", "-keyout", work / "key", "-out", work / "crt"], check=True, capture_output=True)
    # The released image has time zones and authorities of its own. This one gets those of Go and of the stand-in.
    zones = Path(subprocess.run(["go", "env", "GOROOT"], check=True, capture_output=True, text=True).stdout.strip()) / "lib/time/zoneinfo.zip"
    (work / "zones.zip").write_bytes(zones.read_bytes())
    for tag, program in ((BACKEND, "lpmm"), (SIMULATED, "simulated")):
        with tarfile.open(work / "image.tar", "w") as tar:
            for name in (program, "venue", "crt", "key", "zones.zip"):
                info = tar.gettarinfo(work / name, "lpmm" if name == program else name)
                info.mode, info.uid, info.gid = 0o555, 0, 0
                with open(work / name, "rb") as file:
                    tar.addfile(info, file)
            place = tarfile.TarInfo("page")
            place.type, place.mode = tarfile.DIRTYPE, 0o555
            tar.addfile(place)
            for name, data in page.items():
                info = tarfile.TarInfo(name)
                info.mode, info.size = 0o555, len(data)
                tar.addfile(info, io.BytesIO(data))
        docker("import", "--platform", "linux/" + arch, "--change", "ENV SSL_CERT_FILE=/crt ZONEINFO=/zones.zip",
               "--change", 'ENTRYPOINT ["/lpmm"]', work / "image.tar", tag)
    release.image(BACKEND)
    try:
        release.image(SIMULATED)
    except ValueError as error:
        require("构建标签" in str(error), f"测试程序的镜像因别的原因被拒 {error}")
    else:
        raise LocalError("测试程序的镜像通过了核对")
    return len(list((source / "db/migrations").glob("*.sql")))


class Runner(threading.Thread):
    """Starts the containers that a block on the stand-in node asks for, with the options of the block."""
    # Where the node has directories and the proxy, the check has volumes and the stand-in of the testnet.
    PLACES = {"type=bind,src=/srv/lpmm,dst=/srv/lpmm": f"type=volume,src={DATA},dst=/srv/lpmm",
              "type=bind,src=/run/octo-seed,dst=/run/octo-seed,readonly": f"type=volume,src={SEED},dst=/run/octo-seed,readonly",
              "octoport-worker": "lpmm-steps-22", "testnet.binance.vision:172.28.22.1": "testnet.binance.vision:172.28.22.50",
              "octo-once": ONCE, IMAGE: BACKEND, WRONG: SIMULATED}
    OPTIONS = {"--rm": 0, "--read-only": 0, "--pull": 1, "--name": 1, "--user": 1, "--cap-drop": 1, "--security-opt": 1, "--mount": 1,
               "--entrypoint": 1, "--network": 1, "--ip": 1, "--add-host": 1}

    def __init__(self):
        super().__init__(daemon=True)
        self.stopped, self.seen, self.broken = threading.Event(), [], False

    def run(self):
        while not self.stopped.wait(0.3):
            asked = docker("exec", HOST, "sh", "-c", "cat /run/units/run.args && rm /run/units/run.args", check=False)
            if asked.returncode:
                continue
            verb, *args = asked.stdout.split("\0")[:-1]
            if verb == "image":
                done = subprocess.run([sys.executable, "-B", ROOT / "deploy/release.py", "image", self.PLACES.get(args[0], args[0])], capture_output=True, text=True)
                print("　核对镜像", (done.stdout + done.stderr).strip()[-300:], flush=True)
                self.answer(done.returncode)
                continue
            self.seen.append(args)
            done = None
            if not self.broken and self.known(args):
                done = docker("run", *(self.PLACES.get(arg, arg) for arg in args), check=False)
                if done.returncode:
                    print("　测试网替身收到", docker("logs", "--tail", "6", VENUE).stdout.split("\n"), done.stderr.strip()[-300:], flush=True)
            self.answer(done.returncode if done else 1)

    def answer(self, code):
        docker("exec", HOST, "sh", "-c", f"echo {code} > /run/units/run.part && mv /run/units/run.part /run/units/run.code")

    def known(self, args):
        """Every option up to the image is one that the runbook is meant to use."""
        i = 0
        while args[i].startswith("--"):
            if args[i] not in self.OPTIONS:
                return False
            i += 1 + self.OPTIONS[args[i]]
        return args[i] == IMAGE


@contextmanager
def node(work):
    """A stand-in for the node."""
    for kind, name in (("container", HOST), ("container", CLIENT), ("volume", VOLUME), ("volume", DATA), ("volume", SEED), ("container", VENUE), ("container", ONCE),
                       *(("network", name) for name in NETWORKS)):
        require(docker(kind, "inspect", name, check=False).returncode, f"{name} 已存在，请先核对并删除")
    runner = Runner()
    try:
        for name in (VOLUME, DATA, SEED):
            docker("volume", "create", name)
        for name, prefix in NETWORKS.items():
            docker("network", "create", "--internal", "--subnet", prefix + ".0/24", "--gateway", prefix + ".254", name)
        docker("run", "-d", "--init", "--name", HOST, "--network", "lpmm-steps-24", "--ip", "172.28.24.1",
               *(part for name, path in ((DATA, "/srv/lpmm"), (SEED, "/run/octo-seed"), (VOLUME, "/etc/octoport"))
                 for part in ("--mount", f"type=volume,src={name},dst={path}")),
               "--entrypoint=sleep", POSTGRES, "infinity")
        for name, prefix in list(NETWORKS.items())[1:]:
            docker("network", "connect", "--ip", prefix + ".1", name, HOST)
        must("root", PREPARE)
        docker("cp", SEOUL / "access/install.sql", f"{HOST}:/opt/octoport/install.sql")
        docker("cp", ROOT / "deploy/release.py", f"{HOST}:/opt/octoport/release.py")
        for name, text in (("systemctl", SYSTEMCTL), ("nomad", NOMAD), ("docker", DOCKER), ("setfacl", SETFACL), ("python3", PYTHON)):
            must("root", f"cat > /opt/stand-in/{name} <<'END'\n{text}END\nchmod 0755 /opt/stand-in/{name}")
        must("root", "chmod 0644 /opt/octoport/install.sql")
        docker("run", "-d", "--name", VENUE, "--network", "lpmm-steps-22", "--ip", "172.28.22.50", "--entrypoint", "/venue", BACKEND)
        runner.start()
        yield runner
    finally:
        runner.stopped.set()
        if runner.is_alive():
            runner.join(timeout=150)
        for name in (CLIENT, ONCE, VENUE, HOST):
            docker("rm", "--force", "--volumes", name, check=False)
        for name in NETWORKS:
            docker("network", "rm", name, check=False)
        for name in (VOLUME, DATA, SEED):
            docker("volume", "rm", name, check=False)
        docker("image", "rm", BACKEND, SIMULATED, check=False)


def certificates(steps):
    must("root", """set -eu
for name in ca web; do
  install -d -m 0700 /work/$name
  openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=steps check $name" -addext basicConstraints=critical,CA:TRUE \
    -keyout /work/$name/ca.key -out /work/$name/ca 2>/dev/null
done""")
    text = steps.blocks["W1"][1]
    # The node has two issuers that know nothing of each other.
    given = {"DB_CA": "/work/ca", "WEB_CA": "/work/web", "PG_IPS": "172.28.20.1 172.28.21.1 172.28.22.1", "OUT": "/work/pki"}
    steps.blocks["W1"] = ("root", text)
    steps.empty("W1", "DB_CA", "WEB_CA", "PG_IPS", "OUT", **given)
    steps.refuse("W1", "签发目录没有私钥", "缺少 ca", **{**given, "WEB_CA": "/work"})
    steps.run("W1", **given)
    steps.refuse("W1", "输出目录已存在", "换一个新的输出目录", **given)
    for path, check in (("pg/crt", "-checkip 172.28.24.1"), ("pg/crt", "-checkip 172.28.21.1"), ("wallet-api/crt", "-checkip 172.28.24.21"),
                        ("wallet-site/crt", "-checkhost wallet.localhost")):
        require("does match" in must("root", f"openssl x509 -in /work/pki/{path} -noout {check}"), f"{path} 的 SAN 不符")
    must("root", """set -eu
cd /work/pki
cmp wallet-api/ca /work/ca/ca
cmp wallet-site/ca /work/web/ca
for leaf in pg/crt wallet-api/client.crt; do openssl verify -CAfile wallet-api/ca $leaf; ! openssl verify -CAfile wallet-site/ca $leaf 2>&1; done
for leaf in wallet-api/crt wallet-site/crt; do openssl verify -CAfile wallet-site/ca $leaf; ! openssl verify -CAfile wallet-api/ca $leaf 2>&1; done
install -d -o lpmm /work/first
install -o lpmm -m 0600 /work/pki/pg/crt /srv/lpmm/postgres.crt
install -o lpmm -m 0600 /work/pki/pg/key /srv/lpmm/postgres.key
install -o lpmm -m 0600 /work/ca/ca /srv/lpmm/clients.crt
chown -R lpmm /work/pki /work/ca""")
    print("两套签发者各签各的，互不通用", flush=True)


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


# Orders in every state that matters. Keys and triggers are off, so that no trade is needed before them.
ORDERS = """SET session_replication_role = replica;
INSERT INTO hedge_plans (id, entity_id, instrument, trigger_ref, position_revision, risk_action_id, config_revision, route_revision, venue, venue_account,
  client_order_id, side, quantity, limit_price, fee_rate, fee_cap, trading_account, inventory_account, expense_account, mode, generation, sequence_no,
  policy_revision, planned_us, fee_basis) OVERRIDING SYSTEM VALUE
SELECT n, 'issuer', 'BTC', 't' || n, n, 1, 1, 1, 'venue', 'demo', 'H-plan-' || n, 'BUY', 1, 1, 0, 0, 'desk', 'inventory', 'expense', 'NORMAL', 1, 1, 1, 1, 'QUOTE'
FROM generate_series(1, 7) n;
INSERT INTO venue_orders (id, entity_id, plan_id, venue, venue_account, client_order_id, pair, side, quantity, limit_price, trading_account, inventory_account,
  external_id, state, filled, sending_at) OVERRIDING SYSTEM VALUE
SELECT n, 'issuer', n, 'venue', 'demo', 'H-plan-' || n, 'BTC/USDT', 'BUY', 1, 1, 'desk', 'inventory', CASE WHEN state <> 'SENDING' THEN 'x' || n END, state,
  CASE state WHEN 'PARTIAL' THEN 0.5 WHEN 'FILLED' THEN 1 ELSE 0 END, now()
FROM (VALUES (1, 'SENDING'), (2, 'PARTIAL'), (3, 'SENDING'), (4, 'FILLED'), (5, 'CANCELED')) v (n, state);
INSERT INTO hedge_dispatches (entity_id, plan_id, order_id, action_id, generation, sequence_no, claimed_us, deadline_us, next_us)
SELECT 'issuer', n, n, 1, 1, n, 1, 2, 2 FROM generate_series(1, 5) n;
INSERT INTO hedge_recovery_queue (entity_id, order_id, due_us, closed, manual) SELECT 'issuer', n, 1, n > 3, n = 3 FROM generate_series(1, 5) n;
INSERT INTO hedge_withdrawals (entity_id, plan_id, reason, actor) VALUES ('issuer', 7, 'STALE_PLAN', 'worker');"""
TABLES = ("hedge_reports", "hedge_recovery_queue", "hedge_dispatches", "hedge_withdrawals", "venue_orders", "hedge_plans")


def pending(steps):
    """U3 names what is still open. Only a database without the tables may pass by the word of the operator."""
    def sql(text):
        return must("lpmm", f"{SQL} <<'END'\n{text}\nEND")

    def listed(label, *ids):
        output = steps.refuse("U3", label, "先到测试网按原订单号查清")
        found = dict(re.findall(r"^(H-plan-\d) (\S+)", output, re.M))
        require(found == dict(ids), f"U3 在{label}时列出的委托不符 {output[-600:]}")

    output = steps.run("U3")
    require(output.endswith("没有未决委托\n"), "U3 对没有委托的库结果不符")
    must("root", "touch /run/units/run-worker")
    steps.refuse("U3", "业务容器没有停", "先执行 U2")
    must("root", "rm /run/units/run-worker; echo ps > /run/units/docker-hung")
    steps.fails("U3", "docker 被挂起", "docker 报错，或 15 秒内没有应答", limit=40)
    must("root", "rm /run/units/docker-hung")
    sql(ORDERS)
    every = {"H-plan-1": "已发出未结束", "H-plan-2": "已发出未结束", "H-plan-3": "需人工处理", "H-plan-6": "已预留未发出"}
    listed("有四笔未决委托", *every.items())
    # Each kind stops it alone. Order 1 is not in the queue any more, but its state says that it is open.
    sql("SET session_replication_role = replica; UPDATE hedge_recovery_queue SET closed = true, manual = false; "
        "UPDATE venue_orders SET state = 'FILLED', filled = 1, external_id = 'x' || id WHERE id IN (2, 3); "
        "INSERT INTO hedge_withdrawals (entity_id, plan_id, reason, actor) VALUES ('issuer', 6, 'STALE_PLAN', 'worker')")
    listed("只有一笔已发出", ("H-plan-1", "已发出未结束"))
    sql("SET session_replication_role = replica; UPDATE venue_orders SET state = 'FILLED', filled = 1, external_id = 'x1' WHERE id = 1; "
        "UPDATE hedge_recovery_queue SET closed = false, manual = true WHERE order_id = 1")
    listed("只有一笔需人工处理", ("H-plan-1", "需人工处理"))
    sql("SET session_replication_role = replica; UPDATE hedge_recovery_queue SET closed = true, manual = false; DELETE FROM hedge_withdrawals WHERE plan_id = 6")
    listed("只有一笔已预留", ("H-plan-6", "已预留未发出"))
    sql("SET session_replication_role = replica; INSERT INTO hedge_withdrawals (entity_id, plan_id, reason, actor) VALUES ('issuer', 6, 'STALE_PLAN', 'worker')")
    output = steps.run("U3")
    require("有 3 笔委托已撤销、被拒或撤回" in output, "U3 没有提示已撤销与撤回的委托")
    # A disputed end is not looked up any more, but a person still has to settle it. Only its latest report counts.
    def report(review):
        sql("SET session_replication_role = replica; INSERT INTO hedge_reports (entity_id, order_id, actor, evidence_ref, channel, input_seq, proof_hash, "
            "outcome, reason, trusted_seq, remote_id, announced, terminal, review, applied_state, booked) SELECT 'issuer', 5, 'worker', 'r', 'QUERY', 0, "
            f"decode(repeat('00', 32), 'hex'), 'ALERT', 'TERMINAL_CONFLICT', 0, 'x5', 1, 'CANCELED', {review}, 'CANCELED', 0")
    report("true")
    listed("终态有冲突", ("H-plan-5", "需人工处理"))
    report("false")
    require("没有未决委托" in steps.run("U3"), "U3 把已解决的冲突当成未决")
    sql("SET session_replication_role = replica; DELETE FROM hedge_reports")
    # A database from before the orders, and one that lost a part.
    for name in ("hedge_recovery_queue", "hedge_reports"):
        sql(f"ALTER TABLE {name} RENAME TO away")
        for given in ({}, {"ORDERS_ABSENT": "confirmed"}):
            steps.refuse("U3", f"缺 {name}，{given or '没有确认'}", "只有 5 张", **given)
        sql(f"ALTER TABLE away RENAME TO {name}")
    sql("CREATE SCHEMA away; " + "; ".join(f"ALTER TABLE {name} SET SCHEMA away" for name in TABLES))
    for given in ({}, {"ORDERS_ABSENT": ""}, {"ORDERS_ABSENT": "yes"}):
        steps.refuse("U3", f"没有委托相关的表，{given or '没有确认'}", "再以 ORDERS_ABSENT=confirmed 重跑 U3", **given)
    require("操作者已确认" in steps.run("U3", ORDERS_ABSENT="confirmed"), "U3 没有写明库中没有这些表")
    sql("; ".join(f"ALTER TABLE away.{name} SET SCHEMA public" for name in TABLES) + "; DROP SCHEMA away")
    sql("SET session_replication_role = replica; " + "; ".join("DELETE FROM " + name for name in TABLES))
    steps.fails("U3", "主库读不到", "不能认定没有未决委托", path=tool("psql", "exit 2"))


def frozen(steps):
    """The database takes connections and never answers. No block may wait for ever."""
    before = must("root", STATE)
    says = (("U2", "主库仍在运行但读不到", {}), ("U3", "读不到主库，或 15 秒内没有应答", {}), ("W5", "读不到主库，或 15 秒内没有应答", {}))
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


GRANT = "/etc/octoport/worker/spot-testnet.json"
# What the program refuses as well. Each with its way back.
SPOILT = (("缺失", f"mv {GRANT} /work/grant", f"mv /work/grant {GRANT}"),
          ("权限为 0644", f"chmod 0644 {GRANT}", f"chmod 0600 {GRANT}"),
          ("属主不是 65532", f"chown lpmm {GRANT}", f"chown 65532 {GRANT}"),
          ("另有硬链接", f"ln {GRANT} {GRANT}.link", f"rm {GRANT}.link"),
          ("是符号链接", f"mv {GRANT} {GRANT}.real; ln -s spot-testnet.json.real {GRANT}", f"rm {GRANT}; mv {GRANT}.real {GRANT}"))


USED = "/etc/octoport/used-batches"
# Fields that cannot be told apart, and what a block says about them.
UNCLEAR = (("没有 allowOrders", "/allowOrders/d", "allowOrders"), ("有两处 allowOrders", '/"batch"/s/$/ "allowOrders": false,/', "allowOrders"),
           ("没有 batch", "/\"batch\"/d", "uid 与 batch 不是各恰好一处"), ("有两处 uid", '/"batch"/s/$/ "Uid": 7,/', "uid 与 batch 不是各恰好一处"),
           ("batch 含其他字符", 's/"steps"/"ste ps"/', "uid 与 batch 不是各恰好一处"))


def unclear(steps, name, **given):
    must("root", f"cp -p {GRANT} /work/grant")
    for label, change, says in UNCLEAR:
        must("root", f"sed -i '{change}' {GRANT}; ! cmp -s {GRANT} /work/grant; chown 65532 {GRANT}; chmod 0600 {GRANT}")
        steps.refuse(name, "授权文件" + label, says, **given)
        must("root", f"cp -p /work/grant {GRANT}")


def grant(uid=7, batch="steps"):
    text = json.dumps({"environment": "BINANCE_SPOT_TESTNET", "apiKey": "a" * 32, "apiSecret": "b" * 32, "uid": uid, "batch": batch,
                       "expiresAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 86400)), "maxUSDT": "100", "allowOrders": False}, indent=2)
    must("root", f"cat > {GRANT} <<'END'\n{text}\nEND\nchown 65532:65532 {GRANT}; chmod 0600 {GRANT}")


def refused(steps, given):
    """N1 has not touched anything yet."""
    steps.empty("N1", "MARKET", "IMAGE", "SERVER_CA", **given)
    steps.refuse("N1", "MARKET 无效", "填 testnet 或 multi", **{**given, "MARKET": "kraken"})
    for label, change, back in SPOILT:
        must("root", change)
        steps.refuse("N1", "授权文件" + label, "不符合要求", **given)
        must("root", back)
    unclear(steps, "N1", **given)
    must("root", f"sed -i 's/: false/: true/' {GRANT}; chown 65532 {GRANT}")
    steps.refuse("N1", "授权文件已允许下单", "以 ORDERS=false 执行 N3", **given)
    must("root", f"cp -p /work/grant {GRANT}; install -m 0644 /dev/null {USED}")
    steps.refuse("N1", "批次登记的权限不符", "不要删除，先查明原因", **given)
    must("root", f"rm {USED}")
    steps.refuse("N1", "镜像没有摘要", "IMAGE 没有摘要", **{**given, "IMAGE": "lpmm-backend:latest"})
    steps.refuse("N1", "节点没有镜像", "先装好镜像", **{**given, "IMAGE": "other@sha256:" + "0" * 64})
    steps.refuse("N1", "镜像里是测试程序", "镜像里的 /lpmm 不是发布程序", **{**given, "IMAGE": WRONG})
    must("root", "mv /opt/octoport/release.py /work/release.py")
    steps.refuse("N1", "节点没有核对工具", "先完成清单第 2 条", **given)
    must("root", "mv /work/release.py /opt/octoport/release.py")
    steps.refuse("N1", "出网服务是另一模式", "出网服务的模式与 MARKET 不同", **{**given, "MARKET": "multi"})
    must("root", "rm /run/units/octo-egress")
    steps.refuse("N1", "出网服务没有运行", "先完成「worker 受控出网」", **given)
    must("root", "touch /run/units/octo-egress /run/units/run-worker")
    steps.refuse("N1", "业务容器没有停", "先执行 U2", **given)
    must("root", "rm /run/units/run-worker")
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
    require(must("root", "ls -A /run/octo-seed") == "", "授权文件的副本没有删除")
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


def rebuild(steps, runner, given, count):
    """The answer to every failure. What was there before is moved and never written to."""
    seeded = ("keys.json", "users.json", "wallet-staff.json")
    before, files = content("/srv/lpmm/data"), {name: must("root", f"sha256sum < /srv/lpmm/{name}") for name in seeded}
    still = tool("date", 'case "$*" in *%Y*) echo 20260101T000000Z ;; *) exec /usr/bin/date "$@" ;; esac')
    must("lpmm", "mkdir /srv/lpmm/old-20260101T000000Z")
    steps.refuse("N1", "留存目录已存在", "等一秒后重跑", path=still, **given)
    runner.broken = True
    output = steps.fails("N1", "迁移失败", "直接重跑 N1", **given)
    runner.broken = False
    old = re.search(r"/srv/lpmm/old-\S+Z", output)[0]
    require(not must("root", RUNNING), "N1 失败后主库还在运行")
    steps.fails("N2", "新库没有建成", "先完成 N1")
    must("root", "sleep 1")
    # The account of the grant is not the one that the testnet reports.
    grant(uid=8)
    steps.fails("N1", "测试网账户不符", "写入初始数据失败", **given)
    require(not must("root", RUNNING) and must("root", "ls -A /run/octo-seed") == "", "N1 失败后主库还在运行，或授权文件的副本没有删除")
    grant()
    must("root", "sleep 1")
    build(steps, given, count)
    require(content(old + "/data") == before and all(must("root", f"sha256sum < {old}/{name}") == was for name, was in files.items()), "旧数据没有原样留存")
    require(all(must("root", f"sha256sum < /srv/lpmm/{name}") != was for name, was in files.items()), "新库沿用了旧密钥或旧账号")
    steps.run("N2")
    must("root", "cmp /srv/lpmm/keys.json /etc/octoport/wallet-api/keys.json")
    must("root", "rm /etc/octoport/worker/keys.json; mv /etc/octoport/worker /etc/octoport/away")
    steps.fails("N2", "缺少只读目录", "先完成「节点配置」第 4 步")
    must("root", f"mv /etc/octoport/away /etc/octoport/worker; cp {GRANT} /etc/octoport/ops-api/")
    steps.fails("N2", "运营目录里有授权文件", "只能在 worker 目录")
    must("root", "rm /etc/octoport/ops-api/spot-testnet.json")
    steps.run("N2")


def orders(steps):
    steps.empty("N3", "ORDERS")
    steps.refuse("N3", "ORDERS 无效", "填 true 或 false", ORDERS="yes")
    for label, change, back in SPOILT:
        must("root", change)
        steps.refuse("N3", "授权文件" + label, "不符合要求", ORDERS="true")
        must("root", back)
    unclear(steps, "N3", ORDERS="true")
    # Without the record no order may be sent. The first tool cannot write it, the second one not to the disk.
    must("root", f"mkdir {USED}")
    steps.refuse("N3", "批次登记不是文件", "不要删除，先查明原因", ORDERS="true")
    must("root", f"rmdir {USED}")
    steps.fails("N3", "批次登记没有落盘", "授权文件没有改动", path=tool("sync", "exit 1"), ORDERS="true")
    require('"allowOrders": false' in must("root", "cat " + GRANT), "批次没有登记成功，却已允许下单")
    must("root", "rm " + USED)
    before = must("root", "cat " + GRANT)
    steps.run("N3", ORDERS="false")
    require(must("root", f"cat {GRANT}; ls {USED} 2>/dev/null || true") == before, "关闭下单时改动了其他内容，或登记了批次")
    # Somebody has edited the file by hand. Orders may have gone out, so closing it records the batch as well.
    must("root", f"sed -i 's/: false/: true/' {GRANT}; chown 65532 {GRANT}")
    steps.run("N3", ORDERS="false")
    listed = must("root", f"cat {GRANT} {USED}")
    require(listed == before + "\n" + hashlib.sha256(b"7/steps").hexdigest(), "手工改成 true 的授权文件关闭时没有登记批次，或改动不符")
    must("root", "rm " + USED)
    must("root", "(flock 9; touch /run/held; while [ -e /run/held ]; do sleep 0.1; done) 9< /etc/octoport > /dev/null 2>&1 &\n"
                 "for _ in $(seq 50); do [ ! -e /run/held ] || exit 0; sleep 0.1; done; exit 1")
    steps.refuse("N3", "另一个 N3 正在执行", "等它结束后重跑", ORDERS="true")
    must("root", "rm /run/held; flock -w 5 /etc/octoport true")
    for _ in range(2):
        output = steps.run("N3", ORDERS="true")
        after = must("root", "cat " + GRANT)
        require(after == before.replace('"allowOrders": false', '"allowOrders": true') != before and "a" * 32 not in output, "N3 改动不符，或显示了密钥")
        listed = must("root", f"cat {USED}; stat -c '%U %a' {USED}")
        require(listed == hashlib.sha256(b"7/steps").hexdigest() + "\nroot 600", "批次登记不符，或重复登记 " + listed)


def spent(steps, given, count):
    """A batch that was ever allowed to send orders never opens a second database."""
    steps.refuse("N1", "授权文件已允许下单", "以 ORDERS=false 执行 N3", **given)
    steps.run("N3", ORDERS="false")
    steps.refuse("N1", "批次已经允许过下单", "换新批次的授权文件", **given)
    grant(batch="steps-2")
    must("root", "sleep 1")
    build(steps, given, count)
    # The next batch joins the list and the first one stays on it.
    steps.run("N3", ORDERS="true")
    listed = must("root", "cat " + USED).split("\n")
    require(listed == [hashlib.sha256(name).hexdigest() for name in (b"7/steps", b"7/steps-2")], "批次登记不符")


def trades(label, allowed):
    """The worker as the job runs it. Its directory is mounted read-only and the program checks the file itself.

    It is ready once it holds the lease and has stored a book of the testnet. The three
    sources of USDT/USD stay out of reach, which stops quotes and hedges but not the worker."""
    docker("run", "-d", "--name", CLIENT, "--network", "lpmm-steps-22", "--ip", "172.28.22.23", "--user", "65532:65532", "--read-only", "--cap-drop=ALL",
           "--security-opt=no-new-privileges", "--mount", f"type=volume,src={VOLUME},dst=/srv/lpmm,volume-subpath=worker,readonly",
           "--add-host", "testnet.binance.vision:172.28.22.50", "--add-host", "stream.testnet.binance.vision:172.28.22.50", "--entrypoint", "/lpmm", BACKEND, "--runtime", "/srv/lpmm",
           "--database-file", "/srv/lpmm/db", "--action", "worker", "--market", "testnet", "--testnet-file", "/srv/lpmm/spot-testnet.json")
    try:
        state = ""
        for _ in range(60):
            time.sleep(0.5)
            state = docker("inspect", "--format", "{{.State.Running}} {{.State.ExitCode}}", CLIENT).stdout.strip()
            logs = docker("logs", CLIENT, check=False)
            ready = "LPMM_WORKER_READY\n" in logs.stdout
            if ready or not state.startswith("true"):
                break
        require((state, ready) == (("true 0", True) if allowed else ("false 1", False)), f"授权文件{label}时 worker 的结果不符 {state} " + logs.stderr[-300:])
        print(f"worker {'报告就绪' if allowed else '拒绝启动'}，授权文件{label}", flush=True)
    finally:
        docker("rm", "--force", "--volumes", CLIENT, check=False)


def worker(steps):
    must("root", """set -eu
cd /etc/octoport/worker
for name in ca client.crt client.key; do install -o 65532 -g 65532 -m 0600 ../wallet-api/$name $name; done
sed 's/172.28.24.1:/172.28.22.1:/' ../wallet-api/db > db; chown 65532:65532 db; chmod 0600 db""")
    trades("符合要求", True)
    for label, change, back in SPOILT:
        must("root", change)
        trades(label, False)
        must("root", back)
    orders(steps)
    trades("经 N3 改过", True)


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


def ask(address, path="/wallet/healthz", body=None):
    """One request of the host, which stands in for the site."""
    head = f"{'GET' if body is None else 'POST'} {path} HTTP/1.1\r\nHost: wallet.localhost:15175\r\nConnection: close\r\n"
    text = "" if body is None else json.dumps(body)
    if body is not None:
        head += f"Origin: https://wallet.localhost:15175\r\nX-Lpmm-Client-IP: 192.0.2.10\r\nContent-Type: application/json\r\nContent-Length: {len(text)}\r\n"
    data = base64.b64encode((head + "\r\n" + text).encode()).decode()
    return inside("root", f"""echo {data} | base64 -d |
  timeout 5 openssl s_client -quiet -connect {address}:8082 -CAfile /etc/octoport/wallet-site/ca -verify_return_error -verify_ip {address} 2>/dev/null""").stdout


def serving(address, *more, proxy="172.28.24.31"):
    """Start the wallet API with the directory W2 filled, mounted as the job mounts it. Return its state and answer."""
    docker("run", "-d", "--name", CLIENT, "--network", "lpmm-steps-24", "--ip", address, "--user", "65532:65532", "--read-only",
           "--cap-drop=ALL", "--security-opt=no-new-privileges", "--mount", f"type=volume,src={VOLUME},dst=/srv/lpmm,volume-subpath=wallet-api,readonly", "--entrypoint=/lpmm", BACKEND,
           "--runtime", "/srv/lpmm", "--database-file", "/srv/lpmm/db", "--action", "wallet", "--wallet", f"{address}:8082",
           "--wallet-origin", "https://wallet.localhost:15175", "--wallet-proxy", proxy, *more)
    for _ in range(60):
        time.sleep(0.5)
        state = docker("inspect", "--format", "{{.State.Running}} {{.State.ExitCode}}", CLIENT).stdout.strip()
        answer = ask(address)
        if answer.startswith("HTTP/1.1 200") or not state.startswith("true"):
            break
    return state, answer


def connects(address, allowed):
    try:
        state, answer = serving(address)
        require((state == "true 0" and answer.startswith("HTTP/1.1 200")) if allowed else state == "false 1",
                f"{address} 连接主库的结果不符 {state}")
        print(f"钱包 API 从 {address} {'连上主库并应答 200' if allowed else '被 HBA 拒绝，未启动'}", flush=True)
    finally:
        docker("rm", "--force", "--volumes", CLIENT, check=False)


CONFIG = "/etc/octoport/wallet-api/wallet.json"
# One address gets one letter a minute, and the drill registers more often.
CUSTOMERS = itertools.count(1)


def customers(label, registration):
    """The wallet API with wallet.json. A login is judged, a registration needs the mail server."""
    address = "172.28.24.21"
    try:
        state, answer = serving(address, "--wallet-file", "/srv/lpmm/wallet.json", proxy="172.28.24.1")
        require(state == "true 0" and answer.startswith("HTTP/1.1 200"), f"钱包 API 在{label}时没有启动 {state}")
        login = ask(address, "/wallet/v1/session/login", {"email": "nobody@example.test", "password": "nobody has this one"})
        require(login.startswith("HTTP/1.1 401") and '"INVALID_CREDENTIALS"' in login, f"{label}时登录没有比对 " + login[-300:])
        answer = ask(address, "/wallet/v1/registration", {"email": f"new-{next(CUSTOMERS)}@example.test", "password": "somebody new 1", "locale": "en-US"})
        require(answer.startswith(f"HTTP/1.1 {registration}") and ('"UNAVAILABLE"' in answer) == (registration == 503), f"{label}时注册的应答不符 " + answer[-300:])
        print(f"钱包 API {label}：登录可用，注册答 {registration}", flush=True)
    finally:
        docker("rm", "--force", "--volumes", CLIENT, check=False)


def accounts(steps):
    steps.empty("W6", "SUPPORT")
    for label, value in (("不是邮箱", "help@example"), ("含引号", 'he"lp@example.test'), ("含第二行", "help@example.test\nx"), ("带名称", "Help <help@example.test>")):
        steps.refuse("W6", "客服邮箱" + label, "SUPPORT ", SUPPORT=value)
    given = {"SUPPORT": "help@example.test"}
    must("root", "mv /etc/octoport/wallet-api/db /work/db")
    steps.refuse("W6", "没有执行 W2", "先执行 W2", **given)
    must("root", f"mv /work/db /etc/octoport/wallet-api/db; ln -s /nowhere {CONFIG}")
    steps.refuse("W6", "目标是悬空的链接", "已存在，不覆盖", **given)
    must("root", "rm " + CONFIG)
    steps.refuse("W7", "没有执行 W6", "先执行 W6", SMTP="/work/smtp")
    # What an earlier change of certificates may have moved away.
    must("root", "install -d /etc/octoport/wallet-api.bad-20260101T000000Z; echo kept > /etc/octoport/wallet-api.bad-20260101T000000Z/wallet.json")
    steps.refuse("W6", "移走的目录里有原来的密钥", "以前的密钥", **given)
    must("root", "rm /etc/octoport/wallet-api.bad-20260101T000000Z/wallet.json; rmdir /etc/octoport/wallet-api.bad-20260101T000000Z; mv /srv/lpmm/.s.PGSQL.59871 /srv/lpmm/away")
    steps.fails("W6", "读不到主库", "不能确认有没有旧资料", verb="拒绝", **given)
    must("root", f"mv /srv/lpmm/away /srv/lpmm/.s.PGSQL.59871; [ ! -e {CONFIG} ]")
    interrupted(steps, "W6", **given)
    output = steps.run("W6", **given)
    made = must("root", f"stat -c '%U:%G %u:%g %a %h' {CONFIG}; ls -A /etc/octoport/wallet-api | wc -l; cat {CONFIG}").split("\n", 2)
    config = json.loads(made[2])
    secret = config["keys"][0]["secret"]
    require(made[0].endswith(" 65532:65532 600 1") and made[1] == "8" and len(base64.b64decode(secret)) == 32 and secret not in output
            and config == {"currentKey": 1, "keys": [{"version": 1, "secret": secret}], "supportEmail": "help@example.test"}, "W6 的文件不符，或显示了密钥")
    steps.refuse("W6", "重复执行", "已存在，不覆盖", **given)
    customers("只有密钥", 503)
    password = "p\"a\\s%s$HOME `x` ' &/" + os.urandom(8).hex()
    good = ["host=smtp.example.test", "username=user@example.test", "password=" + password, "sender=no-reply@example.test", 'senderName=客服 "A"']

    def put(lines, end="\n", mode="0600"):
        data = base64.b64encode("".join(line + end for line in lines).encode()).decode()
        must("root", f"echo {data} | base64 -d > /work/smtp; chmod {mode} /work/smtp")

    steps.empty("W7", "SMTP")
    put(good)
    steps.refuse("W7", "没有出网域名", "host 与 /etc/octo-egress/mail 不同", SMTP="/work/smtp")
    must("root", "echo OCTO_EGRESS_SMTP_HOST=smtp.example.test > /etc/octo-egress/mail")
    for label, says, lines, more in (
        ("参数文件他人可读", "权限 0600", good, {"mode": "0644"}), ("参数文件是 Windows 换行", "控制字符", good, {"end": "\r\n"}),
        ("参数缺一行", "恰好五行", good[:4], {}), ("参数有重复", "恰好一行", good[:4] + good[:1], {}), ("密码为空", "恰好一行", [*good[:2], "password=", *good[3:]], {}),
        ("主机与出网不同", "不同", ["host=other.example.test", *good[1:]], {}), ("发件地址带名称", "sender", [*good[:3], "sender=A <a@example.test>", good[4]], {}),
    ):
        put(lines, **more)
        output = steps.refuse("W7", label, says, SMTP="/work/smtp")
        require(password not in output, "W7 显示了密码")
    put(good)
    must("root", f"cp -p {CONFIG} /work/config; echo >> {CONFIG}")
    steps.refuse("W7", "配置被手工改过", "不是 W6 写出的格式", SMTP="/work/smtp")
    must("root", f"cp -p /work/config {CONFIG}")
    must("root", "(flock 9; touch /run/held; while [ -e /run/held ]; do sleep 0.1; done) 9< /etc/octoport/wallet-api > /dev/null 2>&1 &\n"
                 "for _ in $(seq 50); do [ ! -e /run/held ] || exit 0; sleep 0.1; done; exit 1")
    steps.refuse("W7", "另一个 W7 正在执行", "等它结束后重跑", SMTP="/work/smtp")
    steps.refuse("W8", "W7 正在执行", "等它结束后重跑", SRC="/work/pki")
    must("root", "rm /run/held; flock -w 5 /etc/octoport/wallet-api true")
    interrupted(steps, "W7", SMTP="/work/smtp")
    # The second run replaces what the first one wrote. The keys never change.
    for word in ("first" + password, password):
        put([*good[:2], "password=" + word, *good[3:]])
        output = steps.run("W7", SMTP="/work/smtp")
        after = json.loads(must("root", "cat " + CONFIG))
        mail = after.pop("smtp")
        require(after == config and word not in output and secret not in output and mail == {
            "host": "smtp.example.test", "port": 465, "security": "tls", "username": "user@example.test", "password": word,
            "sender": "no-reply@example.test", "senderName": '客服 "A"'}, "W7 写入的内容不符，或改动了密钥")
    require(must("root", f"stat -c '%u:%g %a %h' {CONFIG}; ls -A /etc/octoport/wallet-api | wc -l") == "65532:65532 600 1\n8", "W7 之后的权限不符，或留下临时文件")
    # The store of the documents is added by hand, in one line, and stays.
    must("root", rf"""sed -i 's|^  "supportEmail"|  "documents": {{"endpoint": "https://store.example.test"}},\n&|' {CONFIG}""")
    kept = must("root", "cat " + CONFIG)
    steps.run("W7", SMTP="/work/smtp")
    require(must("root", "cat " + CONFIG) == kept and '"documents"' in kept, "W7 改动了附件存储一段")
    must("root", f"""sed -i '/^  "documents"/d' {CONFIG}""")
    customers("写入发信参数后", 200)
    must("root", f"mv {CONFIG} /work/config")
    steps.refuse("W6", "库中已有钱包客户", "已有 1 个钱包客户", **given)
    must("root", f"mv /work/config {CONFIG}")
    renewed(steps)


def interrupted(steps, name, **given):
    """A signal while the new file is there. dash runs no EXIT trap for one by itself."""
    for signal in ("TERM", "INT", "HUP"):
        for shell in ("dash", "bash"):
            must("root", f"mkdir -p /work/{signal}; printf '#!/bin/sh\\nkill -{signal} $PPID\\n' > /work/{signal}/sync; chmod 0755 /work/{signal}/sync")
            steps.refuse(name, f"写入途中收到 {signal}，{shell}", "", path=f"/work/{signal}:", shell=shell, **given)


def renewed(steps):
    """New certificates under the keys that are there. W2 would have to move them away, so it stops."""
    steps.refuse("W2", "目录里有客户资料的密钥", "只换证书执行 W8", SRC="/work/pki")
    steps.run("W1", DB_CA="/work/ca", WEB_CA="/work/web", PG_IPS="172.28.20.1", OUT="/work/next")
    steps.empty("W8", "SRC")
    steps.refuse("W8", "证书不全", "重新传送", SRC="/work/ca")
    for label, says, change in (
        ("签发者已变", "签发者已变", "cp wallet-site/ca wallet-api/ca"), ("证书与私钥不配对", "不是一对", "cp wallet-site/key wallet-api/key"),
        ("两个站点的证书放反", "名称不符", "cp wallet-site/crt wallet-api/crt; cp wallet-site/key wallet-api/key"),
        ("客户端证书是服务证书", "用途", "cp pg/crt wallet-api/client.crt; cp pg/key wallet-api/client.key"),
        ("客户端证书只有名称对", "用途", "printf 'extendedKeyUsage=serverAuth\nsubjectAltName=DNS:wallet-api.invalid\n' > ext; "
         "openssl req -new -key wallet-api/client.key -subj /CN=lpmm_app | openssl x509 -req -CA /work/ca/ca -CAkey /work/ca/ca.key -set_serial 9 -extfile ext -out wallet-api/client.crt"),
    ):
        must("root", f"set -eu; cp -r /work/next /work/odd; cd /work/odd; {change}")
        steps.refuse("W8", label, says, SRC="/work/odd")
        must("root", "rm -r /work/odd")
    others = "cd /etc/octoport; sha256sum wallet-api/ca wallet-api/db wallet-api/keys.json wallet-api/wallet.json wallet-site/ca"
    before = must("root", others)
    steps.fails("W8", "写入途中收到 TERM", "以同一个 SRC 重跑 W8", path="/work/TERM:", shell="dash", SRC="/work/next")
    steps.run("W8", SRC="/work/next")
    require(must("root", others) == before, "W8 改动了证书以外的文件")
    must("root", """set -eu
cd /etc/octoport
for name in wallet-api/crt wallet-api/key wallet-api/client.crt wallet-api/client.key wallet-site/crt wallet-site/key; do
  cmp $name /work/next/$name; [ "$(stat -c '%u:%g %a' $name)" = "65532:65532 600" ]
done
[ -z "$(find . -name '*.new')" ]""")
    customers("更换证书后", 200)


def switches(steps):
    if must("lpmm", f"{SQL} -c \"SELECT to_regclass('public.wallet_controls') IS NOT NULL\"") != "t":
        steps.refuse("W5", "当前版本没有停发开关表", "跳过 W5")
        return
    steps.run("W5")
    # Nobody can write a switch by hand. The rows here are there without any trigger.
    write = """psql -X -q -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -c "SET session_replication_role=replica; %s" """
    row = "INSERT INTO wallet_controls(entity_id,control,halted,proposal_id,requested_by,reason) VALUES('issuer','%s',%s,'p1','operator','test')"
    must("lpmm", write % (row % ("WITHDRAWAL", "true")))
    steps.run("W5")
    must("lpmm", write % (row % ("PAYOUT", "false")))
    steps.refuse("W5", "开关已开启", "PAYOUT 1。首次部署不应开启")
    must("lpmm", write % "DELETE FROM wallet_controls")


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
        with node(work) as runner:
            certificates(steps)
            grant()
            given = {"MARKET": "testnet", "IMAGE": IMAGE, "SERVER_CA": "/work/ca/ca"}
            refused(steps, given)
            build(steps, given, count)
            steps.refuse("N1", "主库未停", "执行 U2 与 U4", **given)
            stopping(steps)
            pending(steps)
            wallet(steps)
            connects("172.28.24.21", True)
            connects("172.28.24.22", False)
            accounts(steps)
            switches(steps)
            killed(steps)
            rebuild(steps, runner, given, count)
            worker(steps)
            connects("172.28.24.21", True)
            # A new database keeps the configuration of the customers.
            customers("重建新库后", 200)
            steps.run("U2")
            steps.run("U3")
            steps.run("U4")
            spent(steps, given, count)
            # The other mode asks nobody.
            steps.run("U2")
            steps.run("U3")
            steps.run("U4")
            must("root", "echo OCTO_EGRESS_MARKET=multi > /etc/octo-egress/market")
            build(steps, {**given, "MARKET": "multi"}, count)
    print(f"通过　README 的 {len(NAMES)} 段命令均按原文执行，迁移 {count} 个", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, subprocess.CalledProcessError) as error:
        sys.exit(f"失败　{error}")

"""Stop PostgreSQL 19 under a real systemd while sessions commit, with the unit and blocks of this folder.

A privileged throwaway container runs systemd. Every commit that a client was told
about has to be there after the next start. Needs Docker and the Debian mirror.
"""
import argparse
import os
from pathlib import Path
import subprocess
import sys
import time

SEOUL = Path(__file__).resolve().parent
sys.path.insert(0, str(SEOUL))
sys.path.insert(0, str(SEOUL.parents[1] / "scripts"))
from check_steps import POSTGRES, blocks, docker  # noqa: E402
from local_demo import LocalError, require  # noqa: E402

HOST = "lpmm-stop-host"
START = "systemctl start octo-pg.service"
RECOVERS = "让它重放日志，再执行 U4"
LOST = "最新检查点之后却还有日志"
BOOT = """apt-get -o Acquire::Retries=3 update -qq && apt-get -o Acquire::Retries=3 install -y -qq --no-install-recommends systemd >/dev/null
exec /lib/systemd/systemd"""
# octo-pg.service needs docker.service and its binaries in /usr/bin.
PREPARE = r"""set -eu
printf '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n' > /etc/systemd/system/docker.service
for tool in postgres pg_isready; do ln -sf /usr/lib/postgresql/19/bin/$tool /usr/bin/$tool; done
useradd --system --uid 990 lpmm
chown lpmm:lpmm /srv/lpmm
chmod 0700 /srv/lpmm
runuser -u lpmm -- initdb -D /srv/lpmm/data -U lpmm_test --locale=C --encoding=UTF8 --auth-local=trust --auth-host=reject >/dev/null
printf "%s\n" "listen_addresses = ''" 'port = 59871' "unix_socket_directories = '/srv/lpmm'" 'log_error_verbosity = terse' >> /srv/lpmm/data/postgresql.conf
systemctl daemon-reload
systemctl start octo-pg.service
runuser -u lpmm -- psql -X -q -h /srv/lpmm -p 59871 -U lpmm_test -d postgres -c 'CREATE TABLE kept (id text PRIMARY KEY)'
"""
# Every line in /tmp/told is a commit that the server confirmed.
WRITE = r"""set -eu
rm -rf /tmp/told
install -d -o lpmm /tmp/told
for n in $(seq "$WRITERS"); do
  seq -f "INSERT INTO kept VALUES ('$ROUND-$n-%.0f') RETURNING id; $PAUSE" 1000000 |
    runuser -u lpmm -- psql -X -qAt -h /srv/lpmm -p 59871 -U lpmm_test -d postgres > /tmp/told/$n 2>/dev/null &
done
for _ in $(seq 100); do [ "$(cat /tmp/told/* | wc -l)" -lt "$ENOUGH" ] || exit 0; sleep 0.1; done
exit 1
"""
# systemd wakes a suspended main process. This one falls asleep again until it is killed.
HOLD = r"""main=$(systemctl show -p MainPID --value octo-pg.service)
while kill -STOP "$main" 2>/dev/null; do :; done
"""
COUNT = r"""set -eu
for _ in $(seq 100); do pgrep -x psql >/dev/null || break; sleep 0.1; done
cat /tmp/told/* | grep -x "$ROUND-[1-8]-[0-9]*" > /tmp/all
runuser -u lpmm -- psql -X -qAt -v ON_ERROR_STOP=1 -h /srv/lpmm -p 59871 -U lpmm_test -d postgres <<'SQL'
CREATE TEMP TABLE told (id text);
\copy told FROM '/tmp/all'
SELECT count(*), count(*) FILTER (WHERE NOT EXISTS (SELECT FROM kept WHERE kept.id = told.id)) FROM told;
SQL
"""


def inside(text, **variables):
    given = [part for name, value in variables.items() for part in ("-e", f"{name}={value}")]
    path = "PATH=/usr/lib/postgresql/19/bin:/usr/sbin:/usr/bin:/sbin:/bin"
    return subprocess.run(["docker", "exec", "-i", "-e", path, *given, HOST, "bash", "-c", text], stdin=subprocess.DEVNULL,
                          capture_output=True, text=True, timeout=300)


def journal():
    """Why the unit is where it is. Everything in this container is made up."""
    done = inside("systemctl status --no-pager --full octo-pg.service; journalctl -u octo-pg --no-pager -o short-precise | tail -n 60")
    return "\n" + (done.stdout + done.stderr)[-6000:]


def must(text, **variables):
    done = inside(text, **variables)
    require(done.returncode == 0, "准备或核对失败 " + (done.stdout + done.stderr)[-900:] + ("" if done.returncode == 0 else journal()))
    return done.stdout.strip()


def block(name, says=None):
    done = inside(blocks()[name][1])
    text = done.stdout + done.stderr
    met = done.returncode == 0 if says is None else done.returncode != 0 and says in text
    require(met, f"{name} 结果不符 {text[-900:]}" + ("" if met else journal()))


def write(label, slow=False):
    # Commits during the shutdown checkpoint make it fail, and the next start replays the log.
    # The old unit lost commits that came after it, so the writer has to leave it room.
    given = {"WRITERS": 1, "PAUSE": "SELECT pg_sleep(0.1);", "ENOUGH": 20} if slow else {"WRITERS": 8, "PAUSE": "", "ENOUGH": 500}
    must(WRITE, ROUND=label, **given)


def told(label):
    """How many commits the clients were told about, and how many of them are gone."""
    seen, lost = map(int, must(COUNT, ROUND=label).split("|"))
    require(seen >= 10, "写入太少，说明不了问题")
    return seen, lost


def drop_in(text):
    must(f"mkdir -p /run/systemd/system/octo-pg.service.d; printf '{text}' > /run/systemd/system/octo-pg.service.d/test.conf; systemctl daemon-reload")


def held(label, slow=False):
    """Stop while the main process never reacts. systemd kills everything after the time limit."""
    write(label, slow)
    holder = subprocess.Popen(["docker", "exec", HOST, "bash", "-c", HOLD], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        time.sleep(1)
        inside("systemctl stop octo-pg.service")
    finally:
        holder.wait(timeout=60)


def starts(rounds):
    """A start on a busy node succeeds the first time. Type=simple failed 2 of 60 like this, the main process being root at first."""
    busy = subprocess.Popen(["docker", "exec", HOST, "bash", "-c", "for _ in $(seq $((8 * $(nproc)))); do (while [ ! -e /tmp/quiet ]; do :; done) & done; wait"])
    try:
        for n in range(rounds):
            must("systemctl stop octo-pg.service; systemctl reset-failed octo-pg.service 2>/dev/null || true; " + START)
    finally:
        inside("touch /tmp/quiet")
        busy.wait(timeout=60)
    print(f"繁忙时启动 {rounds} 次，均一次成功", flush=True)


def check(rounds):
    total = 0
    for n in range(rounds):
        write(f"plain{n}")
        block("U4")
        must(START)
        seen, lost = told(f"plain{n}")
        require(lost == 0, f"普通停库第 {n + 1} 次丢失 {lost} 条")
        total += seen
    print(f"普通停库 {rounds} 次，已确认 {total} 条，丢失 0 条", flush=True)

    drop_in(r"[Service]\nTimeoutStopSec=10\n")
    held("held")
    block("U4", RECOVERS)
    must(START)
    seen, lost = told("held")
    require(lost == 0, f"到时限强制结束后丢失 {lost} 条")
    print(f"主进程不响应，到时限强制结束后恢复，已确认 {seen} 条，丢失 0 条", flush=True)

    # The unit as it was. Without this loss the rounds above would prove nothing.
    drop_in(r"[Service]\nTimeoutStopSec=10\nKillMode=control-group\n")
    block("U4", "不是 mixed")
    require(must("systemctl is-active octo-pg.service") == "active", "U4 拒绝后主库不应停下")
    for n in range(8):
        drop_in(r"[Service]\nTimeoutStopSec=10\nKillMode=control-group\n")
        held(f"old{n}", slow=True)
        drop_in(r"[Service]\nTimeoutStopSec=10\n")
        done = inside(blocks()["U4"][1])
        if LOST in done.stdout + done.stderr:
            break
        # No commit came after the checkpoint this time. Then U4 calls it clean or asks for the log, and nothing may be gone.
        require(done.returncode == 0 or RECOVERS in done.stderr, "U4 结果不符 " + (done.stdout + done.stderr)[-900:])
        must(START)
        require(told(f"old{n}")[1] == 0, "U4 没有报告丢失，重新启动后却有丢失")
    block("U4", LOST)
    must(START)
    seen, lost = told(f"old{n}")
    require(lost > 0, "旧单元没有重现丢失")
    print(f"反例，旧单元在同样情形下已确认 {seen} 条，启动后丢失 {lost} 条，U4 能够发现", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rounds", type=int, default=10)
    args = parser.parse_args()
    require(args.rounds > 0, "至少停库一次")
    require(docker("container", "inspect", HOST, check=False).returncode, f"{HOST} 已存在，请先核对并删除")
    try:
        docker("run", "-d", "--privileged", "--cgroupns=private", "--name", HOST, "--tmpfs", "/run", "--tmpfs", "/srv/lpmm:size=1g",
               "--entrypoint=sh", POSTGRES, "-c", BOOT)
        for _ in range(180):
            if inside("systemctl is-system-running").stdout.strip() in ("running", "degraded"):
                break
            time.sleep(1)
        else:
            raise LocalError("systemd 没有启动 " + docker("logs", "--tail", "20", HOST, check=False).stdout[-900:])
        docker("cp", SEOUL / "octo-pg.service", f"{HOST}:/etc/systemd/system/octo-pg.service")
        must("chown root:root /etc/systemd/system/octo-pg.service")
        must(PREPARE)
        starts(3 * args.rounds)
        check(args.rounds)
    finally:
        docker("rm", "--force", "--volumes", HOST, check=False)
    print("通过", flush=True)


if __name__ == "__main__":
    os.umask(0o077)
    try:
        main()
    except (LocalError, subprocess.SubprocessError) as error:
        sys.exit(f"失败　{error}")

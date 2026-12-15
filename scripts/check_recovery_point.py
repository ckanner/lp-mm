"""T43. Replay a private PG19 archive to both sides of an operations posting."""
from dataclasses import dataclass
from decimal import Decimal
from hashlib import sha256
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

from check_receipts import balances, browser, cli, exercise, sql
from local_demo import LocalError, child, environment, healthy, require
import services as svc


@dataclass(frozen=True)
class Point:
    name: str
    lsn: str
    tables: dict
    ledger: dict


def configure(root, settings):
    with (root / "data/postgresql.conf").open("a", encoding="utf8") as conf:
        conf.write("\n" + settings + "\n")


def tables(root):
    # Hash ordered rows on the server. No business or login data in reports.
    names = sql(root, """SELECT relname FROM pg_class
       WHERE relnamespace='public'::regnamespace AND relkind='r'
       AND relpersistence='p' ORDER BY relname""").splitlines()
    required = {"lpmm_receipt_checks", "lpmm_receipt_imports", "lpmm_receipt_policy", "lpmm_receipt_events",
                "ops_movement_proofs", "ops_cash_proofs", "ops_movement_legs",
                "ledger_accounts", "lpmm_runtime_versions", "lpmm_runtime_seed"}
    require(required.issubset(names) and all(re.fullmatch("[a-z_][a-z0-9_]*", n) for n in names),
            "常驻库持久表清单不完整")
    queries = ["BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY", "SET LOCAL TIME ZONE 'UTC'"]
    for name in names:
        queries.append(f"""SELECT encode(sha256(convert_to(
          coalesce(jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t)), '[]')::text,'UTF8')), 'hex')
          FROM public."{name}" AS t""")
    values = sql(root, ";".join([*queries, "COMMIT"])).splitlines()
    require(len(values) == len(names) and all(re.fullmatch("[a-f0-9]{64}", v) for v in values),
            "逐表摘要无效")
    return dict(zip(names, values))


def mark(root, name):
    # The browser has exited. No other client or worker advances the data.
    lsn = sql(root, f"SELECT pg_create_restore_point('{name}')")
    require(re.fullmatch("[0-9A-F]+/[0-9A-F]+", lsn), "恢复点位置错误")
    return Point(name, lsn, tables(root), balances(root))


def archived(root, archive):
    name = sql(root, "SELECT pg_walfile_name(pg_switch_wal())")
    require(re.fullmatch("[0-9A-F]{24}", name), "归档名称无效")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        target = archive / name
        if target.is_file() and target.stat().st_size == 16 * 1024 * 1024:
            return
        time.sleep(0.1)
    raise LocalError("事务日志未归档")


def verify(root, point):
    state = sql(root, """SELECT pg_is_in_recovery(),pg_get_wal_replay_pause_state(),
        pg_last_wal_replay_lsn(),current_setting('transaction_read_only'),
        current_setting('archive_mode'),current_setting('listen_addresses')=''""")
    require(state == f"t|paused|{point.lsn}|on|off|t", "恢复点位置或只读隔离不符")
    require(balances(root) == point.ledger, "恢复点逐户余额不符")
    require(tables(root) == point.tables, "恢复点逐表数据不符")


def clone(base, backup, archive, point, name):
    root = svc.home(base / name, True)
    data = root / "data"
    shutil.copytree(backup, data)
    # Restored copies have private sockets and never bind to a runtime.
    configure(root, f"""
unix_socket_directories = '{root}'
lpmm.runtime = 'recovery-only'
archive_mode = off
archive_command = ''
default_transaction_read_only = on
hot_standby = on
restore_command = 'cp {archive}/%f "%p"'
recovery_target_name = '{point.name}'
recovery_target_action = 'pause'
""")
    (data / "recovery.signal").touch(exist_ok=False)
    return root


def missing_segment(base, backup, archive, point, segment):
    subset = base / "incomplete"
    subset.mkdir()
    for path in archive.iterdir():
        if path.name != segment and re.fullmatch("[0-9A-F]{24}", path.name):
            os.link(path, subset / path.name)
    root = clone(base, backup, subset, point, "gap")
    # A clean refusal at the missing WAL record is the only acceptable outcome.
    # A timeout, unrelated startup failure or partial recovery must fail.
    with subprocess.Popen([svc.pg_tools() / "postgres", "-D", root / "data"],
                          cwd=root, env=environment(root), start_new_session=True,
                          stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                          stderr=subprocess.PIPE) as process:
        try:
            _, log = process.communicate(timeout=15)
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=10)
    require(process.returncode == 1 and
            b"recovery ended before configured recovery target was reached" in log,
            "归档缺段未被明确拒绝")
    print("缺少目标日志段时拒绝恢复通过", flush=True)


def recover(base, backup, archive, point):
    root = clone(base, backup, archive, point, point.name)
    with child([svc.pg_tools() / "postgres", "-D", root / "data"], root, environment(root)) as reader:
        deadline = time.monotonic() + 25
        while time.monotonic() < deadline:
            healthy([reader])
            try:
                state = sql(root, "SELECT pg_get_wal_replay_pause_state()")
            except LocalError:
                state = ""
            if state == "paused":
                break
            time.sleep(0.1)
        else:
            raise LocalError("未在指定恢复点暂停")
        verify(root, point)
        healthy([reader])


def drill(base):
    source = svc.home(base / "primary", True)
    archive, backup = base / "archive", base / "cold"
    archive.mkdir()
    svc.backend(source)
    svc.build_web("ops")
    svc.initdb(source, svc.pg_tools())
    configure(source, f"""
archive_mode = on
archive_command = 'cp "%p" {archive}/%f.part && mv {archive}/%f.part {archive}/%f'
""")
    with svc.database(source):
        svc.tls(source)
        svc.maintenance(source, "migrate")
        svc.maintenance(source, "seed")
        svc.maintenance(source, "onboard", "test-receipt")
        require(sql(source, "SHOW archive_mode") == "on", "主库归档未开启")
    require(not (source / "data/postmaster.pid").exists(), "制作冷备前必须正常停库")
    shutil.copytree(source / "data", backup)
    with svc.database(source):
        sql(source, "SELECT pg_switch_wal()")
        initial, counter, _, later = exercise(source)
        before = mark(source, "before_registration")
        require(initial == before.ledger, "待核对阶段余额变化")
        browser(source, None, None, registration_only=True)
        after = mark(source, "after_registration")
        expected = initial.copy()
        expected["issuer", "inventory", "USDT"] += Decimal("1.25")
        expected["issuer", counter, "USDT"] -= Decimal("1.25")
        require(after.ledger == expected and before.lsn != after.lsn and
                before.tables["ops_movement_legs"] != after.tables["ops_movement_legs"],
                "恢复点没有覆盖实际登记")
        # Force a committed change beyond both targets. Restoring through
        # the end of WAL, or just checking balances, must fail comparison.
        cli(source, "authorize", "AUTHORIZED")
        cli(source, "import", "IMPORTED", later, sha256(later).hexdigest().encode())
        cli(source, "disable", "DISABLED")
        require(tables(source)["lpmm_receipt_imports"] != after.tables["lpmm_receipt_imports"]
                and balances(source) == after.ledger, "目标后的原件未形成可区分状态")
        segment = sql(source, f"SELECT pg_walfile_name('{after.lsn}'::pg_lsn)")
        archived(source, archive)
        require(re.fullmatch("[0-9A-F]{24}", segment) and (archive / segment).is_file(), "缺少目标日志段")
    missing_segment(base, backup, archive, after, segment)
    for point in (before, after):
        recover(base, backup, archive, point)
        print(f"{point.name} 只读回放与目标一致，核对 {len(point.tables)} 张持久表和 {len(point.ledger)} 个账户", flush=True)


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-pitr-", dir="/tmp") as tmp:
        drill(Path(tmp).resolve())


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "定点恢复验收失败", file=sys.stderr)
        sys.exit(1)

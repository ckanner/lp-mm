"""BG09. Race authorization with revocation, and receipt lookup with import."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from hashlib import sha256
import json
import os
import shutil
from pathlib import Path
import subprocess
import sys
import tempfile
import time

from check_receipts import TEST, balances, cli, exercise, sql
from check_services import sql_command
from local_demo import LocalError, environment, require, run
import services as svc


def wait_locks(root, expected, *, lookup=None):
    # Match the audit blocker, the authorizer waiting on the audit insert
    # and finally the disabler waiting on either policy or audit. Waiting on
    # audit twice is the original bug. Let it complete and check its effect.
    waits = "locktype='advisory'" if lookup is not None else "relation='lpmm_receipt_policy'::regclass"
    query = f"""SELECT count(DISTINCT pid) FROM pg_locks WHERE
      (relation='lpmm_receipt_events'::regclass AND granted AND mode='AccessExclusiveLock')
       OR (NOT granted AND (relation='lpmm_receipt_events'::regclass OR {waits}))"""
    deadline = time.monotonic() + 2
    while time.monotonic() < deadline:
        require(lookup is None or not lookup.done(), "并发回查在导入事务提交前已返回")
        if sql(root, query) == str(expected):
            return
        time.sleep(0.02)
    raise LocalError(f"未观察到预期的 {expected} 个并发数据库会话")


@contextmanager
def pause_audit(root):
    # Use a disposable connection. Closing it also releases the table lock
    # if either participant fails to reach its expected wait.
    with subprocess.Popen(sql_command(root, "lpmm_test"), cwd=root, env=environment(root),
                          stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL) as gate:
        try:
            gate.stdin.write(b"BEGIN; SET LOCAL idle_in_transaction_session_timeout='15s'; "
                             b"LOCK TABLE lpmm_receipt_events IN ACCESS EXCLUSIVE MODE;\n")
            gate.stdin.flush()
            wait_locks(root, 1)
            yield
        finally:
            try:
                gate.communicate(b"ROLLBACK;\n", timeout=5)
            except subprocess.TimeoutExpired:
                gate.kill()
                raise
        require(gate.returncode == 0, "审计锁未正常释放")


def race(root):
    before, counter, prior, raw = exercise(root)
    digest = sha256(raw).hexdigest().encode()
    policy = sha256((root / "receipt-policy.json").read_bytes()).hexdigest().encode()
    empty = "SELECT count(*) FROM lpmm_receipt_policy"
    require(sql(root, empty) == "0", "竞争前必须无生效策略")
    with ThreadPoolExecutor(max_workers=2) as pool:
        with pause_audit(root):
            authorize = pool.submit(cli, root, "authorize", "AUTHORIZED", digest=policy)
            wait_locks(root, 2)
            disable = pool.submit(cli, root, "disable", "DISABLED")
            wait_locks(root, 3)
        authorize.result()
        disable.result()
    require(sql(root, empty) == "0", "撤权已返回 DISABLED，仍有生效策略")
    require(sql(root, """SELECT result FROM lpmm_receipt_events ORDER BY occurred DESC LIMIT 2""")
            .splitlines() == ["DISABLED", "AUTHORIZED"], "授权和撤权审计顺序不符")
    cli(root, "import", None, raw)
    cli(root, "lookup", "NOT_FOUND", digest, digest)
    cli(root, "lookup", "RECORDED", prior, prior)
    # The same signed document must work after a distinct authorization.
    cli(root, "authorize", "AUTHORIZED", digest=policy)
    with ThreadPoolExecutor(max_workers=2) as pool:
        with pause_audit(root):
            imported = pool.submit(cli, root, "import", "IMPORTED", raw, digest)
            wait_locks(root, 2)
            lookup = pool.submit(cli, root, "lookup", "RECORDED", digest, digest)
            # A lookup of the same digest must wait for the outer commit.
            wait_locks(root, 3, lookup=lookup)
        imported.result()
        lookup.result()
    cli(root, "disable", "DISABLED")
    cli(root, "lookup", "RECORDED", digest, digest)
    # Both attempts share the same envelope digest. Only the second one
    # is backed by a committed import. Neither can affect account balances.
    attempts = sql(root, """SELECT e.digest FROM lpmm_receipt_events e
        JOIN lpmm_receipt_imports i USING(digest)
        GROUP BY e.digest HAVING count(*) FILTER (WHERE result='REJECTED')=1
         AND count(*) FILTER (WHERE result='IMPORTED')=1 AND count(*)=2""")
    require(attempts == digest.decode(), "撤权拒绝与重新授权后的导入审计不匹配")
    require(balances(root) == before, "并发授权及导入改变了账户余额")
    expiry(root, counter)


def expiry(root, counter):
    # A short authorization must not survive waiting for its audit INSERT.
    # Use the primary clock as the oracle for expiry, never process timing.
    def short_policy():
        scope = cli(root, "scope", "INSTANCE")
        samples = json.loads(run([shutil.which("node"), TEST, "samples"], root,
                                 "生成短期样例失败", payload=json.dumps([scope.decode(), counter, 3000]).encode()))
        policy = samples["policy"].encode()
        (root / "receipt-policy.json").write_bytes(policy)
        return samples, sha256(policy).hexdigest().encode()

    def expire():
        sql(root, "SELECT pg_sleep(3.1)")
        require(sql(root, """SELECT bool_and(clock_timestamp() >=
              (convert_from(policy,'UTF8')::jsonb->>'ValidUntil')::timestamptz)
              FROM lpmm_receipt_policy""") == "t", "测试授权尚未到期")

    before = balances(root)
    with ThreadPoolExecutor(max_workers=2) as pool:
        samples, policy = short_policy()
        cli(root, "authorize", "AUTHORIZED", digest=policy)
        old, new = (samples[key].encode() for key in ("prior", "fresh"))
        recorded = cli(root, "import", "IMPORTED", old)
        with pause_audit(root):
            replay = pool.submit(cli, root, "import", None, old)
            pending = pool.submit(cli, root, "import", None, new)
            wait_locks(root, 3)
            expire()
        replay.result()
        pending.result()
        cli(root, "lookup", "RECORDED", recorded, recorded)
        missing = sha256(new).hexdigest().encode()
        cli(root, "lookup", "NOT_FOUND", missing, missing)
        require(sql(root, """SELECT count(*) FROM lpmm_receipt_events
                WHERE result='REJECTED' AND digest IN ('%s','%s')""" %
                (recorded.decode(), missing.decode())) == "2", "过期导入或重放漏记拒绝")
        _, replacement = short_policy()
        with pause_audit(root):
            renewal = pool.submit(cli, root, "authorize", None)
            wait_locks(root, 2)
            expire()
        renewal.result()
        current = sql(root, "SELECT encode(sha256(policy),'hex') FROM lpmm_receipt_policy")
        require(current == policy.decode() and current != replacement.decode(), "过期替换未回滚")
    cli(root, "disable", "DISABLED")
    require(balances(root) == before, "等待过期改变了账务")
    print("审计等待跨过有效期，首次导入、原件重放和替换授权均回滚")


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-revoke-", dir="/tmp") as tmp:
        root = svc.home(Path(tmp).resolve() / "host", True)
        svc.backend(root, fixture=True)
        with svc.database(root, create=True):
            svc.maintenance(root, "migrate")
            svc.maintenance(root, "seed")
            svc.maintenance(root, "onboard", "test-receipt")
            race(root)
    print("空策略并发授权与撤权、拒绝新凭据、重新授权及并发按摘要查回通过")


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "收款凭据并发验收失败", file=sys.stderr)
        sys.exit(1)

"""T44: query an existing receipt during a blocked global budget decision."""
from concurrent.futures import ThreadPoolExecutor, wait
from contextlib import contextmanager
from decimal import Decimal
import json
import os
from select import select
import subprocess
import sys
import time

from local_demo import LocalError, require
import stream_staircase as stairs
from stream_probe import local, svc


@contextmanager
def hold_budget(root):
    # This test connection only locks the synthetic issuer row. EOF rolls
    # it back even on probe failure. Neither service pool is used to observe.
    sql = b"""BEGIN;
    SET LOCAL idle_in_transaction_session_timeout = '7s';
    SELECT 'locked' FROM budget_heads
      WHERE entity_id='issuer' AND institution_id='' AND asset='' FOR UPDATE;
    """
    with subprocess.Popen(svc.sql_command(root, "lpmm_test"), env=local.environment(root),
                          cwd=root, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL) as holder:
        try:
            holder.stdin.write(sql)
            holder.stdin.flush()
            require(select([holder.stdout], [], [], 3)[0] and holder.stdout.readline() == b"locked\n",
                    "未取得隔离库全局额度锁")
            yield
            require(holder.poll() is None, "全局额度锁提前释放")
        finally:
            holder.stdin.close()
            holder.wait(timeout=8)


def waiting(root):
    sql = b"""SELECT count(*) FROM pg_stat_activity WHERE usename='lpmm_app'
        AND state='active' AND wait_event_type='Lock' AND query LIKE '-- name: LockBudget %';"""
    return int(local.run(svc.sql_command(root, "lpmm_test"), root, "查询锁等待失败", payload=sql, timeout=2))


def session_waits(root):
    sql = b"""SELECT count(*) FROM pg_stat_activity WHERE usename='lpmm_app'
        AND state='active' AND wait_event_type='Lock' AND query LIKE '-- name: LockSession %';"""
    return int(local.run(svc.sql_command(root, "lpmm_test"), root, "查询会话等待失败", payload=sql, timeout=2))


def check(before, after, completed, latency, expected, actual):
    require(completed and 0 < latency < 1_000_000 and actual == [expected], "原号未在全局锁释放前的一秒内查回")
    require(before == after == 3, "决策等待数不符，未证明保留连接")


def run(site, names, accounts):
    root, ports = site
    writers, reader = accounts[:-1], accounts[-1:]
    n = len(writers)
    with ThreadPoolExecutor(max_workers=3*n+1) as pool, ThreadPoolExecutor(max_workers=4) as jobs:
        initial = stairs.trade(root, pool, accounts, 0, ports)
        query = dict(pair="BTC/USDT", side="BUY", quantity="0.01")
        quotes = stairs.burst(pool, root, "quote", writers, "quotes", [query]*n, ports=ports)
        bodies = [dict(clientOrderId="stairs-1", quoteId=q["quoteId"], quantity="0.01", seenPrice="70070")
                  for q in quotes]
        with hold_budget(root):
            orders = jobs.submit(stairs.burst, pool, root, "order", writers, "orders", bodies, ports=ports)
            until = time.monotonic()+1.5
            while (before := waiting(root)) < 3 and time.monotonic() < until:
                time.sleep(.01)
            require(before >= 3 and not orders.done(), "未观察到并发订单在额度锁排队")
            # Every session behind the lock simultaneously asks for its
            # previous receipt by both supported paths. Check that a fourth
            # session can still read before the blocked decisions commit.
            old = [dict(clientOrderId="stairs-0", quoteId=r["quoteId"], quantity="0.01", seenPrice="70070")
                   for r in initial[:-1]]
            retry = jobs.submit(stairs.burst, pool, root, "replay", writers, "orders", old, ports=ports)
            read = jobs.submit(stairs.burst, pool, root, "lookup", writers, "orders/by-client-id/stairs-0", ports=ports)
            pending = [orders, retry, read]
            require(not wait(pending, timeout=.12)[0], "同会话旧单未等待新事务")
            start = time.monotonic_ns()
            lookup = jobs.submit(stairs.burst, pool, root, "lookup", reader, "orders/by-client-id/stairs-0", ports=ports)
            done, _ = wait([lookup], timeout=1)
            latency = (time.monotonic_ns()-start+999)//1000
            after = waiting(root)
            require(not any(job.done() for job in pending), "额度锁未持续阻塞新单及同会话旧单")
            locks = session_waits(root)
        require(retry.result() == read.result() == initial[:-1], "同会话原号重试回执不符")
        booked = orders.result()
        found = lookup.result()
        replay = stairs.burst(pool, root, "replay", writers, "orders", bodies, ports=ports)
        original = stairs.burst(pool, root, "lookup", writers, "orders/by-client-id/stairs-1", ports=ports)
        require(booked == replay == original, "排队订单回执不一致")
    data = local.run(svc.sql_command(root, "lpmm_test"), root, "查看隔离账本失败", payload=stairs.BOOKS)
    stairs.verify_books(names, [n+1, n], initial+booked, json.loads(data, parse_float=Decimal))
    print(json.dumps(dict(blocked=[before, after], session_waits=locks, lookup_before_release=bool(done), observation_us=latency,
                          orders=len(initial+booked), canScale=False, canRelease=False)), flush=True)
    check(before, after, done, latency, initial[-1], found)
    require(locks == 0, "同会话请求占用交易池等待会话锁")


def main():
    os.umask(0o077)
    names = ["client"] + [f"test-acc{i}" for i in range(1, 4)]
    with stairs.installation(names) as site:
        (_, accounts), = stairs.sign_in([site], names)
        run(site, names, accounts)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError, ValueError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "额度锁并发验证失败", file=sys.stderr)
        sys.exit(1)

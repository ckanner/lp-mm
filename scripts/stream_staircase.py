"""T44 manual staircase. No user installation or external exchange connections."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from decimal import Decimal
import argparse
import json
import math
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from threading import Barrier, Event
import time

from local_demo import LocalError, require
from stream_probe import HOST, PORTS, local, login, svc


def levels(raw):
    result = tuple(int(v) for v in raw.split(","))
    if not result or sorted(set(result)) != list(result) or min(result) < 2 or max(result) > 60 or sum(result) > 120:
        raise argparse.ArgumentTypeError("梯度须严格递增，单档 2～60、累计不超过 120")
    return result


def report(label, size, samples):
    values = sorted((end - begin + 999) // 1000 for begin, end, _, _ in samples)
    peak = current = 0
    for _, change in sorted(moment for start, end, _, _ in samples for moment in ((start, 1), (end, -1))):
        current += change
        peak = max(peak, current)
    elapsed = max(s[1] for s in samples) - min(s[0] for s in samples)
    status = Counter(s[2] for s in samples)
    require(len(values) == size and current == 0 and min(values) > 0 and (peak >= 2 or size == 1), "未形成同步负载")
    data = dict(group=label, size=size, peak=peak, duration_us=(elapsed+999)//1000,
                requests_per_sec_x1000=size*10**12//elapsed, status=dict(status))
    for q in (50, 95, 99, 100):
        data[f"p{q}_us"] = values[math.ceil(size*q/100)-1]
    print(json.dumps(data, sort_keys=True), flush=True)
    return status


def burst(pool, root, group, accounts, path, bodies=None):
    count = len(accounts)
    barrier = Barrier(count, timeout=30)

    def send(i):
        barrier.wait()
        start = time.monotonic_ns()
        try:
            status, _, payload = local.request(root, PORTS[1], HOST, "/v1/" + path,
                                              bodies[i] if bodies else None, accounts[i])
            end = time.monotonic_ns()
            return start, end, status, json.loads(payload)
        except (OSError, ValueError):
            return start, time.monotonic_ns(), 0, {}

    samples = list(pool.map(send, range(count)))
    status = report(group, count, samples)
    allowed = {200, 201} if path == "orders" else {200}
    if group == "overload":
        require(status[429] > 0 and status[200] > 0 and set(status) == {200, 429}
                and all(r["code"] == "RATE_LIMITED" for _, _, s, r in samples if s == 429),
                "未确认交易员只读行情限流")
    elif set(status) - allowed:
        if group == "order":
            # No submission retry under uncertainty. Query only the stable
            # per-account identifier and preserve a failed measurement.
            found = 0
            for i, (_, _, code, _) in enumerate(samples):
                if code in allowed:
                    continue
                reply, _, _ = local.request(root, PORTS[1], HOST,
                                             "/v1/orders/by-client-id/" + bodies[i]["clientOrderId"], headers=accounts[i])
                found += reply == 200
            print(json.dumps({"unknown_orders_found": found}), flush=True)
        raise LocalError(f"{group} 出现异常响应，保留本轮失败")
    return [r for _, _, _, r in samples]


def lock_samples(root, stop):
    # Only aggregate counts leave PostgreSQL. No statements, users or IDs.
    sql = b"""SELECT count(*), count(*) FILTER (WHERE wait_event_type='Lock'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockRiskBook %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockRiskPosition %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockTradingStock %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockBudget %')
      FROM pg_stat_activity WHERE usename='lpmm_app' AND state='active';"""
    command = svc.sql_command(root, "lpmm_test")
    samples = []
    while True:
        line = local.run(command, root, "主库并发采样失败", payload=sql)
        samples.append(tuple(int(v) for v in line.strip().split(b"|")))
        if stop.wait(.025):
            return samples


def sample_orders(root, pool, auth, orders):
    stop = Event()
    with ThreadPoolExecutor(max_workers=1) as observer:
        watch = observer.submit(lock_samples, root, stop)
        try:
            result = burst(pool, root, "order", auth, "orders", orders)
        finally:
            stop.set()
            snapshots = watch.result()
            meta = dict(size=len(auth), samples=len(snapshots))
            for key, values in zip(("active", "waiting", "risk_book", "position", "stock", "budget"),
                                   zip(*snapshots), strict=True):
                meta[key] = max(values)
            print(json.dumps({"pg_peak": meta}, sort_keys=True), flush=True)
    return result


def trade(root, pool, auth, wave):
    n = len(auth)
    query = {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.01"}
    quotes = burst(pool, root, "quote", auth, "quotes", [query]*n)
    require(len({q["quoteId"] for q in quotes}) == n and all(q["levels"][0]["price"] == "70070"
            and q["pair"] == query["pair"] and q["side"] == "BUY" for q in quotes), "报价不符")
    reference = f"stairs-{wave}"
    orders = [dict(clientOrderId=reference, quoteId=q["quoteId"], quantity="0.01", seenPrice="70070") for q in quotes]
    receipts = sample_orders(root, pool, auth, orders)
    for q, item in zip(quotes, receipts):
        require(item["clientOrderId"] == reference and item["quoteId"] == q["quoteId"]
                and item["amount"] == "700.7" and item["price"] == "70070"
                and all(item[k] == v for k, v in query.items())
                and local.trading_time(q["serverTime"]) <= local.trading_time(item["filledAt"])
                <= local.trading_time(q["expiresAt"]), "跨商户回执或时效不符")
    replay = burst(pool, root, "replay", auth, "orders", orders)
    original = burst(pool, root, "lookup", auth, "orders/by-client-id/" + reference)
    require(receipts == replay == original, "重放或原号回执变化")
    return receipts


def exercise(root, names, steps, readers):
    # Existing authorization code enforces 20 logins per IP per UTC
    # minute. Provision the sessions before measuring the trading bursts.
    dealer = login(root, "dealer")
    accounts = []
    for i, name in enumerate(names):
        if i and i % 18 == 0:
            time.sleep(60 - time.time() % 60 + 0.25)
        accounts.append(login(root, "customer", name))
    receipts = []
    with ThreadPoolExecutor(max_workers=max(readers, max(steps))) as pool:
        for wave, n in enumerate(steps):
            receipts.extend(trade(root, pool, accounts[:n], wave))
        # Only a read-only request is sent beyond the per-user budget.
        burst(pool, root, "overload", [dealer]*readers, "trader/depth")
        time.sleep(1.1)
        book, = burst(pool, root, "recovered", [dealer], "trader/depth")
        require(book.get("source") == "local" and book["observedAt"] <= book["serverTime"] < book["expiresAt"]
                and 0 < Decimal(book["bids"][0]["price"]) < Decimal(book["asks"][0]["price"]), "行情未恢复")
    count = sum(steps)
    for key in ("quoteId", "fillId", "orderId"):
        require(len({item[key] for item in receipts}) == count, "订单标识不唯一")
    sql = b"""SELECT (SELECT count(*) FROM customer_trades), (SELECT count(*) FROM order_receipts),
        (SELECT count(*) FROM journals WHERE event_kind='CLIENT_TRADE'), (SELECT count(*) FROM obligations),
        (SELECT count(*) FROM venue_orders), (SELECT trim_scale(net) FROM positions WHERE instrument='BTC/USDT');"""
    actual = local.run(svc.sql_command(root, "lpmm_test"), root, "主库检查失败", payload=sql)
    values = actual.decode().strip().split("|")
    require(values[:5] == [str(count)]*4 + ["0"] and Decimal(values[5]) == Decimal("-0.01")*count, "主库数量或头寸错误")
    print(json.dumps({"orders": count, "replays": count, "unhedgedBTC": values[5], "canScale": False}), flush=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--customers", type=levels, default=(10, 30, 50))
    parser.add_argument("--readers", type=int, default=96)
    args = parser.parse_args()
    if not 64 <= args.readers <= 120:
        parser.error("--readers 限 64～120")
    os.umask(0o077)
    names = ["client"] + [f"test-acc{i}" for i in range(1, max(args.customers))]
    with tempfile.TemporaryDirectory(prefix="lpmm-stairs-", dir="/tmp") as work:
        root = svc.home(Path(work).resolve() / "isolated", True)
        svc.backend(root)
        with svc.database(root, create=True):
            svc.tls(root)
            svc.maintenance(root, "migrate")
            svc.maintenance(root, "seed")
            for account in names[1:]:
                svc.maintenance(root, "onboard", account)
            with svc.service(root, "worker") as worker, svc.service(root, "platform", ports=PORTS) as api:
                exercise(root, names, args.customers, args.readers)
                local.healthy([worker, api])


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError, ValueError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "梯度负载验证失败", file=sys.stderr)
        sys.exit(1)

"""T44 local HTTP burst. A fresh persistent installation, synthetic accounts only."""
from concurrent.futures import ThreadPoolExecutor
from decimal import Decimal
from pathlib import Path
from threading import Barrier
import json
import math
import os
import subprocess
import sys
import tempfile
import time

import local_demo as local
import services as svc
from local_demo import LocalError, require

PORTS = (5673, 8680)
HOST = f"platform.localhost:{PORTS[0]}"
CUSTOMERS = ("client", "test-acc1", "test-acc2", "test-acc3", "test-acc4")
ROUNDS = 3


def login(root, role, account="client", *, ports=PORTS):
    path = "users.json" if account == "client" else f"users-{account}.json"
    test_user = json.loads((root / path).read_bytes())[role]
    status, headers, payload = local.request(
        root, ports[1], f"platform.localhost:{ports[0]}", "/v1/session/login", local.login_body(test_user))
    require(status == 200 and headers.get("Set-Cookie", "").startswith("__Host-lpmm-"), "隔离账户登录失败")
    info = json.loads(payload)
    require(info["role"] == role and info["principal"] == test_user["username"], "登录角色错误")
    auth = {"Cookie": headers["Set-Cookie"].split(";")[0], "X-CSRF-Token": info["csrf"]}
    if role == "customer":
        require(info["account"] == account, "登录商户错误")
        auth["X-Account-ID"] = account
    return auth


def timed(root, auth, path, body=None):
    start = time.monotonic_ns()
    code, _, payload = local.request(root, PORTS[1], HOST, "/v1/" + path, body, auth)
    done = time.monotonic_ns()
    require(code == 200 or (code == 201 and path == "orders"), f"接口 {path.split('/')[0]} HTTP {code}")
    return json.loads(payload), (start, done)


def buy(root, auth, barrier, index):
    quote = {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"}
    barrier.wait()
    q, qt = timed(root, auth, "quotes", quote)
    require(q["pair"] == quote["pair"] and q["side"] == "BUY" and q["quoteId"]
            and q["levels"][0] == {"price": "70070", "quantity": "0.05"}, "询价档位不符")
    # Deliberately use the same client identifier in five separate scopes.
    intent = {"clientOrderId": f"wave-{index}", "quoteId": q["quoteId"], "quantity": "0.05", "seenPrice": "70070"}
    receipt, ot = timed(root, auth, "orders", intent)
    require(all(receipt[k] == v for k, v in quote.items()) and receipt["price"] == "70070"
            and receipt["amount"] == "3503.5" and receipt["clientOrderId"] == intent["clientOrderId"]
            and receipt["quoteId"] == q["quoteId"] and receipt["orderId"] and receipt["fillId"]
            and local.trading_time(q["serverTime"]) <= local.trading_time(receipt["filledAt"])
            <= local.trading_time(q["expiresAt"]), "客户成交回执不符")
    repeat, rt = timed(root, auth, "orders", intent)
    found, ft = timed(root, auth, "orders/by-client-id/" + intent["clientOrderId"])
    require(repeat == receipt == found, "幂等重放或同号查单不符")
    return receipt, dict(quote=qt, order=ot, replay=rt, lookup=ft)


def depth(root, dealer, barrier):
    barrier.wait()
    data, dt = timed(root, dealer, "trader/depth")
    require(data["pair"] == "BTC/USDT" and data["source"] == local.FIXTURE_ORIGIN
            and data["observedAt"] <= data["serverTime"] < data["expiresAt"]
            and 0 < Decimal(data["bids"][0]["price"]) < Decimal(data["asks"][0]["price"]),
            "无效行情快照")
    return None, dict(depth=dt)


def summarize(rows, kind):
    costs = sorted((end - start + 999) // 1000 for _, trace in rows if kind in trace
                   for start, end in [trace[kind]])
    require(len(costs) == len(CUSTOMERS) * ROUNDS and min(costs) > 0, "请求计数不完整")
    return {"count": len(costs), "p95_us": costs[math.ceil(len(costs) * .95)-1], "max_us": max(costs)}


def exercise(root):
    auth = [login(root, "customer", name) for name in CUSTOMERS]
    dealer = login(root, "dealer")
    rows, concurrent = [], []
    n = len(CUSTOMERS)
    with ThreadPoolExecutor(max_workers=2*n) as pool:
        for index in range(ROUNDS):
            barrier = Barrier(2*n, timeout=8)
            tasks = [pool.submit(buy, root, a, barrier, index) for a in auth]
            tasks.extend(pool.submit(depth, root, dealer, barrier) for _ in auth)
            wave = [f.result(timeout=20) for f in tasks]
            rows.extend(wave)
            events = sorted((at, weight) for _, trace in wave for start, end in trace.values()
                            for at, weight in ((start, 1), (end, -1)))
            peak = active = 0
            for _, delta in events:
                active += delta
                peak = max(peak, active)
            require(peak >= 2 and active == 0, "本轮请求没有实际并行")
            concurrent.append(peak)
            if index+1 < ROUNDS:
                time.sleep(1)  # Platform depth refresh period after a successful read.
    for field in ("orderId", "fillId", "quoteId"):
        require(len({item[field] for item, _ in rows if item}) == n * ROUNDS, "跨商户或跨轮次回执冲突")
    sql = b"""SELECT (SELECT count(*) FROM customer_trades), (SELECT count(*) FROM order_receipts),
        (SELECT count(*) FROM journals WHERE event_kind='CLIENT_TRADE'), (SELECT count(*) FROM obligations),
        (SELECT count(*) FROM venue_orders), (SELECT trim_scale(net) FROM positions WHERE instrument='BTC/USDT');"""
    count = str(n * ROUNDS)
    actual = local.run(svc.sql_command(root, "lpmm_test"), root, "核对主库失败", payload=sql)
    require(actual.decode().strip().split("|") == [count]*4 + ["0", "-0.75"], "主库成交、分录、待交收或敞口不符")
    summary = {k: summarize(rows, k) for k in ("quote", "order", "replay", "lookup", "depth")}
    print(json.dumps({"rounds": ROUNDS, "peak_inflight": concurrent, "tls": summary, "committed_orders": int(count),
                      "venue_orders": 0, "canScale": False, "canRelease": False}, sort_keys=True))


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-load-", dir="/tmp") as work:
        root = svc.home(Path(work).resolve() / "isolated", True)
        svc.backend(root, fixture=True)
        with svc.database(root, create=True):
            svc.tls(root)
            svc.maintenance(root, "migrate")
            svc.maintenance(root, "seed")
            for account in CUSTOMERS[1:]:
                svc.maintenance(root, "onboard", account)
            with svc.service(root, "worker") as worker, svc.service(root, "platform", ports=PORTS) as api:
                exercise(root)
                local.healthy([worker, api])


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError, KeyError, ValueError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "隔离并发验证失败", file=sys.stderr)
        sys.exit(1)

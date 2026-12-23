"""Exercise one isolated automatic desk against a single, process-local spot simulator."""
import argparse
from contextlib import contextmanager
from datetime import datetime
from decimal import Decimal
import http.client
import json
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys
import time
from zoneinfo import ZoneInfo

import hedge_band
import hedge_ledger
import local_demo as app
from local_demo import LocalError, require
import rehearse_local as trial
import rehearse_policy as policy

ZONE = ZoneInfo("Asia/Hong_Kong")
STOP_ID = "hedge-stop"
CASES = (*app.HEDGE_MODES, "band")
COUNT = {"sends", "writes", "lookups", "fillQueries", "empty", "reconnects", "rebuilds"}


def private_json(path, limit, message, *, replaced=False):
    # The worker atomically replaces the counter file. An open, unlinked
    # observation still describes one complete cut of the simulator.
    def unique(pairs):
        result = dict(pairs)
        require(len(result) == len(pairs), message)
        return result

    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as fd:
            info = os.fstat(fd.fileno())
            require(stat.S_ISREG(info.st_mode) and info.st_uid == os.geteuid()
                    and (info.st_nlink == 1 or replaced and info.st_nlink == 0)
                    and stat.S_IMODE(info.st_mode) == 0o600 and 0 < info.st_size <= limit, message)
            raw = fd.read(limit+1)
            require(len(raw) == info.st_size, message)
            result = json.loads(raw, object_pairs_hook=unique)
    except (OSError, ValueError, RecursionError):
        raise LocalError(message) from None
    require(type(result) is dict, message)
    return result


def note(root, mode):
    message = "本机模拟计数记录无效"
    result = private_json(root / "hedge.json", 512, message, replaced=True)
    require(result.keys() == COUNT | {"mode", "open", "pending", "writeUs", "writeHash"}
            and result["mode"] == mode and type(result["open"]) is type(result["pending"]) is bool
            and all(type(result[k]) is int and result[k] >= 0 for k in COUNT), message)
    require(result["writes"] == result["sends"] and result["fillQueries"] + result["empty"] <= result["lookups"]
            and (not result["open"] or result["pending"]), "模拟器写入或未决状态不符")
    hedge_ledger._wire(result)
    return result


@contextmanager
def sites(root, mode):
    require(mode in app.HEDGE_MODES and not any(k.upper().startswith("PG")
            or k.upper().endswith(("_DSN", "DATABASE_URL")) for k in os.environ), "本机模拟必须独占临时数据库")
    tools = Path(os.environ.get("LPMM_TEST_PG_BIN", ""))
    body = app.migrations(app.BACKEND / "db" / "migrations")
    app.build(root, body, hedge=mode)
    app.certificate(root)
    require(not app.STOP, "演练已中断")
    with app.database(root, tools), app.child([root / "lpmm", "--local-demo"], root,
                                              app.api_environment(root), body=body) as service:
        for api, host, path in ((8080, trial.PLATFORM, "/healthz"), (8081, trial.OPERATIONS, "/ops/healthz")):
            app.wait_for(root, [service], api, host, path)
        require(not app.STOP, "演练已中断")
        users = private_json(root / "users.json", 8192, "本机临时身份异常")
        require(set(users) == trial.ROLES, "临时身份范围不符")
        first = note(root, mode)
        require(not any(first[k] for k in COUNT | {"open", "pending"}), "首笔客户成交前出现外单")
        yield service, tools, users
        app.healthy([service])
        require(not app.STOP, "演练已中断")


def place(buyer, index, side, qty, price):
    requested = dict(pair="BTC/USDT", side=side, quantity=qty)
    quote = buyer("/quotes", requested, account="client")
    level = next((row for row in quote["levels"] if Decimal(row["quantity"]) >= Decimal(qty)), None)
    require(level is not None and quote["pair"] == "BTC/USDT" and quote["side"] == side and quote["revision"] == "1"
            and quote["usedQuantity"] == "0" and quote["quoteId"]
            and level["price"] == price,
            "合成报价没有使用当前盘口")
    original = f"hedge-{index}"
    order = dict(clientOrderId=original, quoteId=quote["quoteId"], quantity=qty, seenPrice=price)
    trade = buyer("/orders", order, account="client")
    require(all(trade[k] == v for k, v in {**requested, "quoteId": quote["quoteId"], "price": price,
            "clientOrderId": original}.items()) and app.trading_time(quote["serverTime"]) <=
            app.trading_time(trade["filledAt"]) <= app.trading_time(quote["expiresAt"]), "客户原号或生效时点不符")
    require(trade == buyer("/orders", order, account="client")
            == buyer("/orders/by-client-id/" + original, account="client"), "同号重放和查原号不一致")
    return trade


def position(dealer, net, pending="0"):
    rows = dealer("/trader/positions")["positions"]
    require(len(rows) == 1 and rows[0]["pair"] == "BTC/USDT"
            and rows[0]["net"] == net and rows[0]["pending"] == pending, "交易员持仓与未决量不符")
    row = rows[0]
    if pending != "0":
        require(row["reason"] == "UNVERIFIED" and row["sendable"] == "0" and row["externalOrderId"],
                "未决时有可新增量或找不到原外单")
    return row


def original_order(reader, external, filled, held):
    row = reader("/external-orders/" + external + "/review")
    require(row["externalId"] == external and row["venue"] == "alpha" and row["account"] == "demo"
            and row["pair"] == "BTC/USDT" and row["side"] == "BUY" and row["held"] == held
            and row["confirmed"] == filled and row["released"] == "0"
            and len(row["fills"]) == int(filled != "0"), "运营原号或剩余占用不符")
    return row["clientId"]


def wait_cut(root, service, mode, writes, queries, opened, *, settle=False):
    # The zero-write witness spans the whole 8s wait. All paths have an
    # upper bound too, including time spent reading the final observation.
    start = time.monotonic()
    while True:
        app.healthy([service])
        current = note(root, mode)
        elapsed = time.monotonic() - start
        require(not app.STOP, "演练已中断")
        require(elapsed < 25, "未按期取得主库与场所观察")
        require(current["sends"] <= writes and current["lookups"] <= queries, "发现额外委托或遗漏查单截点")
        if (current["writes"] == writes and current["lookups"] == queries and current["open"] == opened
                and current["pending"] == opened and (not settle or elapsed >= 9)):
            return current
        time.sleep(0.10)


def exercise(root, tools, service, mode, buyer, dealer, reader):
    receipts = []

    def order(side, size):
        receipts.append(place(buyer, len(receipts)+1, side, size, "70070" if side == "BUY" else "69920.01"))

    def wait(writes, queries, opened, *, settle=False):
        return wait_cut(root, service, mode, writes, queries, opened, settle=settle)

    policy.control(dealer("/trader/control"), 1)
    order("BUY", "0.05")
    if mode == "auto":
        order("SELL", "0.05")
        first = wait(0, 0, False, settle=True)
        position(dealer, "0")
        state = hedge_ledger.check(root, tools, "offset", receipts, first)
        print("反向全抵，跨过原等待期仍为零派发。", flush=True)
        order("BUY", "0.05")
        order("SELL", "0.02")
        second = wait(1, 1, False)
        position(dealer, "0")
        state = hedge_ledger.check(root, tools, "remainder", receipts, second, previous=state)
        print("部分抵消后只买回 0.03 BTC。", flush=True)
        order("SELL", "0.02")
        third = wait(2, 2, False)
        position(dealer, "0")
        hedge_ledger.check(root, tools, "sale", receipts, third, previous=state)
        print("同一模拟钱包再卖出 0.02 BTC，两个外单各只写出一次，净仓归零。", flush=True)
        return

    empty = wait(1, 1, True)
    require(empty["empty"] == empty["rebuilds"] == empty["reconnects"] == 1 and empty["fillQueries"] == 0,
            "首次空查及更换任务实例未完成")
    # The quote must be blocked while the wallet is unverified, before
    # a stop could mask a stale or reused inventory observation.
    refusal = buyer("/quotes", dict(pair="BTC/USDT", side="BUY", quantity="0.05"), account="client",
                    want=422, error="NO_QUOTE")["requestId"]
    require(buyer("/orders/by-client-id/hedge-1", account="client") == receipts[0],
            "未核实库存时无法查回客户原单")
    if mode == "partial":
        stopped = policy.stopped(dealer, STOP_ID, 2)
    before = position(dealer, "-0.05", "0.05")
    ref = before["externalOrderId"]
    original = original_order(reader, ref, "0", "0.05")
    require(original and note(root, mode) == empty, "首次空查见证不完整")
    def same_wire(current):
        require(hedge_ledger._wire(current) == hedge_ledger._wire(empty), "查单时原写出证据变化")

    if mode == "lost":
        full = wait(1, 2, False)
        same_wire(full)
        position(dealer, "0")
        require(original_order(reader, ref, "0.05", "0") == original, "完整成交未关联原号")
        hedge_ledger.check(root, tools, mode, receipts, full, rejection=refusal)
        print("完整成交丢回报，首次查空，重建任务后按原号查实 0.05 BTC，账本只记一次。", flush=True)
        return

    for attempt in (2, 3):
        final = wait(1, attempt, True)
        same_wire(final)
        require(dealer("/trader/control") == stopped, "停发状态变更")
        after = position(dealer, "-0.03", "0.03")
        require(after["externalOrderId"] == ref and after["dueAt"] == before["dueAt"]
                and original_order(reader, ref, "0.02", "0.03") == original, "部分成交不是原单或原期限变化")
    hedge_ledger.check(root, tools, mode, receipts, final, rejection=refusal)
    print("停发后续查原号，部分成交 0.02 BTC 只入账一次，余量 0.03 BTC 仍占用 2,100 USDT。", flush=True)


def run_case(mode):
    scenario = "auto" if mode == "band" else mode
    with trial.temporary() as root, sites(root, scenario) as (service, tools, users):
        day = datetime.now(ZONE).date()
        with trial.session(root, users, "customer") as buyer, trial.session(root, users, "dealer") as dealer, \
                trial.session(root, users, "ops-reader") as reader:
            if mode == "band":
                hedge_band.exercise(root, tools, service, scenario, buyer, dealer, reader,
                                    place=place, wait_cut=wait_cut, position=position)
            else:
                exercise(root, tools, service, mode, buyer, dealer, reader)
        require(day == datetime.now(ZONE).date(), "跨业务日须重新执行")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", choices=CASES)
    args = parser.parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    for mode in (args.mode,) if args.mode else CASES:
        run_case(mode)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机自动对冲联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, ArithmeticError,
            subprocess.SubprocessError, http.client.HTTPException):
        print("本机自动对冲联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)

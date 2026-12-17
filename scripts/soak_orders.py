"""T44 timed local bursts plus continuous original-key checks. Synthetic PG only."""
import argparse
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from decimal import Decimal
from hashlib import sha256
from http.client import HTTPException
import json
import math
import os
import subprocess
import sys
import time

import stream_staircase as stairs
from local_demo import LocalError, require

PORTS = (5699, 8699)
QUANTITY = "0.001"
# Phase, duration seconds, seconds between bursts, simultaneous customers.
LONG = (("half", 900, 300, 25), ("base", 900, 300, 50),
        ("double", 900, 150, 50), ("steady", 7200, 300, 50))
SMOKE = (("half", 4, 4, 2), ("base", 4, 4, 4), ("double", 4, 2, 4), ("steady", 8, 4, 4))
# No logins on order ticks. Each user reauthenticates before the one-hour
# absolute deadline. At most two batches fit in one server minute (limit 20).
ROTATIONS = {minute*60 + part*60 + 20: part*10 for minute in (45, 90, 135) for part in range(5)}
NEVER = dict(canScale=False, canRelease=False, canTrade=False)


def emit(**fields):
    print(json.dumps(fields, sort_keys=True), flush=True)


def wait_until(start, offset, tick):
    target = start + offset
    time.sleep(max(0, target - time.monotonic()))
    lag = time.monotonic() - target
    require(0 <= lag < tick, "节拍缺失或提前，拒绝追赶或缩短试验")
    return math.ceil(lag * 1_000_000)


def statistics(samples, orders, polls):
    result = {}
    expected = dict(quote=orders, order=orders, replay=orders, lookup=orders,
                    historical_lookup=polls, historical_replay=polls)
    require(set(samples) == set(expected), "缺少接口或存在意外样本")
    for group, count in expected.items():
        values = sorted(samples[group])
        require(len(values) == count > 0 and values[0] > 0, "取样数量或时间有误")
        result[group] = dict(count=count, max_us=values[-1])
        for q in (50, 95, 99):
            result[group][f"p{q}_us"] = values[math.ceil(count*q/100)-1]
    return result


def check_history(site, auth, receipt, samples):
    # Exercise the oldest committed key after quote expiry and session changes.
    root, ports = site
    key = receipt["clientOrderId"]
    intent = dict(clientOrderId=key, quoteId=receipt["quoteId"], quantity=QUANTITY, seenPrice="70070")
    for group, path, body in (("historical_lookup", "orders/by-client-id/"+key, None),
                              ("historical_replay", "orders", intent)):
        start = time.monotonic_ns()
        try:
            status, _, data = stairs.local.request(root, ports[1], f"platform.localhost:{ports[0]}",
                                                  "/v1/"+path, body, auth)
        except (HTTPException, OSError) as exc:
            # No URL, order key, headers or exception text. A transport
            # failure is never retried or counted as a successful sample.
            elapsed = (time.monotonic_ns()-start+999)//1000
            raise LocalError(f"{group} {type(exc).__name__} elapsed_us={elapsed}") from None
        cost = (time.monotonic_ns()-start+999)//1000
        require((status == 200 or (body and status == 201)) and json.loads(data) == receipt,
                f"{group} HTTP {status} 或原单回执有误")
        samples[group].append(cost)


def snapshot(root, batches, receipts):
    size = sum(map(len, batches))
    for key in ("quoteId", "orderId", "fillId"):
        require(len({r[key] for r in receipts}) == size, "订单标识不唯一")
    raw = stairs.local.run(stairs.svc.sql_command(root, "lpmm_test"), root, "隔离主库核对失败",
                           payload=stairs.book_query(QUANTITY))
    books = json.loads(raw, parse_float=Decimal)
    stairs.verify_batches(batches, receipts, books, QUANTITY)
    return dict(orders=size, checkedLines=books["lines"], netBTC=books["net"])


def exercise(site, names, auth, smoke):
    phases, tick, refresh = (SMOKE, 1, {}) if smoke else (LONG, 5, ROTATIONS)
    root, ports = site
    batches, receipts, oldest, phases_done = [], [], {}, []
    start, offset, polls, logins = time.monotonic(), 0, 0, 0
    with ThreadPoolExecutor(max_workers=len(names)) as pool:
        for phase, duration, interval, size in phases:
            samples, worst_lag = defaultdict(list), 0
            for elapsed in range(0, duration, tick):
                at = offset + elapsed
                lag = wait_until(start, at, tick)
                worst_lag = max(worst_lag, lag)
                if at in refresh:
                    first = refresh[at]
                    for i in range(first, first+10):
                        auth[i] = stairs.login(root, "customer", names[i], ports=ports)
                        logins += 1
                    emit(renewed=logins, scheduled_s=at)
                if elapsed % interval:
                    index = polls % len(oldest)
                    try:
                        check_history(site, auth[index], oldest[index], samples)
                    except LocalError:
                        emit(failed_phase=phase, failed_tick_s=at, completed_waves=len(batches),
                             completed_history_pairs=polls, **NEVER)
                        raise
                    polls += 1
                    continue
                wave = len(batches)
                # Alternate the two halves. The second half first trades after
                # five minutes, still within the initial ten-minute idle window.
                first = (wave * size) % len(names)
                indices = range(first, first+size)
                emit(phase=phase, wave=wave, scheduled_s=at, lag_us=lag, size=size)
                got = stairs.trade(root, pool, auth[first:first+size], wave, ports,
                                   quantity=QUANTITY, latency=samples)
                for i, r in zip(indices, got, strict=True):
                    oldest.setdefault(i, r)
                batches.append(names[first:first+size])
                receipts.extend(got)
            offset += duration
            count = duration // interval
            summary = statistics(samples, count*size, duration//tick-count)
            books = snapshot(root, batches, receipts)
            phases_done.append(phase)
            emit(phase_end=phase, samples=summary, worst_lag_us=worst_lag, cumulative=books)
    wait_until(start, offset, tick)
    actual = time.monotonic()-start
    expected = (20, 6, 22, 14, 0) if smoke else (9900, 36, 1725, 1944, 150)
    require((offset, len(batches), len(receipts), polls, logins) == expected
            and phases_done == ["half", "base", "double", "steady"]
            and len(oldest) == len(names) and offset <= actual < offset+tick, "时长、波次或续登不完整")
    return dict(result="SMOKE_ONLY" if smoke else "LOCAL_SOAK_ONLY", elapsed_ms=int(actual*1000),
                waves=len(batches), history_pairs=polls, renewed=logins, **books, **NEVER)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--smoke", action="store_true", help="4 个商户，20 秒，仅验证工具")
    smoke = parser.parse_args().smoke
    os.umask(0o077)
    names = ["client"] + [f"test-acc{i}" for i in range(1, 4 if smoke else 50)]
    with stairs.installation(names, PORTS) as site:
        (_, auth), = stairs.sign_in([site], names)
        emit(backend=sha256((site[0]/"lpmm").read_bytes()).hexdigest(), started_ns=time.time_ns(),
             smoke=smoke, customers=len(names), **NEVER)
        summary = exercise(site, names, auth, smoke)
    emit(**summary)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError, HTTPException, ValueError, KeyError, IndexError) as exc:
        emit(result="FAILED", error=str(exc) if isinstance(exc, LocalError) else type(exc).__name__, **NEVER)
        sys.exit(1)

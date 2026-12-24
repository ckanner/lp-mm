#!/usr/bin/env python3
"""Confirm that one unallocated receipt can be reversed only with separate proof."""
import argparse
from datetime import datetime
from hashlib import sha256
import http.client
import json
import os
import signal
import subprocess
import sys
import time
from zoneinfo import ZoneInfo

import local_demo as app
from local_demo import LocalError, require
import rehearse_local as trial
import reversal_ledger as proof

ZONE = ZoneInfo("Asia/Hong_Kong")


def record(source, state):
    # The service compares a millisecond receipt with the exact customer fill.
    time.sleep(0.002)
    trial.command(source, b"PAYMENT\n")
    ack = trial.receive(source, 25, "未取得收款原件")
    proof.recorded(state)
    require(ack == f"RECORDED {state.at_ms}".encode("ascii"), "收款原件时点不符")


def approve(source, state):
    proof.registered(state)
    trial.command(source, b"BIND\n")
    record = json.dumps(state.target, separators=(",", ":"), allow_nan=False).encode("ascii")
    binding = b"BOUND " + sha256(record).hexdigest().encode("ascii")
    require(trial.receive(source, 25, "无法查证原件") == binding, "未核销收款与本批原件不符")
    trial.command(source, b"APPROVE\n")
    require(trial.receive(source, 25, "未核准冲正材料") == b"AUTHORIZED", "更正凭据未确认")
    proof.authorized(state)


def run_case():
    with trial.temporary() as root, trial.sites(root, purpose="reversal") as (tools, users, service, source):
        day = datetime.now(ZONE).date()
        receipt = trial.trade(root, users)
        state = proof.before(root, tools, receipt)
        record(source, state)

        def ready():
            approve(source, state)

        trial.browser(root, trial.fixture(root, users, receipt), "reversal",
                      coordinate=lambda browser, sync: trial.rendezvous(browser, sync, ready, b"VERIFIED\n"))
        proof.final(state)
        require(day == datetime.now(ZONE).date(), "收款冲正跨业务日，须重新验收")
        app.healthy([source, service])


def main(argv=None):
    argparse.ArgumentParser(description=__doc__).parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    run_case()
    print("浏览器已登记一笔未核销收款，拒绝缺件和错件，按原件追加一次冲正并重放。")
    print("核对五个阶段，原凭证保留，待分配归零，库存恢复，客户履约和 3503.86 USD 占用不变。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机冲正联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError, http.client.HTTPException):
        print("本机冲正联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)

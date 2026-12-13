#!/usr/bin/env python3
"""Rehearse a single original-ID recovery and partial fill in an isolated simulator."""
import argparse
from datetime import datetime
import hashlib
import http.client
import os
import re
import signal
import subprocess
import sys
from uuid import uuid4
from zoneinfo import ZoneInfo

import local_demo as app
from local_demo import LocalError, require
import rehearse_local as trial
import venue_ledger as ledger

ZONE = ZoneInfo("Asia/Hong_Kong")
PROOF = "verified-partial"


def signal_source(source, task):
    require(task in ("VERIFY", "CHECK"), "外单查证阶段不符")
    line = task.encode("ascii")
    trial.command(source, line + b"\n")
    require(trial.receive(source, 25, "本机外单查证未完成 " + task) == line + b"_OK", "外单回执次序不符")


def dispatch(source, receipt):
    trial.command(source, b"DISPATCH\n")
    line = trial.receive(source, 25, "本机模拟派发未完成")
    result = re.fullmatch(rb"SENDING (O[1-9][0-9]{0,18}) (F[1-9][0-9]{0,18}) (H-[1-9][0-9]{0,18})", line)
    require(result and result[1].decode() == receipt["orderId"] and result[2].decode() == receipt["fillId"]
            and all(int(x) < 2**63 for x in (result[1][1:], result[2][1:], result[3][2:])), "查证对象与客户成交不符")
    return result[3].decode("ascii")


def api_review(root, users, external, verify):
    path = "/external-orders/" + external + "/review"
    origin = "H-" + hashlib.sha256(b"issuer\x00BTC/USDT\x00demo-only").hexdigest()[:34]
    with trial.session(root, users, "operator") as send:
        def pending(proof):
            row = send(path)
            require(row["state"] == "UNVERIFIED" and row["revision"] == "1" and row["proof"] == proof
                    and row["clientId"] == origin and row["externalId"] == external and row["confirmed"] == "0"
                    and row["held"] == "0.05" and row["released"] == "0" and row["fills"] == [], "核查前占用不符")
            return row["preview"]

        def command(proof):
            return dict(operationId=str(uuid4()), expectedVersion="1", proof=proof,
                        reason="已核对原号、独立场所凭据及部分成交，余量继续在途")

        def rejected(proof):
            wrong = command(proof)
            send(path, wrong, want=422, error="EVIDENCE_MISMATCH")
            send("/operations/" + wrong["operationId"], want=404, error="NOT_FOUND")

        require(pending("") is None, "未核实已有凭据")
        rejected(PROOF)
        require(pending("") is None, "原件未到却已核实")
        verify()
        proof = pending(PROOF)
        require(proof["remoteId"] == "sim-39-1" and proof["status"] == "PARTIAL"
                and proof["filled"] == "0.02" and len(proof["fills"]) == 1, "原号查证结果异常")
        item = proof["fills"][0]
        require(item == dict(fillId="sim-39-1-1", quantity="0.02", price="70000", at=proof["at"],
                             fee="0", feeAsset="", comparison="NEW"), "场所逐笔凭据不符")
        rejected("wrong-reference")
        require(pending(PROOF) == proof, "错件改变核查事实")
        body = command(PROOF)
        success = send(path, body)
        require(success["status"] == "APPLIED" and success["operationId"] == body["operationId"]
                and success["audit"]["actor"] == "finance" and success["audit"]["resourceId"] == external
                and success["audit"]["version"] == "2" and success["audit"]["kind"] == "EXTERNAL_REVIEW",
                "核查审核人或原号不符")
        row = success["current"]
        require(row["revision"] == "2" and row["externalId"] == external and row["clientId"] == origin
                and row["state"] == "OPEN" and row["confirmed"] == "0.02" and row["held"] == "0.03"
                and row["released"] == "0" and row["proof"] == "" and row["preview"] is None
                and row["fills"] == [dict(fillId=item["fillId"], quantity="0.02", price="70000",
                                          at=item["at"], proof=PROOF)], "外单成交或余量不符")
        require(send(path, body) == success == send("/operations/" + body["operationId"]), "核查同号重放不一致")
        current = send(path)
        require(current == {**row, "asOf": current["asOf"]} and current["asOf"] >= row["asOf"], "核查后原号变化")


def exercise(root, tools, users, source, api_only):
    receipt = trial.trade(root, users)
    state = ledger.before(root, tools, receipt)
    external = dispatch(source, receipt)
    ledger.pending(state)

    def verify():
        signal_source(source, "VERIFY")
        ledger.verified(state)

    if api_only:
        api_review(root, users, external, verify)
    else:
        trial.browser(root, trial.fixture(root, users, receipt), "venue", external=external,
                      coordinate=lambda browser, sync: trial.rendezvous(browser, sync, verify, b"VERIFIED\n"))
    ledger.final(state)
    signal_source(source, "CHECK")
    ledger.observed(state)
    return state, receipt, external


def run_case(api_only):
    with trial.temporary() as root, trial.sites(root, purpose="venue") as (tools, users, service, source):
        day = datetime.now(ZONE).date()
        exercise(root, tools, users, source, api_only)
        require(day == datetime.now(ZONE).date(), "演练跨业务日，须重新验收")
        app.healthy([source, service])


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-only", action="store_true")
    args = parser.parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    run_case(args.api_only)
    print("仅验证外单接口，未执行浏览器。" if args.api_only else "浏览器完成原号核查、凭据拒绝、部分成交和同号重放。")
    print("本机模拟场所写入一次，首次空查后保留占用。入账 0.02 BTC，在途 0.03 BTC，仍冻结 2100 USDT。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机外单联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError, http.client.HTTPException):
        print("本机外单联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)

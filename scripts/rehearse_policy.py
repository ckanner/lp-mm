#!/usr/bin/env python3
"""One isolated rule replacement, a quote, two real stop barriers and a controlled recovery."""
import argparse
from contextlib import contextmanager
import hashlib
import http.client
import json
import os
import signal
import stat
import subprocess
import sys
import time

import local_demo as app
from local_demo import LocalError, require
import policy_ledger as ledger
import rehearse_local as trial

RESOURCE = "QUOTE_TEMPLATE-" + hashlib.sha256(b"issuer|QUOTE_TEMPLATE|client|client|BTC/USDT").hexdigest()[:24]
FIRST, LAST = "policy-stop-first", "policy-stop-final"


def signal_source(source, task):
    require(task in ("TEMPLATE", "REPLACE", "CUT_OLD", "CUT_NEW", "WAIT_RUNNING", "CUT_FINAL"), "审批阶段范围异常")
    line = task.encode("ascii")
    trial.command(source, line + b"\n")
    require(trial.receive(source, 25, "独立审批未完成 " + task) == line + b"_OK", "审批回执次序不符")


def replace(source, browser, sync):
    """Only the fixed, reviewed-screen event may trigger the preset second candidate."""
    deadline = time.monotonic() + 60
    while browser.poll() is None:
        require(not app.STOP and time.monotonic() < deadline, "等待规则复核界面超时")
        try:
            fd = os.open(sync / "ready", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        except FileNotFoundError:
            time.sleep(0.05)
            continue
        with os.fdopen(fd, "rb") as raw:
            info = os.fstat(raw.fileno())
            require(stat.S_ISREG(info.st_mode) and info.st_uid == os.geteuid() and info.st_nlink == 1
                    and not info.st_mode & 0o077 and info.st_size <= 6, "审批同步目录异常")
            if info.st_size < 6:
                time.sleep(0.02)
                continue
            require(raw.read(7) == b"READY\n", "首次审批复核不完整")
        signal_source(source, "REPLACE")
        with (sync / "pending").open("xb") as out:
            os.fchmod(out.fileno(), 0o600)
            out.write(b"REPLACED\n")
        os.replace(sync / "pending", sync / "done")
        return


def browser_review(root, users, source):
    trial.browser(root, trial.fixture(root, users), "policy",
                  coordinate=lambda browser, sync: replace(source, browser, sync))
    trial.next_login(int(time.time()) // 30)


@contextmanager
def session(root, users, role):
    port, host, prefix = (8081, trial.OPERATIONS, "/ops/v1") if role in {"operator", "ops-reader"} else (8080, trial.PLATFORM, "/v1")
    record = users[role]
    status, headers, raw = app.request(root, port, host, prefix + "/session/login", app.login_body(record))
    cookie = headers.get("Set-Cookie", "")
    require(status == 200 and cookie.startswith("__Host-lpmm-"), "审批联验登录被拒")
    ticket = json.loads(raw)
    require(ticket["role"] == role and ticket["principal"] == record["username"], "审批联验身份不符")
    credentials = {"Cookie": cookie.split(";")[0], "X-CSRF-Token": ticket["csrf"]}

    def send(path, body=None, *, account=None, want=200, error=None):
        fields = dict(credentials)
        if account is not None:
            fields["X-Account-ID"] = account
        code, _, data = app.request(root, port, host, prefix + path, body, fields)
        require(code == want, f"审批复验 HTTP {code}，预期 {want}")
        answer = json.loads(data)
        require(isinstance(answer, dict) and (not error or answer.get("code") == error), "审批应答不符")
        return answer

    try:
        yield send
    finally:
        require(app.request(root, port, host, prefix + "/session/logout", {}, credentials)[0] == 204,
                "审批会话未关闭")


def choice(send, revision):
    page = send("/rules?id=" + RESOURCE)
    require(len(page["items"]) == 1 and not page.get("nextCursor"), "未取到唯一模板")
    row = page["items"][0]
    expected = ("0.02", "1") if revision == 2 else ("0.03", "17")
    proposal = {"value": "small", "tiers": [{"through": expected[0], "extraBps": expected[1]}]}
    initial = {"value": "", "tiers": [{"through": t, "extraBps": "0"} for t in ("0.05", "0.1", "0.2")]}
    current = proposal if revision == 4 else initial
    version = 2 if revision == 4 else 1
    payload = ["issuer", RESOURCE, str(version), revision, [current, proposal]]
    digest = hashlib.sha256(json.dumps(payload, separators=(",", ":")).encode("ascii")).hexdigest()
    require(row["detail"] == dict(fingerprint=digest, current=current, options=[proposal])
            and row["resourceId"] == RESOURCE and row["party"] == row["subject"] == "client"
            and row["version"] == str(version) and row["value"] == current["value"] and row["editable"] is True
            and row["options"] == ["small"], "当前模板或可选范围不符")
    return digest


def check_absent(send, operation):
    send("/operations/" + operation, want=404, error="NOT_FOUND")


def template(send, source):
    command = dict(operationId="template-before", resourceId=RESOURCE, expectedVersion="1",
                   value="small", oldValue="", detailFingerprint=choice(send, 2), reason="初次核实模板")
    signal_source(source, "REPLACE")
    blocked = send("/rules", command, want=409, error="VERSION_CONFLICT")
    require(blocked["currentVersion"] == "1", "候选替换错误改动生效版本")
    check_absent(send, command["operationId"])
    current = choice(send, 3)
    require(current != command["detailFingerprint"], "替换后未换审批摘要")
    command.update(detailFingerprint=current, operationId="template-after", reason="重审实际数量和附加基点")
    receipt = send("/rules", command)
    require(receipt["status"] == "APPLIED" and receipt["operationId"] == command["operationId"]
            and receipt["audit"]["version"] == "2" and receipt["audit"]["newValue"] == "small"
            and receipt == send("/operations/" + command["operationId"]), "审批写入与重查不一致")
    choice(send, 4)


def control(snapshot, revision, command=""):
    """An accepted command is not evidence of every required node stopping."""
    require(snapshot["scope"] == "ALL" and snapshot["revision"] == str(revision)
            and snapshot["commandId"] == command and snapshot["required"] == ["simulation-1"]
            and len(snapshot["nodes"]) == 1, "停发命令、节点范围或代次不符")
    node = snapshot["nodes"][0]
    require(node["id"] == "simulation-1", "执行节点不符")
    if not command:
        require(snapshot["phase"] == node["state"] == "RUNNING" and snapshot["requestedAt"] == node["at"] == "",
                "执行端没有恢复")
        return True
    start = app.trading_time(snapshot["requestedAt"])
    if snapshot["phase"] == "RECEIVED":
        require(node["state"] == "PENDING" and node["at"] == "", "等待停发时出现不符的确认")
        return False
    require(snapshot["phase"] == node["state"] == "STOPPED" and app.trading_time(node["at"]) >= start,
            "缺少本次停发后的节点确认")
    return True


def stopped(dealer, command, revision):
    result = dealer("/trader/halt", {"commandId": command})
    received = result["requestedAt"]
    deadline = time.monotonic() + 10
    while not control(result, revision, command):
        require(not app.STOP and time.monotonic() < deadline, "等待执行端停发超时")
        time.sleep(0.1)
        result = dealer("/trader/halt/" + command)
        require(result["requestedAt"] == received, "停发请求时间被替换")
    require(result == dealer("/trader/halt/" + command) == dealer("/trader/control"), "停发回查不符")
    return result


def recovery(send, reader, buyer, dealer, source, state):
    request = {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.03"}
    q = buyer("/quotes", request, account="client")
    require(q["pair"] == request["pair"] and q["side"] == "BUY" and q["quoteId"]
            and q["levels"] == [{"quantity": "0.03", "price": "70189"}]
            and q["revision"] == "1" and q["usedQuantity"] == "0"
            and q["maxQuantity"] == q["remainingQuantity"] == "0.03", "合成客户询价未使用已审模板")
    control(dealer("/trader/control"), 1)
    original = stopped(dealer, FIRST, 2)
    buyer("/quotes", request, account="client", want=422, error="NO_QUOTE")

    def resume(identifier, proof, expected="2"):
        return dict(operationId=identifier, expectedVersion=expected, proof=proof, reason="复核停发确认与同版库存")

    def reject(payload, snapshot):
        send("/resume", payload, want=404, error="NOT_FOUND")
        check_absent(send, payload["operationId"])
        require(dealer("/trader/control") == snapshot, "无效证明改变了控制状态")

    reject(resume("resume-no-proof", "not-present"), original)
    signal_source(source, "CUT_OLD")
    # A normal publication changes the observed facts, not the cash balance.
    # Check after the 5s publication interval, but *inside* the 15s proof TTL.
    time.sleep(5.2)
    reject(resume("resume-stale", "stock-old"), original)
    ledger.retired(state, original)
    current = resume("resume-confirmed", "stock-new")
    signal_source(source, "CUT_NEW")
    # Even in the presence of a valid authorization, the caller must name it.
    reject(resume("resume-old-after-new", "stock-old"), original)
    denied = dict(current, operationId="resume-reader")
    reader("/resume", denied, want=403, error="FORBIDDEN")
    check_absent(send, denied["operationId"])
    require(dealer("/trader/control") == original, "只读身份改变了停发状态")
    receipt = send("/resume", current)
    signal_source(source, "WAIT_RUNNING")
    audit = receipt["audit"]
    require(receipt["status"] == "APPLIED" and receipt["operationId"] == current["operationId"]
            and audit["version"] == "3" and audit["oldValue"] == "HALTED" and audit["newValue"] == "RUNNING"
            and receipt == send("/operations/" + current["operationId"]), "恢复回执或审计不符")
    control(dealer("/trader/control"), 3)
    last = stopped(dealer, LAST, 4)
    signal_source(source, "CUT_FINAL")
    require(send("/resume", current) == receipt, "重放未返回原恢复回执")
    reject(resume("resume-other", "stock-new", "4"), last)
    require(dealer("/trader/halt/" + FIRST) == original, "首个停发确认发生变化")
    buyer("/quotes", request, account="client", want=422, error="NO_QUOTE")
    ledger.final(state, last)


def run_case(api_only):
    with trial.temporary() as root, trial.sites(root, purpose="policy") as (tools, users, _, source):
        state = ledger.initial(root, tools)
        signal_source(source, "TEMPLATE")
        if not api_only:
            browser_review(root, users, source)
        with session(root, users, "operator") as send, session(root, users, "ops-reader") as reader:
            if api_only:
                template(send, source)
            else:
                choice(send, 4)
            with session(root, users, "customer") as buyer, session(root, users, "dealer") as dealer:
                recovery(send, reader, buyer, dealer, source, state)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-only", action="store_true")
    args = parser.parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    run_case(args.api_only)
    print("只验接口，未执行浏览器审批。" if args.api_only else "浏览器同名候选替换、旧摘要拒绝、重新审批与历史回查通过。")
    print("客户询价、两次停发、旧库存拒绝、新代次恢复及原号重放通过，已核对账本未动。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机审批联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError, http.client.HTTPException):
        print("本机审批联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)

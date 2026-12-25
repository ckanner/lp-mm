#!/usr/bin/env python3
"""Reconcile the same partial fill against an independently supplied synthetic statement."""
import argparse
from datetime import datetime, timezone
import http.client
import os
import signal
import subprocess
import sys
import time
from uuid import uuid4

import local_demo as app
from local_demo import LocalError, require
import recon_ledger as proof
import rehearse_local as trial
import rehearse_venue as venue

REFERENCE = "recon-corrected"
REASON = "核对本批场所可用余额及独立更正，保留原差额"


def capture(source, state):
    # Compare private-channel identifiers with an independent database read.
    # The operator receives the approved batch only after both agree.
    trial.command(source, b"CUT\n")
    record = trial.receive(source, 25, "未取得场所对账截点")
    proof.cut(state)
    require(record == f"CUT {state.cut_id} {state.cut_us} {state.day}".encode("ascii"), "对账截点不符")
    proof.check_rate(state)
    trial.command(source, b"SHEET\n")
    record = trial.receive(source, 25, "场所账页未核对")
    proof.captured(state)
    require(record == f"BATCH {state.batch} {state.finding}".encode("ascii"), "对账批次或差异不符")


def correct(source, state):
    proof.unproven(state)
    trial.command(source, b"CORRECT\n")
    require(trial.receive(source, 25, "更正材料未导入") == b"CORRECTED", "更正回执不符")
    proof.corrected(state)


def cut_timestamp(micros):
    seconds, fraction = divmod(micros, 1_000_000)
    return datetime.fromtimestamp(seconds, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S") + f".{fraction:06d}Z"


def summaries(explained):
    # From one customer fill, one partial external fill and no bank accounts.
    # Empty checks remain part of the authenticated scope.
    layers = (("TRIAL", 18), ("TRADING", 8), ("EXTERNAL", 4), ("ORDER", 12), ("SETTLEMENT", 6))
    checks = (("TRADING", 1), ("ORDER", 12), ("EXTERNAL", 4), ("TRIAL", 18), ("TRADING", 1),
              ("TRADING", 4), ("TRADING", 2), ("EXTERNAL", 0), ("EXTERNAL", 0),
              ("SETTLEMENT", 1), ("SETTLEMENT", 1), ("SETTLEMENT", 0), ("SETTLEMENT", 4))

    def summary(layer, count, code=""):
        red = layer == "EXTERNAL" and code in ("", "RECON-03")
        return dict(layer=layer, code=code, count=str(count), missing="0",
                    state="DIFFERENCE" if red else ("MATCH" if count else "EMPTY"),
                    differences="1" if red else "0", unexplained="1" if red and not explained else "0")

    return ([summary(*row) for row in layers],
            [summary(*row, f"RECON-{i:02}" if i <= 9 else f"SETTLE-{i-9:02}") for i, row in enumerate(checks, 1)])


def board(send, state, explained):
    data = send("/reconciliations/" + state.batch + "/board?view=issues&layer=EXTERNAL&limit=50")
    require(data["batch"] == state.batch and data["day"] == state.day and data["zone"] == venue.ZONE.key
            and data["asOf"] == cut_timestamp(state.cut_us)
            and data["state"] == "DIFFERENCE" and data["owner"] == "finance" and data["entity"] == "issuer"
            and data["bankScope"] == "NO_ENABLED_BANKS" and data["nextCursor"] == "" and len(data["items"]) == 1,
            "对账批次内容不符")
    require((data["layers"], data["checks"]) == summaries(explained), "五层汇总、十三项检查或未解释数不符")
    row = data["items"][0]
    expected = dict(id=state.finding, version="1", layer="EXTERNAL", reason="DIFFERENCE", code="RECON-03", venue="alpha", account="demo",
                    asset="BTC", field="AVAILABLE", reference="inventory", expected="2.02", observed="2.03",
                    difference="0.01", tolerance="0", severity="RED", state="DIFFERENCE")
    require(all(row.get(k) == v for k, v in expected.items()), "原差额、口径或严重程度改变")
    applied = row.get("verification")
    if explained:
        require(type(applied) is dict and applied["actor"] == "finance" and applied["proof"] == REFERENCE
                and applied["journalId"] == "" and applied["reason"] == REASON, "没有本批独立核实")
    else:
        require(applied is None, "缺少更正时已有核实")
    return data


def api_review(root, users, state, on_ready):
    path = "/reconciliations/" + state.batch + "/verifications"
    with trial.session(root, users, "operator") as send:
        def command(ref):
            return dict(operationId=str(uuid4()), batch=state.batch, findingId=state.finding,
                        expectedVersion="1", proof=ref, reason=REASON)

        before = board(send, state, False)
        for ref in (REFERENCE, "unrelated"):
            attempt = command(ref)
            send(path, attempt, want=422, error="EVIDENCE_MISMATCH")
            send("/operations/" + attempt["operationId"], want=404, error="NOT_FOUND")
            require(board(send, state, False) == before, "拒绝核实改变了原始情况")
            if ref == REFERENCE:
                on_ready()
        body = command(REFERENCE)
        reply = send(path, body)
        require(reply["operationId"] == body["operationId"] and reply["status"] == "APPLIED"
                and reply["audit"]["resourceId"] == state.finding and reply["audit"]["kind"] == "RECON_VERIFY",
                "对账核实回执不符")
        after = board(send, state, True)
        require(send(path, body) == reply == send("/operations/" + body["operationId"]), "对账重放变更回执")
        require(board(send, state, True) == after, "核实后差异原件变化")


def run_case(api_only):
    with trial.temporary() as root, trial.sites(root, purpose="recon") as (tools, users, service, source):
        day = datetime.now(venue.ZONE).date()
        # The venue-only test separately exercises the six-grant UI. This
        # fresh cluster also needs read and verification on the recon board.
        original, receipt, external = venue.exercise(root, tools, users, source, True)
        last = int(time.time()) // 30
        state = proof.before(original)
        capture(source, state)
        trial.next_login(last)

        def ready():
            correct(source, state)

        if api_only:
            api_review(root, users, state, ready)
        else:
            trial.browser(root, trial.fixture(root, users, receipt), "recon", batch=state.batch, external=external,
                          cut_at=cut_timestamp(state.cut_us),
                          coordinate=lambda browser, sync: trial.rendezvous(browser, sync, ready, b"VERIFIED\n"))
        proof.final(state)
        require(day.isoformat() == state.day == datetime.now(venue.ZONE).date().isoformat(), "对账跨业务日，须重新验收")
        app.healthy([source, service])


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-only", action="store_true")
    args = parser.parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    run_case(args.api_only)
    print("只验对账接口，未执行浏览器。" if args.api_only else "浏览器已核对原外单、更正前后差异、重放及审计。")
    print("原始红差 0.01 BTC 保留，未解释数从 1 降为 0。原分录、余额和两侧在途占用不变。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机对账联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError, http.client.HTTPException):
        print("本机对账联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)

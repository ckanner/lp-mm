"""Replay isolated Go fault scenarios and emit a redacted evidence ledger.

Run under scripts/with_pg19.sh. A subset, missing test, skipped test or
protocol gap must never silently appear as a complete acceptance record.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys


# Some events share a real transaction or a single process kill. A named
# subtest is mandatory even when its enclosing suite reports success.
FAULTS = {
    "F01": ("超时后查空两次，原成交迟到", "TestHedgeRecoveryAfterKill/sent"),
    "F02": ("重复成交、内容冲突与并发入账", "TestHedgeReportOrderAndFees", "TestHedgeConcurrentReceipts", "TestHedgeTradeScope", "TestHedgeStockSnapshotOverlapsReport"),
    "F03": ("乱序、缺序和累计量回退", "TestHedgeReportOrderAndFees"),
    "F04": ("先撤余再补成交明细", "TestHedgeTerminalBeforeDetails"),
    "F05": ("部分成交后迟到全成或撤余重算", "TestHedgeLateVenueFacts", "TestG0LateOutcomes", "TestHedgeRecoveryAfterKill/sent"),
    "F06": ("杀进程时仅有计划，恢复首次发送或释放", "TestHedgeProcessBoundaries/pending", "TestHedgeRecoveryAfterKill/pending"),
    "F07": ("提交发送资格后杀进程并升级核查", "TestHedgeProcessBoundaries/claimed", "TestHedgeRecoveryAfterKill/claimed"),
    "F08": ("写出后杀进程并按原号补查", "TestHedgeProcessBoundaries/sent", "TestHedgeRecoveryAfterKill/sent"),
    "F09": ("客户事务中断及已提交回执丢失", "TestFaultsPrimaryCrash", "TestOrderDisconnectAndLostReply"),
    "F10": ("回报写入断库、连接中断及丢失唤醒", "TestFaultsPrimaryCrash", "TestHedgeReportDisconnect", "TestHedgeBookingRollback", "TestHedgeCommitToWire"),
    "F11": ("单源断流、旧快照和手工关闭", "TestMarketSessionAndFences", "TestMarketOutageRequiresNewSession", "TestMarketReconnectAndOldWriterContend", "TestOrderManualSourceRecovery"),
    "F12": ("限频、FIX 行情及交易断线补报与查证租约", "TestBrokerDisconnectReplay", "TestLoopbackThrottle", "TestFXGapReconnectAndDirection", "TestHedgeProbeLeaseAndRollback", "TestHedgeDispatchQuota"),
    "F13": ("同号、最后档、机构和日上限竞争", "TestOrderPricingReplayAndScopes", "TestOrderRollbackAndCapacity", "TestOrderMultiQuoteBudget/institution", "TestOrderMultiQuoteBudget/daily", "TestIndependentCustomersCompete"),
    "F14": ("共享库存与未决订单反向", "TestHedgeSharedStockAndRollback", "TestHedgeDuplicateAndReversal"),
    "F15": ("普通在写与强制排队时独立停发", "TestHedgeHaltUnderLoad"),
    "F16": ("最早客户提交至合并外单 TCP 写出", "TestHedgeCommitToWire"),
    "F17": ("失权、重启及旧计划重放", "TestHedgeResumeRejectsOldQueue", "TestHedgeControlEpoch", "TestHedgeGateRejectsUnverifiedBalance"),
}
LIMITS = {
    "F12": "FIX 本地回放通过后仍需 C2 经纪商认证与实测",
    "F15": "本地双发送端和独立连接，D3 与全部授权通道时延另验",
    "F16": "同机单调时钟保守上界，生产负载与 D3 测量另验",
}
# Only synthetic financial summaries explicitly logged by the named fixtures
# are retained. Never copy Go failure output or environment into a report.
PROOF = {
    "TestBrokerDisconnectReplay": ("FIX 4.4 loopback: A1 D2",),
    "TestHedgeRecoveryAfterKill/sent": ("attempt=1 ", "attempt=2 ", "F01/F08 "),
    "TestHedgeRecoveryAfterKill/claimed": ("attempt=1 ", "attempt=2 ", "F07 "),
    "TestHedgeRecoveryAfterKill/pending": ("F06 ",),
    "TestHedgeReportOrderAndFees": ("F02/F03 ",),
    "TestHedgeLateVenueFacts": ("F05 FILLED,", "F05 CANCELED,", "F05 REJECTED,"),
    "TestFaultsPrimaryCrash": ("F09/F10 postmaster=immediate ",),
    "TestHedgeReportDisconnect": ("F10 original=",),
    "TestHedgeDuplicateAndReversal": ("P03/F14 ",),
    "TestHedgeSharedStockAndRollback": ("F14 shared ",),
    "TestHedgeHaltUnderLoad": ("F15 local ",),
    "TestHedgeCommitToWire": ("F16 original=",),
    "TestHedgeResumeRejectsOldQueue": ("F17 stale ",),
}


def dependencies(cases):
    return {name for code in cases for name in FAULTS[code][1:]}


SCALAR = re.compile(r"(?:^| )(original|writes|held|checks|net|remaining|reserved|available|customer_used|during_halt_verified|interrupted_writers|quotes)=([A-Za-z0-9_.-]+)")


def timely(name, proof):
    # Repetitions compare stable facts, not variable latencies. Check the
    # actual bound independently in *each* run, including offline re-audits.
    if name not in {"TestHedgeHaltUnderLoad", "TestHedgeCommitToWire"}:
        return True
    if len(proof) != 1 or not isinstance(proof[0], str):
        return False
    field = "elapsed=" if name == "TestHedgeHaltUnderLoad" else "upper_bound_us="
    values = [s[len(field):] for s in proof[0].split() if s.startswith(field)]
    if len(values) != 1:
        return False
    value = values[0]
    if field == "upper_bound_us=":
        return bool(re.fullmatch(r"[0-9]{1,7}", value)) and int(value) <= 1_000_000
    # Go time.Duration.String uses one of these units up to and including
    # one second. Preserve nanoseconds and reject sub-nanosecond precision.
    match = re.fullmatch(r"([0-9]{1,10})(?:[.]([0-9]{1,9}))?(ns|µs|ms|s)", value)
    if not match:
        return False
    whole, fraction, unit = match.groups("")
    digits = {"ns": 0, "µs": 3, "ms": 6, "s": 9}[unit]
    return len(fraction) <= digits and int(whole + fraction.ljust(digits, "0")) <= 1_000_000_000


def summarize(events, cases, exit_code):
    expected = dependencies(cases)
    suites = {name.split("/")[0] for name in expected}
    timeline, invalid, sequence = {}, set(), []
    package_passed = False
    for event in events:
        action, name = event["Action"], event.get("Test", "")
        if not name:
            if action == "pass":
                package_passed = True
            continue
        if action in {"fail", "skip"}:
            invalid.add(name.split("/")[0])
        if name not in expected | suites:
            continue
        if action == "run":
            if name in timeline:
                invalid.add(name)
            sequence.append(name)
            timeline[name] = {"start": event["Time"], "proof": []}
        elif action == "pass" and name in timeline:
            timeline[name]["end"] = event["Time"]
        elif action == "output" and name in timeline and name in PROOF:
            message = re.fullmatch(r"\s*\w+_test\.go:\d+: (.{1,512})", event.get("Output", "").rstrip())
            if message and message[1].startswith(PROOF[name]):
                timeline[name]["proof"].append(message[1])
    for name in expected | suites:
        item = timeline.get(name, {})
        if ("end" not in item or not timely(name, item["proof"]) or
                any(not any(line.startswith(key) for line in item["proof"]) for key in PROOF.get(name, ()))):
            invalid.add(name)
    cases_report = {}
    for code in cases:
        title, *names = FAULTS[code]
        failures = sorted(invalid.intersection(names + [n.split("/")[0] for n in names]))
        cases_report[code] = {"event": title, "tests": names, "failed_or_missing": failures,
                              "local_checks_passed": not failures, "pending": LIMITS.get(code, "")}
    # Keep timing and process identifiers out of this comparison. Each
    # repetition must produce the same execution order and financial facts.
    facts = {name: [SCALAR.findall(message) for message in item["proof"]]
             for name, item in timeline.items() if item["proof"]}
    stable = json.dumps([sequence, cases_report, facts], sort_keys=True).encode()
    return {"passed": not invalid and exit_code == 0 and package_passed,
            "cases": cases_report, "timeline": timeline, "invalid": sorted(invalid),
            "fingerprint": hashlib.sha256(stable).hexdigest()}


def replay(seed, cases):
    names = sorted({n.split("/")[0] for n in dependencies(cases)})
    command = ["go", "test", "-json", "-count=1", "-race", "-tags=integration,pgrestart",
               "-shuffle=" + str(seed), "-run=^(" + "|".join(names) + ")$", "./tests/integration"]
    work = Path(__file__).resolve().parents[1] / "backend"
    process = subprocess.run(command, cwd=work, env={**os.environ, "GOFLAGS": "", "GOWORK": "off"},
                             capture_output=True, text=True, timeout=600, check=False)
    return summarize((json.loads(line) for line in process.stdout.splitlines()), cases, process.returncode)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--seed", type=int, default=25)
    parser.add_argument("--repeat", type=int, default=2)
    parser.add_argument("--case", action="append", choices=sorted(FAULTS), dest="cases")
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    if not (1 <= args.seed < 2**63 and args.repeat >= 1):
        parser.error("use a positive int64 seed and a positive repetition count")
    if not os.environ.get("LPMM_TEST_DSN") or not Path(os.environ.get("LPMM_TEST_PG_BIN", "")).is_absolute():
        parser.error("run under with_pg19.sh with LPMM_TEST_PG_BIN set")
    cases = sorted(set(args.cases or FAULTS))
    runs = [replay(args.seed, cases) for _ in range(args.repeat)]
    stable = len({r["fingerprint"] for r in runs}) == 1
    success = stable and all(r["passed"] for r in runs)
    report = {"scope": "local_pg19_loopback_only", "seed": args.seed, "all_cases": len(cases) == len(FAULTS),
              "repeated": len(runs) > 1, "same_outcomes_and_order": stable, "local_checks_passed": success, "runs": runs}
    data = json.dumps(report, ensure_ascii=False, indent=2) + "\n"
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(data, encoding="utf-8")
    else:
        sys.stdout.write(data)
    return 0 if success else 1


if __name__ == "__main__":
    sys.exit(main())

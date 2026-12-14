#!/usr/bin/env python3
"""对 T44 本机逐笔事件分组复算。只输出观测值，不审核冷恢复或额外的 T25 材料。"""
import argparse
import json
import sys
from collections import Counter

import replay_pressure as pressure
from audit_local import pressure_events
from release_gate import NEVER
from venue_evidence import load_pack, require


def breakdown(pack):
    summary = pressure_events(pack)
    data = pack["events"]
    run, = (r for r in data if r["kind"] == "run")
    # Only worker requests participate. The fixture adds two quote inputs per
    # group, blocked requests at primary loss and a probe after each halt.
    work = [r for r in data if r["kind"] == "quote" and r["id"].startswith(r["group"] + "-w")]
    expected = run["rounds"] * run["workers"] * run["quotes"]
    successful = [r for r in work if r["outcome"] == "OK"]
    early = [r for r in work if r["group"].endswith(("-g1", "-g2", "-g3"))]
    require(len(work) == 5 * expected and len(early) == 3 * expected and
            all(r["outcome"] == "OK" for r in early), "INVALID_WORKLOAD")

    samples = [r for r in data if r["kind"] == "sample"]
    trades = [r for r in data if r["kind"] == "trade"]
    restarts = [r for r in data if r["kind"] == "restart"]
    stats = pressure.usage(successful, summary["elapsed_ns"])
    return {
        "profile": pack["profile"], "params": pack["params"], "gomaxprocs": run["cpus"],
        "all_quotes": summary["quote"]["outcomes"],
        "worker_quotes": dict(Counter(r["outcome"] for r in work)),
        "worker_success_ns": {k: v for k, v in stats.items() if k == "n" or k.endswith("_ns")},
        "worker_success_peak_1s": stats["peak_completed_1s"],
        "groups_1_to_3_ns": pressure.stats(r["done_ns"] - r["start_ns"] for r in early),
        "blocked_sample_peak": max(r["lock_waiters"] for r in samples if r["phase"].startswith("blocked-")),
        "other_sample_peak": max(r["lock_waiters"] for r in samples if not r["phase"].startswith("blocked-")),
        "trade_observations": summary["observations"],
        "trade_requests": len(trades), "sampled_requests": sum(r["samples"] > 0 for r in trades),
        "stop_to_reconnect_ns": pressure.stats(r["restored_ns"] - r["start_ns"] for r in restarts),
        "stop_to_applied_ns": summary["recovery"],
        "maximum_ns": {rule: b["max_ns"] for rule, b in summary["bounds"].items()},
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("files", nargs="+", metavar="pressure.json")
    args = parser.parse_args(argv)
    try:
        results = [breakdown(load_pack(path)) for path in args.files]
    except (ValueError, KeyError, TypeError, ArithmeticError, AttributeError, IndexError, RecursionError):
        print("INVALID_PRESSURE_EVENTS", file=sys.stderr)
        return 1
    print(json.dumps(dict(scope="LOCAL_DIAGNOSTICS_ONLY", results=results, **NEVER), sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())

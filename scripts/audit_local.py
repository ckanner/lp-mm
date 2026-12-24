#!/usr/bin/env python3
"""Review local simulation artifacts. Outputs cannot serve as release evidence."""
import argparse
from datetime import datetime, timedelta, timezone
import hashlib
import json
import sys

from release_gate import NEVER
from release_checks import canonical, digest, mapping
from venue_evidence import EvidenceError, fields, integer, load_pack, require, rows


def fault_report(run):
    import replay_faults as f
    fields(run, "passed cases timeline invalid fingerprint")
    require(run["passed"] is True and run["invalid"] == [], "LOCAL_FAULT_FAILURE")
    expected = f.dependencies(f.FAULTS)
    timeline = mapping(run["timeline"], expected | {n.split("/")[0] for n in expected}, "FAULT_TEST_SET")
    reports = mapping(run["cases"], set(f.FAULTS), "FAULT_CASE_SET")
    for code, (event, *names) in f.FAULTS.items():
        x = reports[code]
        require(x == dict(event=event, tests=names, failed_or_missing=[], local_checks_passed=True,
                          pending=f.LIMITS.get(code, "")) and x["local_checks_passed"] is True, "FAULT_REPORT")
    facts, spans = {}, {}
    for name, item in timeline.items():
        fields(item, "start end proof")
        begin, end = (datetime.fromisoformat(item[k]) for k in ("start", "end"))
        require(begin.utcoffset() is not None and end.utcoffset() is not None and begin <= end, "FAULT_CLOCK")
        spans[name] = begin, end
        evidence = rows(item["proof"], 0)
        require(f.timely(name, evidence), "FAULT_TIMING")
        for prefix in f.PROOF.get(name, ()):
            require(any(x.startswith(prefix) for x in evidence), "FAULT_TRACE")
        if evidence:
            facts[name] = [f.SCALAR.findall(message) for message in evidence]
    first = min(x[0] for x in spans.values())
    last = max(x[1] for x in spans.values())
    require(last - first <= timedelta(seconds=600), "FAULT_CLOCK")
    for name, (begin, end) in spans.items():
        parent = spans[name.split("/", 1)[0]]
        require(parent[0] <= begin <= end <= parent[1], "FAULT_CLOCK")
    key = hashlib.sha256(json.dumps([list(timeline), reports, facts], sort_keys=True).encode()).hexdigest()
    require(key == run["fingerprint"], "FAULT_DRIFT")
    return key, first, last


def restore_evidence(pg):
    if pg == "NOT_RUN":
        return dict(pgRestore="NOT_RUN", restoreProfiles=[], rollbackScope="NOT_RUN", restoreSha256="")
    fields(pg, "scope backupSha256 copyAndVerifyMs readOnlyVerified tradesAfterRollback halted rollbackScope managed")
    history = digest(pg["backupSha256"])
    integer(pg["copyAndVerifyMs"], 1)
    require(pg["scope"] == "DISPOSABLE_PG19_ONLY" and pg["readOnlyVerified"] is True and
            integer(pg["tradesAfterRollback"]) == 2 and pg["halted"] is True and
            pg["rollbackScope"] == "DRILL_PROJECTION_ONLY", "LOCAL_RESTORE")
    managed = fields(pg["managed"], "migrations venueTables positionTables backupSha256 copyAndVerifyMs factsBefore factsReadOnly factsReopened "
                     "rowsBefore rowsAfterReplay unapprovedResumeDenied policyRevision trades movements "
                     "allocations reconRuns readOnlyVerified halted replayVerified externalSends")
    backup = digest(managed["backupSha256"])
    integer(managed["copyAndVerifyMs"], 1)
    before = digest(managed["factsBefore"])
    prior = digest(managed["rowsBefore"])
    require(before == managed["factsReadOnly"] == managed["factsReopened"] and
            prior == managed["rowsAfterReplay"] and len({before, prior, history, backup, "0"*64}) == 5, "LOCAL_RESTORE_DIGEST")
    counts = dict(migrations=41, venueTables=7, positionTables=2, policyRevision=1, trades=1, movements=2, allocations=2, reconRuns=1, externalSends=0)
    require(all(integer(managed[k]) == v for k, v in counts.items()) and
            all(managed[k] is True for k in ("readOnlyVerified", "halted", "unapprovedResumeDenied", "replayVerified")), "LOCAL_MANAGED_RESTORE")
    return dict(pgRestore="LOCAL_ONLY", restoreProfiles=["historical_order_fixture", "managed_00041"],
                rollbackScope=pg["rollbackScope"], restoreSha256=canonical(pg))


def pressure_events(pressure):
    """Recompute the load run only. Independent fault replay and recovery require review()."""
    import replay_pressure as p
    fields(pressure, "schema scope params profile acceptance clock basis events invalid summary missing local_checks_passed faults")
    require(pressure["schema"] == "lpmm.pressure.v1" and pressure["scope"] == "local_pg19_loopback_only" and
            pressure["acceptance"] == dict(C4="UNSIGNED", D3="UNSIGNED", T43="NOT_MEASURED", release=False)
            and pressure["acceptance"]["release"] is False, "LOCAL_ONLY_REQUIRED")
    profile = pressure["profile"]
    require(profile in ("historical_replay", "managed_00041"), "LOCAL_PROFILE")
    basis = dict(F15="authorized storage call to complete durable ACK proof",
                 F16="earliest surviving customer COMMIT bounds to HTTP WroteRequest",
                 stages="additive F16 upper bound, customer SQL durations overlap it and are separate",
                 samples="10 ms PG observer snapshots of customer activity, not measured lock durations",
                 merge="up to two distinct committed fills or 200 ms from first COMMIT lower bound",
                 load="bounded burst, direct connections, race instrumentation, one disposable primary, no WAN")
    require(pressure["basis"] == basis and pressure["clock"] == "same-process monotonic ns, UTC metadata only",
            "LOCAL_MEASUREMENT")
    require(pressure["invalid"] == [] and pressure["missing"] ==
            {k:[] for k in ("plan","wire","settle","halt","fence")}, "INCOMPLETE_PRESSURE")
    params = mapping(pressure["params"], set(p.PARAMS), "LOCAL_PROFILE")
    for k, (_, lo, hi) in p.PARAMS.items():
        require(lo <= integer(params[k]) <= hi, "LOCAL_PROFILE")
    observed = p.report(rows(pressure["events"]), params, managed=profile == "managed_00041")
    require(observed["within_local_bounds"] is True, "LOCAL_DEADLINE")
    require(canonical(observed) == canonical(pressure["summary"]) and pressure["local_checks_passed"] is True,
            "LOCAL_SUMMARY_DRIFT")
    return observed


def review(pressure, infra):
    import infra_probe
    baseline = infra_probe.local_report()
    report = dict(infra)
    pg = report.pop("postgres")
    baseline.pop("postgres")
    require(canonical(report) == canonical(baseline), "LOCAL_INFRA_DRIFT")
    restore = restore_evidence(pg)
    observed = pressure_events(pressure)
    profile = pressure["profile"]
    f = fields(pressure["faults"], "status runs")
    require(len(rows(f["runs"],2)) == 2, "FAULT_REPEAT_COUNT")
    trials = [fault_report(run) for run in f["runs"]]
    require(f["status"] == "PASS" and len({key for key, _, _ in trials}) == 1, "FAULT_DRIFT")
    # replay_pressure runs the load first (300 s subprocess timeout), then
    # exactly two sequential replay_faults processes (600 s timeout each).
    # This only rejects contradictory timelines, it cannot attest provenance.
    run, = (x for x in pressure["events"] if x["kind"] == "run")
    epoch = datetime(1970, 1, 1, tzinfo=timezone.utc)
    start = epoch + timedelta(microseconds=run["origin_utc_ns"] // 1000)
    end = epoch + timedelta(microseconds=(run["origin_utc_ns"] + observed["elapsed_ns"]) // 1000)
    require(end <= trials[0][1] < trials[1][1] and trials[0][2] <= trials[1][1]
            and trials[1][2] <= start + timedelta(seconds=300 + 2*600), "REUSED_FAULT_RUN")
    return dict(status="LOCAL_ONLY", profile=profile, pending=["C1","C2","C3","C4","D1","D2","D3","D4","D5"],
                simulatedAlerts=len(report["simulatedAlarms"]), **restore,
                faultRows=17, maximumNs={k: v["max_ns"] for k,v in observed["bounds"].items()}, **NEVER)


def audit(pressure, infra):
    try:
        return review(pressure, infra)
    except EvidenceError:
        raise
    except (KeyError, TypeError, ValueError, ArithmeticError, AttributeError, IndexError, RecursionError, OSError,
            ImportError, AssertionError, RuntimeError):
        raise EvidenceError("INVALID_LOCAL_EVIDENCE") from None


def main(argv=None):
    parser = argparse.ArgumentParser(description="Inspect local T43/T44/T25 results without certifying any milestone.")
    parser.add_argument("--pressure", required=True)
    parser.add_argument("--infra", required=True)
    args = parser.parse_args(argv)
    try:
        print(json.dumps(audit(load_pack(args.pressure), load_pack(args.infra)), sort_keys=True))
        return 0
    except EvidenceError as exc:
        print(json.dumps(dict(status="BLOCKED", reason=str(exc), **NEVER)))
        return 1


if __name__ == "__main__":
    sys.exit(main())

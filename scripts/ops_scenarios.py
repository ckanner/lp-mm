"""Review two local BG15 go test -json logs. No network, signing or release."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import sys

import check_ops_acceptance as audit

CASES = {
    "OB01": ("TestOpsAcceptanceCapitalOutReplay", "TestOpsAcceptanceMovementPreview"),
    "OB02": ("TestOpsAcceptanceTwoSides",),
    "OB03": ("TestOpsAcceptanceMissingPayee", "TestRegistryPayments", "TestRegistryRejectLatePayments"),
    "OB04": ("TestOpsAcceptanceChainHash", "TestOpsAcceptanceConcurrentChainImport"),
    "OB05": ("TestOpsAcceptanceTransferReversal", "TestOpsAcceptanceConcurrentTransferReversal"),
    "OB06": ("TestOpsAcceptanceNoTradeReversals",),
    "OB07": ("TestRegistryLifecycle", "TestRegistryVenueRacesAndRollback"),
    "OB08": (audit.TEST, "TestOpsAcceptancePartialFinance"),
    "OB09": ("TestOpsAcceptanceThreeChecks", "TestOpsAcceptanceBoardRecheck"),
    "OB10": ("TestOpsAcceptanceVenueCorrection", "TestFinanceConsoleReversedVerification",
             "TestStatementSnapshotCut", "TestStatementJointBoard"),
    "OB11": ("TestBoardStopAndIndependentResume",),
    "OB12": ("TestOpsAcceptanceBoardRecheck", "TestOpsAcceptanceConcurrentConfig"),
    "OB13": ("TestOpsHealthRefreshTLS", "TestOpsHealth"),
}
CHILDREN = {
    "TestOpsAcceptanceCapitalOutReplay": ("ConcurrentSameID",),
    "TestOpsAcceptanceMissingPayee": ("OwnerAndSettlement", "NetworkAndDisabledDraft"),
    "TestOpsAcceptanceChainHash": ("BankAndSettlement",),
    "TestOpsAcceptanceVenueCorrection": ("MissingDataYellow",),
    "TestBoardStopAndIndependentResume": ("TraderStopOnly",),
}
REVISION = "TestOpsAcceptanceRevision"
EXPECTED = {test for group in CASES.values() for test in group if test != audit.TEST} | {REVISION}
SUBTESTS = {parent + "/" + name: parent for parent, names in CHILDREN.items() for name in names}
REQUIRED = EXPECTED | set(SUBTESTS)


def pattern():
    return "^(" + "|".join(sorted(EXPECTED)) + ")$"


def scenario_hash(root, source):
    h = hashlib.sha256((source + "\n").encode())
    for path in sorted((root / "backend/tests/integration").glob("*.go")):
        fingerprint = hashlib.sha256(path.read_bytes()).hexdigest()
        h.update(f"{fingerprint}  {path.name}\n".encode())
    return h.hexdigest()


def scenarios(lines, revision):
    """Require a complete top-level run with no skipped or unrelated cases."""
    started = {}
    finished = {}
    begin = end = marker = None
    digest = hashlib.sha256()
    for raw in lines:
        audit.require(0 < len(raw) <= 65536 and end is None, "UNEXPECTED_RECORD")
        digest.update(raw)
        e = json.loads(raw, object_pairs_hook=audit.unique)
        action, name, at = e["Action"], e.get("Test"), audit.clock(e["Time"])
        audit.require(e["Package"] == audit.PACKAGE and action in {"start","run","output","pass"},
                      "FAILED_OR_FOREIGN")
        if action == "start":
            audit.require(begin is None and name is None, "REPEATED_SUITE")
            begin = at
            continue
        audit.require(begin and begin <= at, "UNSCOPED_EVENT")
        if action == "run":
            audit.require(name in REQUIRED and name not in started, "UNKNOWN_TEST")
            if name in SUBTESTS:
                parent = SUBTESTS[name]
                audit.require(parent in started and parent not in finished and started[parent] <= at, "ORPHAN_CASE")
            started[name] = at
        elif action == "pass":
            if name is None:
                audit.require(set(finished) == REQUIRED and max(finished.values()) <= at, "MISSING_CASE")
                end = at
            else:
                audit.require(name in started and name not in finished and started[name] <= at, "UNPROVEN_PASS")
                for child in CHILDREN.get(name, ()):
                    key = name + "/" + child
                    audit.require(key in finished and finished[key] <= at, "MISSING_SUBTEST")
                finished[name] = at
        else:
            audit.require(name is None or name in started and name not in finished, "UNSCOPED_OUTPUT")
            if "BG15_SCENARIOS" in e["Output"]:
                match = re.fullmatch(r"\s*ops_funds_acceptance_test\.go:\d+: BG15_SCENARIOS ([0-9a-f]{64})\s*",
                                     e["Output"])
                audit.require(name == REVISION and marker is None and match, "UNSCOPED_REVISION")
                audit.require(match[1] == revision, "STALE_SCENARIOS")
                marker = at
    audit.require(end and marker and started[REVISION] <= marker <= finished[REVISION], "INCOMPLETE_SUITE")
    return digest.hexdigest()


def review(root, writes, log):
    scope = audit.planned(*[(root / path).read_text() for path in (audit.PRD, "docs/MASTER.md", audit.DOC)])
    mapping = {row[0]: row[1] for row in audit.rows((root / audit.DOC).read_text()) if row[0] in CASES}
    audit.require(len(CASES) == scope["scenarios"] and set(CASES) == set(mapping) and
                  all(set(tests) <= set(re.findall(r"Test\w+", mapping[key], re.ASCII))
                      for key, tests in CASES.items()), "SCENARIO_MAP")
    vectors, missing = audit.inventory(root)
    audit.require(len(vectors) >= 22 and not missing, "INCOMPLETE_ROUTES")
    with writes.open("rb") as source:
        proof = audit.evidence(source, vectors)
    revision = scenario_hash(root, proof["sourceSha256"])
    with log.open("rb") as source:
        fingerprint = scenarios(source, revision)
    return dict(**audit.NEVER, **scope, status="LOCAL_ONLY", checkedWrites=len(proof["writes"]),
                checkedScenarios=len(CASES), sourceSha256=proof["sourceSha256"], scenarioSha256=revision,
                writesLogSha256=proof["logSha256"], scenarioLogSha256=fingerprint,
                localChecks={key: dict(result="PASS", tests=names,
                                      subtests=sorted(k for k, parent in SUBTESTS.items() if parent in names))
                             for key, names in CASES.items()},
                pending=["OB01-OB13_REVIEW", "B4", "D3", "FIVE_ROLE_TRIAL", "INDEPENDENT_SECURITY", "T45"])


def main(argv=None, root=audit.ROOT):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--pattern", action="store_true", help="print the separate scenario test filter")
    parser.add_argument("--writes", type=Path, help="dedicated OB08 write denials log")
    parser.add_argument("--log", type=Path, help="dedicated scenario suite log")
    parser.add_argument("--require-signoff", action="store_true")
    args = parser.parse_args(argv)
    try:
        if args.pattern:
            audit.require(not (args.writes or args.log or args.require_signoff), "PATTERN_ONLY")
            print(pattern())
            return 0
        audit.require(args.writes and args.log, "MISSING_LOGS")
        result = review(root, args.writes, args.log)
        if args.require_signoff:
            result["status"] = "BLOCKED"
        print(json.dumps(result, sort_keys=True))
        return 3 if args.require_signoff else 0
    except (KeyError, IndexError, ValueError, TypeError, AttributeError, OverflowError, OSError, RecursionError) as exc:
        reason = str(exc) if isinstance(exc, audit.Blocked) else "INVALID_EVIDENCE"
        print(json.dumps(dict(**audit.NEVER, status="BLOCKED", reason=reason)))
        return 1


if __name__ == "__main__":
    sys.exit(main())

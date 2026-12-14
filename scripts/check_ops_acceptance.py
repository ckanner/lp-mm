"""BG15 / T45 local evidence review. No network, signing or release actions."""
import argparse
from datetime import datetime
import hashlib
import json
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]
PACKAGE = "github.com/ckanner/lp-mm/backend/tests/integration"
TEST = "TestOpsReadOnlyWrites"
PRD = "assets/PRD-LP-MM后台.md"
DOC = "docs/delivery/BG15-T45.md"
SESSION = {"/ops/v1/session/login", "/ops/v1/session/logout", "/ops/v1/session/renew"}
SCOPE = re.compile(r"(?:[A-Z]{3,4})-[0-9]{2}")
DIGEST = re.compile(r"[0-9a-f]{64}")
KEY = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")
# Proposed paths never count as exercised until OpenAPI, the registration
# table, real TLS route inventory and an actual denial record all agree.
FOLLOWUP = {
    "/ops/v1/rules", "/ops/v1/halt", "/ops/v1/resume", "/ops/v1/restore-risk",
    "/ops/v1/movements", "/ops/v1/movements/preview", "/ops/v1/balances/export",
    "/ops/v1/reconciliations/{id}/banks", "/ops/v1/reconciliations/{id}/verifications",
}
NEVER = dict(canSign=False, canRelease=False, canTrade=False)


class Blocked(ValueError):
    pass


def require(condition, message):
    if not condition:
        raise Blocked(message)


def unique(entries):
    require(len(dict(entries)) == len(entries), "DUPLICATE_KEY")
    return dict(entries)


def decode(raw):
    def invalid(_):
        raise Blocked("INVALID_NUMBER")
    return json.loads(raw, object_pairs_hook=unique, parse_float=invalid, parse_constant=invalid)


def rows(raw):
    for line in raw.splitlines():
        if line.startswith("| ") and line.endswith("|"):
            yield [s.strip() for s in line[1:-1].split("|")]


def planned(prd, master, document):
    """Reconcile the original denominator with the plan and the delivery map."""
    launch, backlog, rules, examples = set(), set(), set(), set()
    for row in rows(prd):
        k = row[0]
        if SCOPE.fullmatch(k):
            require(k not in launch | backlog | rules, "DUPLICATE_REQUIREMENT")
            if k.startswith("BNF-"):
                rules.add(k)
            else:
                require(len(row) == 3, "PRD_FORMAT")
                (launch if row[2] == "首发" else backlog).add(k)
        if re.fullmatch(r"B[0-9]+", k) and row[-1] == "首发":
            example = "OB%02d" % int(k[1:])
            require(example not in examples, "DUPLICATE_SCENARIO")
            examples.add(example)
    require(len(launch) == 90 and len(backlog) == 29 and len(rules) == 17 and
            examples == {"OB%02d" % i for i in range(1,14)}, "PRD_SCOPE_CHANGED")
    assignments = {}
    for row in rows(master):
        if not re.fullmatch(r"BG(?:0[1-9]|1[0-4])",row[0]):
            continue
        for portion in row[6].split("、"):
            found = re.fullmatch(r"([A-Z]{3,4}-)([0-9]{2})(?:～([0-9]{2}))?",portion)
            require(found, "MASTER_FORMAT")
            for i in range(int(found[2]),int(found[3] or found[2])+1):
                k = found[1] + "%02d" % i
                require(k not in assignments, "DUPLICATE_ASSIGNMENT")
                assignments[k] = row[0]
    require(set(assignments) == launch | rules, "MASTER_DRIFT")
    actual, cases = {}, set()
    for row in rows(document):
        k = row[0]
        if SCOPE.fullmatch(k):
            require(k not in actual and len(row) == 6 and all(row[1:]) and
                    row[2] in {"现有","分支","待接","待定"}, "DELIVERY_ROW")
            actual[k] = row[1]
        elif re.fullmatch(r"OB\d{2}",k):
            require(k not in cases and len(row) == 4 and all(row[1:]), "SCENARIO_ROW")
            cases.add(k)
    require(cases == examples and actual == assignments, "DELIVERY_SCOPE")
    return dict(launch=len(launch), constraints=len(rules), scenarios=len(cases))


def payload(raw, key):
    # Mirror encoding/json.RawMessage, including original whitespace and
    # escape sequences. The parent document was already checked for duplicates.
    reader = json.JSONDecoder()
    text = raw.decode("utf-8").strip()
    offset = 1
    while offset < len(text):
        offset = re.compile(r"\s*").match(text,offset).end()
        candidate, stop = reader.raw_decode(text,offset)
        begin = re.compile(r"\s*:\s*").match(text,stop).end()
        _, end = reader.raw_decode(text,begin)
        if candidate == key:
            return text[begin:end]
        offset = re.compile(r"\s*[,}]").match(text,end).end()
    raise Blocked("MISSING_PAYLOAD")


def confirmation(raw, fixture, preview):
    # Mirror operations.py. Keep the original request bytes when adding
    # the snapshot from this intent's own successful preview.
    require("snapshot" not in fixture and preview["operationId"] == fixture["operationId"] and
            preview["canSubmit"] is True and isinstance(preview["snapshot"], str) and
            DIGEST.fullmatch(preview["snapshot"]), "UNBOUND_PREVIEW")
    return raw[:-1] + ',"snapshot":' + json.dumps(preview["snapshot"]) + "}"


def source_hash(root):
    names = ["backend/go.mod","backend/go.sum","backend/tests/integration/ops_acceptance_test.go",
             "tests/fixtures/ops-writes.json","contracts/operations.openapi.json"]
    for sub in ("backend/internal","backend/db"):
        names.extend(p.relative_to(root).as_posix() for p in (root/sub).rglob("*") if p.is_file() and
                     p.suffix in {".sql",".go"} and not p.name.endswith("_test.go"))
    source = hashlib.sha256()
    for name in sorted(names):
        content = hashlib.sha256((root/name).read_bytes()).hexdigest()
        source.update(f"{content}  {name}\n".encode())
    return source.hexdigest()


def inventory(root):
    spec = decode((root / "contracts/operations.openapi.json").read_bytes())
    vectors = decode((root / "tests/fixtures/ops-writes.json").read_bytes())
    announced = {}
    for path, methods in spec["paths"].items():
        for method, op in methods.items():
            if method in {"get","parameters","description","summary"}:
                continue
            require(method in {"post","put","delete","patch"} and path not in SESSION, "UNSUPPORTED_WRITE")
            name = op["operationId"]
            require(name not in announced and KEY.fullmatch(name), "DUPLICATE_OPERATION")
            announced[name] = method.upper()+" "+path
    require(announced and set(announced) == set(vectors), "UNTESTED_WRITE")
    source = (root / "backend/internal/adapters/httpapi/ops_console.go").read_text()
    table = source.split("var consoleRoutes = []opsRoute{",1)[1].split("\n}",1)[0]
    mounted = []
    for line in table.strip().splitlines():
        method, path, _, _, _, _ = decode("["+line.strip()[1:-2]+"]")
        if method != "GET":
            mounted.append(method+" "+re.sub(r":(\w+)",r"{\1}",path))
    require(sorted(mounted) == sorted(announced.values()), "ROUTER_DRIFT")
    seen = set()
    version = source_hash(root)
    for name, v in vectors.items():
        require(set(v) == set("method route path sample key action resource target".split()), "VECTOR_FIELDS")
        require(announced[name] == v["method"]+" "+v["route"] and
                re.fullmatch(r"[a-z0-9-]+\.json",v["sample"]), "VECTOR_TARGET")
        pattern = re.sub(r"\{\w+\}", r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}",v["route"])
        require(re.fullmatch(pattern,v["path"]), "VECTOR_PATH")
        raw = (root / "web/test/fixtures" / v["sample"]).read_bytes()
        examples = decode(raw)
        fixture = examples[v["key"]]
        v["payload"] = payload(raw,v["key"])
        if v["route"] == "/ops/v1/movements":
            v["payload"] = confirmation(v["payload"], fixture, examples[v["key"] + "Preview"])
        v["source"] = version
        op = fixture["operationId"]
        require(KEY.fullmatch(op) and op not in seen, "REUSED_INTENT")
        seen.add(op)
        v["operationId"] = op
    active = {re.sub(r"\{\w+\}", "{id}", v["route"]) for v in vectors.values()}
    return vectors, sorted(FOLLOWUP - active)


def clock(raw):
    match = re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.(\d{1,9}))?(?:Z|[+-]\d\d:\d\d)", raw)
    require(match, "CLOCK_ZONE")
    # datetime normalizes the offset but only stores microseconds. Keep the
    # final three digits separately to compare Go's RFC3339Nano events.
    fraction = (match[1] or "").ljust(9, "0")
    return datetime.fromisoformat(raw), int(fraction[6:])


def db_clock(raw):
    # PostgreSQL emits microseconds. Reject finer precision before Python
    # truncates it, including a nominally late event one nanosecond past end.
    require(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?Z", raw), "DATABASE_CLOCK")
    return clock(raw)


def proof(event, name, vector, traces):
    keep = "route role status request audit before after".split()
    fields = set(keep) | set("source operation operationId at callStart callEnd binding requestId action resource target".split())
    require(set(event) == fields and event["operation"] == name and
            all(event[k] == vector[k] for k in ("operationId","action","resource","target")) and
            event["route"] == vector["method"]+" "+vector["route"], "AUDIT_TARGET")
    require(event["source"] == vector["source"], "STALE_BACKEND")
    require(event["role"] == "ops-reader" and type(event["status"]) is int and event["status"] == 403,
            "WRONG_DECISION")
    require(DIGEST.fullmatch(event["before"]) and event["before"] == event["after"], "BUSINESS_CHANGE")
    for k in ("request","audit","requestId"):
        value = event[k]
        require((KEY if k == "requestId" else DIGEST).fullmatch(value) and value not in traces, "REUSED_PROOF")
        traces.add(value)
    message = "\n".join((vector["method"],vector["path"],event["requestId"],vector["payload"]))
    require(hashlib.sha256(message.encode()).hexdigest() == event["request"], "REQUEST_DRIFT")
    binding = "\n".join(event[k] for k in ("operationId","requestId","callStart","at","callEnd","audit"))
    require(hashlib.sha256(binding.encode()).hexdigest() == event["binding"], "AUDIT_BINDING")
    return {k:event[k] for k in keep}


def evidence(lines, vectors):
    started, finished, traces = {}, {}, set()
    expected = {TEST+"/"+k for k in vectors} | {TEST}
    evidence_at, writes = {}, {}
    package_start = package_end = current = None
    fingerprint = hashlib.sha256()
    for raw in lines:
        require(0 < len(raw) <= 65536 and package_end is None, "UNEXPECTED_RECORD")
        fingerprint.update(raw)
        # Go test emits floating-point Elapsed. Never use it for identity,
        # financial facts or event ordering. Proof JSON is decoded separately.
        e = json.loads(raw,object_pairs_hook=unique)
        action, name, at = e["Action"], e.get("Test"), clock(e["Time"])
        require(e["Package"] == PACKAGE and action in {"start","run","output","pass"}, "FAILED_OR_FOREIGN")
        if action == "start":
            require(package_start is None and name is None, "REPEATED_SUITE")
            package_start = at
            continue
        require(package_start is not None and at >= package_start, "UNSCOPED_EVENT")
        if action == "run":
            require(name in expected and name not in started and
                    (name == TEST or TEST in started and TEST not in finished), "UNKNOWN_TEST")
            require(current is None, "OVERLAPPING_TESTS")
            started[name] = at
            if name != TEST:
                current = name
        elif action == "pass":
            if name is None:
                require(TEST in finished and finished[TEST] <= at, "UNFINISHED_TEST")
                package_end = at
            else:
                require(name in started and name not in finished and started[name] <= at, "UNPROVEN_PASS")
                require(current == (None if name == TEST else name), "OVERLAPPING_TESTS")
                current = None
                finished[name] = at
        elif "BG15_OB08" in e["Output"]:
            match = re.fullmatch(r"\s*ops_acceptance_test\.go:\d+: BG15_OB08 (\{.+\})\s*",e["Output"])
            require(match and name == current and name in started and name != TEST and name not in finished, "UNSCOPED_PROOF")
            key = name.split("/",1)[1]
            require(key not in writes, "DUPLICATE_ROUTE")
            item = decode(match[1])
            writes[key] = proof(item, key, vectors[key], traces)
            evidence_at[key] = (db_clock(item["callStart"]), db_clock(item["at"]), db_clock(item["callEnd"]), at)
    require(package_end is not None and set(finished) == expected == set(started)
            and set(writes) == set(vectors), "MISSING_ROUTE")
    # test2json timestamps consumption, not the start of the HTTP request.
    # Keep its per-test order and independently bracket the event with the
    # database clock. No slack, overlap or reuse between sequential requests.
    previous_end, previous_pass = None, started[TEST]
    for key, (start, captured, end, logged) in evidence_at.items():
        name = TEST+"/"+key
        require(previous_pass <= started[name] <= logged <= finished[name] <= finished[TEST] and
                started[TEST] <= start <= captured <= end <= logged and start < end and
                (previous_end is None or previous_end < start), "MISPLACED_AUDIT")
        previous_end, previous_pass = end, finished[name]
    require(len({record["before"] for record in writes.values()}) == 1, "MIXED_FACTS")
    return dict(writes=writes, sourceSha256=next(iter(vectors.values()))["source"], logSha256=fingerprint.hexdigest())


def main(argv=None,root=ROOT):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--log",type=Path,help="go test -json output restricted to TestOpsReadOnlyWrites")
    parser.add_argument("--require-signoff",action="store_true")
    args = parser.parse_args(argv)
    try:
        scope = planned(*[(root/f).read_text() for f in (PRD,"docs/MASTER.md",DOC)])
        vectors, missing = inventory(root)
        result = dict(**NEVER, status="INVENTORY_ONLY", **scope, plannedRoutes=missing,
                      installedWrites=len(vectors), checkedWrites=0,
                      pending=["OB01-OB13_REVIEW","B4","D3","FIVE_ROLE_TRIAL","INDEPENDENT_SECURITY","T45"])
        if args.log:
            with args.log.open("rb") as lines:
                result.update(evidence(lines,vectors),status="LOCAL_ONLY",checkedWrites=len(vectors))
        if args.require_signoff:
            result["status"] = "BLOCKED"
        print(json.dumps(result,sort_keys=True))
        return 3 if args.require_signoff else 0
    except (KeyError,IndexError,ValueError,TypeError,AttributeError,OverflowError,OSError,RecursionError) as exc:
        print(json.dumps(dict(**NEVER,status="BLOCKED",reason=str(exc) if isinstance(exc,Blocked) else "INVALID_EVIDENCE")))
        return 1


if __name__ == "__main__":
    sys.exit(main())

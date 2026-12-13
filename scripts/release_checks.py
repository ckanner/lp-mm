"""Pure evidence checks for LP-MM. Nothing in this module grants a permission."""
from collections import Counter
from datetime import timedelta
from hashlib import sha256
import json
from pathlib import Path

import venue_evidence as ve
from venue_evidence import aliases, fields, integer, require, rows, stamp, text

ROOT = Path(__file__).resolve().parents[1]
TOOLS = ("platform", "operations", "shared")
METRICS = ("statements", "branches", "functions", "lines")
PROFILES = {"MIXED", "HOT", "THROTTLE", "RECOVERY"}
ROLES = {"customer", "trader", "platform-reader", "operator", "ops-reader", "trading-lead"}
DRILLS = {"STOP", "RESTART", "FIX_RECONNECT", "CLOSED", "COLD_RESTORE", "ROLLBACK", "ALERT_ESCALATION"}
RULES = {"IMMEDIATE", "DUE", "STOP"}
# MON-02 plus the settlement and risk-lot alarms in the current design.
# D4 can add other routes. Local simulation thresholds do not apply here.
ALERTS = {
    "NO_PRICE", "FEED_LOST", "VERIFY_ORDER", "RECON_BREAK", "FORCED_HEDGE",
    "POSITION_LIMIT", "USD_LIMIT", "LOW_BALANCE", "LOGIN_LOCK", "HALTED",
    "NEAR_LIMIT", "DOWNGRADE_GAP", "LATE_RECEIVE", "LATE_DELIVER", "DUE_SOON", "OVERDUE",
}
STAGES = ("G0", "G1", "G2", "G3")


def canonical(value):
    return sha256(json.dumps(value, ensure_ascii=False, sort_keys=True,
                             separators=(",", ":"), allow_nan=False).encode()).hexdigest()


def digest(value):
    return text(value, r"[0-9a-f]{64}")


def sequence(prefix, n):
    return {f"{prefix}{i:02}" for i in range(1, n+1)}


def mapping(value, expected, reason):
    require(type(value) is dict and set(value) == expected, reason)
    return value


def distinct(group, key, reason):
    require(key not in group, reason)
    group.add(key)
    return key


def policy(batch):
    """Use actual final prerequisites, never early mock/preview dependencies."""
    document = (ROOT / "docs/engineering/ui/plan.html").read_text(encoding="utf-8")
    start = '<script id="plan-data" type="application/json">'
    require(document.count(start) == 1, "TASK_GRAPH")
    raw = json.loads(document.split(start)[1].split("</script>")[0])
    graph, children = {}, {}
    for task in rows(raw):
        name = text(task["id"])
        require(name not in graph, "TASK_GRAPH")
        plan = task["scenarios"][int(batch == "SAME")]
        graph[name] = dict(stage=plan["stage"], needs=plan["needs"])
        for child in task.get("operations", []):
            if child["stage"] == "G2":
                k = text(child["id"])
                require(k not in children and child["parent"] == name, "BG_GRAPH")
                children[k] = child["needs"]
                graph[name]["needs"] = [*graph[name]["needs"], k]
    require(len(graph) == 67 and set(children) == sequence("BG", 15), "TASK_GRAPH")
    require("T49" in graph["T66"]["needs"] if batch == "SPLIT" else
            "T47" in graph["T66"]["needs"] and "T65" in graph["T47"]["needs"]
            and "T66" in graph["T48"]["needs"], "BATCH_GRAPH")
    return graph, children


def operations():
    contract = ve.load_pack(ROOT / "contracts/operations.openapi.json")
    routes = {}
    for path, spec in contract["paths"].items():
        for method, operation in spec.items():
            if method.lower() in {"post", "put", "patch", "delete"}:
                key = text(operation["operationId"])
                require(key not in routes, "DUPLICATE_OPERATION")
                routes[key] = method.upper()+" "+path
    require(routes, "NO_BUSINESS_WRITES")
    return canonical(contract), routes


def coverage(scope, body, traces):
    """Check the thirteen measures against a separately approved inventory."""
    areas = {"go", *TOOLS}
    mapping(scope, areas, "COVERAGE_SCOPE")
    mapping(body, areas, "COVERAGE_GROUP")
    paths, metrics = set(), 0
    for area, source in scope.items():
        mapping(source, {"sourceFiles", "exclusions"}, "SOURCE_INVENTORY")
        files = {text(v, r"[A-Za-z0-9][A-Za-z0-9_./:@-]{0,255}") for v in rows(source["sourceFiles"])}
        require(len(files) == len(source["sourceFiles"]) and
                all(not {".", "..", ""}.intersection(v.split("/")) for v in files), "SOURCE_INVENTORY")
        require(not (files & paths), "DUPLICATE_SOURCE")
        paths.update(files)
        exclusions = {digest(v) for v in rows(source["exclusions"], 0)}
        require(len(exclusions) == len(source["exclusions"]), "DUPLICATE_EXCLUSION")
        suite = fields(body[area], "process report files missing skipped mutations")
        require(suite["process"] == "UNIT_ONLY" and suite["missing"] == [] and suite["skipped"] == [],
                "INCOMPLETE_COVERAGE")
        distinct(traces, digest(suite["report"]), "DUPLICATE_REPORT")
        results = mapping(suite["files"], files, "MISSING_FILE")
        mutants = fields(suite["mutations"], "planned detected")
        require(aliases(mutants["planned"]) == aliases(mutants["detected"]), "SURVIVING_MUTATION")
        dimensions = ("statements",) if area == "go" else METRICS
        totals = dict.fromkeys(dimensions, 0)
        for counts in results.values():
            mapping(counts, set(dimensions), "MISSING_METRIC")
            for name, counts_for_metric in counts.items():
                r = fields(counts_for_metric, "hit total")
                total = integer(r["total"], int(name == "statements"))
                require(integer(r["hit"]) == total, "UNIT_NOT_FULL")
                totals[name] += total
        require(all(totals.values()), "EMPTY_METRIC")
        metrics += len(dimensions)
    require(metrics == 13, "COVERAGE_GROUP")
    return metrics


def control_matrix(required, checks, trails):
    """Each write is attempted directly, with a least-privileged reader."""
    mapping(checks, set(required), "OB08_ROUTE_SET")
    for operation, route in required.items():
        r = fields(checks[operation], "route role status request audit before after")
        require(r["route"] == route and r["role"] == "ops-reader" and integer(r["status"]) == 403,
                "OB08_NOT_DENIED")
        require(digest(r["before"]) == digest(r["after"]), "OB08_FACT_CHANGED")
        for field in ("request", "audit"):
            distinct(trails, digest(r[field]), "DUPLICATE_TRACE")


def security(body, designated, at, traces):
    x = fields(body, "roles panel scan risks cleared trial scanAt retestAt")
    require(aliases(x["roles"]) == ROLES and integer(x["panel"]) == 7, "ROLE_TRIAL")
    require(text(x["trial"]) == designated, "TRIAL_REPRESENTATIVE")
    scan, retest = stamp(x["scanAt"]), stamp(x["retestAt"])
    require(scan <= retest <= at, "SECURITY_TIMELINE")
    distinct(traces, digest(x["scan"]), "DUPLICATE_TRACE")
    registered, high = set(), set()
    for issue in rows(x["risks"], 0):
        fields(issue, "id level")
        name = distinct(registered, text(issue["id"]), "DUPLICATE_RISK")
        require(issue["level"] in {"LOW", "MEDIUM", "HIGH", "CRITICAL"}, "RISK_LEVEL")
        if issue["level"] in {"HIGH", "CRITICAL"}:
            high.add(name)
    cleared = mapping(x["cleared"], high, "OPEN_HIGH_RISK")
    for evidence in cleared.values():
        fields(evidence, "fix retest fixedAt blockers")
        require(scan <= stamp(evidence["fixedAt"]) <= retest and evidence["blockers"] == [], "RETEST_REQUIRED")
        for key in ("fix", "retest"):
            distinct(traces, digest(evidence[key]), "DUPLICATE_TRACE")


def trial_balance(table, assets):
    mapping(table, assets, "ASSET_SCOPE")
    for asset, row in table.items():
        ve.asset(asset)
        fields(row, "debit credit")
        require(ve.amount(row["debit"], asset) == ve.amount(row["credit"], asset), "UNBALANCED")


def duration(start, end):
    return (end-start)//timedelta(microseconds=1)


def alarm_receipts(duty, receipts, authorized, recorded, traces):
    """Bind each incident to its own approved channel and escalation path."""
    drill = fields(duty["drill"], "from until routes")
    begin, end = stamp(drill["from"]), stamp(drill["until"])
    require(begin < end, "DRILL_WINDOW")
    routes = drill["routes"]
    require(type(routes) is dict and ALERTS <= routes.keys(), "ALERT_SCOPE")
    mapping(receipts, set(routes), "ALERT_RECEIPTS")
    links = set()
    for code, assigned in routes.items():
        text(code)
        fields(assigned, "channel receiver escalation")
        event = fields(receipts[code], "id channel receiver escalatedTo acknowledgedBy "
                       "triggered received escalated acknowledged trace")
        distinct(links, text(event["id"]), "DUPLICATE_ALARM")
        distinct(traces, digest(event["trace"]), "DUPLICATE_TRACE")
        require(event["channel"] == text(assigned["channel"]) and
                event["receiver"] == text(assigned["receiver"]) and
                event["escalatedTo"] == event["acknowledgedBy"] == text(assigned["escalation"]), "ALERT_ROUTE")
        instants = ("triggered", "received", "escalated", "acknowledged")
        fired, received, escalated, ack = (stamp(event[k]) for k in instants)
        require(max(begin, authorized) <= fired <= received <= escalated <= ack <= recorded
                and ack < end, "ALERT_CLOCK")
        require(duration(fired, ack) <= duty["responseUs"], "ALERT_TIMEOUT")
    return begin, end


def approved_profiles(targets, d3):
    """The signers choose the applicable events and minimum count per profile."""
    scopes = mapping(d3["coverage"], PROFILES, "D3_COVERAGE")
    covered = set()
    for profile, target in targets.items():
        fields(target, "workers commits quotes coverage")
        rules = target["coverage"]
        require(type(rules) is dict and rules and set(rules) <= RULES, "C4_COVERAGE")
        signed = mapping(scopes[profile], set(rules), "D3_COVERAGE")
        for kind, minimum in rules.items():
            require(integer(minimum, 1) == integer(signed[kind], 1), "D3_COVERAGE")
        covered.update(rules)
    require(covered == RULES, "INCOMPLETE_TIMELINES")


def commit_origins(manifest, seen, traces, lower, recorded, finished):
    """Anchor a merge to its earliest eligible commit or original due instant."""
    planned = manifest["events"]
    commits = manifest["commits"]
    require(type(planned) is dict and planned, "TRIGGER_MANIFEST")
    require(type(commits) is dict, "COMMIT_INVENTORY")
    origins, latest = {}, {}
    submitted = []
    for commit, decision in commits.items():
        distinct(seen, text(commit), "DUPLICATE_COMMIT")
        events = aliases(decision["triggers"], 0)
        require(events <= planned.keys(), "COMMIT_TRIGGER_LINK")
        due = {key for key in events if planned[key]["kind"] == "DUE"}
        fields(decision, "committed triggers reason trace" + (" due" if due else ""))
        if due:
            mapping(decision["due"], due, "ORIGINAL_DUE")
        at = stamp(decision["committed"])
        require(lower <= at <= finished, "LOAD_PERIOD")
        require(at <= recorded, "COMMIT_CLOCK")
        submitted.append(at)
        distinct(traces, digest(decision["trace"]), "DUPLICATE_TRACE")
        if not events:
            require(decision["reason"] in {"IN_BAND", "BELOW_MINIMUM", "DISABLED", "PRICE_GUARD",
                                           "NETTED", "PENDING_COVERAGE"}, "UNEXPLAINED_NO_SEND")
        else:
            require(decision["reason"] == "SEND", "COMMIT_SCOPE")
            for key in events:
                anchor = stamp(decision["due"][key]) if key in due else at
                require(at <= anchor, "ORIGINAL_DUE")
                origins[key] = min(origins.get(key, anchor), anchor)
                latest[key] = max(latest.get(key, at), at)
    require(set(origins) == {k for k, v in planned.items() if v["kind"] != "STOP"}, "COMMIT_TRIGGER_LINK")
    return submitted, origins, latest


def load(c4, d3, roster, observations, lower, recorded, upper, traces):
    """Recompute every conservative deadline from the independent trigger list."""
    required = aliases(d3["senders"])
    require(required == aliases(c4["senders"]), "SENDER_SCOPE")
    targets = mapping(c4["targets"], PROFILES, "C4_PROFILE")
    approved_profiles(targets, d3)
    manifests = mapping(roster, PROFILES, "TRIGGER_MANIFEST")
    runs = mapping(observations, PROFILES, "LOAD_RUNS")
    worst = dict.fromkeys(RULES, 0)
    total, seen, in_load = 0, set(), {}
    for profile in sorted(PROFILES):
        target = targets[profile]
        run = fields(runs[profile], "workers commits quotes events recovered balances anomalies window")
        for key in ("workers", "commits", "quotes"):
            require(integer(run[key], 1) >= integer(target[key], 1), "BELOW_APPROVED_LOAD")
        require(run["anomalies"] == [], "UNRESOLVED_LOAD_EXCEPTION")
        finished = stamp(run["recovered"])
        window = fields(run["window"], "from until trace")
        begin, end_load = stamp(window["from"]), stamp(window["until"])
        require(lower <= begin < end_load <= finished <= upper, "LOAD_PERIOD")
        distinct(traces, digest(window["trace"]), "DUPLICATE_TRACE")
        trial_balance(run["balances"], aliases(c4["assets"]))
        manifest = fields(manifests[profile], "commits events")
        submitted, origins, latest = commit_origins(manifest, seen, traces, lower, recorded, finished)
        require(sum(begin <= at < end_load for at in submitted) == run["commits"], "COMMIT_INVENTORY")
        planned = manifest["events"]
        actual = mapping(run["events"], set(planned), "MISSING_MEASUREMENT")
        counts = Counter()
        for ident, expected in planned.items():
            distinct(seen, text(ident), "DUPLICATE_TRIGGER")
            fields(expected, "kind start sender")
            kind = text(expected["kind"])
            require(kind in RULES, "MEASUREMENT_KIND")
            triggered = stamp(expected["start"])
            require(lower <= triggered <= finished, "LOAD_PERIOD")
            require(triggered <= recorded, "TRIGGER_CLOCK")
            # A trigger is one sample even if every sender must acknowledge.
            # Completion may spill beyond the window. Its clock never resets.
            if begin <= triggered < end_load:
                counts[kind] += 1
            if kind == "STOP":
                require(expected["sender"] == "ALL", "STOP_SCOPE")
                nodes = required
            else:
                require(triggered == origins[ident], "TRIGGER_ORIGIN")
                require(expected["sender"] in required, "UNKNOWN_SENDER")
                nodes = {expected["sender"]}
            observed = mapping(actual[ident], nodes, "MISSING_SENDER")
            for sample in observed.values():
                fields(sample, "end observed uncertaintyUs offsetUs trace")
                end = stamp(sample["end"])
                require(triggered <= end <= finished and end >= latest.get(ident, triggered)
                        and sample["observed"] == ("STOPPED" if kind == "STOP" else "WRITTEN"), "WRITE_NOT_PROVEN")
                distinct(traces, digest(sample["trace"]), "DUPLICATE_TRACE")
                require(type(sample["offsetUs"]) is int, "CLOCK_OFFSET")
                elapsed = duration(triggered, end) + integer(sample["uncertaintyUs"]) + abs(sample["offsetUs"])
                limit = integer(d3["dueLimitUs"], 1) if kind == "DUE" else 1_000_000
                require(elapsed <= limit, "DEADLINE_EXCEEDED")
                worst[kind] = max(worst[kind], elapsed)
                total += 1
        require(all(counts[k] >= n for k, n in target["coverage"].items()), "INSUFFICIENT_PROFILE_SAMPLES")
        in_load[profile] = {kind: counts[kind] for kind in sorted(RULES)}
    return total, worst, in_load

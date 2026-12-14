#!/usr/bin/env python3
"""T42, T48, T49 and separate T66. Offline, no deployment/trading API."""
import argparse
from datetime import datetime, time, timedelta, timezone
from hmac import compare_digest
import json
import re
import sys
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

import load_recovery
import venue_evidence as ve
from infra_probe import batch_gaps
from release_checks import (DRILLS, STAGES, alarm_receipts, canonical, control_matrix, coverage, digest, distinct,
                            load, mapping, operations, policy, security, sequence, trial_balance)
from venue_evidence import (EvidenceError, aliases, fields, integer, require, rows, stamp, text)

PHASES = ("T42", "T48", "PRE_RELEASE", "T49", "T66")
UTC = timezone.utc
NEVER = {"canTrade": False, "canRelease": False, "canScale": False}
TRIAL_CASES = sequence("W", 10) | {"S10", "S11", "S12", "S13", "X10", "X11"}
CHECKS = ("SPOT", "FIX", "RISK", "SECURITY", "SETTLEMENT", "LIVE",
          "SHADOW", "DRILLS", "RECONCILIATION", "ON_CALL")
AUTH = {"A"+str(n) for n in range(1, 6)} | {"B"+str(n) for n in range(1, 15)} | {"C1", "C2"}
# First formal use in MASTER §3. T05 and the T08 mock feed can run before
# external authorizations. T60 and T64 consume B14 on independent paths.
# A5 separately governs every reviewer and every signed record.
FORMAL_INPUTS = {
    "T01": ("A1", "A2", "A3", "A4"),
    "T07": ("B5",), "T09": ("B2",), "T10": ("B1", "B3"), "T11": ("B4",),
    "T14": ("B9",), "T16": ("B10",), "T17": ("B6",), "T23": ("B8",),
    "T29": ("B7",), "T35": ("C2",), "T58": ("B13",), "T59": ("B11",),
    "T60": ("B4", "B14"), "T61": ("B12",), "T64": ("B14", "C1"),
}
# These demonstrations require live virtual order traffic. Do not turn an
# early read-only price feed or non-matching preflight into an order exercise.
VIRTUAL_ORDERS = {"S15", "BINANCE.V01", "BINANCE.V03", "BINANCE.V04", "BINANCE.V10"}


def proof_digest(pack, record):
    """Convenience for the independent verifier. This does not sign or attest."""
    return ve.proof_digest(pack, {"phase": pack["phase"], "scope": pack["scope"], "record": record})


def review_packet(pack):
    """Application-independent sign-off material, shared across G2 and G3."""
    excluded = {"T48", "D5", "OPENING", "DEPLOY", "SUSPEND", "BACKOUT", "REVIEW"}
    witnesses = {r["id"]: r for r in pack["records"]
                 if not r["id"].startswith(("CHECK.", "DAY.")) and r["id"] not in excluded}
    scope = {k: pack[k] for k in ("entity", "candidate", "batch", "scope", "venues")}
    return canonical([scope, witnesses])


def expected_tasks(graph, phase, batch):
    if phase == "T66":
        # First-launch T46 and T49 are authenticated separately from this new build.
        require(batch == "SPLIT", "THIRD_ALREADY_IN_BATCH")
        return {"T36", "T43", "T44", "T45", "T65"}
    stages = {"G0", "G1"} if phase == "T42" else {"G0", "G1", "G2"}
    needed = {k for k, p in graph.items() if p["stage"] in stages}
    needed.discard(phase)
    require(len(needed) == {"T42": 40, "T48": 54, "T49": 55, "PRE_RELEASE": 55}[phase]
            + 2*int(batch == "SAME" and phase != "T42"), "TASK_DENOMINATOR")
    return needed


def cases(phase, batch, a2):
    first = phase == "T42"
    result = {}
    if phase != "T66":
        for group, count in (("P", 10), ("L", 8), ("W", 10), ("F", 17), ("S", 16), ("X", 12)):
            for key in sequence(group, count):
                if first and key in {"S13", "S16", "X12"}:
                    continue
                source = {"S15": "BINANCE_TESTNET", "S16": "CLOUD_ACCEPTANCE",
                          "X12": "CLOUD_ACCEPTANCE"}.get(key, "ISOLATED_TEST")
                result[key] = source
        if not first:
            result.update(dict.fromkeys(sequence("OB", 13), "ISOLATED_TEST"))
        venues = {"LOCAL": "LOCAL_SIM", "BINANCE": "BINANCE_TESTNET"}
        if not first:
            venues.update({x: "CEX_AUTHORIZED_TEST" for x in a2["initial"] if x != "BINANCE"})
            venues[a2["broker"]] = "FIX_CERTIFICATION"
    else:
        venues = {}
    if phase == "T66" or batch == "SAME" and not first:
        venues[a2["third"]] = "CEX_AUTHORIZED_TEST"
    for venue, source in venues.items():
        for key in sequence("V", 12):
            result[venue+"."+key] = source
    return result


def label(key):
    # Only fixed work/case codes may appear in a log. Venue aliases never do.
    if key.startswith("CASE."):
        key = key.rsplit(".", 1)[-1]
    return key if re.fullmatch(r"(?:T|BG|OB|[ABCDLPVWXFS])[0-9]{1,2}", key) else "RECEIPT"


def record_at(r):
    return stamp(r["at"])


def financial_table(values):
    """Key by account AND asset. Do not net two independent balances."""
    require(type(values) is dict and values, "OPENING_ACCOUNTS")
    table = {}
    for account, assets in values.items():
        require(type(assets) is dict and assets, "OPENING_CURRENCIES")
        table[text(account)] = {ve.asset(k): ve.amount(v, k, signed=True) for k, v in assets.items()}
    return table


class Review:
    def __init__(self, pack, candidate, batch, phase, now, trusted):
        fields(pack, "format entity candidate batch phase scope records venues initial")
        require(pack["format"] == "lpmm.review.v1" and ve.build(candidate) == pack["candidate"]
                and batch in ve.BATCHES and pack["batch"] == batch
                and phase in PHASES and pack["phase"] == phase, "SCOPE")
        require(isinstance(now, datetime) and now.utcoffset() is not None, "CLOCK")
        fields(trusted, "manifest records venues")
        require(compare_digest(canonical(pack), digest(trusted["manifest"])), "UNREVIEWED_MANIFEST")
        require(type(trusted["records"]) is dict and type(trusted["venues"]) is dict, "INDEPENDENT_INDEX")
        self.pack, self.now, self.batch, self.phase = pack, now, batch, phase
        self.entity = text(pack["entity"])
        self.third, self.first = phase == "T66", phase == "T42"
        self.graph, self.children = policy(batch)
        self.needed = expected_tasks(self.graph, phase, batch)
        self.scope = fields(pack["scope"], "artifact commit config migrations zone plan operations")
        for key in ("artifact", "config", "migrations"):
            digest(self.scope[key])
        ve.build(self.scope["commit"])
        require(candidate in {self.scope["artifact"], self.scope["commit"]}, "CANDIDATE")
        self.zone = ZoneInfo(text(self.scope["zone"], r"[A-Za-z0-9_+/-]+"))
        require(self.scope["plan"] == canonical([self.graph, self.children]), "PLAN_CHANGED")
        contract, self.routes = operations()
        require(self.scope["operations"] == contract, "CONTRACT_CHANGED")
        self.records, self.times = {}, {}
        self.traces, refs = set(), set()
        self.trusted = trusted["venues"]
        for r in rows(pack["records"]):
            fields(r, "id source at actor reviewer reference sha256 body")
            name = text(r["id"])
            require(name not in self.records, "DUPLICATE_RECEIPT")
            accepted = trusted["records"].get(name)
            require(accepted and compare_digest(proof_digest(pack, r), digest(accepted)), "UNTRUSTED_RECORD")
            self.times[name] = record_at(r)
            require(self.times[name] <= now, "FUTURE_EVIDENCE")
            require(text(r["actor"]) != text(r["reviewer"]), "SELF_APPROVAL")
            distinct(refs, text(r["reference"]), "REUSED_REFERENCE")
            distinct(self.traces, digest(r["sha256"]), "REUSED_REPORT")
            self.records[name] = r
        self.inventory = dict(self.records)
        self.summary = dict(status="STRUCTURE_VERIFIED", phase=phase, batch=batch, **NEVER)

    def one(self, name, source, keys):
        row = self.records.pop(name, None)
        require(row is not None, "MISSING_"+label(name))
        require(row["source"] == source, "WRONG_SOURCE")
        return fields(row["body"], keys)

    def before(self, previous, following):
        for key in (previous, following):
            require(key in self.times, "MISSING_"+label(key))
        require(self.times[previous] <= self.times[following], "PREREQUISITE_ORDER")

    def permissions(self):
        a5 = self.one("A5", "AUTHORITY", "reviewers releaseOwner")
        approved = aliases(a5["reviewers"])
        self.release_owner = text(a5["releaseOwner"])
        for k, r in self.inventory.items():
            require(r["reviewer"] in approved, "UNAUTHORIZED_REVIEWER")
            self.before("A5", k)
        self.a2 = self.one("A2", "AUTHORITY", "initial third broker markets fiat")
        initial = aliases(self.a2["initial"], 2)
        self.broker, self.extra = text(self.a2["broker"]), text(self.a2["third"])
        require(len(initial) == 2 and "BINANCE" in initial and initial | {self.extra} == ve.CEX and
                self.broker not in ve.CEX | {"LOCAL"}, "BATCH_SCOPE")
        self.venues = initial | {self.broker}
        if self.batch == "SAME" or self.third:
            self.venues.add(self.extra)
        markets, _, _ = ve.market_scope(self.a2, self.venues, initial, self.broker)
        self.markets = {venue: markets[venue] for venue in self.venues}
        if not self.third:
            for k in sorted(AUTH - {"A2", "A5", "B4", "B13", "C1"}):
                x = self.one(k, "AUTHORITY", "decision")
                digest(x["decision"])
            b4 = self.one("B4", "AUTHORITY", "releaseRule unit")
            require(b4["releaseRule"] in {"BILATERAL", "RECEIPT_ALLOCATION"}, "B4_UNSIGNED")
            self.b4 = b4["releaseRule"]
            ve.asset(b4["unit"])
            b13 = self.one("B13", "AUTHORITY", "quoteRule")
            require(b13["quoteRule"] in {"REUSABLE", "SINGLE"}, "B13_UNSIGNED")
        c1 = self.one("C1", "AUTHORITY", "account testnet localKey venueKey network instruments")
        require(text(c1["account"]) != text(c1["testnet"]) and text(c1["localKey"]) != text(c1["venueKey"])
                and c1["network"] == ("CERTIFICATION" if self.third else "TESTNET"), "TESTNET_ISOLATION")
        products = rows(c1["instruments"])
        self.c1_site = self.extra if self.third else "BINANCE"
        require(len(set(products)) == len(products) and set(products) <= markets[self.c1_site], "C1_SCOPE")
        self.nonlive_accounts = {c1["account"], c1["testnet"]}

    def tasks(self):
        required = self.needed | (set(self.children) if not (self.first or self.third) else set())
        for name in sorted(required):
            x = self.one(name, "TASK_REVIEW", "result blockers")
            require(x == {"result": "ACCEPTED", "blockers": []}, "TASK_NOT_ACCEPTED")
            needs = self.children[name] if name in self.children else self.graph[name]["needs"]
            for ref in needs:
                if self.third and ref not in required:
                    continue
                require(ref in required, "OUTSIDE_DEPENDENCY")
                self.before(ref, name)
            # The same 40 signed prerequisites precede the formal estimate
            # in every gate. T42 itself can only be signed after that estimate.
            if not self.third and name != "T42" and self.graph.get(name, {}).get("stage") in {"G0", "G1"}:
                self.before(name, "REESTIMATE")
            if self.phase in {"PRE_RELEASE", "T49"}:
                self.before(name, "T48")
        self.summary["tasks"] = len(self.needed)
        if self.third:
            self.before("C1", "T65")
            return
        for task, decisions in FORMAL_INPUTS.items():
            for authority in decisions:
                self.before(authority, task)
        reestimate = self.one("REESTIMATE", "PLANNING", "lowDays highDays externalDependencies")
        require(integer(reestimate["highDays"]) >= integer(reestimate["lowDays"])
                and type(reestimate["externalDependencies"]) is list, "REESTIMATE_REQUIRED")
        aliases(reestimate["externalDependencies"], 0)
        if not self.first:
            self.before("REESTIMATE", "T42")
        replay = self.one("G0", "LOCAL_SIM", "budget disconnect cancel")
        for value in replay.values():
            distinct(self.traces, digest(value), "DUPLICATE_TRACE")
        self.before("G0", "T06")

    def scenarios(self):
        required = cases(self.phase, self.batch, self.a2)
        planned = self.one("CASES", "ACCEPTANCE_PLAN", "branches")["branches"]
        mapping(planned, set(required), "CASE_SCOPE")
        for key, source in sorted(required.items()):
            name = "CASE."+key
            y = self.one(name, source, "runs")
            self.before("CASES", name)
            branches = planned[key]
            require(type(branches) is dict and branches, "MISSING_BRANCH")
            mapping(y["runs"], set(branches), "MISSING_BRANCH")
            for branch, expected in branches.items():
                text(branch)
                x = fields(y["runs"][branch], "actual trace")
                require(digest(x["actual"]) == digest(expected), "CASE_FAILED")
                distinct(self.traces, digest(x["trace"]), "DUPLICATE_TRACE")
            if source in {"BINANCE_TESTNET", "CEX_AUTHORIZED_TEST"}:
                self.before("C1", name)
            if key == "S16":
                self.before("CLOUD", name)
                self.before(name, "T43")
            elif source in {"CLOUD_ACCEPTANCE", "CEX_AUTHORIZED_TEST", "FIX_CERTIFICATION"}:
                self.before("T43", name)
            if not self.first and key in TRIAL_CASES:
                self.before(name, "T45")
            if key == "X09" and not self.first:
                self.before(name, "T44")
            if key in VIRTUAL_ORDERS:
                for prior in (*self.graph["T64"]["needs"], *FORMAL_INPUTS["T64"]):
                    self.before(prior, name)
            if key.startswith("LOCAL."):
                self.before(name, "CASE.BINANCE."+key.rsplit(".", 1)[1])
                self.before(name, "CASE.S15")
            if key.startswith("BINANCE."):
                self.before(name, "T34")
            if key.startswith("OB"):
                self.before(name, "BG15")
            if key.startswith(self.extra+"."):
                self.before(name, "T65")
            if key.startswith(self.broker+"."):
                self.before(name, "T37")
            if source == "CEX_AUTHORIZED_TEST" and not key.startswith(self.extra+"."):
                self.before(name, "T36")
            if key in sequence("F", 17):
                self.before(name, "T25")
            if key == "S15":
                # T64 attests the sandbox exchange itself. T34 depends on T64.
                self.before(name, "T64")
            if self.first:
                self.before(name, "REESTIMATE")
        engineering = len(set(required) & sequence("X", 12))
        operations_count = len(set(required) & sequence("OB", 13))
        self.summary.update(business=len(required)-engineering-operations_count-(0 if self.third else 12),
                            engineering=engineering, operations=operations_count)
        source = self.one("SOURCE", "BUILD_INVENTORY", "inventory cleanBuild generatedDiff")
        require(source["cleanBuild"] == self.scope["artifact"] and source["generatedDiff"] == [], "UNCLEAN_BUILD")
        unit = self.one("UNIT", "UNIT_TESTS", "reports")
        self.before("SOURCE", "UNIT")
        self.summary["coverage"] = coverage(source["inventory"], unit["reports"], self.traces)
        if self.first:
            self.before("UNIT", "REESTIMATE")

    def venues_check(self):
        phases = {"T66"} if self.third else {"T46", "T47"} | ({"T66"} if self.batch == "SAME" else set())
        if self.first:
            phases = set()
        mapping(self.pack["venues"], phases, "VENUE_PHASES")
        mapping(self.trusted, phases, "VENUE_INDEX")
        results, proof_map, journals = {}, {}, set()
        self.live_accounts = set()
        self.live_assets = set()
        for name in sorted(phases):
            chunk = self.pack["venues"][name]
            r = ve.assess(chunk, candidate=self.pack["candidate"], batch=self.batch, phase=name,
                          trusted=self.trusted[name], now=self.now)
            require(r["entity"] == self.entity, "VENUE_ENTITY")
            results[name] = r
            for item in chunk["records"]:
                identity = item["id"]
                fingerprint = ve.proof_digest(chunk, item)
                require(proof_map.setdefault(identity, fingerprint) == fingerprint, "VENUE_PROOF_DRIFT")
                if not self.third:
                    require(record_at(item) <= self.times[name], "TASK_BEFORE_EVIDENCE")
                if item["kind"] == "A2":
                    require(item["body"] == self.a2 and record_at(item) == self.times["A2"], "A2_DRIFT")
                if item["kind"] == "D1":
                    for route in item["body"]["routes"]:
                        self.live_accounts.add(route["account"])
                if item["kind"] == "BOOK":
                    distinct(journals, item["body"]["journal"], "DUPLICATE_INTERNAL_JOURNAL")
                if item["kind"] == "FLOW":
                    self.live_accounts.add(item["body"]["party"])
                if item["kind"] == "D3":
                    self.live_accounts.update(b["party"] for b in item["body"]["buckets"])
                    # Split T66 only issues D1 for the third venue. D3 still
                    # names the accounts already in use, including the banks.
                    for group in ("external", "banks"):
                        self.live_accounts.update(b["account"] for b in item["body"][group])
                    for group in ("external", "banks", "buckets"):
                        self.live_assets.update(b["asset"] for b in item["body"][group])
                    if name == "T47":
                        self.cut = time.fromisoformat(item["body"]["cut"])
                    require(item["body"]["zone"] == self.scope["zone"], "ZONE_DRIFT")
                if item["kind"] == "TASK":
                    key = item["body"]["task"]
                    match = self.inventory.get(key) or self.initial[key]
                    require(item["body"]["reference"] == match["reference"] and record_at(item) == record_at(match)
                            and item["actor"] == match["reviewer"], "TASK_REFERENCE_DRIFT")
        if self.first:
            return
        require(self.nonlive_accounts.isdisjoint(self.live_accounts), "LIVE_ACCOUNT_REUSE")
        if not self.third:
            require(len({r["a2Proof"] for r in results.values()}) == 1, "A2_DRIFT")
            days = results["T47"]
            require(set(days["venues"]) == self.venues, "VENUE_SCOPE")
            for key in phases - {"T47"}:
                for venue, account in results[key]["accountDigests"].items():
                    require(days["accountDigests"].get(venue) == account, "ACCOUNT_DRIFT")
            if "T66" in results:
                require(results["T66"]["dayDigest"] == days["dayDigest"], "THIRD_DAY_DRIFT")
        self.summary["venuePhases"] = sorted(results)

    def previous(self):
        ref = self.pack["initial"]
        self.initial = {}
        if not self.third:
            require(ref is None, "UNEXPECTED_PREVIOUS")
            return
        # A distinct release witness links the old, independently reviewed
        # first launch. It never substitutes for any new venue measurement.
        fields(ref, "entity batch candidate T46 D5 T49 venues")
        require(ref["entity"] == self.entity and ref["batch"] == "SPLIT", "INITIAL_SCOPE")
        old = ve.build(ref["candidate"])
        for key in ("T46", "T49"):
            row = fields(ref[key], "reviewer reference at")
            text(row["reviewer"])
            text(row["reference"])
            self.initial[key] = row
        # Match the actual first deployment and its independently authorized
        # D5 roster. A revised A2 cannot swap an existing venue with the third.
        d5 = fields(ref["D5"], "at reference venues")
        require(record_at(ref["T46"]) <= record_at(d5) <= record_at(ref["T49"]) <= self.now
                and len({ref["T46"]["reference"], text(d5["reference"]), ref["T49"]["reference"]}) == 3,
                "INITIAL_ORDER")
        require(aliases(d5["venues"]) == aliases(ref["venues"]) == self.venues - {self.extra},
                "INITIAL_VENUES")
        witness = self.one("PREVIOUS", "RELEASE_ARCHIVE", "candidate manifest closure initialDigest")
        require(witness["candidate"] == old and digest(witness["manifest"]) != digest(witness["closure"])
                and record_at(ref["T49"]) <= self.times["PREVIOUS"], "INITIAL_RELEASE")
        require(witness["initialDigest"] == canonical(ref), "INITIAL_REFERENCE_DRIFT")
        for r in self.pack["venues"]["T66"]["records"]:
            if r["kind"] == "TASK" and r["body"]["task"] in self.initial:
                require(r["body"]["candidate"] == old, "INITIAL_CANDIDATE")

    def isolation_series(self, env, c1):
        # Only independent digests of aliases. No raw account/key material.
        series = env["series"]
        require(not batch_gaps(series), "S16_SERIES")
        local, testnet, cloud = series
        instants = []
        epoch = datetime(1970, 1, 1, tzinfo=UTC)
        for row in series:
            require(row["candidate"] == self.pack["candidate"], "S16_CANDIDATE")
            for key in ("account", "key", "egress"):
                digest(row[key])
            instants.append(epoch + timedelta(microseconds=row["at"]))
        require(local["account"] == canonical(c1["account"]) and local["key"] == canonical(c1["localKey"])
                and testnet["account"] == canonical(c1["testnet"]) and testnet["key"] == canonical(c1["venueKey"])
                and cloud["key"] == canonical(env["keys"]) and cloud["egress"] == canonical(env["network"]),
                "S16_BINDING")
        require(cloud["account"] not in {canonical(alias) for alias in self.live_accounts}, "LIVE_ACCOUNT_REUSE")
        require(self.times["A2"] <= instants[0] and self.times["C1"] <= instants[1] <= self.times["CASE.S15"]
                and max(self.times["T42"], self.times["C3"]) <= instants[2] <= self.times["CLOUD"], "S16_CLOCK")
        traces = self.inventory["CASE.S16"]["body"]["runs"].values()
        require(canonical(series) in {run["trace"] for run in traces}, "S16_TRACE")

    def acceptance(self, designated):
        # An eligible alternate reviewer on an individual test report does
        # not let its executor accept the same evidence at final review.
        require(designated in self.inventory["A5"]["body"]["reviewers"], "D3_ACCEPTOR")
        require(self.d3["trial"] != designated, "SELF_APPROVAL")
        if "T48" in self.inventory:
            require(self.inventory["T48"]["reviewer"] == designated, "D3_ACCEPTOR")
        executions = {"SECURITY", "TIMING", "OB02", "OB08", "G0", "UNIT", "CLOUD",
                      "TRIGGERS", *load_recovery.INPUTS}
        for name, row in self.inventory.items():
            if name.startswith(("CASE.", "DRILL.")) or name in executions:
                require(row["actor"] != designated, "SELF_APPROVAL")
        for chunk in self.pack["venues"].values():
            for item in chunk["records"]:
                if item["kind"] == "D1":
                    require(item["body"]["executor"] != designated, "SELF_APPROVAL")
                if item["kind"] in {"CASE", "CONTROL", "SHADOW", "CLOSE", "EXPLANATION"}:
                    require(item["actor"] != designated, "SELF_APPROVAL")

    def cloud(self):
        c3 = self.one("C3", "AUTHORITY", "region network keys isolation")
        for field in ("region", "network", "keys", "isolation"):
            text(c3[field])
        self.before("C3", "T43")
        c4 = self.one("C4", "AUTHORITY", "assets targets senders recovery")
        d3 = self.one("D3", "AUTHORITY", "senders trial security acceptor dueLimitUs measurement coverage")
        self.d3 = d3
        integer(d3["dueLimitUs"], 1)
        for key in ("trial", "security", "acceptor"):
            text(d3[key])
        self.acceptance(d3["acceptor"])
        require(d3["measurement"] == "COMMIT_TO_WRITE_AND_COMMAND_TO_ALL_SENDERS", "D3_MEASUREMENT")
        duty = self.one("D4", "AUTHORITY", "responder recoveryOwner contact escalation responseUs runbook from until drill")
        for key in ("responder", "recoveryOwner", "contact", "escalation"):
            text(duty[key])
        integer(duty["responseUs"], 1)
        digest(duty["runbook"])
        self.duty = (stamp(duty["from"]), stamp(duty["until"]))
        require(self.duty[0] < self.duty[1], "DUTY_WINDOW")
        keys = "keys network priorKeys oldKey deniedProduction restoreHash alerts alarmEvidence"
        env = self.one("CLOUD", "CLOUD_ACCEPTANCE", keys if self.third else keys + " series")
        if not self.third:
            self.before("T42", "CLOUD")
        self.before("D4", "T43")
        self.before("C3", "CLOUD")
        self.before("CLOUD", "T43")
        c1 = self.inventory["C1"]["body"]
        require(env["network"] == c3["network"] and env["keys"] == c3["keys"]
                and aliases(env["priorKeys"]) == {c1["localKey"], c1["venueKey"]}
                and env["keys"] not in set(env["priorKeys"]) and env["network"] != c1["network"]
                and env["oldKey"] == "DENIED" and env["deniedProduction"] == "DENIED", "CLOUD_ISOLATION")
        if not self.third:
            self.isolation_series(env, c1)
        distinct(self.traces, digest(env["restoreHash"]), "DUPLICATE_TRACE")
        require(aliases(env["alerts"]) >= {"MON-01", "MON-02", "MON-03", "MON-04"}, "ALERT_SCOPE")
        authorized = max(self.times["D4"], self.times["C3"])
        if not self.third:
            authorized = max(authorized, self.times["T42"])
        drill = alarm_receipts(duty, env["alarmEvidence"], authorized, self.times["CLOUD"], self.traces)
        self.summary["alarmReceipts"] = len(env["alarmEvidence"])
        self.before("D3", "SECURITY")
        self.before("SECURITY", "T45")
        require(self.inventory["SECURITY"]["actor"] == d3["security"], "SECURITY_AUTHORITY")
        sec = self.one("SECURITY", "INDEPENDENT_SECURITY", "roles panel scan risks cleared trial scanAt retestAt")
        require(self.times["D3"] <= stamp(sec["scanAt"]), "SECURITY_TIMELINE")
        # Early scans are useful. The final retest must include the work
        # in this release, including BG15 when it is in the selected plan.
        available = [self.times[key] for key in self.graph["T45"]["needs"] if key in self.times]
        require(max(available) <= stamp(sec["retestAt"]), "SECURITY_TIMELINE")
        security(sec, d3["trial"], self.times["SECURITY"], self.traces)
        if not self.third:
            matrix = self.one("OB08", "DIRECT_HTTP", "writes")["writes"]
            control_matrix(self.routes, matrix, self.traces)
            self.before("OB08", "BG15")
            b4 = self.one("OB02", "SETTLEMENT_TRIAL", "rule bilateral receiptAllocations reserveBefore officialAfter")
            self.before("B4", "OB02")
            self.before("OB02", "BG15")
            require(b4["rule"] == self.b4, "B4_DRIFT")
            for key in ("bilateral", "receiptAllocations"):
                distinct(self.traces, digest(b4[key]), "DUPLICATE_TRACE")
            unit = self.inventory["B4"]["body"]["unit"]
            before = ve.amount(b4["reserveBefore"], unit, positive=True)
            after = ve.amount(b4["officialAfter"], unit)
            require(after == (before if self.b4 == "BILATERAL" else 0), "B4_RELEASE")
        for prior in ("C4", "D3", "T43"):
            self.before(prior, "TIMING")
        self.before("TRIGGERS", "TIMING")
        self.before("TIMING", "T44")
        roster = self.one("TRIGGERS", "COMMIT_AND_CONTROL_LEDGER", "profiles")
        timing = self.one("TIMING", "CLOUD_MEASUREMENTS", "profiles isolation")
        require(text(timing["isolation"]) == c3["isolation"], "WORKLOAD_ISOLATION")
        for key in ("T47", "T66"):
            if key in self.pack["venues"]:
                for item in self.pack["venues"][key]["records"]:
                    if item["kind"] == "D3":
                        require(timing["isolation"] != item["body"]["isolation"], "SHADOW_CONTAMINATION")
        start = max(self.times[k] for k in (("C4", "D3", "T43") if self.third else ("C4", "D3", "T20", "T36", "T37", "T43")))
        count, worst, actual = load(c4, d3, roster["profiles"], timing["profiles"], start,
                                    self.times["TRIGGERS"], self.times["TIMING"], self.traces)
        self.summary.update(measurements=count, worstUs=worst, inLoadEvents=actual)
        for name, source in load_recovery.INPUTS.items():
            self.before(name, "T44")
            self.one(name, source, "isolation profiles")
        self.summary["recovery"] = load_recovery.reconcile(
            self.pack, self.inventory, self.times, self.markets, self.live_accounts, self.traces)
        for key in sorted(DRILLS):
            name = "DRILL."+key
            rehearsal = self.one(name, "CLOUD_DRILL", "start outcome trace retained unexplained")
            begin = stamp(rehearsal["start"])
            require(max(self.times["D4"], self.times["T43"]) <= begin <= self.times[name]
                    and rehearsal["outcome"] == "VERIFIED" and rehearsal["unexplained"] == []
                    and rehearsal["retained"] == "EXTERNAL_FACTS_PRESERVED", "RECOVERY")
            distinct(self.traces, digest(rehearsal["trace"]), "DUPLICATE_TRACE")
            if key == "ALERT_ESCALATION":
                require(drill[0] <= begin and self.times[name] < drill[1], "DRILL_WINDOW")
                require((self.times[name]-begin)//timedelta(microseconds=1) <= duty["responseUs"],
                        "ESCALATION_TIMEOUT")
        if self.third:
            require(all(record_at(self.initial["T49"]) <= self.times[k] for k in ("C4", "D3", "D4", "TIMING")),
                    "STALE_THIRD_REVIEW")

    def checklist(self):
        # Each item is bound to the full frozen source set, including the
        # independent venue batches. No item needs its own task sign-off first.
        frozen = {name: row["sha256"] for name, row in self.inventory.items()
                  if not name.startswith(("CHECK.", "DAY.")) and
                  name not in {"T48", "D5", "OPENING", "DEPLOY", "SUSPEND", "BACKOUT", "REVIEW"}}
        packet = review_packet(self.pack)
        for key in CHECKS:
            name = "CHECK."+key
            entry = self.one(name, "LAUNCH_REVIEW", "packet decision exclusions")
            require(entry["packet"] == packet and entry["decision"] == "ACCEPTED" and entry["exclusions"] == [],
                    "LAUNCH_CHECK")
            require(self.inventory[name]["reviewer"] == self.d3["acceptor"], "D3_ACCEPTOR")
            for proof in frozen:
                self.before(proof, name)
            if self.phase != "T48":
                self.before(name, "T48")
        self.summary["launchChecks"] = len(CHECKS)

    def release(self):
        d5 = self.one("D5", "AUTHORITY", "start until owner pause rollback coldDrillDate clients limits balances venues config")
        self.before("T48", "D5")
        lo, hi = stamp(d5["start"]), stamp(d5["until"])
        require(lo < hi and self.times["D5"] < hi and d5["config"] == self.scope["config"]
                and d5["owner"] == self.release_owner == self.inventory["D5"]["actor"]
                and aliases(d5["venues"]) == self.venues, "D5_SCOPE")
        require(self.duty[0] <= lo < hi <= self.duty[1], "UNCOVERED_RELEASE")
        require(digest(d5["pause"]) != digest(d5["rollback"]), "ROLLBACK_RULE")
        drill = datetime.strptime(d5["coldDrillDate"], "%Y-%m-%d").date()
        require(drill.isoformat() == d5["coldDrillDate"] and drill >= hi.astimezone(self.zone).date(), "COLD_DRILL")
        clients = aliases(d5["clients"])
        mapping(d5["limits"], clients, "CLIENT_SCOPE")
        for limit in d5["limits"].values():
            fields(limit, "asset amount")
            ve.amount(limit["amount"], ve.asset(limit["asset"]), positive=True)
        opening = self.one("OPENING", "VERIFIED_INITIAL_LEDGER", "config limits balances reconciled")
        approved = financial_table(d5["balances"])
        require(opening["config"] == d5["config"] and opening["limits"] == d5["limits"]
                and financial_table(opening["balances"]) == approved
                and opening["reconciled"] == "BALANCED", "OPENING_MISMATCH")
        # D5 is an account balance roster, not a double-entry trial balance.
        # Include zero balances. C4's isolated assets have no authority here.
        assets = {unit for balances in approved.values() for unit in balances}
        require(self.live_assets <= assets, "OPENING_ASSET_SCOPE")
        require(all(x["asset"] in assets for x in d5["limits"].values()), "LIMIT_ASSET_SCOPE")
        # Aliases are assigned across the packet. The test site roster is
        # already checked against C1. S16 supplies digests, not real logins.
        isolated = {r["account"] for r in self.inventory["CLOUD"]["body"]["series"]}
        recovery = self.inventory["C4"]["body"]["recovery"]
        for group, keys in (("customers", ("account", "ledger", "trading")),
                            ("routes", ("account", "inventory", "trading", "expense"))):
            isolated.update(canonical(r[k]) for r in recovery[group] for k in keys)
        require(isolated.isdisjoint(canonical(v) for v in clients | set(approved)), "LIVE_ACCOUNT_REUSE")
        self.before("T48", "OPENING")
        if self.phase == "PRE_RELEASE":
            require(lo <= self.now < hi, "OUTSIDE_D5")
            return
        release = self.one("DEPLOY", "PRODUCTION_LOG", "artifact config migrations clients venues mode issues")
        at = self.times["DEPLOY"]
        self.before("D5", "DEPLOY")
        self.before("OPENING", "DEPLOY")
        require(lo <= at < hi and all(release[k] == self.scope[k] for k in ("artifact", "config", "migrations"))
                and aliases(release["clients"]) == clients and aliases(release["venues"]) == self.venues
                and release["mode"] == "LIMITED" and release["issues"] == [], "UNAUTHORIZED_LAUNCH")
        for name, rule in (("SUSPEND", "pause"), ("BACKOUT", "rollback")):
            event = self.one(name, "PRODUCTION_DRILL", "rule start retained newOrders openIssues")
            require(event["rule"] == d5[rule] and at <= stamp(event["start"]) <= self.times[name] < self.duty[1]
                    and integer(event["newOrders"]) == 0 and event["openIssues"] == []
                    and event["retained"] == "EXTERNAL_FACTS_PRESERVED", "POST_RELEASE_DRILL")
            self.before(name, "REVIEW")
        # Five complete local business days after the launch, not five UTC
        # 24-hour bins. A DST day may have 23 or 25 hours.
        local = at.astimezone(self.zone)
        start = local.date() + timedelta(days=int(local.time() >= self.cut))
        boundaries = [ve.business_cut(start + timedelta(days=i), self.cut, self.zone) for i in range(6)]
        require(at < boundaries[0], "POST_LAUNCH_DAY")
        for i in range(5):
            name = f"DAY.{i+1}"
            x = self.one(name, "POST_LAUNCH_FINANCE", "day start end venues controls balances openAlerts unresolved")
            day = start+timedelta(days=i)
            window = boundaries[i:i+2]
            require(x["day"] == day.isoformat() and [stamp(x[k]) for k in ("start", "end")] == window and
                    window[1] <= self.times[name] and aliases(x["venues"]) == self.venues and
                    x["unresolved"] == [] and integer(x["openAlerts"]) == 0, "POST_LAUNCH_DAY")
            trial_balance(x["balances"], assets)
            distinct(self.traces, digest(x["controls"]), "DUPLICATE_TRACE")
            self.before(name, "REVIEW")
        review = self.one("REVIEW", "POST_LAUNCH_REVIEW", "disposition outstanding")
        require(review["disposition"] in {"REMAIN_LIMITED", "SEPARATE_APPROVAL_REQUIRED"}
                and review["outstanding"] == [], "NO_SCALE_UP")
        self.summary["postLaunchDays"] = 5

    def evaluate(self):
        self.permissions()
        self.tasks()
        self.scenarios()
        self.previous()
        self.venues_check()
        if not self.first:
            self.cloud()
            if not self.third:
                self.checklist()
        if self.phase in {"PRE_RELEASE", "T49"}:
            self.release()
        require(not self.records, "UNEXPECTED_RECORD")
        return self.summary


def assess(pack, *, candidate, batch, phase, now, trusted):
    try:
        return Review(pack, candidate, batch, phase, now, trusted).evaluate()
    except EvidenceError:
        raise
    except (TypeError, ValueError, KeyError, IndexError, AttributeError, OSError, ArithmeticError,
            RecursionError, ZoneInfoNotFoundError):
        raise EvidenceError("MALFORMED_REVIEW") from None


def main(argv=None, *, clock=lambda: datetime.now(UTC)):
    parser = argparse.ArgumentParser(description="Offline readiness review only. Never approves trading or release.")
    parser.add_argument("pack")
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--phase", choices=PHASES, required=True)
    parser.add_argument("--batch", choices=ve.BATCHES, required=True)
    parser.add_argument("--trusted-index", required=True)
    args = parser.parse_args(argv)
    try:
        result = assess(ve.load_pack(args.pack), candidate=args.candidate, phase=args.phase, batch=args.batch,
                        now=clock(), trusted=ve.load_pack(args.trusted_index))
    except EvidenceError as exc:
        print(json.dumps({"status": "BLOCKED", "reason": str(exc), **NEVER}))
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())

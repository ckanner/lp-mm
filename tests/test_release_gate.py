"""Offline synthetic witnesses. No test index is suitable for a real review."""
from contextlib import redirect_stdout
from copy import deepcopy
from datetime import datetime, timedelta, timezone
from functools import lru_cache
from io import StringIO
import json
from pathlib import Path
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent / "scripts"), str(HERE)]
from load_witness import materialize
import release_gate as gate
import infra_probe
import release_checks as check
import test_venue_evidence as venue
import venue_evidence as ev
del sys.path[:2]

T0 = "2026-10-21T00:00:00Z"
T1 = "2026-10-22T00:00:00Z"
T2 = "2026-10-24T00:00:00Z"
G2 = "2026-11-11T00:00:00Z"
DEPLOY = "2026-11-12T14:00:00Z"
NOW = datetime(2026, 11, 21, tzinfo=timezone.utc)
BUILD = venue.BUILD
sha = check.canonical


def witnesses(p):
    return dict(manifest=sha(p), records={r["id"]: gate.proof_digest(p, r) for r in p["records"]},
                venues={k: venue.fake_index(v) for k, v in p["venues"].items()})


def record(p, name, source, body, at=T0, actor="builder"):
    p["records"].append(dict(id=name, source=source, actor=actor, reviewer="auditor",
                             reference="approved-"+name, sha256=sha("report-"+name), at=at, body=body))


def coverage(p):
    hardware, results = {}, {}
    for k in ("go", *check.TOOLS):
        path = "file-"+k
        hardware[k] = dict(sourceFiles=[path], exclusions=[])
        metrics = ("statements",) if k == "go" else check.METRICS
        results[k] = dict(process="UNIT_ONLY", report=sha("unit"+k), missing=[], skipped=[],
                          files={path: {x: dict(total=11, hit=11) for x in metrics}},
                          mutations=dict(planned=["bad-1"], detected=["bad-1"]))
    record(p, "SOURCE", "BUILD_INVENTORY", dict(inventory=hardware, cleanBuild=p["scope"]["artifact"], generatedDiff=[]))
    record(p, "UNIT", "UNIT_TESTS", dict(reports=results))


def cloud(p):
    third = p["phase"] == "T66"
    stamp = "2026-10-29" if third else "2026-10-24"
    completed = "2026-10-30T00:00:00Z" if third else "2026-10-25T00:00:00Z"
    release = stamp+"T00:00:00Z"
    def prior(seconds):
        return (ev.stamp(release)-timedelta(seconds=seconds)).strftime("%Y-%m-%dT%H:%M:%SZ")

    routes, alerts = {}, {}
    for index, code in enumerate(sorted(check.ALERTS)):
        team = "finance" if code in {"LATE_RECEIVE", "LATE_DELIVER", "RECON_BREAK"} else "operations"
        routes[code] = dict(channel="page-"+team, receiver=team, escalation="lead-"+team)
        alerts[code] = dict(id="alert-"+str(index), channel="page-"+team, receiver=team,
                            escalatedTo="lead-"+team, acknowledgedBy="lead-"+team,
                            triggered=prior(5), received=prior(4), escalated=prior(2), acknowledged=release,
                            trace=sha("alert-"+code))
    drill = {"from": prior(5), "until": "2026-11-10T01:00:00Z", "routes": routes}
    record(p, "C3", "AUTHORITY", dict(region="zone-A", network="cloud", keys="key-3", isolation="cluster-B"))
    record(p, "CLOUD", "CLOUD_ACCEPTANCE", dict(keys="key-3", network="cloud", priorKeys=["k1", "k2"],
           oldKey="DENIED", deniedProduction="DENIED", restoreHash=sha("restore"),
           alerts=["MON-01","MON-02","MON-03","MON-04"], alarmEvidence=alerts), release)
    if not third:
        epoch = datetime(1970, 1, 1, tzinfo=timezone.utc)
        def stage(name, source, at, account, key, route):
            return dict(stage=name, source=source, at=(ev.stamp(at)-epoch)//timedelta(microseconds=1),
                        candidate=BUILD, account=sha(account), key=sha(key), egress=sha(route),
                        production=False, thirdVenue=False, purpose="ISOLATION", result="PASS")
        series = [stage("LOCAL", "SIM", T0, "local", "k1", "loopback"),
                  stage("TESTNET", "VENUE", T1, "authorized", "k2", "sandbox"),
                  stage("CLOUD", "ISOLATED", T2, "isolated", "key-3", "cloud")]
        body(p,"CLOUD")["series"] = series
        body(p,"CASE.S16")["runs"]["base"]["trace"] = sha(series)
    senders = ["sender-1", "sender-2"]
    counts = dict(workers=12, commits=3, quotes=500)
    coverage = {profile: dict.fromkeys(check.RULES, 1) for profile in check.PROFILES}
    targets = {k: dict(**counts, coverage=coverage[k].copy()) for k in check.PROFILES}
    record(p, "C4", "AUTHORITY", dict(assets=["USD"], targets=targets, senders=senders), release)
    record(p, "D3", "AUTHORITY", dict(senders=senders, coverage=coverage, trial="trial", security="independent", acceptor="auditor",
           dueLimitUs=1_500_000, measurement="COMMIT_TO_WRITE_AND_COMMAND_TO_ALL_SENDERS"), release)
    record(p, "D4", "AUTHORITY", {"responder":"first", "recoveryOwner":"ops", "contact":"desk", "escalation":"manager",
           "responseUs":5_000_000, "runbook":sha("manual"), "drill":drill,
           "from":"2026-11-12T00:00:00Z","until":"2026-12-31T00:00:00Z"}, prior(5))
    record(p, "SECURITY", "INDEPENDENT_SECURITY", dict(roles=sorted(check.ROLES), panel=7, scan=sha("security"), trial="trial",
           scanAt=release, retestAt=completed, risks=[dict(id="issue", level="HIGH")],
           cleared={"issue":dict(fix=sha("fix"), retest=sha("rescan"), fixedAt=completed, blockers=[])}), completed, "independent")
    if not third:
        record(p, "OB08", "DIRECT_HTTP", dict(writes={k: dict(route=route, role="ops-reader", status=403,
               request=sha("request:"+k), audit=sha("audit:"+k), before=sha("before"), after=sha("before"))
               for k, route in check.operations()[1].items()}), T2)
        record(p, "OB02", "SETTLEMENT_TRIAL", dict(rule="BILATERAL", bilateral=sha("bilateral"),
               receiptAllocations=sha("receipt"), reserveBefore="70070", officialAfter="70070"), T2)
    intended, results = {}, {}
    start, end = stamp+"T12:00:00Z", stamp+"T12:00:00.999900Z"
    for mode in sorted(check.PROFILES):
        commits, triggers, timings = {}, {}, {}
        for kind in sorted(check.RULES):
            name = mode+"-"+kind
            group = senders if kind == "STOP" else senders[:1]
            triggers[name] = dict(kind=kind, start=start, sender="ALL" if kind == "STOP" else "sender-1")
            timings[name] = {key:dict(end=end, observed="STOPPED" if kind == "STOP" else "WRITTEN",
                         uncertaintyUs=90, offsetUs=-10, trace=sha(name+key)) for key in group}
            if kind != "STOP":
                commits["commit-"+name] = dict(committed=start, triggers=[name], reason="SEND", trace=sha("decision:"+name))
                if kind == "DUE":
                    commits["commit-"+name].update(committed=stamp+"T11:59:59Z", due={name: start})
        commits["no-send-"+mode] = dict(committed=start, triggers=[], reason="IN_BAND", trace=sha("decision:"+mode))
        intended[mode] = dict(commits=commits, events=triggers)
        window = {"from": stamp+"T11:59:59Z", "until": stamp+"T12:00:00.000001Z", "trace": sha("load:"+mode)}
        results[mode] = dict(**counts, window=window, events=timings, recovered=stamp+"T13:00:00Z",
                             balances={"USD":dict(debit="1.2",credit="1.20")}, anomalies=[])
    record(p, "TRIGGERS", "COMMIT_AND_CONTROL_LEDGER", dict(profiles=intended), completed)
    record(p, "TIMING", "CLOUD_MEASUREMENTS", dict(profiles=results,isolation="cluster-B"), completed)
    materialize(p)
    for key in sorted(check.DRILLS):
        record(p, "DRILL."+key, "CLOUD_DRILL", dict(start="2026-11-09T23:59:59Z", outcome="VERIFIED",
               trace=sha("drill-"+key), retained="EXTERNAL_FACTS_PRESERVED", unexplained=[]), "2026-11-10T00:00:00Z")


def launch(p):
    s = p["scope"]
    approved = ["BINANCE", "BITSTAMP", "BROKER"] + (["KRAKEN"] if p["batch"] == "SAME" else [])
    # Production opening includes currencies absent from the isolated load.
    common = dict(config=s["config"], limits={"customer":dict(asset="USD",amount="10000")},
                  balances={"vault":{"USD":"10000","BTC":"0.1","USDT":"100"},
                            "fx":{"JPY":"0","EUR":"10.00"}})
    units = sorted({unit for account in common["balances"].values() for unit in account})
    record(p, "D5", "AUTHORITY", dict(**deepcopy(common), start="2026-11-12T13:00:00Z", until="2026-11-12T18:00:00Z",
           owner="release-owner", pause=sha("pause"),rollback=sha("rollback"),coldDrillDate="2026-12-01",
           clients=["customer"],venues=approved), "2026-11-12T12:00:00Z", "release-owner")
    record(p, "OPENING", "VERIFIED_INITIAL_LEDGER", dict(**common, reconciled="BALANCED"), "2026-11-12T12:30:00Z")
    if p["phase"] == "PRE_RELEASE":
        return
    record(p, "DEPLOY", "PRODUCTION_LOG", dict(config=s["config"], migrations=s["migrations"], artifact=s["artifact"],
           clients=["customer"], venues=approved, mode="LIMITED", issues=[]), DEPLOY)
    for k, rule in (("SUSPEND","pause"),("BACKOUT","rollback")):
        record(p, k, "PRODUCTION_DRILL", dict(rule=sha(rule), start=DEPLOY, retained="EXTERNAL_FACTS_PRESERVED",
               newOrders=0, openIssues=[]), "2026-11-12T16:00:00Z")
    for i in range(5):
        day = datetime(2026, 11, 13, 5)+timedelta(days=i)
        end = (day+timedelta(days=1)).isoformat()+"Z"
        record(p, "DAY."+str(i+1), "POST_LAUNCH_FINANCE", dict(day=day.date().isoformat(),start=day.isoformat()+"Z",
               end=end, venues=approved, controls=sha("day"+str(i)),balances={unit:dict(debit="9",credit="9") for unit in units},
               openAlerts=0,unresolved=[]),end)
    record(p, "REVIEW", "POST_LAUNCH_REVIEW", dict(disposition="REMAIN_LIMITED",outstanding=[]),"2026-11-19T00:00:00Z")


@lru_cache(maxsize=10)
def baseline(phase, batch):
    first, third = phase == "T42", phase == "T66"
    graph, children = check.policy(batch)
    scope = dict(artifact=sha("executable"), commit=BUILD, config=sha("config"), migrations=sha("db"),
                 zone="America/New_York", plan=sha([graph,children]),operations=check.operations()[0])
    p = dict(format="lpmm.review.v1",entity="demo",candidate=BUILD,phase=phase,batch=batch,
             records=[],scope=scope,venues={},initial=None)
    record(p,"A5","AUTHORITY",dict(reviewers=["auditor"], releaseOwner="release-owner"))
    a2 = venue.body(venue.fixture("T47",batch),"A2")
    record(p,"A2","AUTHORITY",a2)
    record(p,"C1","AUTHORITY",dict(account="local",testnet="authorized",localKey="k1",venueKey="k2",
           network="CERTIFICATION" if third else "TESTNET",instruments=["BTC/USDT"]))
    if not third:
        for k in sorted(gate.AUTH - {"A5","A2","C1","B4","B13"}):
            record(p,k,"AUTHORITY",dict(decision=sha("decision-"+k)))
        record(p,"B13","AUTHORITY",dict(quoteRule="REUSABLE"))
        record(p,"B4","AUTHORITY",dict(releaseRule="BILATERAL",unit="USD"))
        record(p,"REESTIMATE","PLANNING",dict(lowDays=20,highDays=30,externalDependencies=["D5"]),T1)
        record(p,"G0","LOCAL_SIM",dict(budget=sha("budget"),disconnect=sha("lost"),cancel=sha("cancel")))
    approvals = {"T44":"2026-10-25T00:00:00Z","T45":"2026-10-25T00:00:00Z","T46":"2026-11-09T00:00:00Z","T47":"2026-11-06T00:00:00Z",
                 "T66":"2026-11-10T00:00:00Z","T48":G2}
    if third:
        approvals.update(T43="2026-10-29T00:00:00Z", T36="2026-10-29T00:00:00Z",
                         T65="2026-10-29T00:00:00Z", T44="2026-10-30T00:00:00Z", T45="2026-10-30T00:00:00Z")
        first_venues = ["BINANCE", "BITSTAMP", "BROKER"]
        initial = dict(entity="demo",batch="SPLIT",candidate="b"*40,venues=first_venues,
                       D5=dict(at="2026-10-20T00:00:00Z", reference="old-launch", venues=first_venues.copy()))
        for task, at in (("T46","2026-10-19T00:00:00Z"),("T49","2026-10-28T00:00:00Z")):
            initial[task] = dict(reviewer="auditor",reference="approved-"+task,at=at)
        p["initial"] = initial
        record(p,"PREVIOUS","RELEASE_ARCHIVE",dict(candidate=initial["candidate"],initialDigest=sha(initial),manifest=sha("initial"),
               closure=sha("closed")), "2026-10-29T00:00:00Z")
    needs = gate.expected_tasks(graph,phase,batch)
    if not first and not third:
        needs |= set(children)
    for k in sorted(needs):
        at = T1 if k in graph and graph[k]["stage"] in ("G0","G1") else T2
        record(p,k,"TASK_REVIEW",dict(result="ACCEPTED",blockers=[]),approvals.get(k,at))
    specs = {}
    for k, origin in sorted(gate.cases(phase,batch,a2).items()):
        specs[k] = {"base":sha("expected-"+k)}
        cloud_time = approvals.get("T43", T2)
        record(p,"CASE."+k,origin,dict(runs={"base":dict(actual=specs[k]["base"],trace=sha("trace-"+k))}),cloud_time if origin in {"CLOUD_ACCEPTANCE","CEX_AUTHORIZED_TEST","FIX_CERTIFICATION"} else T1)
    record(p,"CASES","ACCEPTANCE_PLAN",dict(branches=specs))
    coverage(p)
    if first:
        return p
    phases = ["T66"] if third else ["T46","T47"]+(["T66"] if batch=="SAME" else [])
    for k in phases:
        chunk=venue.fixture(k,batch)
        if third:
            get(chunk,"T46")["at"] = p["initial"]["T46"]["at"]
        for row in chunk["records"]:
            if row["kind"] in {"CASE", "CONTROL"}:
                row["actor"] = "test-runner"
            if row["kind"]=="TASK" and row["id"] in ("T44","T45","T65") and row["id"] in approvals:
                row["at"]=approvals[row["id"]]
        p["venues"][k]=chunk
    cloud(p)
    if not third:
        packet=gate.review_packet(p)
        for k in gate.CHECKS:
            record(p,"CHECK."+k,"LAUNCH_REVIEW",dict(packet=packet,decision="ACCEPTED",exclusions=[]),G2)
    if phase in {"PRE_RELEASE","T49"}:
        launch(p)
    return p


def fixture(phase="T48",batch="SPLIT"):
    return deepcopy(baseline(phase,batch))


def refresh_checks(p):
    # Bind the changed synthetic inputs so a stale manifest or checklist
    # cannot hide the specific contradiction we intend to test.
    if p["phase"] in {"T48", "PRE_RELEASE", "T49"}:
        packet = gate.review_packet(p)
        for name in gate.CHECKS:
            body(p, "CHECK."+name)["packet"] = packet


def inspect(p, **changes):
    args=dict(candidate=BUILD,batch=p["batch"],phase=p["phase"],now=NOW,trusted=witnesses(p))
    args.update(changes)
    return gate.assess(p,**args)

get = venue.get
body = venue.body
drop = venue.drop


class OfflineGate(unittest.TestCase):
    def assert_structure_only(self, summary):
        self.assertEqual(summary["status"], "STRUCTURE_VERIFIED")
        for action in ("canTrade", "canRelease", "canScale"):
            self.assertIs(summary.get(action), False, action)

    def blocked(self,p,reason=None,**scope):
        with self.assertRaises(ev.EvidenceError) as raised:
            inspect(p,**scope)
        if reason:
            self.assertEqual(str(raised.exception),reason)


    def test_reestimate_follows_all_formal_t42_prerequisites(self):
        # Advancing the review phase cannot make premature re-estimation valid.
        for phase in ("T42", "T48", "PRE_RELEASE", "T49"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                get(p, "REESTIMATE")["at"] = "2026-10-21T23:59:59.999999Z"
                refresh_checks(p)
                self.blocked(p, "PREREQUISITE_ORDER",
                             now=ev.stamp(DEPLOY) if phase == "PRE_RELEASE" else NOW)
        # Keep the allowed interval open. T42 can follow re-estimation later.
        p = fixture("T48", "SAME")
        get(p, "T42")["at"] = "2026-10-22T00:00:00.000001Z"
        refresh_checks(p)
        self.assertEqual(inspect(p)["tasks"], 56)

    def test_executor_cannot_review_own_live_evidence(self):
        for phase, batch, stage in (("T48", "SPLIT", "T46"), ("T48", "SAME", "T66"), ("T66", "SPLIT", "T66")):
            with self.subTest(phase=phase, batch=batch, stage=stage):
                p = fixture(phase, batch)
                records = {r["kind"]: r for r in p["venues"][stage]["records"]}
                actor = records["D1"]["body"]["executor"]
                records["D2"]["body"]["reviewer"] = actor
                records["REVIEW"]["actor"] = actor
                refresh_checks(p)
                self.blocked(p, "SELF_APPROVAL")

    def test_sandbox_evidence_precedes_t64_review(self):
        late = "2026-10-22T00:00:00.000001Z"
        for phase in ("T42", "T48", "PRE_RELEASE", "T49"):
            for batch in ("SPLIT", "SAME"):
                with self.subTest(phase=phase, batch=batch):
                    p = fixture(phase, batch)
                    now = ev.stamp(DEPLOY) if phase == "PRE_RELEASE" else NOW
                    # Keep every downstream review valid. Only S15 is later
                    # than the T64 sign-off, by exactly one microsecond.
                    self.assertEqual(get(p, "T64")["at"], T1)
                    for key in ("CASE.S15", "T34", "REESTIMATE"):
                        get(p, key)["at"] = late
                    if phase != "T42":
                        get(p, "T42")["at"] = late
                    refresh_checks(p)
                    self.blocked(p, "PREREQUISITE_ORDER", now=now)
                    # Equality is allowed. A later S15 must not invalidate
                    # a report once the dependent review has also advanced.
                    get(p, "T64")["at"] = late
                    refresh_checks(p)
                    self.assertGreaterEqual(inspect(p, now=now)["tasks"], 40)
                    # T34 inherits the same evidence through the dependency
                    # graph. Changing T34 alone must invalidate the review.
                    get(p, "T34")["at"] = T1
                    refresh_checks(p)
                    self.blocked(p, "PREREQUISITE_ORDER", now=now)

    def test_virtual_orders_need_the_control_chain_and_signed_scope(self):
        early = "2026-10-21T23:59:59.999999Z"
        for blocker in ("T24", "B14"):
            base = fixture("T42")
            # Put the other inputs in force. Keep the chosen prerequisite
            # exactly one microsecond after the proposed virtual evidence.
            graph = gate.policy("SPLIT")[0]
            pending = list(graph["T64"]["needs"])
            while pending:
                key = pending.pop()
                if key != blocker and get(base, key)["at"] != T0:
                    get(base, key)["at"] = T0
                    pending.extend(graph[key]["needs"])
            get(base, blocker)["at"] = T1
            for row in base["records"]:
                if row["id"].startswith("CASE.LOCAL."):
                    row["at"] = T0
            # The ordinary feed and read-only format checks may run first.
            for key in ("BINANCE.V05", "BINANCE.V08"):
                get(base, "CASE."+key)["at"] = early
            self.assertEqual(inspect(base)["tasks"], 40)
            for key in ("S15", "BINANCE.V01", "BINANCE.V03", "BINANCE.V04", "BINANCE.V10"):
                with self.subTest(blocker=blocker, case=key):
                    p = deepcopy(base)
                    get(p, "CASE."+key)["at"] = early
                    self.blocked(p, "PREREQUISITE_ORDER")

    def test_acceptor_does_not_sign_own_execution(self):
        for source in ("CASE.S01", "OB02", "OB08", "SECURITY", "TIMING", "DRILL.ALERT_ESCALATION", "D1",
                       "TRIGGERS", "G0", "CLOUD", "UNIT", *gate.load_recovery.INPUTS):
            with self.subTest(source=source):
                p = fixture()
                actor = body(p, "D3")["acceptor"]
                if source == "D1":
                    chunk = p["venues"]["T46"]
                    body(chunk, "D1")["executor"] = actor
                    for item in chunk["records"]:
                        if item["kind"] in {"BOOK", "FLOW"}:
                            item["actor"] = actor
                else:
                    # Each report already has a different authorized reviewer.
                    # Assigning that reviewer does not cure final self-acceptance.
                    body(p, "A5")["reviewers"].append("second-reviewer")
                    get(p, source).update(actor=actor, reviewer="second-reviewer")
                    if source == "SECURITY":
                        body(p, "D3")["security"] = actor
                refresh_checks(p)
                self.blocked(p, "SELF_APPROVAL")
        # A5 contacts may overlap where no evidence was executed by them.
        p = fixture()
        body(p, "D4")["contact"] = body(p, "D3")["acceptor"]
        refresh_checks(p)
        self.assertEqual(inspect(p)["launchChecks"], 10)

    def test_retest_covers_the_final_work_and_drills_are_staffed(self):
        p = fixture("T49")
        too_early = "2026-10-21T22:00:00Z"
        get(p,"D3")["at"] = too_early
        sec = body(p,"SECURITY")
        sec["scanAt"] = sec["retestAt"] = sec["cleared"]["issue"]["fixedAt"] = too_early
        # A late signature cannot repair a pre-implementation retest.
        refresh_checks(p)
        self.blocked(p, "SECURITY_TIMELINE")
        for key in ("SUSPEND", "BACKOUT"):
            p = fixture("T49")
            until = body(p, "D5")["until"]
            body(p, "D4")["until"] = until
            get(p, key)["at"] = until
            refresh_checks(p)
            self.blocked(p, "POST_RELEASE_DRILL")
        # A separate post-launch drill is valid when D4 still covers it.
        p = fixture("T49")
        get(p,"BACKOUT")["at"] = body(p, "BACKOUT")["start"] = "2026-11-13T03:00:00Z"
        refresh_checks(p)
        self.assertEqual(inspect(p)["status"], "STRUCTURE_VERIFIED")

    def test_internal_journal_cannot_pay_two_venues(self):
        p = fixture("T48","SAME")
        def first_book(task):
            return next(item["body"] for item in p["venues"][task]["records"] if item["kind"] == "BOOK")
        first_book("T66")["journal"] = first_book("T46")["journal"]
        refresh_checks(p)
        self.blocked(p, "DUPLICATE_INTERNAL_JOURNAL")

    def test_assessment_scenarios_precede_signatures(self):
        for scenario in ("W01", "W10", "S10", "S13", "X10", "X11", "X09", "S16"):
            with self.subTest(scenario=scenario):
                p = fixture()
                get(p, "CASE."+scenario)["at"] = "2026-11-10T00:00:00Z"
                refresh_checks(p)
                self.blocked(p, "PREREQUISITE_ORDER")

    def test_opening_and_customer_scope_isolated(self):
        for source, name in (("clients", "test-customer"), ("clients", "authorized"),
                             ("balances", "test-venue"), ("balances", "venue"), ("balances", "desk"),
                             ("balances", "expense"), ("balances", "client"), ("balances", "local"),
                             ("balances", "authorized"), ("balances", "cloud-account")):
            with self.subTest(source=source, name=name):
                p = fixture("T49")
                if name == "cloud-account":
                    series = body(p, "CLOUD")["series"]
                    series[2]["account"] = sha(name)
                    body(p, "CASE.S16")["runs"]["base"]["trace"] = sha(series)
                if source == "clients":
                    body(p, "D5")["clients"] = body(p, "DEPLOY")["clients"] = [name]
                for k in ("D5", "OPENING"):
                    values = body(p,k)["limits" if source == "clients" else "balances"]
                    values[name] = values.pop("customer" if source == "clients" else "vault")
                refresh_checks(p)
                self.blocked(p, "LIVE_ACCOUNT_REUSE")
        p = fixture("T49")
        for k in ("D5", "OPENING"):
            body(p,k)["limits"]["customer"]["asset"] = "ZZZ"
        refresh_checks(p)
        self.blocked(p, "LIMIT_ASSET_SCOPE")

    def test_live_customers_cannot_supply_load(self):
        for party in ("client", "retail"):
            p = fixture()
            body(p,"C4")["recovery"]["customers"][0]["account"] = party
            for key in ("X09_REFERENCE", "X09_RESTORED"):
                for profile in body(p,key)["profiles"].values():
                    for row in profile["trades"].values():
                        row["account"] = party
            refresh_checks(p)
            self.blocked(p, "X09_LIVE_ACCOUNT")

    def test_embedded_executors_and_trial_cannot_accept(self):
        for phase, batch, chunk, kind in (("T48", "SPLIT", "T46", "CASE"),
                                           ("T48", "SPLIT", "T47", "SHADOW"),
                                           ("T48", "SAME", "T66", "CONTROL"),
                                           ("T66", "SPLIT", "T66", "CONTROL")):
            with self.subTest(phase=phase, batch=batch, kind=kind):
                p = fixture(phase, batch)
                record = next(r for r in p["venues"][chunk]["records"] if r["kind"] == kind)
                record["actor"] = body(p, "D3")["acceptor"]
                refresh_checks(p)
                self.blocked(p, "SELF_APPROVAL")
        p = fixture()
        body(p, "D3")["trial"] = body(p, "SECURITY")["trial"] = body(p, "D3")["acceptor"]
        refresh_checks(p)
        self.blocked(p, "SELF_APPROVAL")
        # Split T66 has no outer CHECK.* or T48 record to bind D3 to A5.
        p = fixture("T66")
        body(p, "D3")["acceptor"] = "not-authorized"
        self.blocked(p, "D3_ACCEPTOR")

    def test_formal_t48_signed_by_designated_acceptor(self):
        for phase in ("PRE_RELEASE", "T49"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                body(p, "A5")["reviewers"].append("second-reviewer")
                get(p, "T48")["reviewer"] = "second-reviewer"
                refresh_checks(p)
                self.blocked(p, "D3_ACCEPTOR", now=ev.stamp(DEPLOY) if phase == "PRE_RELEASE" else NOW)

    def test_phase_denominators(self):
        for batch in ("SPLIT","SAME"):
            same = batch=="SAME"
            for phase in ("T42","T48","PRE_RELEASE","T49"):
                with self.subTest(batch=batch,phase=phase):
                    p = fixture(phase,batch)
                    summary=inspect(p,now=ev.stamp(DEPLOY) if phase=="PRE_RELEASE" else NOW)
                    self.assertEqual(summary["tasks"],40 if phase=="T42" else 54+2*same+(phase!="T48"))
                    self.assertEqual(summary["coverage"],13)
                    self.assertEqual(summary["operations"],0 if phase=="T42" else 13)
                    self.assertEqual(summary["engineering"],11 if phase=="T42" else 12)
                    self.assertEqual(summary["business"],71 if phase=="T42" else 97+12*same)
                    if phase!="T42":
                        self.assertEqual(summary["launchChecks"],10)
                        self.assertEqual(summary["worstUs"],dict.fromkeys(check.RULES,1_000_000))
                        self.assertEqual(len(summary["venuePhases"]),2+same)
                    if phase=="T49":
                        self.assertEqual(summary["postLaunchDays"],5)
                    self.assert_structure_only(summary)
        third = fixture("T66")
        summary = inspect(third)
        self.assertEqual(summary["business"], 12)
        self.assertEqual(summary["tasks"], 5)
        self.assertEqual(summary["coverage"], 13)
        self.assert_structure_only(summary)
        self.assertEqual({r["id"] for r in third["records"] if r["source"] == "TASK_REVIEW"},
                         {"T36", "T43", "T44", "T45", "T65"})

    def test_each_phase_requires_original_evidence(self):
        # Rebind the packet after deletion so only the missing record blocks it.
        cases = [("T42", "CASE.BINANCE.V12", "MISSING_V12"), ("T48", "T45", "MISSING_T45"),
                 ("PRE_RELEASE", "D5", "MISSING_D5"), ("T49", "D5", "MISSING_D5")]
        for batch in ("SAME", "SPLIT"):
            extra = [("T66", "T65", "MISSING_T65")] if batch == "SPLIT" else []
            for phase, record_id, reason in cases + extra:
                with self.subTest(batch=batch, phase=phase):
                    packet = fixture(phase, batch)
                    drop(packet, record_id)
                    refresh_checks(packet)
                    self.blocked(packet, reason, now=ev.stamp(DEPLOY) if phase == "PRE_RELEASE" else NOW)

    def test_scope_trust_clock_and_privacy(self):
        p=fixture("T42")
        index=witnesses(p)
        self.blocked(p,"SCOPE",batch="SAME")
        self.blocked(p,"SCOPE",candidate="c"*40)
        self.blocked(p,"SCOPE",phase="T48")
        self.blocked(p,"CLOCK",now=NOW.replace(tzinfo=None))
        self.blocked(p,"FUTURE_EVIDENCE",now=ev.stamp(T0))
        self.blocked(p,trusted={})
        self.blocked(p,trusted=deepcopy(p))
        get(p,"T01")["reference"]="foreign"
        self.blocked(p,"UNREVIEWED_MANIFEST",trusted=index)
        index["manifest"]=sha(p)
        self.blocked(p,"UNTRUSTED_RECORD",trusted=index)
        p=fixture("T42");p["scope"]["config"]=sha("new")
        self.blocked(p,"UNTRUSTED_RECORD",trusted={**index,"manifest":sha(p)})
        p=fixture("T42");p["scope"]["plan"]=sha("stale")
        self.blocked(p,"PLAN_CHANGED")
        p=fixture("T42");p["scope"]["operations"]=sha("stale")
        self.blocked(p,"CONTRACT_CHANGED")
        p=fixture("T42");get(p,"T19")["reviewer"]="builder"
        self.blocked(p,"SELF_APPROVAL")
        p=fixture("T42");get(p,"T19")["reviewer"]="other"
        self.blocked(p,"UNAUTHORIZED_REVIEWER")
        p=fixture("T42");get(p,"T25")["sha256"]=get(p,"T34")["sha256"]
        self.blocked(p,"REUSED_REPORT")
        p=fixture("T42");p["records"].append(deepcopy(get(p,"T01")))
        self.blocked(p,"DUPLICATE_RECEIPT")

    def test_decisions_precede_formal_consumers(self):
        # Put the named task and its predecessors before both the other
        # consumers and the re-estimate. One microsecond late must still fail.
        inputs = {
            "T01": ("A1", "A2", "A3", "A4"),
            "T58": ("B13",), "T07": ("B5",), "T09": ("B2",), "T10": ("B1", "B3"),
            "T11": ("B4",), "T14": ("B9",), "T16": ("B10",), "T17": ("B6",),
            "T23": ("B8",), "T29": ("B7",), "T35": ("C2",), "T59": ("B11",),
            "T60": ("B14",), "T61": ("B12",), "T64": ("B14", "C1"),
        }
        early = "2026-10-21T12:00:00Z"
        late = "2026-10-21T12:00:00.000001Z"
        graph, _ = check.policy("SPLIT")
        base = fixture("T42")
        for task, decisions in inputs.items():
            p = deepcopy(base)
            ancestors = [task]
            while ancestors:
                name = ancestors.pop()
                row = get(p, name)
                if row["at"] != early:
                    row["at"] = early
                    ancestors.extend(graph[name]["needs"])
            for authority in decisions:
                with self.subTest(task=task, authority=authority):
                    get(p, authority)["at"] = late
                    self.blocked(p, "PREREQUISITE_ORDER")
                    get(p, authority)["at"] = T0
        # Local simulations and an early rehearsal of market data do not
        # require an external account. The formal customer evidence may be
        # effective at the exact time of its first formal use.
        p = fixture("T42", "SAME")
        for name in ("T01","T02","T03","T04","T05","T06","T07","T08","T33"):
            get(p, name)["at"] = early
        for name in ("C1","C2","B14","B13"):
            get(p, name)["at"] = T1
        self.assertEqual(inspect(p)["status"], "STRUCTURE_VERIFIED")
        for phase in ("T48", "PRE_RELEASE", "T49"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                get(p, "B6")["at"] = late
                get(p, "T17")["at"] = early
                # Keep the T17 prerequisites contemporaneous with the signed task.
                for name in ("T01","T02","T03","T04","T05","T06"):
                    get(p, name)["at"] = early
                refresh_checks(p)
                self.blocked(p, "PREREQUISITE_ORDER",
                             now=ev.stamp(DEPLOY) if phase == "PRE_RELEASE" else NOW)

    def test_missing_testnet_and_real_task_order(self):
        for name in ("T06","T58","T34","B4","B13","C1","REESTIMATE","CASE.S14","CASE.F17",
                     "CASE.BINANCE.V04","CASE.LOCAL.V04","CASE.X11"):
            p=fixture("T42");drop(p,name);self.blocked(p)
        p=fixture("T42");get(p,"CASE.BINANCE.V04")["source"]="LOCAL_SIM"
        self.blocked(p,"WRONG_SOURCE")
        p=fixture("T42");body(p,"C1")["venueKey"]="k1";self.blocked(p,"TESTNET_ISOLATION")
        p=fixture("T42");body(p,"T06")["blockers"]=["gap"];self.blocked(p,"TASK_NOT_ACCEPTED")
        p=fixture("T42");get(p,"T02")["at"]="2026-10-22T18:00:00Z";self.blocked(p,"PREREQUISITE_ORDER")
        p=fixture("T42");body(p,"CASE.P03")["runs"]["base"]["actual"]=sha("failed")
        self.blocked(p,"CASE_FAILED")
        p=fixture("T42");body(p,"CASES")["branches"]["S01"]["other"]=sha("negative")
        self.blocked(p,"MISSING_BRANCH")
        p=fixture("T48","SAME");get(p,"T65")["at"]="2026-11-07T00:00:00Z";self.blocked(p,"PREREQUISITE_ORDER")
        p=fixture("T48","SAME");drop(p,"T66");self.blocked(p)
        p=fixture("T48");drop(p,"BG01");self.blocked(p)

    def test_unit_process_denominator_and_mutation(self):
        for name in ("go","shared","operations","platform"):
            p=fixture("T42")
            reports=body(p,"UNIT")["reports"][name]
            reports["files"]["file-"+name]["statements"]["hit"]=10
            self.blocked(p,"UNIT_NOT_FULL")
        p=fixture("T42");body(p,"UNIT")["reports"]["shared"]["process"]="INTEGRATION"
        self.blocked(p,"INCOMPLETE_COVERAGE")
        p=fixture("T42");body(p,"SOURCE")["inventory"]["shared"]["sourceFiles"].append("uncounted")
        self.blocked(p,"MISSING_FILE")
        p=fixture("T42");body(p,"UNIT")["reports"]["shared"]["mutations"]["detected"]=["other"]
        self.blocked(p,"SURVIVING_MUTATION")
        p=fixture("T42");body(p,"UNIT")["reports"]["operations"]["files"]["file-operations"]["branches"]={"total":0,"hit":0}
        self.blocked(p,"EMPTY_METRIC")
        p=fixture("T42");body(p,"UNIT")["reports"]["go"]["files"]["file-go"]["statements"]={"total":True,"hit":1}
        self.blocked(p,"INVALID_COUNT")

    def test_trial_and_independent_security(self):
        for k in ("BG15","CASE.OB08","CASE.OB13","OB02","OB08","SECURITY","D3","D4","C3","C4","DRILL.FIX_RECONNECT"):
            p=fixture();drop(p,k);self.blocked(p)
        p=fixture();body(p,"OB08")["writes"].popitem();self.blocked(p,"OB08_ROUTE_SET")
        p=fixture();next(iter(body(p,"OB08")["writes"].values()))["status"]=200;self.blocked(p,"OB08_NOT_DENIED")
        p=fixture();next(iter(body(p,"OB08")["writes"].values()))["after"]=sha("changed");self.blocked(p,"OB08_FACT_CHANGED")
        p=fixture();body(p,"OB02")["officialAfter"]="0";self.blocked(p,"B4_RELEASE")
        p=fixture();body(p,"SECURITY")["cleared"].clear();self.blocked(p,"OPEN_HIGH_RISK")
        p=fixture();body(p,"SECURITY")["cleared"]["issue"]["blockers"]=["high"];self.blocked(p,"RETEST_REQUIRED")
        p=fixture();get(p,"SECURITY")["actor"]="operator";self.blocked(p,"SECURITY_AUTHORITY")
        p=fixture();body(p,"CLOUD")["deniedProduction"]="ALLOWED";self.blocked(p,"CLOUD_ISOLATION")

    def test_individual_alarm_scope_under_d4(self):
        required = {
            "NO_PRICE", "FEED_LOST", "VERIFY_ORDER", "RECON_BREAK", "FORCED_HEDGE",
            "POSITION_LIMIT", "USD_LIMIT", "LOW_BALANCE", "LOGIN_LOCK", "HALTED",
            "NEAR_LIMIT", "DOWNGRADE_GAP", "LATE_RECEIVE", "LATE_DELIVER", "DUE_SOON", "OVERDUE",
        }
        self.assertEqual(check.ALERTS, required)
        p = fixture()
        routes = body(p, "D4")["drill"]["routes"]
        receipts = body(p, "CLOUD")["alarmEvidence"]
        self.assertNotEqual(routes["FEED_LOST"]["receiver"], routes["LATE_RECEIVE"]["receiver"])
        for code in ("HALTED", "DUE_SOON"):
            incomplete = deepcopy(p)
            del body(incomplete, "D4")["drill"]["routes"][code]
            del body(incomplete, "CLOUD")["alarmEvidence"][code]
            refresh_checks(incomplete)
            self.blocked(incomplete, "ALERT_SCOPE")
        # D4 may name more alarms. These also need their own receipts.
        routes["PRIMARY_DOWN"] = dict(channel="pager", receiver="oncall", escalation="backup")
        refresh_checks(p)
        self.blocked(p, "ALERT_RECEIPTS")
        receipts["PRIMARY_DOWN"] = dict(receipts["HALTED"], id="extra-event", channel="pager",
                                         receiver="oncall", escalatedTo="backup", acknowledgedBy="backup",
                                         trace=sha("extra-page"))
        refresh_checks(p)
        self.assertEqual(inspect(p)["alarmReceipts"], 17)

    def test_alarm_recipient_and_trace(self):
        p = fixture()
        duty = body(p, "D4")
        receipts = body(p, "CLOUD")["alarmEvidence"]
        for field, value, reason in (
            ("channel", "other", "ALERT_ROUTE"), ("receiver", "finance", "ALERT_ROUTE"),
            ("escalatedTo", "finance", "ALERT_ROUTE"), ("acknowledgedBy", "operations", "ALERT_ROUTE"),
            ("id", receipts["HALTED"]["id"], "DUPLICATE_ALARM"),
            ("trace", receipts["HALTED"]["trace"], "DUPLICATE_TRACE"),
        ):
            with self.subTest(field=field):
                wrong = deepcopy(receipts)
                wrong["NO_PRICE"][field] = value
                with self.assertRaisesRegex(ev.EvidenceError, reason):
                    check.alarm_receipts(duty, wrong, ev.stamp(T1), ev.stamp(T2), set())

    def test_alarm_clocks_and_escalation(self):
        p = fixture()
        duty = body(p, "D4")
        receipts = body(p, "CLOUD")["alarmEvidence"]
        expected = receipts["HALTED"]
        for key, at in (
            ("triggered", expected["escalated"]), ("received", expected["acknowledged"]),
            ("escalated", expected["triggered"]), ("acknowledged", expected["received"]),
            ("acknowledged", "2026-10-24T00:00:00.000001Z"),
        ):
            with self.subTest(key=key, at=at):
                wrong = deepcopy(receipts)
                wrong["HALTED"][key] = at
                with self.assertRaisesRegex(ev.EvidenceError, "ALERT_CLOCK"):
                    check.alarm_receipts(duty, wrong, ev.stamp(T1), ev.stamp(T2), set())
        for field, at in (("from", expected["received"]), ("until", expected["acknowledged"])):
            wrong = deepcopy(duty)
            wrong["drill"][field] = at
            with self.assertRaisesRegex(ev.EvidenceError, "ALERT_CLOCK"):
                check.alarm_receipts(wrong, receipts, ev.stamp(T1), ev.stamp(T2), set())
        # The signal at the signing instant and a response exactly at the signed
        # deadline are valid. One microsecond less permitted time is not.
        self.assertEqual(inspect(p)["alarmReceipts"], len(check.ALERTS))
        duty["responseUs"] -= 1
        refresh_checks(p)
        self.blocked(p, "ALERT_TIMEOUT")
        for phase in ("T48", "T66"):
            p = fixture(phase)
            get(p, "D4")["at"] = body(p, "CLOUD")["alarmEvidence"]["HALTED"]["received"]
            refresh_checks(p)
            self.blocked(p, "ALERT_CLOCK")

    def test_drill_window_is_separate_from_launch_duty(self):
        p = fixture("PRE_RELEASE")
        duty = body(p, "D4")
        self.assertLess(ev.stamp(duty["drill"]["until"]), ev.stamp(duty["from"]))
        self.assertEqual(inspect(p, now=ev.stamp(DEPLOY))["status"], "STRUCTURE_VERIFIED")
        duty["from"] = DEPLOY
        refresh_checks(p)
        self.blocked(p, "UNCOVERED_RELEASE", now=ev.stamp(DEPLOY))
        p = fixture()
        body(p, "D4")["drill"]["until"] = get(p, "DRILL.ALERT_ESCALATION")["at"]
        refresh_checks(p)
        self.blocked(p, "DRILL_WINDOW")

    def test_monitor_labels_cannot_replace_individual_receipts(self):
        for phase in ("T48", "T66"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                del body(p, "CLOUD")["alarmEvidence"]
                refresh_checks(p)
                self.blocked(p, "FIELDS")

    def test_missing_formal_pressure_scope(self):
        p = fixture()
        del body(p, "D3")["coverage"]
        refresh_checks(p)
        self.blocked(p, "FIELDS")

    def test_each_stress_profile_needs_actual_samples(self):
        for phase in ("T48", "T66"):
            for removed in (("STOP",), ("IMMEDIATE", "DUE")):
                with self.subTest(phase=phase, removed=removed):
                    p = fixture(phase)
                    for profile in ("HOT", "THROTTLE", "RECOVERY"):
                        source = body(p, "TRIGGERS")["profiles"][profile]
                        actual = body(p, "TIMING")["profiles"][profile]
                        for kind in removed:
                            key = profile+"-"+kind
                            del source["events"][key]
                            del actual["events"][key]
                            if kind != "STOP":
                                old = source["commits"]["commit-"+key]
                                old.update(triggers=[], reason="IN_BAND")
                                old.pop("due", None)
                    refresh_checks(p)
                    self.blocked(p, "INSUFFICIENT_PROFILE_SAMPLES")

    def test_workload_profiles_may_have_different_signed_rules(self):
        # These are synthetic choices, not approved minimums for a real client.
        scopes = {"MIXED": {"IMMEDIATE": 1, "DUE": 1}, "HOT": {"IMMEDIATE": 1},
                  "THROTTLE": {"DUE": 1, "STOP": 1}, "RECOVERY": {"STOP": 1}}
        for phase in ("T48", "T66"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                for name, approved in scopes.items():
                    body(p, "C4")["targets"][name]["coverage"] = approved.copy()
                    body(p, "D3")["coverage"][name] = approved.copy()
                    source = body(p, "TRIGGERS")["profiles"][name]
                    actual = body(p, "TIMING")["profiles"][name]
                    for kind in check.RULES - set(approved):
                        key = name+"-"+kind
                        del source["events"][key]
                        del actual["events"][key]
                        if kind != "STOP":
                            old = source["commits"]["commit-"+key]
                            old.update(triggers=[], reason="IN_BAND")
                            old.pop("due", None)
                materialize(p)
                refresh_checks(p)
                result = inspect(p)
                self.assertEqual(result["measurements"], 8)
                for mode, rules in scopes.items():
                    self.assertEqual(result["inLoadEvents"][mode], {k: rules.get(k, 0) for k in check.RULES})
                self.assertEqual(result["worstUs"]["IMMEDIATE"], 1_000_000)
                self.assertEqual(result["worstUs"]["STOP"], 1_000_000)
                self.assert_structure_only(result)

    def test_profile_approval_and_minimum(self):
        for invalid, reason in (({}, "C4_COVERAGE"), ({"OTHER": 1}, "C4_COVERAGE"),
                                ({"DUE": True}, "INVALID_COUNT"), ({"STOP": 0}, "INVALID_COUNT")):
            p = fixture()
            body(p, "C4")["targets"]["HOT"]["coverage"] = invalid.copy()
            body(p, "D3")["coverage"]["HOT"] = invalid.copy()
            refresh_checks(p)
            self.blocked(p, reason)
        p = fixture()
        body(p, "D3")["coverage"]["HOT"].pop("DUE")
        refresh_checks(p)
        self.blocked(p, "D3_COVERAGE")
        p = fixture()
        body(p, "D3")["coverage"]["HOT"]["STOP"] = 2
        refresh_checks(p)
        self.blocked(p, "D3_COVERAGE")
        # Two node acknowledgements do not make two independent STOPs.
        body(p, "C4")["targets"]["HOT"]["coverage"]["STOP"] = 2
        refresh_checks(p)
        self.blocked(p, "INSUFFICIENT_PROFILE_SAMPLES")
        source = body(p, "TRIGGERS")["profiles"]["HOT"]["events"]
        actual = body(p, "TIMING")["profiles"]["HOT"]["events"]
        source["another-stop"] = source["HOT-STOP"].copy()
        actual["another-stop"] = {n: dict(event, trace=sha("new-stop-"+n)) for n, event in actual["HOT-STOP"].items()}
        materialize(p)
        refresh_checks(p)
        self.assertEqual(inspect(p)["measurements"], 18)
        p = fixture()
        for kind in check.PROFILES:
            body(p, "C4")["targets"][kind]["coverage"].pop("STOP")
            body(p, "D3")["coverage"][kind].pop("STOP")
        refresh_checks(p)
        self.blocked(p, "INCOMPLETE_TIMELINES")

    def test_pressure_window_counts_triggers_not_finishes(self):
        p = fixture()
        profile = body(p, "TIMING")["profiles"]["HOT"]
        start = body(p, "TRIGGERS")["profiles"]["HOT"]["events"]["HOT-STOP"]
        # A STOP during load counts. Both acknowledgements are after
        # the load window, still within the hard 1s limit including uncertainty.
        self.assertGreater(ev.stamp(profile["events"]["HOT-STOP"]["sender-1"]["end"]),
                           ev.stamp(profile["window"]["until"]))
        self.assertEqual(inspect(p)["worstUs"]["STOP"], 1_000_000)
        start["start"] = profile["window"]["until"]
        refresh_checks(p)
        self.blocked(p, "INSUFFICIENT_PROFILE_SAMPLES")
        # A short sample immediately before the pressure window is also insufficient.
        start["start"] = "2026-10-24T11:59:58Z"
        for observation in profile["events"]["HOT-STOP"].values():
            observation["end"] = "2026-10-24T11:59:58.500000Z"
        refresh_checks(p)
        self.blocked(p, "INSUFFICIENT_PROFILE_SAMPLES")
        p = fixture()
        load = body(p, "TIMING")["profiles"]["HOT"]
        load["window"]["from"] = "2026-10-24T12:00:00Z"
        refresh_checks(p)
        self.blocked(p, "COMMIT_INVENTORY")
        # The first commit predates this load. It can trigger a DUE under
        # load but cannot be counted as a new commit toward the C4 target.
        load["commits"] = body(p, "C4")["targets"]["HOT"]["commits"] = 2
        materialize(p)
        refresh_checks(p)
        self.assertEqual(inspect(p)["measurements"], 16)
        load["window"]["until"] = load["window"]["from"]
        refresh_checks(p)
        self.blocked(p, "LOAD_PERIOD")
        load["window"]["until"] = "2026-10-24T13:00:00.000001Z"
        refresh_checks(p)
        self.blocked(p, "LOAD_PERIOD")
        p = fixture()
        all_runs = body(p, "TIMING")["profiles"]
        all_runs["HOT"]["window"]["trace"] = all_runs["MIXED"]["window"]["trace"]
        refresh_checks(p)
        self.blocked(p, "DUPLICATE_TRACE")

    def test_trigger_origins_and_merged_commits(self):
        for kind in ("IMMEDIATE", "DUE"):
            p = fixture()
            event = "HOT-"+kind
            source = body(p, "TRIGGERS")["profiles"]["HOT"]
            source["events"][event]["start"] = "2026-10-24T12:00:00.000001Z"
            refresh_checks(p)
            self.blocked(p, "TRIGGER_ORIGIN")
        p = fixture()
        source = body(p, "TRIGGERS")["profiles"]["HOT"]
        merged = source["commits"]["no-send-HOT"]
        merged.update(triggers=["HOT-IMMEDIATE"], reason="SEND", committed="2026-10-24T11:59:59.999999Z")
        refresh_checks(p)
        self.blocked(p, "TRIGGER_ORIGIN")
        # Moving the start back exposes a 1 µs breach that cannot be hidden by merging.
        source["events"]["HOT-IMMEDIATE"]["start"] = merged["committed"]
        refresh_checks(p)
        self.blocked(p, "DEADLINE_EXCEEDED")
        p = fixture()
        source = body(p, "TRIGGERS")["profiles"]["HOT"]
        source["commits"]["no-send-HOT"].update(triggers=["HOT-IMMEDIATE"], reason="SEND",
                                                  committed="2026-10-24T12:00:01Z")
        body(p, "TIMING")["profiles"]["HOT"]["window"]["until"] = "2026-10-24T12:00:02Z"
        refresh_checks(p)
        self.blocked(p, "WRITE_NOT_PROVEN")
        p = fixture()
        due = body(p, "TRIGGERS")["profiles"]["HOT"]["commits"]["commit-HOT-DUE"]["due"]
        due["HOT-DUE"] = "2026-10-24T11:59:58Z"
        refresh_checks(p)
        self.blocked(p, "ORIGINAL_DUE")
        due.clear()
        refresh_checks(p)
        self.blocked(p, "ORIGINAL_DUE")

    def test_extra_triggers_and_ledger_clock(self):
        p = fixture()
        # A trigger outside the mandatory subset is still checked.
        for coverage in (body(p, "D3")["coverage"]["HOT"], body(p, "C4")["targets"]["HOT"]["coverage"]):
            coverage.pop("STOP")
        body(p, "TIMING")["profiles"]["HOT"]["events"]["HOT-STOP"]["sender-2"]["uncertaintyUs"] += 1
        refresh_checks(p)
        self.blocked(p, "DEADLINE_EXCEEDED")
        p = fixture()
        get(p, "TRIGGERS")["at"] = "2026-10-24T12:00:00Z"
        chosen = body(p, "TRIGGERS")["profiles"]["HOT"]["commits"]["no-send-HOT"]
        chosen["committed"] = "2026-10-24T12:00:00.000001Z"
        refresh_checks(p)
        self.blocked(p, "COMMIT_CLOCK")

    def test_load_inventory_and_tail(self):
        for profile in sorted(check.PROFILES):
            for rule in sorted(check.RULES):
                p=fixture()
                timing=body(p,"TIMING")["profiles"][profile]["events"][profile+"-"+rule]
                next(iter(timing.values()))["uncertaintyUs"]=500091 if rule=="DUE" else 91
                self.blocked(p,"DEADLINE_EXCEEDED")
        p=fixture();body(p,"TIMING")["profiles"]["HOT"]["events"]["HOT-STOP"].popitem();self.blocked(p,"MISSING_SENDER")
        p=fixture();del body(p,"TIMING")["profiles"]["MIXED"]["events"]["MIXED-IMMEDIATE"];self.blocked(p,"MISSING_MEASUREMENT")
        p=fixture();body(p,"TRIGGERS")["profiles"]["HOT"]["commits"].popitem();self.blocked(p,"COMMIT_INVENTORY")
        p=fixture();body(p,"TIMING")["profiles"]["HOT"]["workers"]=1;self.blocked(p,"BELOW_APPROVED_LOAD")
        p=fixture();body(p,"TIMING")["profiles"]["RECOVERY"]["anomalies"]=["duplicate"];self.blocked(p,"UNRESOLVED_LOAD_EXCEPTION")
        p=fixture();body(p,"TIMING")["profiles"]["RECOVERY"]["balances"]["USD"]["credit"]="1.19";self.blocked(p,"UNBALANCED")
        p=fixture();body(p,"TIMING")["isolation"]="cluster-A";body(p,"C3")["isolation"]="cluster-A";self.blocked(p,"SHADOW_CONTAMINATION")

    def test_real_packages_must_match(self):
        p=fixture("T48","SAME");p["venues"].pop("T66");self.blocked(p,"VENUE_PHASES")
        p=fixture();p["venues"]["T46"]["candidate"]="d"*40;self.blocked(p,"SCOPE")
        p=fixture();p["venues"]["T47"]["entity"]="other";self.blocked(p,"VENUE_ENTITY")
        p=fixture();body(p["venues"]["T47"],"T43")["reference"]="unrelated";self.blocked(p,"TASK_REFERENCE_DRIFT")
        p=fixture();drop(p["venues"]["T47"],"D3");self.blocked(p)
        p=fixture();drop(p["venues"]["T46"],"D1");self.blocked(p)
        p=fixture();get(p["venues"]["T46"],"E1")["source"]="SANDBOX";self.blocked(p,"SOURCE")
        p=fixture("T48","SAME")
        item=next(r for r in p["venues"]["T66"]["records"] if r["kind"]=="FEED")
        item["actor"]="other";self.blocked(p,"VENUE_PROOF_DRIFT")
        p=fixture("T66");p["initial"]["candidate"]="f"*40;self.blocked(p,"INITIAL_RELEASE")
        p=fixture("T66");p["initial"]["T49"]["reference"]="unverified"
        body(p,"PREVIOUS")["initialDigest"]=sha(p["initial"])
        self.blocked(p,"TASK_REFERENCE_DRIFT")
        p=fixture("T66");body(p["venues"]["T66"],"T49")["candidate"]=BUILD;self.blocked(p,"INITIAL_CANDIDATE")

    def test_release_window_and_later_recap(self):
        for stage in ("T48","D5","OPENING"):
            p=fixture("PRE_RELEASE");drop(p,stage);self.blocked(p,now=ev.stamp(DEPLOY))
        p=fixture("PRE_RELEASE")
        self.blocked(p,"OUTSIDE_D5",now=ev.stamp(body(p,"D5")["until"]))
        self.blocked(p,"OUTSIDE_D5",now=ev.stamp("2026-11-12T12:55:00Z"))
        for stage in ("DAY.1","DAY.4","BACKOUT","SUSPEND","REVIEW","CHECK.ON_CALL"):
            p=fixture("T49");drop(p,stage);self.blocked(p)
        p=fixture("T49");get(p,"D5")["actor"]="other";self.blocked(p,"D5_SCOPE")
        p=fixture("T49");body(p,"OPENING")["balances"]["vault"]["USD"]="9999.99";self.blocked(p,"OPENING_MISMATCH")
        p=fixture("T49");body(p,"DEPLOY")["clients"]=["unauthorized"];self.blocked(p,"UNAUTHORIZED_LAUNCH")
        p=fixture("T49");body(p,"DEPLOY")["artifact"]=sha("wrong build");self.blocked(p,"UNAUTHORIZED_LAUNCH")
        p=fixture("T49");body(p,"DAY.3")["start"]=body(p,"DAY.2")["start"];self.blocked(p,"POST_LAUNCH_DAY")
        p=fixture("T49");body(p,"REVIEW")["disposition"]="RAISE_LIMIT";self.blocked(p,"NO_SCALE_UP")
        p=fixture("T48");body(p,"CHECK.RECONCILIATION")["packet"]=sha("old");self.blocked(p,"LAUNCH_CHECK")

    def test_post_launch_asset_scope_and_precision(self):
        p = fixture("PRE_RELEASE")
        # Signing both sides of an incomplete opening still omits live JPY.
        for name in ("D5", "OPENING"):
            body(p, name)["balances"]["fx"].pop("JPY")
        self.blocked(p, "OPENING_ASSET_SCOPE", now=ev.stamp(DEPLOY))
        p = fixture("T49")
        for i in range(1, 6):
            row = body(p, f"DAY.{i}")["balances"]
            row.pop("JPY")
            row.pop("EUR")
        self.blocked(p, "ASSET_SCOPE")
        p = fixture("T49", "SAME")
        # D5 covers an additional ledger currency, including a zero balance.
        for name in ("D5", "OPENING"):
            body(p, name)["balances"]["bank"] = {"HKD": "0.00"}
        self.blocked(p, "ASSET_SCOPE")
        for i in range(1, 6):
            body(p, f"DAY.{i}")["balances"]["HKD"] = dict(debit="0", credit="0.00")
        self.assertEqual(inspect(p)["postLaunchDays"], 5)
        body(p, "DAY.5")["balances"].pop("JPY")
        self.blocked(p, "ASSET_SCOPE")
        for account, unit, value in (("vault", "USD", "0.001"), ("fx", "JPY", "1.0")):
            with self.subTest(unit=unit):
                p = fixture("PRE_RELEASE")
                for name in ("D5", "OPENING"):
                    body(p, name)["balances"][account][unit] = value
                self.blocked(p, "PRECISION", now=ev.stamp(DEPLOY))
                p = fixture("T49")
                body(p, "DAY.2")["balances"][unit] = dict(debit=value, credit=value)
                self.blocked(p, "PRECISION")
        p = fixture("T49")
        body(p, "DAY.3")["balances"]["EUR"]["credit"] = "9.001"
        self.blocked(p, "PRECISION")
        # A correct D5 and daily roster cannot repair an omitted C4 currency.
        p = fixture("T49")
        body(p, "TIMING")["profiles"]["HOT"]["balances"].pop("USDT")
        refresh_checks(p)
        self.blocked(p, "ASSET_SCOPE")

    def test_authority_market_scope_and_testnet_order(self):
        for phase in ("T42", "T66"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                body(p,"C1")["instruments"] = ["ETH/USDT"]
                self.blocked(p, "C1_SCOPE")
        p = fixture("T42")
        body(p,"A2")["markets"] = []
        self.blocked(p, "MISSING_ROWS")
        p = fixture("T42")
        body(p,"A2")["fiat"][0]["fx"] = "USD/EUR"
        self.blocked(p, "A2_FX")
        p = fixture("T42")
        get(p,"CASE.S15")["at"] = T0
        self.blocked(p, "PREREQUISITE_ORDER")

    def test_shared_authority_and_manifest_clock(self):
        for phase, site in (("T48","BINANCE"), ("T66","KRAKEN")):
            with self.subTest(phase=phase):
                p = fixture(phase)
                body(p, "C1")["testnet"] = "account-" + site
                refresh_checks(p)
                self.blocked(p, "LIVE_ACCOUNT_REUSE")
        p = fixture("T48","SAME")
        get(p["venues"]["T46"],"A2")["id"] = "another-approval"
        refresh_checks(p)
        self.blocked(p, "A2_DRIFT")
        for phase in ("T48","T66"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                day = get(p, "C4")["at"][:10]
                get(p, "TRIGGERS")["at"] = day+"T12:00:00Z"
                body(p, "TRIGGERS")["profiles"]["HOT"]["events"]["HOT-STOP"]["start"] = day+"T12:00:00.000001Z"
                refresh_checks(p)
                self.blocked(p, "TRIGGER_CLOCK")
        p = fixture("T48")
        get(p,"CLOUD")["at"] = T0
        refresh_checks(p)
        self.blocked(p, "PREREQUISITE_ORDER")

    def test_release_recap_uses_signed_business_cut(self):
        # Deploy at 09:00 local before, exactly on or after the signed cut.
        for cut, first in ((10,12), (9,13), (8,13)):
            with self.subTest(cut=cut):
                p = fixture("T49")
                days = p["venues"]["T47"]
                days["records"] = [r for r in days["records"] if r["kind"] not in ev.DAY_RECORDS]
                venue.days(days, hour=cut)
                refresh_checks(p)
                self.blocked(p, "POST_LAUNCH_DAY")
                for n in range(5):
                    start = datetime(2026,11,first+n,cut+5)
                    end = (start+timedelta(days=1)).isoformat()+"Z"
                    name = "DAY."+str(n+1)
                    get(p,name)["at"] = end
                    body(p,name).update(day=start.date().isoformat(), start=start.isoformat()+"Z", end=end)
                self.assertEqual(inspect(p)["postLaunchDays"], 5)
                body(p,"DAY.2")["end"] = body(p,"DAY.2")["start"]
                self.blocked(p, "POST_LAUNCH_DAY")

    def test_isolation_series_binding(self):
        for field, bad, reason in (
            ("account", sha("account-BINANCE"), "LIVE_ACCOUNT_REUSE"),
            ("account", sha("local"), "S16_SERIES"),
            ("key", sha("k2"), "S16_SERIES"),
            ("egress", sha("sandbox"), "S16_SERIES"),
            ("key", sha("unknown"), "S16_BINDING"),
            ("egress", sha("foreign-network"), "S16_BINDING"),
            ("source", "SIM", "S16_SERIES"),
            ("production", True, "S16_SERIES"),
            ("thirdVenue", True, "S16_SERIES"),
            ("at", 1, "S16_SERIES"),
        ):
            with self.subTest(field=field,reason=reason):
                p = fixture("T48","SAME")
                series = body(p, "CLOUD")["series"]
                series[2][field] = bad
                body(p,"CASE.S16")["runs"]["base"]["trace"] = sha(series)
                refresh_checks(p)
                self.blocked(p, reason)
        for mutate, reason in (
            (lambda rows: rows.pop(), "S16_SERIES"),
            (lambda rows: rows.reverse(), "S16_SERIES"),
            (lambda rows: rows[2].update(infra_probe.local_report()["localBatch"]), "S16_SERIES"),
            (lambda rows: rows[2].update(at=rows[2]["at"]+1), "S16_CLOCK"),
            (lambda rows: rows[1].update(at=rows[1]["at"]+1), "S16_CLOCK"),
            (lambda rows: rows[1].update(account=sha("unrelated")), "S16_BINDING"),
            (lambda rows: rows[0].update(key=sha("another-key")), "S16_BINDING"),
            (lambda rows: rows[0].update(egress=sha("another-loopback")), "S16_TRACE"),
            (lambda rows: [row.update(candidate="b"*40) for row in rows], "S16_CANDIDATE"),
        ):
            with self.subTest(reason=reason):
                p = fixture("T48")
                mutate(body(p, "CLOUD")["series"])
                refresh_checks(p)
                self.blocked(p, reason)

    def test_missing_isolation_provenance(self):
        # A signed CASE.S16 alone does not establish the three separate runs.
        for phase in ("T48","PRE_RELEASE","T49"):
            with self.subTest(phase=phase):
                p = fixture(phase)
                body(p, "CLOUD").pop("series", None)
                refresh_checks(p)
                self.blocked(p, "FIELDS", now=ev.stamp(DEPLOY) if phase=="PRE_RELEASE" else NOW)

    def test_split_requires_original_first_venue_roster(self):
        p = fixture("T66")
        # Exchange the roles of the two non-Binance venues only in the
        # new candidate, keeping the previously reviewed launch intact.
        original = p["initial"]
        swap = json.dumps(p).replace("BITSTAMP","TEMP").replace("KRAKEN","BITSTAMP").replace("TEMP","KRAKEN")
        changed = json.loads(swap)
        changed["initial"] = original
        self.blocked(changed, "INITIAL_VENUES")

    def test_split_requires_linked_d5_scope(self):
        p = fixture("T66")
        p["initial"].pop("D5", None)
        self.blocked(p, "FIELDS")
        for key in ("venues","authorized","batch","after","alias"):
            with self.subTest(key=key):
                p = fixture("T66")
                ref = p["initial"]
                wanted = "INITIAL_VENUES"
                if key == "venues":
                    ref["venues"].append("KRAKEN")
                elif key == "authorized":
                    ref["D5"]["venues"].remove("BITSTAMP")
                elif key == "batch":
                    ref["batch"] = "SAME"
                    wanted = "INITIAL_SCOPE"
                elif key == "after":
                    ref["D5"]["at"] = "2026-10-29T00:00:00Z"
                    wanted = "INITIAL_ORDER"
                else:
                    ref["D5"]["reference"] = ref["T46"]["reference"]
                    wanted = "INITIAL_ORDER"
                body(p,"PREVIOUS")["initialDigest"] = sha(ref)
                self.blocked(p, wanted)
        p = fixture("T66")
        p["initial"]["D5"]["reference"] = "replaced"
        self.blocked(p, "INITIAL_REFERENCE_DRIFT")

    def test_cli_does_not_dump_input(self):
        p=fixture("T42")
        with tempfile.TemporaryDirectory() as root:
            raw,idx=Path(root)/"input",Path(root)/"index"
            raw.write_text(json.dumps(p)); idx.write_text(json.dumps(witnesses(p)))
            flags=[str(raw),"--candidate",BUILD,"--batch","SPLIT","--phase","T42","--trusted-index",str(idx)]
            def call():
                with redirect_stdout(StringIO()) as out:
                    code=gate.main(flags,clock=lambda:NOW)
                self.assertNotIn("approved-",out.getvalue())
                return code,json.loads(out.getvalue())
            self.assertEqual(call()[0],0)
            for data in ('{"sensitive":1,"sensitive":2}','{"infinite":NaN}','{"value":0.1}','{}'):
                raw.write_text(data)
                code,result=call()
                self.assertEqual(code,1)
                self.assertEqual(result["status"],"BLOCKED")
                self.assertFalse(result["canRelease"])

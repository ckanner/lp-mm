#!/usr/bin/env python3
"""T44 本机 PG19 混合负载及故障证据。需要 LPMM_TEST_PG_BIN。可用 --with-faults 另跑 F01～F17。"""
import argparse
from collections import Counter, defaultdict
from decimal import Decimal
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

NS = 1_000_000_000
MERGE_NS = 200_000_000  # Local fixture only. Both acceptance limits remain one second.
# Local delays mirror pressure_faults_test.go. F15 and F16 keep their own bounds.
SUBMIT_SLOT_NS = 150_000_000
INITIAL_RETRY_NS = 1_100_000_000
TEST = "TestPressureReplay"
MANAGED_TEST = "TestPressureManagedReplay"
ROOT = Path(__file__).resolve().parents[1]
PARAMS = {"seed": (44, 1, 2**31 - 1), "rounds": (1, 1, 3), "workers": (3, 2, 5), "quotes": (5, 1, 20)}
ATTEMPTS = {1: ["NO_EXECUTABLE_ROUTE"], 2: ["SUBMIT_LIMIT", "QUERY_LIMIT"], 3: ["PARTIAL"], 4: ["HALTED"], 5: ["HALTED"]}
FIELDS = {
    "managed": "migration venue_tables position_tables policy proofs bindings denials account_reads",
    "refresh": "start_ns done_ns started_utc_ns completed_utc_ns prior available frozen asset denials revision",
    "resume": "revision active required captured_utc_ns verified_utc_ns until_utc_ns start_ns done_ns",
    "inventory": "round cut asset ledger available statement observed_utc_ns expires_utc_ns at_utc_ns start_ns done_ns",
    "run": "origin_utc_ns seed rounds workers quotes go os arch cpus pg merge_ns",
    "sample": "phase start_ns done_ns pg_utc_ns cpu_ns heap_bytes pg_bytes clients lock_waiters pending oldest_utc_ns",
    "quote": "group id pair start_ns done_ns quote outcome",
    "trade": "group id client quote pair start_ns done_ns fill amount qty price commit_low_ns commit_high_ns filled_utc_ns outcome sql_calls sql_ns budget_ns risk_ns longest_sql_ns samples locks io quote_blockers",
    "plan": "group client node pair mode qty wake_utc_ns excess_utc_ns ready_ns merged start_ns swept_ns reserve_ns reserved_ns done_ns",
    "wire": "group client start_ns claim_ns claimed_ns checked_ns connected_ns reused wire_ns done_ns writes",
    "settle": "group client start_ns done_ns state filled fills duplicate",
    "attempt": "group client outcome start_ns done_ns writes",
    "halt": "round id revision required stalled queued_ns start_ns committed_ns done_ns accepted_utc_ns writes",
    "restart": "group client start_ns stopped_ns restored_ns done_ns waiting rolled_back preserved retry_utc_ns writes",
    "fence": "id group revision required start_ns committed_ns done_ns accepted_utc_ns writes spot-1_utc_ns forced-1_utc_ns",
    "recon": "round cut trades receipts budgets hedges fills open unbalanced nonzero_positions used held journals checks findings posts reads throttled done_ns",
    "balance": "round cut asset debit credit",
}
MORE = {"SUBMIT_LIMIT": "until_utc_ns", "QUERY_LIMIT": "until_utc_ns", "PARTIAL": "filled pending", "HALTED": "node ack_utc_ns"}
TEXT = set("go os arch phase group id pair quote outcome client fill amount qty price node mode state filled preserved used held asset debit credit".split())


def check(value, why):
    if not value:
        raise ValueError(why)


def unique_fields(pairs):
    check(len(pairs) == len(dict(pairs)), "duplicate evidence key")
    return dict(pairs)


def validate(r):
    kind = r["kind"]
    extra = MORE.get(r.get("outcome"), "") if kind == "attempt" else ""
    fields = (FIELDS[kind] + " " + extra).split()
    check(set(r) == {"kind", *fields}, "unexpected or missing fields")
    for name in fields:
        v = r[name]
        if name in {"qty", "price", "amount", "filled", "preserved", "used", "held", "debit", "credit", "ledger", "available", "statement", "frozen", "prior"} or (
                name == "pending" and kind == "attempt"):
            check(type(v) is str and re.fullmatch(r"(?:0|[1-9][0-9]*)(?:[.][0-9]{1,18})?", v)
                  and len(v.replace(".", "")) <= 38, "invalid decimal")
        elif name in TEXT:
            check(isinstance(v, str) and re.fullmatch(r"[a-zA-Z0-9_./-]{0,64}", v), "invalid text")
        elif name == "required":
            check(v in (["forced-1", "spot-1"], ["spot-1", "forced-1"]), "missing halt node")
        elif name == "duplicate":
            check(v is True, "duplicate was not verified")
        else:
            check(type(v) is int and 0 <= v < 2**63, "invalid integer")
    if "start_ns" in r:
        check(r["start_ns"] <= r["done_ns"], "negative interval")


def decode_marker(output):
    match = re.fullmatch(r"\s*pressure_test\.go:\d+: P44 (.{1,900})", output.rstrip())
    check(match, "invalid pressure marker")
    return json.loads(match[1], object_pairs_hook=unique_fields)


def collect(events, code, managed=False):
    target = MANAGED_TEST if managed else TEST
    rows, status, problems = [], [], []
    for e in events:
        name, action = e.get("Test", ""), e["Action"]
        if action in {"skip", "fail", "build-fail"}:
            problems.append("Go failed or skipped")
        if name in {TEST, MANAGED_TEST} and name != target:
            problems.append("unexpected pressure profile")
        if name == target and action in {"run", "pass"} or not name and action == "pass":
            status.append((name, action))
        if name == target and action == "output" and "P44 " in e.get("Output", ""):
            try:
                check(status == [(target, "run")], "unscoped row")
                r = decode_marker(e["Output"])
                validate(r)
                rows.append(r)
            except (ValueError, KeyError, TypeError):
                problems.append("invalid pressure row")
    if code or status != [(target, "run"), (target, "pass"), ("", "pass")]:
        problems.append("missing successful Go test or package result")
    return rows, sorted(set(problems))


def stats(values):
    data = sorted(values)
    check(data, "empty distribution")
    return {"n": len(data), "max_ns": data[-1], **{
        f"p{q}_ns": data[(len(data) * q + 99) // 100 - 1] for q in (50, 95, 99)}}


def timing(key, low, high, end):
    check(0 <= low <= high <= end, "reversed clock bounds")
    lower, upper = end - high, end - low
    outcome = "WITHIN" if upper <= NS else "LATE" if lower > NS else "UNPROVEN"
    return {"id": key, "lower_ns": lower, "upper_ns": upper, "outcome": outcome}


def usage(rows, elapsed):
    times = sorted(r["done_ns"] for r in rows)
    i, peak = 0, 0
    for j, end in enumerate(times):
        while end - times[i] >= NS:
            i += 1
        peak = max(peak, j - i + 1)
    return {**stats(r["done_ns"] - r["start_ns"] for r in rows),
            "outcomes": dict(Counter(r["outcome"] for r in rows)), "peak_completed_1s": peak,
            "completed_per_s_x1000": len(rows) * NS * 1000 // elapsed}


def client_id(pair, group):
    digest = hashlib.sha256(b"issuer\0" + pair.encode() + b"\0" + group.encode()).hexdigest()
    return "H-" + digest[:34]


def pipeline(g, live, plan, wire, upper):
    # The bounds still start before the earliest COMMIT. SQL traces of the
    # customer transactions overlap other stages and are reported separately.
    first = min(t["commit_low_ns"] for t in live)
    ready = plan["ready_ns"]
    check(plan["merged"] in (1, 2) and
          (ready >= max(t["done_ns"] for t in live) if plan["merged"] == 2 else ready >= first + MERGE_NS),
          g + " invalid merge clock")
    check(wire["reused"] in (0, 1), g + " invalid connection flag")
    boundaries = [("commit", min(t["commit_high_ns"] for t in live)), ("merge", ready),
                  ("queue", plan["start_ns"]), ("sweep", plan["swept_ns"]), ("route_retry", plan["reserve_ns"]),
                  ("plan", plan["reserved_ns"]), ("verify", plan["done_ns"]), ("rate_wait", wire["start_ns"]),
                  ("sender_queue", wire["claim_ns"]), ("claim", wire["claimed_ns"]), ("gate", wire["checked_ns"]),
                  ("connection", wire["connected_ns"]), ("write", wire["wire_ns"])]
    stages = {}
    for name, end in boundaries:
        check(first <= end, g + " reversed " + name)
        stages[name], first = end - first, end
    check(sum(stages.values()) == upper, g + " incomplete timeline")
    return stages


def group_times(g, step, records, params, seen):
    pair, node, mode, price = ("ETH/USDT", "forced-1", "FORCED", "1001") if step == 5 else ("BTC/USDT", "spot-1", "NORMAL", "70070")
    client = client_id(pair, g)
    quotes = {r["id"]: r for r in records["quote"]}
    wanted = {f"{g}-q{i}" for i in range(2)}
    wanted.update(f"{g}-w{i}-{j}" for i in range(params["workers"]) for j in range(params["quotes"]))
    halted = {k for k, v in quotes.items() if v["outcome"] == "HALTED_IN_LOAD"}
    check(not halted or step in (4, 5) and all(k.startswith(g+"-w") and not quotes[k]["quote"] for k in halted), g + " wrong halt traffic")
    check({k for k, v in quotes.items() if v["outcome"] == "OK"} == wanted - halted and halted <= wanted, g + " quote loss")
    check(len(quotes) == len(records["quote"]) and all(r["pair"] == pair for r in quotes.values()), g + " duplicate quote")
    for k in wanted - halted:
        v = quotes[k]["quote"]
        check(re.fullmatch(r"Q[1-9][0-9]*", v) and v not in seen, g + " invalid quote identity")
        seen.add(v)

    trades = records["trade"]
    check({r["id"] for r in trades} == {f"{g}-t{i}" for i in range(3)} and len(trades) == 3, g + " trade loss")
    check(Counter(r["outcome"] for r in trades) == {"OK": 2, "REPLAY": 1}, g + " replay count")
    for r in trades:
        check(0 < r["sql_calls"] and 0 < r["longest_sql_ns"] <= r["sql_ns"] <= r["done_ns"] - r["start_ns"]
              and r["budget_ns"] + r["risk_ns"] <= r["sql_ns"] and r["locks"] + r["io"] <= r["samples"]
              and r["quote_blockers"] <= r["samples"] and r["sql_ns"] <= r["sql_calls"]*r["longest_sql_ns"], g + " invalid SQL diagnostics")
        i = 1 if r["id"].endswith("t1") else 0
        q = quotes[f"{g}-q{i}"]
        check(q["done_ns"] <= r["start_ns"] <= r["commit_low_ns"] <= r["commit_high_ns"] <= r["done_ns"], g + " commit interval")
        check(r["client"] == f"{g}-c{i}" and r["quote"] == q["quote"] and r["qty"] == "0.05" and r["pair"] == pair
              and r["price"] == price and r["amount"] == str((Decimal(price) * Decimal("0.05")).normalize()), g + " receipt")
    live = [r for r in trades if r["outcome"] == "OK"]
    replay, = [r for r in trades if r["outcome"] == "REPLAY"]
    check(replay["client"] == g + "-c0" and any(r["client"] == replay["client"] and r["fill"] == replay["fill"]
          and r["filled_utc_ns"] == replay["filled_utc_ns"] for r in live), g + " replay identity")
    for r in live:
        check(re.fullmatch(r"F[1-9][0-9]*", r["fill"]) and r["fill"] not in seen, g + " fill identity")
        seen.add(r["fill"])
    plan, = records["plan"]
    wire, = records["wire"]
    settled, = records["settle"]
    check(all(r["client"] == client for k in ("plan", "wire", "attempt", "settle", "restart") for r in records[k]), g + " changed venue identifier")
    check((plan["node"], plan["pair"], plan["mode"], plan["qty"]) == (node, pair, mode, "0.1"), g + " route")
    check(plan["excess_utc_ns"] == min(r["filled_utc_ns"] for r in live) > 0 and plan["wake_utc_ns"] >= plan["excess_utc_ns"], g + " reset exposure clock")
    check(max(r["done_ns"] for r in live) <= plan["done_ns"] <= wire["start_ns"] <= wire["wire_ns"] <= wire["done_ns"]
          <= settled["start_ns"] and wire["writes"] == 1, g + " wire")
    check(settled["filled"] == "0.1" and settled["state"] == "FILLED" and settled["fills"] == (2 if step == 3 else 1), g + " settlement")
    a = records["attempt"]
    check([r["outcome"] for r in a] == ATTEMPTS[step] and all(r["writes"] == 0 for r in a), g + " missing deferred attempts")
    check(len(records["restart"]) == len(records["fence"]) == int(step == 2), g + " crash proof")
    other = [r for r in quotes.values() if r["outcome"] not in {"OK","HALTED_IN_LOAD"}]
    if step == 1:
        check(max(r["done_ns"] for r in live) <= a[0]["start_ns"] <= a[0]["done_ns"] <= plan["done_ns"], g + " no-route clock")
    if step == 2:
        crash, = records["restart"]
        fence, = records["fence"]
        check(fence["id"] == "fence-" + g and fence["writes"] == 0 and
              crash["restored_ns"] <= fence["start_ns"] <= fence["committed_ns"] <= fence["done_ns"] <= a[1]["start_ns"],
              g + " missing authority fence")
        check(min(fence[n + "_utc_ns"] for n in fence["required"]) >= fence["accepted_utc_ns"] > 0, g + " missing fence ACK")
        check(plan["done_ns"] <= a[0]["start_ns"] <= a[0]["done_ns"] <= wire["start_ns"] and a[0]["until_utc_ns"] > plan["excess_utc_ns"], g + " quota")
        check(settled["start_ns"] <= crash["start_ns"] <= crash["stopped_ns"] <= crash["restored_ns"] <= a[1]["start_ns"]
              <= a[1]["done_ns"] <= crash["done_ns"] <= settled["done_ns"], g + " recovery timeline")
        check(crash["writes"] == 0 and crash["rolled_back"] == 1 and crash["preserved"] == "0.1" and
              crash["retry_utc_ns"] >= a[1]["until_utc_ns"] > a[0]["until_utc_ns"], g + " unsafe recovery")
        check(crash["waiting"] == params["workers"] and {r["id"] for r in other} == {f"{g}-lost-{i}" for i in range(params["workers"])}
              and all(r["outcome"] == "PRIMARY_LOST" and not r["quote"] and
                      settled["start_ns"] <= r["start_ns"] <= crash["start_ns"] <= r["done_ns"] <= crash["restored_ns"]
                      for r in other), g + " missing crash traffic")
    elif step == 4:
        check(len(other) == 1 and other[0]["outcome"] == "HALTED" and not other[0]["quote"], g + " halted traffic")
    else:
        check(not other, g + " unexpected rejects")
    if step == 3:
        check(a[0]["filled"] == "0.04" and a[0]["pending"] == "0.06" and settled["start_ns"] <= a[0]["start_ns"]
              <= a[0]["done_ns"] <= settled["done_ns"], g + " partial")
    per_fill = [timing(r["fill"], r["commit_low_ns"], r["commit_high_ns"], wire["wire_ns"]) for r in live]
    group = timing(g, min(r["commit_low_ns"] for r in live), min(r["commit_high_ns"] for r in live), wire["wire_ns"])
    group.update(client=client, pair=pair, fills=per_fill, stages_ns=pipeline(g, live, plan, wire, group["upper_ns"]))
    return group


def halt_time(i, h, groups):
    check(h["id"] == f"stop-{i}" and h["revision"] == 4 * i + 2 and h["writes"] == 0 and h["stalled"] == 2 and
          h["queued_ns"] <= h["start_ns"] <= h["committed_ns"] <= h["done_ns"] and h["accepted_utc_ns"] > 0, "halt command")
    nodes = []
    for step, node in ((4, "spot-1"), (5, "forced-1")):
        g = groups[f"r{i}-g{step}"]
        ack, = g["attempt"]
        for q in g["quote"]:
            if q["outcome"] == "HALTED":
                check(q["id"] == h["id"] and h["done_ns"] <= q["start_ns"]
                      and q["done_ns"] <= g["settle"][0]["start_ns"], "unrelated post-stop probe")
            if q["outcome"] == "HALTED_IN_LOAD":
                check(q["done_ns"] >= h["start_ns"], "unexpected halt before command")
            if q["start_ns"] >= h["committed_ns"]:
                check(q["outcome"] in {"HALTED_IN_LOAD","HALTED"}, "quote started after halt")
        check(ack["node"] == node and ack["ack_utc_ns"] >= h["accepted_utc_ns"] and ack["start_ns"] == h["start_ns"]
              and h["committed_ns"] <= ack["done_ns"] <= h["done_ns"], "missing node evidence")
        check(g["wire"][0]["done_ns"] <= h["queued_ns"] and h["done_ns"] <= g["settle"][0]["start_ns"], "halt did not fence both sends")
        nodes.append(timing(node, h["start_ns"], h["start_ns"], ack["done_ns"]))
    return {**timing(h["id"], h["start_ns"], h["start_ns"], h["done_ns"]), "nodes": nodes, "phase":"congested"}


def reconciliation(i, cut, r, balances, used):
    recovery = cut % 2
    orders = 5*i - 3*recovery
    fills = 6*i - 4*recovery
    expected = dict(trades=2*orders, receipts=2*orders, budgets=2*orders, hedges=orders, posts=orders,
                    reads=22*i-12*recovery, fills=fills, journals=6+2*orders+fills, throttled=i, open=0,
                    checks=12, findings=0, unbalanced=0, nonzero_positions=0, held="0")
    check(all(r[k] == v for k, v in expected.items()) and Decimal(r["used"]) == used, "ledger or quota mismatch")
    expected_balance = {"BTC": Decimal(12)+i*Decimal("0.8")-recovery*Decimal("0.4"),
                        "ETH": Decimal(12)+(i-recovery)*Decimal("0.2"),
                        "USDT": Decimal(1200000)+used+i*28100-recovery*14100}
    check(len(balances) == 3 and {b["asset"] for b in balances} == set(expected_balance), "missing currency")
    for b in balances:
        check(b["credit"] == b["debit"] and Decimal(b["credit"]) == expected_balance[b["asset"]], "currency imbalance")


def clock_evidence(rows, origin, groups, by_phase):
    # Single-host drill only. The latency decision uses monotonic timestamps.
    # Reject a stale primary sample, an ACK from another run or a write before
    # quota expiry. PostgreSQL timestamptz is expressed in whole microseconds.
    check(origin > 0, "missing clock origin")

    def inside(value, start, end):
        check(start-1_000 <= value-origin <= end+1_000, "clock outside measured operation")

    for row in rows:
        kind = row["kind"]
        if kind == "sample":
            inside(row["pg_utc_ns"], row["start_ns"], row["done_ns"])
        elif kind == "refresh":
            inside(row["started_utc_ns"], row["start_ns"], row["done_ns"])
            inside(row["completed_utc_ns"], row["start_ns"], row["done_ns"])
            check(row["started_utc_ns"] <= row["completed_utc_ns"], "backwards observation")
        elif kind == "inventory":
            inside(row["at_utc_ns"], row["start_ns"], row["done_ns"])
            check(0 < row["observed_utc_ns"] <= origin <= row["at_utc_ns"] < row["expires_utc_ns"],
                  "unverified inventory observation")
        elif kind == "resume":
            inside(row["captured_utc_ns"], row["start_ns"], row["done_ns"])
            inside(row["verified_utc_ns"], row["start_ns"], row["done_ns"])
            check(row["captured_utc_ns"] <= row["verified_utc_ns"] <= origin + row["done_ns"]+1_000
                  < row["until_utc_ns"], "invalid recovery verification interval")
        elif kind == "trade" and row["outcome"] == "OK":
            inside(row["filled_utc_ns"], row["start_ns"], row["commit_high_ns"])
        elif kind in {"halt", "fence"}:
            inside(row["accepted_utc_ns"], row["start_ns"], row["committed_ns"])
            if kind == "fence":
                for sender in row["required"]:
                    inside(row[sender+"_utc_ns"], row["start_ns"], row["done_ns"])
        elif kind == "attempt" and row["outcome"] == "HALTED":
            inside(row["ack_utc_ns"], row["start_ns"], row["done_ns"])
        elif kind == "restart":
            _, query = groups[row["group"]]["attempt"]
            inside(row["retry_utc_ns"], query["done_ns"], row["done_ns"])
        elif kind == "attempt" and row["outcome"] == "SUBMIT_LIMIT":
            # The send slot is occupied after planning and before the first
            # dispatch. The next dispatch starts only after it has expired.
            plan, = groups[row["group"]]["plan"]
            wire, = groups[row["group"]]["wire"]
            inside(row["until_utc_ns"] - SUBMIT_SLOT_NS, plan["done_ns"], row["start_ns"])
            inside(row["until_utc_ns"], row["start_ns"], wire["start_ns"])
            check(row["until_utc_ns"] <= origin+wire["wire_ns"], "wire before quota expiry")
        elif kind == "attempt" and row["outcome"] == "QUERY_LIMIT":
            # FinishProbe sets next_us in the failed probe transaction.
            # The pending observer runs after commit, before the next probe.
            pending = by_phase["limited-" + row["group"]]
            inside(row["until_utc_ns"] - INITIAL_RETRY_NS, row["start_ns"], pending["start_ns"])


def check_profile_proof(records, count, managed):
    if not managed:
        check(not records, "unexpected managed evidence")
        return
    expected = dict(kind="managed", migration=36, venue_tables=7, position_tables=2, policy=1,
                    proofs=2*count, bindings=3, denials=2, account_reads=1)
    check(records == [expected], "missing or unexpected policy verification")
    validate(records[0])  # Reject bool/float values equal to integers under Python equality.


def check_managed(kinds, groups, count, managed, by_phase):
    check_profile_proof(kinds["managed"], count, managed)
    if not managed:
        check(not any(kinds[k] for k in ("inventory","resume","refresh")), "unexpected managed evidence")
        return
    check(len(kinds["resume"]) == 2*count and len(kinds["inventory"]) == 6*count, "incomplete managed proof")
    prior = by_phase["before"]["done_ns"]
    for sequence in range(1, 2*count+1):
        approved, = [r for r in kinds["resume"] if r["revision"] == 2*sequence]
        check(approved["active"] == approved["revision"]+1 and approved["start_ns"] >= prior, "invalid resume revision")
        i = (sequence+1)//2
        recovery = sequence%2
        first = groups[f"r{i}-g{1 if recovery else 3}"]
        last = groups[f"r{i}-g{2 if recovery else 5}"]
        check(approved["done_ns"] <= min(q["start_ns"] for q in first["quote"]), "quote before resume")
        cut, = [r for r in kinds["recon"] if r["cut"] == sequence]
        received = {"BTC": Decimal(10)+Decimal("0.4")*i-Decimal("0.2")*recovery,
                    "ETH": Decimal(10)+Decimal("0.1")*(i-recovery),
                    "USDT":Decimal(1_000_000)-28_100*i+14_100*recovery}
        for asset, booked in received.items():
            row, = [r for r in kinds["inventory"] if r["cut"]==sequence and r["asset"]==asset]
            check(last["settle"][0]["done_ns"] <= row["start_ns"] <= row["done_ns"] <= cut["done_ns"],
                  "inventory outside reconciliation cut")
            check(row["ledger"] == row["statement"] and Decimal(row["ledger"])==booked and
                  Decimal(row["available"])==(booked if asset=="USDT" else Decimal(10)),
                  "ledger, statement or spendable quantity mismatch")
        prior = cut["done_ns"]
    snapshots = kinds["refresh"]
    check(len(snapshots)==2 and {r["asset"] for r in snapshots}=={"BTC","ETH"} and
          len({(r["start_ns"],r["started_utc_ns"],r["completed_utc_ns"]) for r in snapshots})==1,
          "missing or inconsistent account refresh")
    for r in snapshots:
        check(prior <= r["start_ns"] and r["done_ns"] <= by_phase["after"]["start_ns"],
              "account refresh outside managed run")
        check(r["denials"]==3 and r["revision"]==2 and r["prior"]=="10" and r["frozen"]=="0"
              and Decimal(r["available"])==received[r["asset"]], "unverified inventory credit")


def worker_clocks(groups, rounds, params):
    """Reconstruct each connection's call order, independent of event output order."""
    for i in rounds:
        for steps in ((1,), (2,), (3,), (4, 5)):
            names = [f"r{i}-g{step}" for step in steps]
            quotes = {q["id"]: q for name in names for q in groups[name]["quote"]}
            for worker in range(params["workers"]):
                previous = 0
                for index in range(params["quotes"]):
                    for name in names:
                        current = quotes[f"{name}-w{worker}-{index}"]
                        check(previous <= current["start_ns"], "overlapping worker quotes")
                        previous = current["done_ns"]


def sample_clocks(groups, by_phase, cuts, rounds):
    """Mirror burst, observe, settle and reconcile order in the Go fixture."""
    previous = by_phase["before"]["done_ns"]
    for i in rounds:
        for step in range(1, 6):
            name = f"r{i}-g{step}"
            g, sample = groups[name], by_phase[name]
            check(min(q["start_ns"] for q in g["quote"]) >= previous, "burst before prior cut")
            # burst() joins all quote workers before observe(). Groups 4 and 5
            # share that join, while the separate fault probes use other IDs.
            cutoff = sample["start_ns"]
            if step == 5:
                # Sends are returned in group order. observe(5) follows settle(4).
                first = f"r{i}-g4"
                check(groups[first]["settle"][0]["done_ns"] <= sample["start_ns"],
                      "group 5 sampled before group 4 settled")
                cutoff = by_phase[first]["start_ns"]
            check(all(q["done_ns"] <= cutoff for q in g["quote"] if q["id"].startswith(name + "-w")),
                  "worker quote after burst")
            check(g["wire"][0]["done_ns"] <= sample["start_ns"]
                  and sample["done_ns"] <= g["settle"][0]["start_ns"], "sample outside dispatch")
            if step == 2:
                blocked, limited = by_phase["blocked-"+name], by_phase["limited-"+name]
                lost = [q["start_ns"] for q in g["quote"] if q["outcome"] == "PRIMARY_LOST"]
                check(max(lost) <= blocked["start_ns"] and blocked["done_ns"] <= g["restart"][0]["start_ns"],
                      "contention outside blocked requests")
                query = g["attempt"][1]
                check(query["start_ns"] <= limited["start_ns"] and limited["done_ns"] <= query["done_ns"],
                      "pending sample outside limited query")
            # Steps 4 and 5 are parallel bursts. Neither may precede step 3.
            if step in (1, 3):
                previous = g["settle"][0]["done_ns"]
            elif step in (2, 5):
                previous = cuts[2*i - int(step == 2)]
    check(previous <= by_phase["after"]["start_ns"], "final sample before reconciliation")


def report(rows, params, managed=False):
    check(set(params)==set(PARAMS) and all(type(params[k]) is int and lo<=params[k]<=hi
          for k,(_,lo,hi) in PARAMS.items()), "invalid bounded workload")
    groups = defaultdict(lambda: defaultdict(list))
    kinds = defaultdict(list)
    rounds = range(1, params["rounds"] + 1)
    phases = {"before", "after"}
    for r in rows:
        validate(r)
        kinds[r["kind"]].append(r)
        if "group" in r:
            groups[r["group"]][r["kind"]].append(r)
        if "round" in r:
            check(r["round"] in rounds, "foreign round")
            if "cut" in r:
                check(r["cut"] in (2*r["round"] - 1, 2*r["round"]), "foreign statement cut")
    run, = kinds["run"]
    check(all(run[k] == v for k,v in params.items()) and run["pg"] == 190000 and run["cpus"] > 0 and run["merge_ns"] == MERGE_NS, "workload mismatch")
    check(set(groups) == {f"r{i}-g{j}" for i in rounds for j in range(1, 6)}, "missing or unexpected group")
    samples = kinds["sample"]
    by_phase = {r["phase"]: r for r in samples}
    clock_evidence(rows, run["origin_utc_ns"], groups, by_phase)
    check_managed(kinds, groups, params["rounds"], managed, by_phase)
    seen, used = set(), Decimal(0)
    f15, f16 = [], []
    for i in rounds:
        for step in range(1, 6):
            name = f"r{i}-g{step}"
            phases.add(name)
            f16.append(group_times(name, step, groups[name], params, seen))
            used += sum(Decimal(t["amount"]) for t in groups[name]["trade"] if t["outcome"] == "OK")
            if step in (2, 5):
                cut = 2*i - int(step == 2)
                c, = [r for r in kinds["recon"] if r["cut"] == cut]
                reconciliation(i, cut, c, [b for b in kinds["balance"] if b["cut"] == cut], used)
                check(max(groups[f"r{i}-g{j}"]["settle"][0]["done_ns"] for j in range(1,step+1)) <= c["done_ns"], "premature reconciliation")
                if step == 2:
                    check(c["done_ns"] <= min(q["start_ns"] for q in groups[f"r{i}-g3"]["quote"]), "resumed before reconciliation")
        phases.update({f"blocked-r{i}-g2", f"limited-r{i}-g2"})
        h, = [r for r in kinds["halt"] if r["round"] == i]
        fence, = groups[f"r{i}-g2"]["fence"]
        check(fence["revision"] == 4*i, "wrong writer epoch")
        f15.append({**timing(fence["id"], fence["start_ns"], fence["start_ns"], fence["done_ns"]), "phase":"restart"})
        f15.append(halt_time(i, h, groups))

    check(len(samples) == len(phases) and set(by_phase) == phases
          and samples[0]["phase"] == "before" and samples[-1]["phase"] == "after", "sampling gaps")
    sample_clocks(groups, by_phase, {c["cut"]: c["done_ns"] for c in kinds["recon"]}, rounds)
    worker_clocks(groups, rounds, params)
    for s in samples:
        check(min(s["heap_bytes"], s["pg_bytes"], s["clients"]) > 0 and s["pg_utc_ns"] >= s["oldest_utc_ns"]
              and bool(s["pending"]) == bool(s["oldest_utc_ns"]), "invalid resource sample")
        if s["phase"].startswith("blocked-"):
            check(s["lock_waiters"] >= params["workers"] + 1, "load did not contend")
        if s["phase"].startswith("limited-"):
            check(s["pending"] == 1, "lost queue during throttle")
    elapsed = samples[-1]["done_ns"]
    check(elapsed >= max(r.get("done_ns", 0) for r in rows) > 0 and samples[-1]["cpu_ns"] >= samples[0]["cpu_ns"], "bad sample clock")
    resources = {key: max(s[key] for s in samples) for key in ("clients", "lock_waiters", "heap_bytes", "pg_bytes", "pending")}
    resources["oldest_pending_ns"] = max((s["pg_utc_ns"] - s["oldest_utc_ns"] for s in samples if s["pending"]), default=0)
    resources["test_process_cpu_ns"] = samples[-1]["cpu_ns"] - samples[0]["cpu_ns"]
    resources["pg_growth_bytes"] = samples[-1]["pg_bytes"] - samples[0]["pg_bytes"]
    resources["pg_clock_offset_bounds_ns"] = [[s["pg_utc_ns"]-run["origin_utc_ns"]-s[k] for k in ("done_ns", "start_ns")] for s in samples]

    attempts = kinds["attempt"]
    by_rule = {"F15": f15, "F16": f16}
    late = {key: [e["id"] for e in series if e["outcome"] == "LATE"] for key,series in by_rule.items()}
    uncertain = {key: [e["id"] for e in series if e["outcome"] == "UNPROVEN"] for key,series in by_rule.items()}
    return {"elapsed_ns": elapsed, "nearest_rank": True, "resources_sampled": resources,
            "quote": usage(kinds["quote"], elapsed), "trade": usage(kinds["trade"], elapsed),
            "submit": usage([{**r, "done_ns":r["wire_ns"], "outcome":"SENT"} for r in kinds["wire"]], elapsed),
            "attempts_without_write": dict(Counter(r["outcome"] for r in attempts)),
            "recovery": stats(r["done_ns"] - r["start_ns"] for r in kinds["restart"]),
            "timelines": by_rule, "timeout_ids": late, "unproven_ids": uncertain,
            "stage_bounds": {k: stats(g["stages_ns"][k] for g in f16) for k in f16[0]["stages_ns"]},
            "customer_sql": {k: stats(t[k] for t in kinds["trade"]) for k in ("sql_ns","budget_ns","risk_ns","longest_sql_ns")},
            "observations": {k: sum(t[k] for t in kinds["trade"]) for k in ("samples","locks","io","quote_blockers")},
            "bounds": {k: stats(r["upper_ns"] for r in values) for k,values in by_rule.items()},
            "within_local_bounds": not any(late.values()) and not any(uncertain.values())}


def summarize(events, code, params, managed=False):
    rows, invalid = collect(events, code, managed)
    result = {"schema": "lpmm.pressure.v1", "scope": "local_pg19_loopback_only", "params": params,
              "profile":"managed_00036" if managed else "historical_replay",
              "acceptance": {"C4":"UNSIGNED", "D3":"UNSIGNED", "T43":"NOT_MEASURED", "release":False},
              "clock":"same-process monotonic ns, UTC metadata only",
              "basis":{"F15":"authorized storage call to complete durable ACK proof",
                       "F16":"earliest surviving customer COMMIT bounds to HTTP WroteRequest",
                       "stages":"additive F16 upper bound, customer SQL durations overlap it and are separate",
                       "samples":"10 ms PG observer snapshots of customer activity, not measured lock durations",
                       "merge":"up to two distinct committed fills or 200 ms from first COMMIT lower bound",
                       "load":"bounded burst, direct connections, race instrumentation, one disposable primary, no WAN"},
              "events":rows, "invalid":invalid}
    try:
        result["summary"] = report(rows, params, managed)
    except (ValueError, KeyError, IndexError, TypeError, ArithmeticError) as err:
        invalid.append("invalid or incomplete proof: " + str(err)[:120])
    expected = {f"r{i}-g{j}" for i in range(1, params["rounds"]+1) for j in range(1,6)}
    result["missing"] = {k:sorted(expected - {r["group"] for r in rows if r["kind"] == k})
                         for k in ("plan","wire","settle")}
    result["missing"]["fence"] = sorted({f"r{i}-g2" for i in range(1,params["rounds"]+1)}
                                          - {r["group"] for r in rows if r["kind"]=="fence"})
    result["missing"]["halt"] = sorted(set(range(1,params["rounds"]+1)) - {r["round"] for r in rows if r["kind"]=="halt"})
    result["local_checks_passed"] = not invalid and result["summary"]["within_local_bounds"]
    return result


def replay(params, managed=False):
    target = MANAGED_TEST if managed else TEST
    command = ["go", "test", "-json", "-race", "-count=1", "-tags=integration,pgrestart", "-run=^"+target+"$", "./tests/integration"]
    env = {**os.environ,"GOFLAGS":"","GOWORK":"off",**{"LPMM_PRESSURE_"+k.upper():str(v) for k,v in params.items()}}
    process = subprocess.run(command, cwd=ROOT/"backend", env=env, capture_output=True, text=True, timeout=300, check=False)
    return summarize((json.loads(line) for line in process.stdout.splitlines()),process.returncode,params,managed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for k,(default,lo,hi) in PARAMS.items():
        parser.add_argument("--"+k,type=int,default=default,metavar=f"{lo}..{hi}")
    parser.add_argument("--managed",action="store_true",help="独立运行至 00036 的受管理回环夹具，历史重放仍为默认")
    parser.add_argument("--with-faults",action="store_true",help="另跑 F01～F17 两次，需由 with_pg19.sh 设置隔离测试库")
    parser.add_argument("--output",type=Path)
    args = parser.parse_args()
    params = {k:getattr(args,k) for k in PARAMS}
    if not all(lo<=params[k]<=hi for k,(_,lo,hi) in PARAMS.items()):
        parser.error("invalid bounded workload")
    if not Path(os.environ.get("LPMM_TEST_PG_BIN","")).is_absolute() or args.with_faults and not os.environ.get("LPMM_TEST_DSN"):
        parser.error("set LPMM_TEST_PG_BIN to an absolute PG19 bin directory and use with_pg19.sh for --with-faults")
    result = replay(params, args.managed)
    result["faults"] = {"status":"NOT_RUN"}
    if args.with_faults:
        import replay_faults
        cases = [f"F{i:02d}" for i in range(1,18)]
        runs = [replay_faults.replay(args.seed,cases) for _ in range(2)]
        ok = all(r["passed"] and set(r["cases"]) == set(cases) for r in runs) and runs[0]["fingerprint"] == runs[1]["fingerprint"]
        result["faults"] = {"status":"PASS" if ok else "FAIL","runs":runs}
        result["local_checks_passed"] &= ok
    body = json.dumps(result, ensure_ascii=False, indent=2) + "\n"
    if args.output:
        args.output.parent.mkdir(parents=True,exist_ok=True)
        args.output.write_text(body,encoding="utf-8")
    else:
        sys.stdout.write(body)
    return 0 if result["local_checks_passed"] else 1


if __name__ == "__main__":
    sys.exit(main())

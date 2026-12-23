import copy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import replay_pressure as pressure
import replay_faults as faults


PARAMS = dict(seed=44, rounds=1, workers=2, quotes=1)
ORIGIN = 1_797_000_000_000_000_000
MS = 1_000_000


def fixture():
    rows = [dict(kind="run", origin_utc_ns=ORIGIN, go="go1.27.5", os="linux", arch="amd64", cpus=4, pg=190000, merge_ns=200*MS, **PARAMS)]

    def sample(name, tick, wait=0, pending=0):
        rows.append(dict(kind="sample", phase=name, start_ns=tick, done_ns=tick+10, pg_utc_ns=ORIGIN+tick+5,
                         cpu_ns=tick//3, heap_bytes=5000, pg_bytes=2000, clients=8, lock_waiters=wait,
                         pending=pending, oldest_utc_ns=ORIGIN+tick-20 if pending else 0))

    sample("before", 0)
    stop = 11 * pressure.NS
    for step in range(1, 6):
        g, t = f"r1-g{step}", 2 * step * pressure.NS
        forced = step == 5
        pair = "ETH/USDT" if forced else "BTC/USDT"
        node = "forced-1" if forced else "spot-1"
        key = pressure.client_id(pair, g)

        def add(kind, **kwargs):
            rows.append(dict(group=g, kind=kind, **kwargs))

        def attempt(outcome, start, end, **kwargs):
            add("attempt", outcome=outcome, client=key, writes=0, start_ns=start, done_ns=end, **kwargs)

        for k, suffix in enumerate(["q0", "q1", "w0-0", "w1-0"]):
            add("quote", id=g+"-"+suffix, pair=pair, quote=f"Q{step*10+k}", outcome="OK", start_ns=t, done_ns=t+MS)
        for j, i in enumerate((0, 1, 0)):
            add("trade", id=f"{g}-t{j}", pair=pair, quote=f"Q{step*10+i}", client=f"{g}-c{i}", qty="0.05",
                amount="50.05" if forced else "3503.5", price="1001" if forced else "70070", fill=f"F{step*10+i}",
                outcome="REPLAY" if j == 2 else "OK", filled_utc_ns=ORIGIN+t+(2+i)*MS,
                sql_calls=2,sql_ns=2*MS,budget_ns=MS,risk_ns=0,longest_sql_ns=MS,samples=2,locks=1,io=0,quote_blockers=1,
                start_ns=t+MS, commit_low_ns=t+(4+j)*MS, commit_high_ns=t+(5+j)*MS, done_ns=t+(6+j)*MS)
        if step == 1:
            attempt("NO_EXECUTABLE_ROUTE", t+9*MS, t+10*MS)
        add("plan", client=key, node=node, pair=pair, mode="FORCED" if forced else "NORMAL", qty="0.1",
            ready_ns=t+7*MS,merged=2,start_ns=t+8*MS,swept_ns=t+9*MS,reserve_ns=t+10*MS,reserved_ns=t+11*MS,
            wake_utc_ns=ORIGIN+t+3*MS, excess_utc_ns=ORIGIN+t+2*MS, done_ns=t+12*MS)
        if step == 2:
            attempt("SUBMIT_LIMIT", t+13*MS, t+15*MS, until_utc_ns=ORIGIN+t+163*MS)
        add("wire", client=key, writes=1, start_ns=t+165*MS, claim_ns=t+165*MS,claimed_ns=t+166*MS,
            checked_ns=t+167*MS,connected_ns=t+168*MS,reused=0, wire_ns=t+170*MS, done_ns=t+175*MS)
        sample(g, t+178*MS if step < 4 else stop+(5 if step == 4 else 8)*MS, pending=1)
        begin, end = t+180*MS, t+200*MS
        if step == 2:
            sample("blocked-"+g, t+190*MS, wait=3, pending=1)
            sample("limited-"+g, t+500*MS, pending=1)
            add("fence", id="fence-"+g, revision=4, required=["spot-1","forced-1"], start_ns=t+401*MS,
                committed_ns=t+402*MS, done_ns=t+405*MS, accepted_utc_ns=ORIGIN+t+401*MS, writes=0,
                **{"spot-1_utc_ns":ORIGIN+t+403*MS, "forced-1_utc_ns":ORIGIN+t+404*MS})
            rows.append(dict(kind="recon", round=1, cut=1, trades=4, receipts=4, budgets=4, hedges=2, fills=2, open=0,
                             unbalanced=0, nonzero_positions=0, used="14014", held="0", journals=12, checks=12,
                             findings=0, posts=2, reads=10, throttled=1, done_ns=t+1600*MS))
            for asset,q in (("BTC","12.4"), ("ETH","12"), ("USDT","1228014")):
                rows.append(dict(kind="balance", round=1, cut=1, asset=asset, debit=q, credit=q))
            for k in range(2):
                add("quote", id=f"{g}-lost-{k}", pair=pair, quote="", outcome="PRIMARY_LOST", start_ns=t+189*MS, done_ns=t+205*MS)
            attempt("QUERY_LIMIT", t+420*MS, t+520*MS, until_utc_ns=ORIGIN+t+1530*MS)
            add("restart", client=key, writes=0, start_ns=t+200*MS, stopped_ns=t+300*MS, restored_ns=t+400*MS,
                waiting=2, rolled_back=1, preserved="0.1", retry_utc_ns=ORIGIN+t+1540*MS, done_ns=t+1560*MS)
            end = t+1570*MS
        if step == 3:
            attempt("PARTIAL", begin, begin+MS, filled="0.04", pending="0.06")
        if step >= 4:
            attempt("HALTED", stop, stop+2*MS, node=node, ack_utc_ns=ORIGIN+stop+2*MS)
            begin = stop+(6 if step == 4 else 9)*MS
            end = begin+MS
        if step == 4:
            add("quote", id="stop-1", pair=pair, quote="", outcome="HALTED", start_ns=stop+4*MS, done_ns=stop+5*MS)
        add("settle", client=key, start_ns=begin, done_ns=end, state="FILLED", filled="0.1", fills=2 if step==3 else 1, duplicate=True)

    rows.append(dict(kind="halt", stalled=2, round=1, id="stop-1", revision=6, required=["spot-1","forced-1"],
                     queued_ns=stop-1, start_ns=stop, committed_ns=stop+MS, done_ns=stop+3*MS, accepted_utc_ns=ORIGIN+stop, writes=0))
    rows.append(dict(kind="recon", round=1, cut=2, trades=10, receipts=10, budgets=10, hedges=5, fills=6, open=0, unbalanced=0,
                     nonzero_positions=0, used="28128.1", held="0", journals=22, checks=12, findings=0, posts=5,
                     reads=22, throttled=1, done_ns=stop+20*MS))
    for asset,q in (("BTC","12.8"), ("ETH","12.2"), ("USDT","1256228.1")):
        rows.append(dict(kind="balance", round=1, cut=2, asset=asset, debit=q, credit=q))
    sample("after", stop+30*MS)
    return rows


def events(rows, test=pressure.TEST):
    return ([{"Action":"run","Test":test}] +
            [{"Action":"output","Test":test,"Output":"    pressure_test.go:50: P44 "+json.dumps(r)+"\n"} for r in rows] +
            [{"Action":"pass","Test":test}, {"Action":"pass"}])


class PressureEvidence(unittest.TestCase):
    def test_reject_invalid_workload_before_counting(self):
        for key, bad in (("rounds",0),("seed",0),("workers",1),("quotes",21),("rounds",True)):
            rows=fixture()
            next(r for r in rows if r["kind"]=="run")[key]=bad
            result=pressure.summarize(events(rows),0,{**PARAMS,key:bad})
            self.assertFalse(result["local_checks_passed"])
            self.assertTrue(any("invalid bounded workload" in e for e in result["invalid"]))

    def test_denominators(self):
        result = pressure.summarize(events(fixture()), 0, PARAMS)
        self.assertTrue(result["local_checks_passed"], result["invalid"])
        self.assertEqual(result["acceptance"]["C4"], "UNSIGNED")
        self.assertEqual(result["acceptance"]["D3"], "UNSIGNED")
        self.assertFalse(result["acceptance"]["release"])
        summary = result["summary"]
        self.assertEqual(summary["quote"]["outcomes"], {"OK":20,"PRIMARY_LOST":2,"HALTED":1})
        self.assertEqual(summary["trade"]["outcomes"], {"OK":10,"REPLAY":5})
        self.assertEqual(summary["bounds"]["F16"]["n"], 5)
        self.assertEqual(summary["observations"], dict(samples=30,locks=15,io=0,quote_blockers=15))
        self.assertEqual(summary["stage_bounds"]["queue"]["n"], 5)
        self.assertEqual(summary["customer_sql"]["budget_ns"]["max_ns"], MS)
        for group in summary["timelines"]["F16"]:
            self.assertEqual(sum(group["stages_ns"].values()), group["upper_ns"])
            self.assertEqual(group["stages_ns"]["merge"], 2*MS)
            self.assertEqual(group["stages_ns"]["write"], 2*MS)
        self.assertEqual(summary["bounds"]["F15"]["n"], 2)
        self.assertEqual(len(summary["timelines"]["F15"][1]["nodes"]), 2)
        self.assertEqual(sum(summary["attempts_without_write"].values()), 6)
        self.assertEqual(summary["resources_sampled"]["lock_waiters"], 3)

    def test_managed_evidence_is_not_interchangeable(self):
        rows=fixture()
        for sequence,start in ((1,MS),(2,5650*MS)):
            rows.append(dict(kind="resume", revision=sequence*2, active=sequence*2+1, required=["spot-1","forced-1"],
                             captured_utc_ns=ORIGIN+start+MS, verified_utc_ns=ORIGIN+start+2*MS,
                             until_utc_ns=ORIGIN+start+60*pressure.NS, start_ns=start,done_ns=start+3*MS))
            first=sequence==1
            balances={"BTC":"10.2" if first else "10.4","ETH":"10" if first else "10.1","USDT":"986000" if first else "971900"}
            end=next(r["done_ns"] for r in rows if r["kind"]=="recon" and r["cut"]==sequence)
            for asset,qty in balances.items():
                rows.append(dict(kind="inventory",round=1,cut=sequence,asset=asset,ledger=qty,statement=qty,
                    available=qty if asset=="USDT" else "10",observed_utc_ns=ORIGIN-1000,expires_utc_ns=ORIGIN+60*pressure.NS,
                    at_utc_ns=ORIGIN+end-MS,start_ns=end-2*MS,done_ns=end))
        for asset in ("BTC","ETH"):
            rows.append(dict(kind="refresh",start_ns=end,done_ns=end+3*MS,started_utc_ns=ORIGIN+end+MS,
                             completed_utc_ns=ORIGIN+end+2*MS,asset=asset,prior="10",available=balances[asset],frozen="0",revision=2,denials=3))
        proof=dict(kind="managed",migration=37,venue_tables=7,position_tables=2,policy=1,proofs=2,bindings=3,denials=2,account_reads=1)
        rows.append(proof)
        def read():
            return pressure.summarize(events(rows,pressure.MANAGED_TEST),0,PARAMS,managed=True)
        result=read()
        self.assertTrue(result["local_checks_passed"],result["invalid"])
        self.assertEqual(result["profile"],"managed_00037")
        self.assertEqual(pressure.summarize(events(fixture()),0,PARAMS)["profile"],"historical_replay")
        self.assertFalse(pressure.summarize(events(rows),0,PARAMS)["local_checks_passed"])
        self.assertFalse(pressure.summarize(events(rows),0,PARAMS,managed=True)["local_checks_passed"])
        # The initial resume follows the baseline observation. Both credits
        # are verified before recording the final resource observation.
        before = next(r["done_ns"] for r in rows if r.get("phase") == "before")
        after = next(r["start_ns"] for r in rows if r.get("phase") == "after")
        for record, field, boundary, wrong in (
            (next(r for r in rows if r.get("kind") == "resume"), "start_ns", before, before - 1),
            *((r, "done_ns", after, after + 1) for r in rows if r.get("kind") == "refresh"),
        ):
            with self.subTest(phase=record["kind"], asset=record.get("asset")):
                old = record[field]
                try:
                    record[field] = boundary
                    self.assertTrue(read()["local_checks_passed"])
                    record[field] = wrong
                    self.assertFalse(read()["local_checks_passed"])
                finally:
                    record[field] = old
        for kind,bad in (("inventory",dict(ledger="10",statement="11",available="10.2",asset="ETH",expires_utc_ns=ORIGIN,observed_utc_ns=ORIGIN+1)),
                         ("refresh",dict(prior="11",available="10",frozen="1",revision=1,denials=2,started_utc_ns=ORIGIN)),
                         ("resume",dict(active=4,revision=4,until_utc_ns=ORIGIN,captured_utc_ns=ORIGIN+4*MS,verified_utc_ns=ORIGIN))):
            row=next(r for r in rows if r["kind"]==kind)
            for k,v in bad.items():
                before=row[k]
                row[k]=v
                self.assertFalse(read()["local_checks_passed"],k)
                row[k]=before
        for table in ("venue_tables", "position_tables"):
            tables = proof.pop(table)
            self.assertFalse(read()["local_checks_passed"])
            proof[table] = tables
        for k in ("migration","venue_tables","position_tables","policy","proofs","bindings","denials","account_reads"):
            proof[k]-=1
            self.assertFalse(read()["local_checks_passed"])
            proof[k]+=1
        rows.append(proof)
        self.assertFalse(read()["local_checks_passed"])
        rows.pop()
        rows.pop()
        self.assertFalse(read()["local_checks_passed"])

    def test_merge_deadline_interlocks(self):
        rows = fixture()
        def pick(kind):
            return next(r for r in rows if r["kind"] == kind and r.get("group") == "r1-g3")

        plan,wire,settled = (pick(k) for k in ("plan","wire","settle"))
        # A first-fill timeout can still find the second committed receipt
        # when reloading the locked position. Neither the clock nor volume
        # may be inferred solely from the number of asynchronous wake hints.
        first=pick("trade")["commit_low_ns"]
        shift=first+200*MS-plan["ready_ns"]
        for r in (plan,wire,settled):
            for k in r:
                if k.endswith("_ns") and not k.endswith("_utc_ns"):
                    r[k]+=shift
        partial=next(r for r in rows if r.get("outcome")=="PARTIAL")
        partial["start_ns"]+=shift
        partial["done_ns"]+=shift
        observation = next(r for r in rows if r.get("phase") == "r1-g3")
        for field in ("start_ns", "done_ns", "pg_utc_ns", "oldest_utc_ns"):
            observation[field] += shift
        plan["merged"]=1
        got=pressure.summarize(events(rows),0,PARAMS)
        self.assertTrue(got["local_checks_passed"],got["invalid"])
        self.assertEqual(got["summary"]["timelines"]["F16"][2]["upper_ns"],wire["wire_ns"]-first)
        plan["ready_ns"]-=1
        self.assertFalse(pressure.summarize(events(rows),0,PARAMS)["local_checks_passed"])
        plan["ready_ns"]+=1
        plan["qty"]="0.05"
        bad=pressure.summarize(events(rows),0,PARAMS)
        self.assertFalse(bad["local_checks_passed"])
        self.assertIn(wire,bad["events"])

    def test_replay_after_dispatch_never_resets_clock(self):
        rows = fixture()
        duplicate=next(r for r in rows if r.get("outcome")=="REPLAY")
        original=pressure.summarize(events(rows),0,PARAMS)["summary"]["timelines"]["F16"]
        for k in ("commit_low_ns","commit_high_ns","done_ns"):
            duplicate[k]+=pressure.NS
        got=pressure.summarize(events(rows),0,PARAMS)
        self.assertTrue(got["local_checks_passed"],got["invalid"])
        self.assertEqual(got["summary"]["timelines"]["F16"],original)
        self.assertEqual(got["summary"]["trade"]["n"],15)

    def test_nearest_rank_and_cutoff(self):
        n = pressure.NS
        self.assertEqual(pressure.stats([9, 1, 2, 7]), {"p50_ns":2,"p95_ns":9,"p99_ns":9,"max_ns":9,"n":4})
        self.assertEqual(pressure.stats(range(1,101))["p99_ns"], 99)
        self.assertEqual(pressure.timing("x", 1, 1, 1+n)["outcome"], "WITHIN")
        self.assertEqual(pressure.timing("x", 1, 2, 2+n)["outcome"], "UNPROVEN")
        self.assertEqual(pressure.timing("x", 1, 2, 3+n)["outcome"], "LATE")
        rows = fixture()
        wire = next(r for r in rows if r["kind"]=="wire")
        start = next(r for r in rows if r["kind"]=="trade")["commit_low_ns"]
        for delta, key in ((1, "unproven_ids"), (MS+1, "timeout_ids")):
            wire["wire_ns"] = wire["done_ns"] = start+n+delta
            settling = next(r for r in rows if r["kind"]=="settle")
            settling["start_ns"],settling["done_ns"] = start+n+2*MS,start+n+3*MS
            observation = next(r for r in rows if r.get("phase") == "r1-g1")
            tick = wire["done_ns"]
            observation.update(start_ns=tick, done_ns=tick+10, pg_utc_ns=ORIGIN+tick+5, oldest_utc_ns=ORIGIN+tick-20)
            report = pressure.summarize(events(rows), 0, PARAMS)
            self.assertFalse(report["local_checks_passed"])
            self.assertEqual(report["summary"][key]["F16"], ["r1-g1"])
            self.assertEqual(report["summary"]["bounds"]["F16"]["n"], 5)

    def test_missing_duplicate_or_unsuccessful(self):
        source = fixture()
        raw = events(source)
        for bad in (raw[:-1], raw[1:], raw+raw, raw+[{"Action":"skip","Test":pressure.TEST}]):
            self.assertFalse(pressure.summarize(bad, 0, PARAMS)["local_checks_passed"])
        self.assertFalse(pressure.summarize(raw, 1, PARAMS)["local_checks_passed"])
        for i,r in enumerate(source):
            with self.subTest(row=i,kind=r["kind"]):
                for bad in (source[:i]+source[i+1:], source+[r]):
                    result = pressure.summarize(events(bad), 0, PARAMS)
                    self.assertFalse(result["local_checks_passed"])
                    if r["kind"] == "wire" and len(bad)<len(source):
                        self.assertIn(r["group"],result["missing"]["wire"])

    def test_quote_queue_survives_counting_after_halt(self):
        rows = fixture()
        late = next(r for r in rows if r.get("id") == "r1-g4-w0-0")
        last = next(r for r in rows if r.get("id") == "r1-g5-w0-0")
        stop = next(r for r in rows if r["kind"] == "halt")
        end = stop["done_ns"]
        late.update(outcome="HALTED_IN_LOAD", quote="", start_ns=end, done_ns=end+1)
        last.update(outcome="HALTED_IN_LOAD", quote="", start_ns=end+1, done_ns=end+2)
        result = pressure.summarize(events(rows), 0, PARAMS)
        self.assertTrue(result["local_checks_passed"], result["invalid"])
        self.assertEqual(result["summary"]["quote"]["outcomes"]["HALTED_IN_LOAD"], 2)
        late.update(outcome="OK", quote="Q4999")
        self.assertFalse(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])

    def test_halt_probe_identity_and_window(self):
        for change in ({"id": "stop-2"}, {"start_ns": 11*pressure.NS+2*MS},
                       {"done_ns": 11*pressure.NS+8*MS}):
            with self.subTest(change=change):
                rows = fixture()
                probe = next(r for r in rows if r["kind"] == "quote" and r["outcome"] == "HALTED")
                probe.update(change)
                self.assertFalse(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])

    def test_samples_must_overlap_the_observed_operation(self):
        for role, tick in (("blocked-r1-g2", 4188), ("blocked-r1-g2", 4201),
                           ("limited-r1-g2", 4419), ("limited-r1-g2", 4521),
                           ("r1-g3", 6100), ("r1-g3", 6200)):
            with self.subTest(role=role, tick=tick):
                rows = fixture()
                row = next(r for r in rows if r.get("phase") == role)
                at = tick * MS
                row.update(start_ns=at, done_ns=at+10, pg_utc_ns=ORIGIN+at+5, oldest_utc_ns=ORIGIN+at-20)
                self.assertFalse(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])

    def test_no_later_burst_before_recovery(self):
        for group in ("r1-g4", "r1-g5"):
            rows = fixture()
            quote = next(r for r in rows if r.get("id") == group+"-w0-0")
            quote.update(start_ns=4500*MS, done_ns=4501*MS)
            self.assertFalse(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])

    def test_parallel_burst_samples_follow_settlement_order(self):
        for offset in (0, -1, -4 * MS):
            with self.subTest(offset=offset):
                rows = fixture()
                fourth = next(r for r in rows if r.get("group") == "r1-g4" and r["kind"] == "settle")
                fifth = next(r for r in rows if r.get("phase") == "r1-g5")
                delta = fourth["done_ns"] + offset - fifth["start_ns"]
                for name in ("start_ns", "done_ns", "pg_utc_ns", "oldest_utc_ns"):
                    fifth[name] += delta
                result = pressure.summarize(events(rows), 0, PARAMS)
                if offset == 0:
                    self.assertTrue(result["local_checks_passed"], result["invalid"])
                else:
                    self.assertFalse(result["local_checks_passed"])
                    self.assertIn("group 5 sampled before group 4 settled", result["invalid"][0])

    def test_worker_quotes_finish_before_the_first_sample_of_the_burst(self):
        for step, first in ((1, 1), (2, 2), (3, 3), (4, 4), (5, 4)):
            with self.subTest(group=step):
                rows = fixture()
                sample = next(r for r in rows if r.get("phase") == f"r1-g{first}")
                worker = next(r for r in rows if r.get("id") == f"r1-g{step}-w1-0")
                cutoff = sample["start_ns"]
                if step >= 4:
                    worker.update(outcome="HALTED_IN_LOAD", quote="")
                if step == 4:
                    last = next(r for r in rows if r.get("id") == "r1-g5-w1-0")
                    last.update(outcome="HALTED_IN_LOAD", quote="", start_ns=cutoff-1, done_ns=cutoff)
                worker.update(start_ns=cutoff - MS, done_ns=cutoff-1 if step == 4 else cutoff)
                self.assertTrue(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])
                too_late = [cutoff + 1]
                if step == 5:
                    later = next(r for r in rows if r.get("phase") == "r1-g5")
                    too_late.append(sample["done_ns"] + 1)
                    self.assertLess(too_late[-1], later["start_ns"])
                for tick in too_late:
                    worker["done_ns"] = tick
                    rejected = pressure.summarize(events(rows), 0, PARAMS)
                    self.assertFalse(rejected["local_checks_passed"])
                    self.assertIn("worker quote after burst", rejected["invalid"][0])

    def test_worker_requests_are_serial_even_across_paired_groups(self):
        rows = fixture()
        params = dict(PARAMS, quotes=2)
        rows[0].update(params)
        quotes = {r["id"]: r for r in rows if r["kind"] == "quote" and "-w" in r["id"]}
        for key, first in quotes.items():
            # For each worker the last burst alternates 4/0, 5/0, 4/1, 5/1.
            start = first["done_ns"]
            if first["group"] == "r1-g4":
                start = quotes[key.replace("g4", "g5")]["done_ns"]
            if first["group"] == "r1-g5":
                start += MS
            rows.append(dict(first, id=key[:-1]+"1", quote=first["quote"]+"0",
                             start_ns=start, done_ns=start+MS))
        baseline = pressure.summarize(events(rows), 0, params)
        self.assertTrue(baseline["local_checks_passed"], baseline["invalid"])
        for before, after in (("g1-w0-0", "g1-w0-1"), ("g4-w1-0", "g5-w1-0"),
                              ("g5-w0-0", "g4-w0-1"), ("g4-w1-1", "g5-w1-1")):
            with self.subTest(before=before, after=after):
                changed = copy.deepcopy(rows)
                end = next(r["done_ns"] for r in changed if r.get("id") == "r1-"+before)
                following = next(r for r in changed if r.get("id") == "r1-"+after)
                following.update(start_ns=end-1, done_ns=end-1+MS)
                result = pressure.summarize(events(changed), 0, params)
                self.assertFalse(result["local_checks_passed"])
                self.assertIn("overlapping worker quotes", result["invalid"][0])

    def test_fault_replay_checks_each_duration_before_comparison(self):
        for case, name, prefix, key, good, bad in (
            ("F15", "TestHedgeHaltUnderLoad", "F15 local", "elapsed",
             ("1s", "999.999999ms", "5.25µs", "100ns"), ("1.000000001s", "1001ms", "NaN", "-1s", "1.2ns")),
            ("F16", "TestHedgeCommitToWire", "F16 original=H-1", "upper_bound_us",
             ("1000000", "3257"), ("1000001", "-1", "1e1", "1.2")),
        ):
            def replay(suffix):
                item = {"Test": name}
                event = {**item, "Action": "output", "Output": f"    faults_test.go:80: {prefix} {suffix}"}
                return faults.summarize([{**item, "Action": "run", "Time": "start"}, event,
                                         {**item, "Action": "pass", "Time": "end"}, {"Action": "pass"}], [case], 0)

            for value in good:
                self.assertTrue(replay(f"{key}={value}")["passed"])
            for suffix in ("writes=1", f"{key}={good[0]} {key}={good[1]}", *(f"{key}={v}" for v in bad)):
                with self.subTest(case=case, suffix=suffix):
                    self.assertFalse(replay(suffix)["passed"])

    def test_negative_mutations(self):
        mutations = {
            "run":{"merge_ns":199*MS,"workers":1,"seed":45,"pg":180000,"private":"never-log"},
            "sample":{"lock_waiters":-1,"cpu_ns":False,"pg_bytes":0},
            "quote":{"quote":"other","id":"wrong","done_ns":0},
            "trade":{"sql_calls":0,"sql_ns":10*MS,"risk_ns":2*MS,"longest_sql_ns":0,"samples":0,"io":2,"quote_blockers":3,
                     "commit_low_ns":1,"commit_high_ns":2**63,"amount":"3503.51","qty":"0.06","outcome":"REPLAY","price":12.01,"fill":"F999"},
            "plan":{"ready_ns":1,"start_ns":0,"merged":1,"swept_ns":1,"reserve_ns":1,"reserved_ns":1,
                    "excess_utc_ns":ORIGIN,"mode":"FORCED","client":"changed"},
            "wire":{"claim_ns":1,"claimed_ns":0,"checked_ns":0,"connected_ns":1,"reused":2,"wire_ns":0,"writes":2},
            "settle":{"state":"PARTIAL","duplicate":False,"fills":0},
            "attempt":{"writes":1,"outcome":"HALTED"},
            "halt":{"stalled":1,"required":["spot-1","spot-1"],"revision":3,"writes":1},
            "restart":{"waiting":1,"preserved":"0","retry_utc_ns":1,"rolled_back":0},
            "fence":{"revision":3,"forced-1_utc_ns":0,"writes":1},
            "recon":{"held":"1","findings":1,"unbalanced":1,"posts":6,"open":1,"receipts":11,"used":"28128.11"},
            "balance":{"credit":"12.7","debit":"12.7"},
        }
        source = fixture()
        for kind, tests in mutations.items():
            for field, replacement in tests.items():
                with self.subTest(kind=kind, field=field):
                    rows = copy.deepcopy(source)
                    next(r for r in rows if r["kind"]==kind)[field] = replacement
                    result = pressure.summarize(events(rows),0,PARAMS)
                    self.assertFalse(result["local_checks_passed"])
                    self.assertNotIn("never-log", json.dumps(result))


class TimelineIsolation(unittest.TestCase):
    def test_contradictory_monotonic_and_primary_clocks(self):
        def row(events, kind, **matching):
            return next(r for r in events if r["kind"] == kind and
                        all(r[k] == value for k, value in matching.items()))

        corrupt = {
            "historical-origin": lambda r: row(r, "run").update(origin_utc_ns=1),
            "ack-after-stop": lambda r: row(r, "attempt", outcome="HALTED").update(ack_utc_ns=ORIGIN + 60*pressure.NS),
            "old-fence": lambda r: row(r, "fence").update(accepted_utc_ns=1),
            "fence-ack-after-return": lambda r: row(r, "fence").update({"spot-1_utc_ns": ORIGIN+60*pressure.NS}),
            "sent-before-quota": lambda r: row(r, "attempt", outcome="SUBMIT_LIMIT").update(
                until_utc_ns=ORIGIN+row(r, "wire", group="r1-g2")["wire_ns"]+100*MS),
            "future-retry": lambda r: row(r, "restart").update(retry_utc_ns=ORIGIN+60*pressure.NS),
            "future-settlement": lambda r: row(r, "trade", id="r1-g1-t1").update(filled_utc_ns=ORIGIN+60*pressure.NS),
            "stale-database": lambda r: row(r, "sample", phase="before").update(pg_utc_ns=1),
            "exponent": lambda r: row(r,"balance").update(debit=row(r,"balance")["debit"]+"e0",
                                                        credit=row(r,"balance")["credit"]+"e0"),
        }
        for key, change in corrupt.items():
            with self.subTest(key):
                records = fixture()
                change(records)
                self.assertFalse(pressure.summarize(events(records),0,PARAMS)["local_checks_passed"])

    def test_recovery_attempts_use_their_own_clocks(self):
        rows = fixture()
        submit, query = [r for r in rows if r.get("outcome") in ("SUBMIT_LIMIT", "QUERY_LIMIT")]
        crash = next(r for r in rows if r["kind"] == "restart")
        lost = next(r for r in rows if r.get("outcome") == "PRIMARY_LOST")
        plan, wire, settle = (next(r for r in rows if r["kind"] == k and r.get("group") == "r1-g2")
                              for k in ("plan", "wire", "settle"))
        observed = next(r for r in rows if r.get("phase") == "limited-r1-g2")

        def check_edge(row, key, valid, invalid):
            with self.subTest(event=row.get("outcome", row["kind"]), field=key, value=invalid):
                old = row[key]
                try:
                    row[key] = valid
                    result = pressure.summarize(events(rows), 0, PARAMS)
                    self.assertTrue(result["local_checks_passed"], result["invalid"])
                    row[key] = invalid
                    self.assertFalse(pressure.summarize(events(rows), 0, PARAMS)["local_checks_passed"])
                finally:
                    row[key] = old

        # Monotonic timestamps have no rounding allowance. A blocked worker
        # can surface its disconnect after pg_ctl stop has returned.
        check_edge(lost, "start_ns", settle["start_ns"], settle["start_ns"] - 1)
        check_edge(lost, "done_ns", crash["restored_ns"], crash["restored_ns"] + 1)

        # Derive the two SQL write instants from the fixture's own delays.
        # PostgreSQL timestamps only carry microsecond precision.
        slot = ORIGIN + 150*MS
        backoff = ORIGIN + 1100*MS
        check_edge(submit, "until_utc_ns", slot + plan["done_ns"] - 1000, slot + plan["done_ns"] - 1001)
        check_edge(submit, "until_utc_ns", slot + submit["start_ns"] + 1000, slot + submit["start_ns"] + 1001)
        check_edge(query, "until_utc_ns", backoff + query["start_ns"] - 1000, backoff + query["start_ns"] - 1001)
        observed["start_ns"] = query["until_utc_ns"] - backoff
        check_edge(query, "until_utc_ns", backoff + observed["start_ns"] + 1000, backoff + observed["start_ns"] + 1001)
        # Permit a slow dispatch or a slow observation. Check both sides of
        # the actual calls, even if a backoff elapsed while observing.
        submit["start_ns"] = submit["until_utc_ns"] - ORIGIN
        submit["done_ns"] = submit["start_ns"] + MS
        check_edge(submit, "until_utc_ns", ORIGIN + submit["start_ns"] - 1000, ORIGIN + submit["start_ns"] - 1001)
        check_edge(submit, "until_utc_ns", ORIGIN + wire["start_ns"] + 1000, ORIGIN + wire["start_ns"] + 1001)
        query["done_ns"] = query["until_utc_ns"] - ORIGIN + 5*MS
        check_edge(crash, "retry_utc_ns", ORIGIN + query["done_ns"] - 1000, ORIGIN + query["done_ns"] - 1001)

    def test_duplicate_event_keys(self):
        raw = events(fixture())
        raw[1]["Output"] = raw[1]["Output"].replace('P44 {', 'P44 {"pg":180000,')
        self.assertFalse(pressure.summarize(raw,0,PARAMS)["local_checks_passed"])


if __name__ == "__main__":
    unittest.main()

"""Synthetic pressure/fault records exercise offline reviewer behavior only."""
from contextlib import redirect_stdout
from copy import deepcopy
from datetime import datetime, timedelta, timezone
from io import StringIO
import json
from pathlib import Path
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent / "scripts"), str(HERE)]
import audit_local as gate
import infra_probe
import replay_pressure as pressure
import replay_faults as faults
import test_replay_pressure as sample
import venue_evidence as ve
del sys.path[:2]


def simulate(seconds):
    base = datetime.fromtimestamp(sample.ORIGIN//pressure.NS, tz=timezone.utc) + timedelta(seconds=seconds)
    end = base + timedelta(seconds=60)
    required = faults.dependencies(faults.FAULTS)
    events = []
    for key in sorted(required | {x.split("/")[0] for x in required}):
        events.append(dict(Test=key, Action="run", Time=base.isoformat()))
        for prefix in faults.PROOF.get(key, ()):
            message = prefix + "1"
            if key == "TestHedgeHaltUnderLoad":
                message += " elapsed=20.125ms"
            if key == "TestHedgeCommitToWire":
                message += " upper_bound_us=100000"
            events.append(dict(Test=key,Action="output",Output=f"fake_test.go:2: {message}"))
        events.append(dict(Test=key, Action="pass", Time=end.isoformat()))
    events.append(dict(Action="pass"))
    return faults.summarize(events,sorted(faults.FAULTS),0)


def local():
    p = pressure.summarize(sample.events(sample.fixture()),0,sample.PARAMS.copy())
    p["faults"] = dict(status="PASS",runs=[simulate(30),simulate(120)])
    return p,infra_probe.local_report()


def local_pg():
    return dict(scope="DISPOSABLE_PG19_ONLY", backupSha256="a"*64, copyAndVerifyMs=1, readOnlyVerified=True,
                tradesAfterRollback=2, halted=True, rollbackScope="DRILL_PROJECTION_ONLY",
                managed=dict(migrations=44, venueTables=7, positionTables=2, backupSha256="b"*64, copyAndVerifyMs=22, factsBefore="c"*64,
                             factsReadOnly="c"*64, factsReopened="c"*64, rowsBefore="d"*64, rowsAfterReplay="d"*64,
                             unapprovedResumeDenied=True, policyRevision=1, trades=1,
                             movements=2, allocations=2, reconRuns=1, readOnlyVerified=True, halted=True,
                             replayVerified=True, externalSends=0))


class LocalAudit(unittest.TestCase):
    def test_replay_and_drill(self):
        p,i=local()
        result=gate.audit(p,i)
        self.assertEqual(result["status"],"LOCAL_ONLY")
        self.assertEqual(result["profile"],"historical_replay")
        self.assertEqual(result["pgRestore"],"NOT_RUN")
        self.assertTrue(all(result[k] is False for k in gate.NEVER))
        self.assertEqual(result["restoreProfiles"], [])
        i["postgres"]=local_pg()
        valid = gate.audit(p,i)
        self.assertEqual(valid["pgRestore"],"LOCAL_ONLY")
        self.assertEqual(valid["restoreProfiles"], ["historical_order_fixture", "managed_00044"])
        self.assertEqual(valid["rollbackScope"], "DRILL_PROJECTION_ONLY")
        self.assertEqual(valid["restoreSha256"], gate.canonical(i["postgres"]))
        i["postgres"]["halted"]=False
        with self.assertRaisesRegex(ve.EvidenceError,"LOCAL_RESTORE"):
            gate.audit(p,i)

    def test_restore_uses_both_immutable_cuts(self):
        p,i=local()
        for update in (dict(factsBefore="f"*64), dict(factsReadOnly="e"*64), dict(factsReopened="d"*64),
                       dict(rowsBefore="e"*64), dict(rowsAfterReplay="e"*64), dict(unapprovedResumeDenied=False),
                       dict(policyRevision=True), dict(migrations=32), dict(migrations=33), dict(migrations=34),
                       dict(migrations=35), dict(migrations=36), dict(migrations=37), dict(migrations=40), dict(migrations=42), dict(positionTables=1), dict(positionTables=2.0),
                       dict(venueTables=6), dict(venueTables=7.0), dict(allocations=1), dict(trades=0),
                       dict(backupSha256="a"*64), dict(backupSha256="0"*64), dict(halted=False),
                       dict(reconRuns=0), dict(readOnlyVerified=1), dict(replayVerified=False), dict(externalSends=1),
                       dict(copyAndVerifyMs=False), dict(extra=True)):
            i["postgres"]=local_pg()
            i["postgres"]["managed"].update(update)
            with self.assertRaises(ve.EvidenceError):
                gate.audit(p,i)
        for key in ("managed", "rollbackScope", "copyAndVerifyMs"):
            i["postgres"]=local_pg()
            del i["postgres"][key]
            with self.assertRaises(ve.EvidenceError):
                gate.audit(p,i)
        i["postgres"] = dict(local_pg(), rollbackScope="DATABASE")
        with self.assertRaises(ve.EvidenceError):
            gate.audit(p,i)

    def test_events_not_summary_or_booleans(self):
        for mutate in (
            lambda p,i:i.update(cloudApproved=True),
            lambda p,i:i.update(externalMessages=1),
            lambda p,i:p["events"].pop(),
            lambda p,i:p["summary"]["bounds"]["F15"].update(max_ns=1),
            lambda p,i:p["acceptance"].update(D3="PASS",release=True),
            lambda p,i:p["params"].update(rounds=999999999999),
            lambda p,i:p["faults"]["runs"].pop(),
            lambda p,i:p["faults"]["runs"][0]["timeline"].popitem(),
            lambda p,i:p["faults"]["runs"][0]["cases"]["F08"].update(tests=[]),
            lambda p,i:p["faults"]["runs"][0]["cases"]["F15"].update(pending=""),
            lambda p,i:p["faults"]["runs"].__setitem__(1,deepcopy(p["faults"]["runs"][0])),
        ):
            p,i=local()
            mutate(p,i)
            with self.assertRaises(ve.EvidenceError):
                gate.audit(p,i)

    def test_parent_encloses_each_subtest_and_single_run_budget(self):
        for key, field, delta in (("TestHedgeProcessBoundaries/claimed", "start", -1),
                                  ("TestHedgeProcessBoundaries/claimed", "end", 1),
                                  ("TestHedgeProcessBoundaries", "end", 541)):
            batch = simulate(30)
            event = batch["timeline"][key]
            event[field] = (datetime.fromisoformat(event[field]) + timedelta(seconds=delta)).isoformat()
            with self.assertRaisesRegex(ve.EvidenceError, "FAULT_CLOCK"):
                gate.fault_report(batch)

    def test_reaudit_timing_even_when_fingerprint_is_unchanged(self):
        for name, old, changed in (
            ("TestHedgeHaltUnderLoad", "elapsed=20.125ms", "elapsed=1.000000001s"),
            ("TestHedgeCommitToWire", "upper_bound_us=100000", "upper_bound_us=1000001"),
            ("TestHedgeCommitToWire", "upper_bound_us=100000", "upper_bound_us=10 upper_bound_us=20"),
            ("TestHedgeHaltUnderLoad", "elapsed=20.125ms", ""),
        ):
            with self.subTest(changed=changed):
                p, i = local()
                lines = p["faults"]["runs"][1]["timeline"][name]["proof"]
                lines[0] = lines[0].replace(old, changed)
                with self.assertRaisesRegex(ve.EvidenceError, "FAULT_TIMING"):
                    gate.audit(p, i)

    def test_faults_must_follow_this_load_run(self):
        for offsets in ((-120, -50), (0, 90), (30, 86_400), (30, 120, 210)):
            with self.subTest(offsets=offsets):
                p, i = local()
                p["faults"]["runs"] = [simulate(t) for t in offsets]
                with self.assertRaises(ve.EvidenceError):
                    gate.audit(p,i)

    def test_local_clock_and_load_description(self):
        for field, value in (("basis", {"load":"production"}), ("clock","wall clock")):
            with self.subTest(field=field):
                p, i = local()
                p[field] = value
                with self.assertRaises(ve.EvidenceError):
                    gate.audit(p, i)

    def test_reject_relabelled_profile_or_changed_measurement(self):
        for value in ("managed_00034", "managed_00035", "managed_00036", "managed_00037", "managed_00041", "managed_00044", "production", "local"):
            p, i = local()
            p["profile"] = value
            with self.assertRaises(ve.EvidenceError):
                gate.audit(p, i)
        for key in ("stages", "merge", "samples"):
            p, i = local()
            p["basis"].pop(key)
            with self.assertRaisesRegex(ve.EvidenceError, "LOCAL_MEASUREMENT"):
                gate.audit(p, i)

    def test_cli_does_not_promote_local(self):
        p,i=local()
        with tempfile.TemporaryDirectory() as tmp:
            one,two=Path(tmp)/"pressure",Path(tmp)/"infra"
            one.write_text(json.dumps(p));two.write_text(json.dumps(i))
            args=["--pressure",str(one),"--infra",str(two)]
            with redirect_stdout(StringIO()) as out:
                self.assertEqual(gate.main(args),0)
            self.assertEqual(json.loads(out.getvalue())["status"],"LOCAL_ONLY")
            with redirect_stdout(StringIO()) as out:
                self.assertEqual(gate.main(["--pressure",str(two),"--infra",str(one)]),1)
            self.assertEqual(json.loads(out.getvalue())["status"],"BLOCKED")

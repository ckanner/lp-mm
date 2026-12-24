import contextlib
import copy
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest

from test_replay_pressure import MS, PARAMS, events, fixture, pressure

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import pressure_breakdown as detail
del sys.path[0]


def report():
    data = fixture()
    for group, extra in ((3, 2), (5, 6)):
        next(r for r in data if r.get("id") == f"r1-g{group}-w0-0")["done_ns"] += extra * MS
    late = next(r for r in data if r.get("id") == "r1-g5-w1-0")
    end = next(r["done_ns"] for r in data if r["kind"] == "halt")
    late.update(outcome="HALTED_IN_LOAD", quote="", start_ns=end, done_ns=end+1)
    return dict(pressure.summarize(events(data), 0, PARAMS), faults={"status": "NOT_RUN"})


class PressureBreakdown(unittest.TestCase):
    def test_distinguish_load_probes_and_recovery_stages(self):
        v = detail.breakdown(report())
        self.assertEqual(v["all_quotes"], {"OK": 19, "HALTED_IN_LOAD": 1, "PRIMARY_LOST": 2, "HALTED": 1})
        self.assertEqual(v["worker_quotes"], {"OK": 9, "HALTED_IN_LOAD": 1})
        self.assertEqual(v["worker_success_peak_1s"], 2)
        self.assertEqual(v["worker_success_ns"], dict(n=9, p50_ns=MS, p95_ns=7*MS, p99_ns=7*MS, max_ns=7*MS))
        self.assertEqual(v["groups_1_to_3_ns"], dict(n=6, p50_ns=MS, p95_ns=3*MS, p99_ns=3*MS, max_ns=3*MS))
        self.assertEqual(v["stop_to_reconnect_ns"]["max_ns"], 200 * MS)
        self.assertEqual(v["stop_to_applied_ns"]["max_ns"], 1360 * MS)
        self.assertEqual(v["maximum_ns"], dict(F15=4 * MS, F16=166 * MS))
        self.assertEqual(v["blocked_sample_peak"], 3)
        self.assertEqual(v["other_sample_peak"], 0)
        self.assertEqual(v["trade_observations"], dict(samples=30, locks=15, io=0, quote_blockers=15))
        self.assertEqual(v["gomaxprocs"], 4)
        self.assertEqual((v["sampled_requests"], v["trade_requests"]), (15, 15))

    def test_non_fault_sample_is_measured_independently(self):
        data = fixture()
        next(r for r in data if r.get("phase") == "r1-g1")["lock_waiters"] = 4
        next(r for r in data if r["kind"] == "trade").update(samples=0, locks=0, quote_blockers=0)
        pack = pressure.summarize(events(data), 0, PARAMS)
        v = detail.breakdown(dict(pack, faults={"status": "NOT_RUN"}))
        self.assertEqual(v["blocked_sample_peak"], 3)
        self.assertEqual(v["other_sample_peak"], 4)
        self.assertEqual((v["sampled_requests"], v["trade_requests"]), (14, 15))
        self.assertEqual(v["worker_quotes"], {"OK": 10})

    def test_reject_worker_shift_into_outage_with_unchanged_summary(self):
        pack = report()
        restart = next(r for r in pack["events"] if r["kind"] == "restart")
        worker = next(r for r in pack["events"] if r.get("id") == "r1-g2-w0-0")
        duration = worker["done_ns"] - worker["start_ns"]
        start = restart["stopped_ns"] + 1
        worker.update(start_ns=start, done_ns=start + duration)
        self.assertLess(worker["done_ns"], restart["restored_ns"])
        with self.assertRaisesRegex(ValueError, "worker quote after burst"):
            detail.breakdown(pack)

    def test_refuse_unverified_or_changed_input(self):
        source = report()
        for change in (
            lambda p: p.update(local_checks_passed=False),
            lambda p: p.update(scope="APPROVED"),
            lambda p: p["basis"].update(F16="HTTP response time"),
            lambda p: p.update(profile="managed_00044"),
            lambda p: p.update(profile="other"),
            lambda p: p["acceptance"].update(release=0),
            lambda p: p.update(invalid=["failed"]),
            lambda p: p["missing"].update(halt=[1]),
            lambda p: p["summary"]["quote"].update(n=22),
            lambda p: p["events"].pop(),
            lambda p: next(r for r in p["events"] if r["kind"] == "restart").update(writes=1),
        ):
            with self.subTest(change=change), self.assertRaises(ValueError):
                pack = copy.deepcopy(source)
                change(pack)
                detail.breakdown(pack)

    def test_print_only_grouped_diagnostics_or_no_results(self):
        with tempfile.TemporaryDirectory() as folder:
            good, bad = (Path(folder) / name for name in ("good", "bad"))
            good.write_text(json.dumps(report()))
            bad.write_text('{"test":1,"test":1}')
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                self.assertEqual(detail.main([good.as_posix()]), 0)
            self.assertEqual(json.loads(out.getvalue()), dict(
                scope="LOCAL_DIAGNOSTICS_ONLY", results=[detail.breakdown(report())],
                canTrade=False, canScale=False, canRelease=False))
            self.assertEqual(err.getvalue(), "")
            out = io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                self.assertEqual(detail.main([good.as_posix(), bad.as_posix()]), 1)
            self.assertEqual(out.getvalue(), "")
            self.assertEqual(err.getvalue(), "INVALID_PRESSURE_EVENTS\n")

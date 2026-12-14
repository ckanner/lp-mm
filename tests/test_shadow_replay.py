"""Deterministic, synthetic T47 rehearsal. No trusted index or live records."""
from contextlib import closing
from datetime import datetime, timezone
import json
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import release_gate
import shadow_replay as replay
import venue_evidence as gate
sys.path.pop(0)


def run(directory, *options):
    return subprocess.run([sys.executable, "-B", str(ROOT / "scripts/shadow_replay.py"),
                           "--state", str(directory), *options],
                          text=True, capture_output=True, timeout=20, cwd=ROOT)


class LocalShadow(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.folder = Path(directory.name)

    def inspect(self, name, *options, complete=False):
        result = run(self.folder / name, *options)
        self.assertEqual(result.stderr, "")
        self.assertEqual(result.returncode, 0 if complete else 1, result.stdout[:160])
        report = json.loads(result.stdout)
        self.assertEqual(report["status"], "LOCAL_COMPLETE" if complete else "NOT_READY")
        self.assertEqual(report["origin"], "SYNTHETIC_ONLY")
        self.assertEqual(report["clock"], "SIMULATED")
        self.assertEqual(report["actualObservationDays"], 0)
        self.assertEqual(report["formalT47"], "BLOCKED")
        for key in ("canRelease", "canTrade", "canScale"):
            self.assertIs(report[key], False)
        return report

    def test_local_shadow_checkpoint(self):
        for batch in ("SPLIT", "SAME"):
            with self.subTest(batch=batch):
                self.check_checkpoint(batch)

    def check_checkpoint(self, batch):
        def resume(*args, complete=False):
            return self.inspect(batch, "--batch", batch, *args, complete=complete)

        start = resume("--steps", "55")
        self.assertEqual(start["blockers"], ["INCOMPLETE_WINDOW"])
        self.assertEqual(start["observedTicks"], 55)
        self.assertEqual(sum(x["gaps"] for x in start["days"]), 242 - 55)
        self.assertEqual(resume("--steps", "0"), start)
        near = resume("--steps", "186")
        self.assertEqual(near["observedTicks"], 241)
        self.assertEqual(near["blockers"], ["INCOMPLETE_WINDOW"])
        full = resume(complete=True)
        self.assertEqual(full, self.inspect("clean-" + batch, "--batch", batch, complete=True))
        self.assertEqual(full, resume("--steps", "0", complete=True))
        self.assertEqual((full["expectedTicks"], full["observedTicks"]), (242, 242))
        expected = ["T20", "T43", "T45"] + (["T65"] if batch == "SAME" else [])
        self.assertEqual(full["prerequisitesNotAttested"], expected)
        self.assertEqual(len(full["days"]), 10)
        for stream in ("SHADOW", "CLOSE"):
            days = [row for row in full["days"] if row["stream"] == stream]
            self.assertEqual([day["observedTicks"] for day in days], [24, 24, 25, 24, 24])
            self.assertEqual([x["end"] for x in days[:-1]], [x["start"] for x in days[1:]])
        self.assertEqual(full["days"][2]["simulatedOrders"], 25)
        self.assertTrue(all(x["gaps"] == 0 for x in full["days"]))
        self.assertTrue(all(x["loadIsolated"] is True for x in full["days"]))
        self.assertTrue(all(x["autoAdjusted"] is False for x in full["days"][5:]))
        for day in full["days"][:5]:
            self.assertEqual(day["productionRoute"], "BLOCKED")
            self.assertEqual(day["productionSends"], 0)
            self.assertEqual(day["realOrders"], 0)
            self.assertEqual("KRAKEN" in day["samples"], batch == "SAME")
        self.assertEqual(full["days"][2]["samples"]["BROKER"]["USD/JPY"], 0)
        self.assertEqual(full["days"][2]["closedCalendar"], "sim-weekend")
        self.assertEqual(full["days"][7]["checks"]["RECON-05"], 25)
        self.assertEqual(full["days"][7]["checks"]["RECON-09"], 1)
        self.assertEqual(full["days"][7]["observedBalances"], 11 if batch == "SAME" else 9)
        self.assertEqual(sum(x["simulatedOrders"] for x in full["days"][:5]), 121)
        self.assertEqual((self.folder / batch / replay.FILE).stat().st_mode & 0o777, 0o600)

    def test_local_shadow_process_loss(self):
        initial = self.inspect("run", "--steps", "8")
        # Drop the writer process between updating a checkpoint and commit.
        path = self.folder / "run" / replay.FILE
        child = subprocess.run([sys.executable, "-B", "-c", """
import os, sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("PRAGMA cache_size=1")
db.execute("UPDATE checkpoint SET n=n+1")
db.execute("INSERT INTO ticks VALUES(8,zeroblob(65536),'uncommitted')")
os._exit(27)
""", str(path)], check=False, timeout=20)
        self.assertEqual(child.returncode, 27)
        self.assertEqual(self.inspect("run", "--steps", "0"), initial)
        self.assertEqual(self.inspect("run", complete=True), self.inspect("clean", complete=True))

    def test_local_shadow_final_tick_interrupted_before_commit(self):
        # Exercise collect's real checkpoint and payload writes in a separate process.
        # Only a pre-existing file is opened, so the first two changes are for tick 242.
        child = """
from contextlib import contextmanager
import os
import shadow_replay as replay

original = replay.local_store
@contextmanager
def interrupt(*args):
    with original(*args) as db:
        def before_commit(statement):
            if statement == "COMMIT" and db.total_changes == 2:
                os._exit(27)
        db.set_trace_callback(before_commit)
        yield db
replay.local_store = interrupt
raise SystemExit(replay.main())
"""
        for batch in ("SPLIT", "SAME"):
            with self.subTest(batch=batch):
                options = ("--batch", batch)
                near = self.inspect(batch, *options, "--steps", "241")
                self.assertEqual(near["observedTicks"], 241)
                self.assertEqual(near["blockers"], ["INCOMPLETE_WINDOW"])
                result = subprocess.run(
                    [sys.executable, "-B", "-c", child, "--state", str(self.folder / batch), *options],
                    cwd=ROOT / "scripts", text=True, capture_output=True, timeout=20)
                self.assertEqual(result.returncode, 27, result.stderr)
                self.assertEqual(result.stdout, "")
                self.assertEqual(self.inspect(batch, *options, "--steps", "0"), near)
                finished = self.inspect(batch, *options, complete=True)
                self.assertEqual(finished["observedTicks"], 242)
                self.assertEqual(finished, self.inspect("clean-" + batch, *options, complete=True))

    def test_local_shadow_concurrent_writer(self):
        # Pause the first collector after it read its committed prefix.
        # A second connection writes the next tick before its CAS.
        scope, ticks = replay.plan("SPLIT", "2026-10-30", "2026-10-30", "America/New_York", "00:00", "none")
        target = self.folder / "competing"
        original = replay.observe
        writer = []
        def compete(tick, settings):
            if not writer:
                writer.append(True)
                replay.collect(target, scope, ticks, 1)
            return original(tick, settings)
        with patch.object(replay, "observe", compete), self.assertRaisesRegex(gate.EvidenceError, "^CONCURRENT_REPLAY$"):
            replay.collect(target, scope, ticks, 2)
        self.assertEqual(self.inspect("competing", "--steps", "0")["observedTicks"], 1)
        self.assertEqual(self.inspect("competing", complete=True), self.inspect("clean", complete=True))

    def test_local_shadow_calendar_and_batch(self):
        args = ["--batch", "SAME", "--shadow-start", "2026-03-06", "--recon-start", "2026-03-11"]
        full = self.inspect("run", *args, complete=True)
        self.assertEqual(full["days"][2]["observedTicks"], 23)
        self.assertEqual(full["days"][4]["end"], full["days"][5]["start"])
        self.assertEqual(full["expectedTicks"], 239)
        self.assertIn("T65", full["prerequisitesNotAttested"])
        self.assertEqual(full["days"][1]["samples"]["KRAKEN"], {"BTC/USD": 24})
        self.assertEqual(full["days"][5]["expectedBalances"], 11)
        for altered in (["--batch", "SPLIT"], ["--zone", "UTC"], ["--cut", "01:00"],
                        ["--fault", "missing-feed"], ["--recon-start", "2026-03-12"]):
            self.assertEqual(self.inspect("run", *args, *altered)["blockers"], ["SCENARIO_CHANGED"])
        self.assertEqual(self.inspect("run", *args, complete=True), full)
        for first, cut in (("2026-10-30", "01:30"), ("2026-03-06", "02:30")):
            self.assertEqual(self.inspect("invalid", "--shadow-start", first, "--cut", cut)["blockers"], ["AMBIGUOUS_CUT"])
        for options, reason in ((["--steps", "-1"], "INVALID_COUNT"),
                                (["--zone", "unknown/not_a_zone"], "INVALID_SCENARIO_OR_STATE"),
                                (["--cut", "25:00"], "INVALID_SCENARIO_OR_STATE")):
            self.assertEqual(self.inspect("invalid", *options)["blockers"], [reason])
        self.assertFalse((self.folder / "invalid").exists())

    def test_local_shadow_faults(self):
        expected = {"missing-feed": "MISSING_PRODUCT_FEED", "isolation-unknown": "DAY_BOUNDARY_OR_LOAD",
                    "cursor-gap": "CURSOR_GAP", "missing-run": "RECON_FREQUENCY",
                    "unexplained": "UNEXPLAINED_DIFFERENCE"}
        for batch in ("SPLIT", "SAME"):
            for name, reason in expected.items():
                with self.subTest(batch=batch, name=name):
                    opts = (batch + "-" + name, "--batch", batch, "--fault", name)
                    report = self.inspect(*opts)
                    self.assertEqual(report["blockers"], [reason])
                    self.assertEqual((report["observedTicks"], report["expectedTicks"]), (242, 242))
                    self.assertEqual(self.inspect(*opts), report)
                    self.assertIn(reason, [row.get("reason") for row in report["days"]])
                    if name == "unexplained":
                        self.assertEqual(report["days"][7]["unexplained"], 1)

    def test_local_shadow_journal_binding(self):
        for i, sql in enumerate(("DELETE FROM ticks WHERE seq=3", "DELETE FROM ticks WHERE seq=7",
                                 "UPDATE checkpoint SET chain='changed'", "UPDATE ticks SET payload='{}' WHERE seq=2",
                                 "UPDATE ticks SET chain='changed' WHERE seq=6", "UPDATE checkpoint SET scope='another'")):
            name = str(i)
            self.inspect(name, "--steps", "8")
            with closing(sqlite3.connect(self.folder / name / replay.FILE)) as db, db:
                db.execute(sql)
            result = self.inspect(name)
            self.assertNotIn("days", result)
            self.assertEqual(result["blockers"], [["MISSING_TICK"], ["INVALID_CHECKPOINT"], ["INVALID_CHECKPOINT"],
                                                  ["TICK_CHANGED"], ["TICK_CHANGED"], ["SCENARIO_CHANGED"]][i])

    def test_local_shadow_storage_is_private(self):
        other = self.folder / "unrelated"
        other.write_bytes(b"not a local run")
        self.assertEqual(self.inspect(".")["blockers"], ["FOREIGN_STATE"])
        path = self.folder / "run"
        path.mkdir(mode=0o700)
        (path / replay.FILE).symlink_to(other)
        self.assertEqual(self.inspect("run")["blockers"], ["FOREIGN_STATE"])
        (path / replay.FILE).unlink()
        other.rename(path / replay.FILE)
        (path / replay.FILE).chmod(0o600)
        self.assertEqual(self.inspect("run")["blockers"], ["FOREIGN_STATE"])
        self.assertEqual((path / replay.FILE).read_bytes(), b"not a local run")
        path.chmod(0o755)
        self.assertEqual(self.inspect("run")["blockers"], ["PRIVATE_DIRECTORY"])

    def test_local_shadow_shared_checks(self):
        scope, ticks = replay.plan("SAME", "2026-10-30", "2026-10-30", "America/New_York", "00:00", "none")
        def changed(stream, mutate):
            samples = [replay.observe(t, scope) for t in ticks]
            item = next(x for t, x in zip(ticks, samples) if t.stream == stream and t.last)
            mutate(item)
            result = replay.report(scope, ticks, samples, "local")
            self.assertEqual(result["status"], "NOT_READY")
            return result["blockers"]

        for reason, mutate in (("SHADOW_NOT_ISOLATED", lambda r: r.update(productionRoute="UNKNOWN")),
                               ("SHADOW_NOT_ISOLATED", lambda r: r.update(productionSends=1)),
                               ("SHADOW_NOT_ISOLATED", lambda r: r.update(realOrders=1)),
                               ("MISSING_VENUE_DAY", lambda r: r["quotes"].pop("KRAKEN")),
                               ("SIMULATED_NOTIONAL", lambda r: r.update(notional="699.99"))):
            self.assertIn(reason, changed("SHADOW", mutate))
        for reason, mutate in (("DAY_BOUNDARY_OR_LOAD", lambda r: r.update(loadIsolated=None)),
                               ("OPEN_RECONCILIATION", lambda r: r.update(autoAdjusted=True)),
                               ("OPEN_RECONCILIATION", lambda r: r.update(marginChecked=False)),
                               ("OPEN_RECONCILIATION", lambda r: r.update(brokerPositionChecked=False)),
                               ("FREE_FROZEN", lambda r: r["balances"][0]["values"][0].update(frozen="4")),
                               ("NO_EXTERNAL_DATA", lambda r: r["balances"].pop()),
                               ("BANK_SCOPE", lambda r: r["bank"].update(asset="EUR")),
                               ("UNBALANCED", lambda r: r["settlement"][0].update(eligible="9")),
                               ("UNEXPLAINED_DIFFERENCE", lambda r: r["balances"][2]["values"][0].update(ledger="-24"))):
            self.assertIn(reason, changed("CLOSE", mutate))

    def test_local_shadow_never_accepted(self):
        result = self.inspect("run", complete=True)
        self.assertFalse(set(result) & {"records", "candidate", "entity", "phase", "dayDigest", "trusted"})
        for module, phase in ((gate, "T47"), (release_gate, "T48")):
            with self.assertRaisesRegex(gate.EvidenceError, "^FIELDS$"):
                module.assess(result, candidate="a" * 40, batch="SPLIT", phase=phase,
                              now=datetime.now(timezone.utc), trusted={})
        for marker in ("LIVE_CEX", "LIVE_FIX", "LIVE_MARKET", "AUTHORITY", "STRUCTURE_VERIFIED"):
            self.assertNotIn(marker, replay.encode(result))
        self.assertEqual(result["productionSends"], 0)
        self.assertEqual(result["realOrders"], 0)


if __name__ == "__main__":
    unittest.main()

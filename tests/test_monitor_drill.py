"""Fixture controls for the PG monitor-to-inbox bridge. No real recipient."""
from copy import deepcopy
import json
import os
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from scripts import monitor_drill as drill


def fixture():
    seq = {
        "clean": (10, []), "near": (19, ["NEAR_LIMIT", "USD_LIMIT"]),
        "active": (20, ["DOWNGRADE_GAP", "HALTED", "LATE_RECEIVE", "LATE_DELIVER", "LOGIN_LOCK", "USD_LIMIT"]),
        "repeat": (21, ["DOWNGRADE_GAP", "HALTED", "LATE_RECEIVE", "LATE_DELIVER", "LOGIN_LOCK", "USD_LIMIT"]),
        "received": (22, ["DOWNGRADE_GAP", "HALTED", "LATE_DELIVER", "LOGIN_LOCK", "USD_LIMIT"]),
        "recovered": (23, []), "missed": (25, []),
    }
    codes = ["NEAR_LIMIT", "DOWNGRADE_GAP", "HALTED", "LATE_RECEIVE", "LATE_DELIVER", "LOGIN_LOCK", "USD_LIMIT"]

    def item(code, at, ref=None):
        return {"code": code, "reference": ref or str(codes.index(code) + 1) * 64, "atUs": at}

    samples = {}
    for name, (at, active) in seq.items():
        samples[name] = {"entity": "a" * 64, "atUs": at, "active": [item(code, at) for code in active],
                         "locks": [item("LOGIN_LOCK", 17)] if at >= 20 else [],
                         "changes": {"opened": [], "cleared": [], "historical": []}}
    samples["near"]["changes"]["opened"] = deepcopy(samples["near"]["active"])
    samples["active"]["changes"].update(opened=[item(x, 20) for x in codes[1:6]], cleared=[item("NEAR_LIMIT", 19)])
    samples["received"]["changes"]["cleared"] = [item("LATE_RECEIVE", 20)]
    samples["recovered"]["changes"]["cleared"] = [item(x, 20) for x in codes[1:6] if x != "LATE_RECEIVE"] + [item("USD_LIMIT", 19)]
    samples["missed"]["locks"].append(item("LOGIN_LOCK", 18, "b" * 64))
    samples["missed"]["changes"]["historical"] = [item("LOGIN_LOCK", 18, "b" * 64)]
    return samples


def events():
    def event(action, test=True, **extra):
        row = {"Package": drill.PACKAGE, "Action": action, **extra}
        if test:
            row["Test"] = drill.TEST
        return json.dumps(row)
    rows = [event("start", False), event("run")]
    for label, sample in fixture().items():
        line = "LOCAL_MONITOR " + label + " " + json.dumps(sample) + "\n"
        rows += [event("output", Output=line[:31]), event("output", Output=line[31:])]
    return rows + [event("pass"), event("output", False, Output="PASS\n"), event("pass", False)]


class MonitorDrill(unittest.TestCase):
    def test_cut_repeated_suppressed_and_unlock_reported(self):
        raw = "\n".join(events())
        with patch.dict(os.environ, {"LPMM_TEST_DSN": "fixture"}), patch.object(
                drill.subprocess, "run", return_value=SimpleNamespace(stdout=raw)) as run:
            report = drill.run()
        self.assertIn("^TestMonitorFacts$", run.call_args.args[0])
        self.assertEqual("1", run.call_args.kwargs["env"]["LPMM_TEST_MONITOR_FRAMES"])
        self.assertTrue(run.call_args.kwargs["check"] and run.call_args.kwargs["capture_output"])
        self.assertEqual((report["scope"], report["frames"]), ("LOCAL_PG_INBOX", 7))
        self.assertIs(report["externalDelivery"], False)
        self.assertIs(report["releaseApproved"], False)
        receipts = report["receipts"]
        self.assertEqual(len(receipts), 8)
        self.assertEqual(len({r["code"] for r in receipts}), 7)
        self.assertEqual([r["source"] for r in receipts if r["code"] == "LOGIN_LOCK"], ["active", "history"])
        for i, receipt in enumerate(receipts):
            self.assertEqual((receipt["link"], receipt["channel"]), (f"LOCAL-{i+1:03d}", "mock-inbox"))
            self.assertEqual(receipt["acknowledgedBy"], ("sim-oncall-A", "sim-oncall-B")[i % 2])
            self.assertEqual(receipt["escalatedTo"], (None, "sim-oncall-B")[i % 2])
            self.assertEqual(receipt["delayMs"], drill.policy()["acknowledgeMs"] - 1 + i % 2)
        self.assertNotRegex(json.dumps(report), r'[0-9a-f]{64}|"entity"|"reference"|fixture')
        with patch.dict(os.environ, {}, clear=True), patch.object(drill.subprocess, "run") as denied:
            self.assertRaises(drill.Blocked, drill.run)
            denied.assert_not_called()

    def test_delivery_identity_survives_reordering_and_recurrence(self):
        tickets = drill.verify(fixture())
        self.assertEqual([r.at_us for r in tickets if r.code == "LOGIN_LOCK"], [17, 18])
        one = drill.Notice("active", "USD_LIMIT", "a" * 64, 10)
        two = drill.Notice("active", "USD_LIMIT", "b" * 64, 10)
        three = drill.Notice("active", "USD_LIMIT", "a" * 64, 20)
        sequence = []
        original = drill.Inbox.send

        def record(inbox, key, kind, number):
            sequence.append(number)
            return original(inbox, key, kind, number)

        with patch.object(drill.Inbox, "send", record):
            report = drill.deliver([one, two, three])
        self.assertEqual([1, 2, 3, 3, 2, 1], sequence)
        self.assertEqual(len(report["receipts"]), 3)
        self.assertRaises(drill.Blocked, drill.deliver, [one, one])

    def test_requires_one_complete_fresh_run(self):
        lines = events()
        for bad in [[], lines[:-1], lines + lines, lines[:4] + lines[6:], lines[:4] + lines[2:],
                    lines[:2] + lines[4:6] + lines[2:4] + lines[6:]]:
            self.assertRaises(drill.Blocked, drill.frames, "\n".join(bad))
        raw = "\n".join(lines)
        for old, new in [('TestMonitorFacts', 'TestOther'), ('"pass"', '"skip"'), ('"pass"', '"fail"'),
                         ('"Action": "start"', '"Action":"start","Action":"start"'),
                         ('"start"', '"output"'), (drill.PACKAGE, "wrong"), ("clean", "absent")]:
            self.assertRaises(drill.Blocked, drill.frames, raw.replace(old, new, 1))

    def test_no_false_recovery_or_duplicate(self):
        cases = [
            ("received", ("atUs",), 20), ("received", ("entity",), "f" * 64),
            ("missed", ("atUs",), 24), ("repeat", ("locks",), []),
            ("repeat", ("active",), []), ("active", ("active", 0, "reference"), "raw"),
            ("active", ("locks", 0, "reference"), "b" * 64), ("active", ("locks", 0, "atUs"), 20),
            ("repeat", ("active", 0, "reference"), "c" * 64),
            ("repeat", ("active", 0, "atUs"), True), ("active", ("active", 0, "principal"), "extra"),
            ("repeat", ("locks", 0, "atUs"), 16), ("repeat", ("active", 1, "atUs"), 20),
            ("active", ("changes", "opened"), None), ("recovered", ("changes", "cleared"), []),
            ("received", ("changes", "cleared", 0, "atUs"), 22),
            ("repeat", ("changes", "opened"), fixture()["active"]["active"]),
            ("missed", ("changes", "historical"), []), ("missed", ("active",), fixture()["missed"]["locks"]),
            ("near", ("changes", "opened"), fixture()["near"]["active"] * 2),
        ]
        for scene, keys, value in cases:
            with self.subTest(scene=scene, keys=keys):
                rows = fixture()
                target = rows[scene]
                for key in keys[:-1]:
                    target = target[key]
                target[keys[-1]] = value
                self.assertRaises(drill.Blocked, drill.verify, rows)

    def test_rejects_unverified_delivery(self):
        raw = "\n".join(events())
        with patch.object(drill.Inbox, "acknowledge", return_value={"escalatedTo": "unapproved"}):
            self.assertRaises(drill.Blocked, drill.exercise, raw)
        with patch.object(drill.Inbox, "tick", return_value={}):
            self.assertRaises(drill.Blocked, drill.exercise, raw)
